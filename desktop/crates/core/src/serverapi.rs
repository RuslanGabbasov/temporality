//! Типизированный API-клиент Temporality Server (agent-kernel, §16 ТЗ).
//!
//! REST-операции `temporality.desktop/1` поверх [`HttpClient`]: ping, снимок
//! состояния, задачи, inbox, time blocks, календарь, агенты, артефакты, HITL,
//! узлы исполнения и Tool Requests. Ошибки сервера (401/403/404/409/422)
//! нормализуются в [`ServerApiError`]; идемпотентные GET повторяются по
//! [`RetryPolicy`]. Понимает и операционный стиль mock-сервера
//! (`POST /v1/desktop/{operation}`) как fallback для offline-очереди.

use std::sync::Arc;
use std::time::Duration;

use chrono::{DateTime, Utc};
use futures_util::future::BoxFuture;
use serde::de::DeserializeOwned;
use serde::{Deserialize, Serialize};
use serde_json::Value;

use crate::connection::ConnectionError;
use crate::http::HttpClient;
use crate::state::{MutationError, MutationExecutor, QueuedMutation};

/// Адрес agent-kernel по умолчанию (порт `KERNEL_HTTP_ADDR` в docker-compose).
pub const DEFAULT_SERVER_URL: &str = "http://localhost:8090";

/// Нормализация базового адреса сервера: только `http://`/`https://`, без
/// завершающих `/`; пустой адрес — [`DEFAULT_SERVER_URL`].
pub fn normalize_base_url(url: &str) -> Result<String, ConnectionError> {
    let url = url.trim();
    if url.is_empty() {
        return Ok(DEFAULT_SERVER_URL.to_string());
    }
    HttpClient::new(url)?;
    Ok(url.trim_end_matches('/').to_string())
}

/// Типизированная ошибка вызова серверного API.
#[derive(Debug, Clone, PartialEq, Eq, thiserror::Error)]
pub enum ServerApiError {
    #[error("требуется вход: {0}")]
    Unauthorized(String),
    #[error("доступ запрещён: {0}")]
    Forbidden(String),
    #[error("не найдено: {0}")]
    NotFound(String),
    #[error("конфликт: {message}")]
    Conflict {
        message: String,
        server_version: Option<u64>,
    },
    #[error("некорректный запрос: {0}")]
    Validation(String),
    #[error("сервер вернул {status}: {message}")]
    Server { status: u16, message: String },
    #[error("сервер недоступен: {0}")]
    Unavailable(String),
    #[error("нарушение протокола: {0}")]
    Protocol(String),
}

impl ServerApiError {
    /// Сервер недоступен или не принял учётные данные: команда уходит
    /// в локальный fallback и offline-очередь (§16.3).
    pub fn is_recoverable(&self) -> bool {
        matches!(self, Self::Unavailable(_) | Self::Unauthorized(_))
    }

    /// Нет сети/сервера: безопасные изменения ставятся в offline-очередь.
    /// При 401 изменения НЕ ставятся в очередь — нужна повторная авторизация.
    pub fn is_offline(&self) -> bool {
        matches!(self, Self::Unavailable(_))
    }

    /// 401 — состояние «unauthenticated» для индикатора UI.
    pub fn is_unauthenticated(&self) -> bool {
        matches!(self, Self::Unauthorized(_))
    }
}

/// Повторная политика для идемпотентных GET.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct RetryPolicy {
    pub attempts: u32,
    pub base_delay: Duration,
}

impl Default for RetryPolicy {
    fn default() -> Self {
        Self {
            attempts: 3,
            base_delay: Duration::from_millis(200),
        }
    }
}

/// Ответ `POST /v1/auth/login` (`{token,user_id,subject}`; alias — `access_token`).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct LoginResponse {
    #[serde(alias = "access_token")]
    pub token: String,
    #[serde(default)]
    pub user_id: String,
    #[serde(default)]
    pub subject: String,
}

/// Ответ `GET /v1/desktop/ping`.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct PingResponse {
    pub protocol_version: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub server_time: Option<DateTime<Utc>>,
}

/// Состояние авторизации для Settings / offline-индикатора.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ServerAuthStatus {
    pub base_url: String,
    /// `unconfigured` | `unauthenticated` | `authenticated`.
    pub auth_state: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub user_id: Option<String>,
}

// ---------------------------------------------------------------------------
// Клиент
// ---------------------------------------------------------------------------

pub struct ServerApiClient {
    http: Arc<HttpClient>,
    base_url: String,
    client_id: String,
    retry: RetryPolicy,
}

impl ServerApiClient {
    pub fn new(base_url: &str) -> Result<Self, ConnectionError> {
        Ok(Self {
            http: Arc::new(HttpClient::new(base_url)?),
            base_url: base_url.trim_end_matches('/').to_string(),
            client_id: "temporality-desktop".to_string(),
            retry: RetryPolicy::default(),
        })
    }

    pub fn with_token(self, token: Option<String>) -> Self {
        Self {
            http: Arc::new(self.http.as_ref().clone().with_token(token)),
            ..self
        }
    }

    pub fn with_client_id(self, client_id: impl Into<String>) -> Self {
        Self {
            client_id: client_id.into(),
            ..self
        }
    }

    pub fn with_retry(self, retry: RetryPolicy) -> Self {
        Self { retry, ..self }
    }

    pub fn base_url(&self) -> &str {
        &self.base_url
    }

    /// Сырой вызов с нормализацией ошибок (без повторов).
    pub async fn call(&self, method: &str, path: &str, body: Option<&Value>) -> Result<Value, ServerApiError> {
        let (status, value) = self
            .http
            .request_status(method, path, body)
            .await
            .map_err(|error| match error {
                ConnectionError::Transport(message) => ServerApiError::Unavailable(message),
                other => ServerApiError::Protocol(other.to_string()),
            })?;
        if (200..300).contains(&status) {
            return Ok(value);
        }
        Err(status_error(status, &value))
    }

    /// Идемпотентный GET с повторами при недоступности и 5xx.
    async fn call_retry(&self, method: &str, path: &str) -> Result<Value, ServerApiError> {
        let mut attempt = 0u32;
        loop {
            match self.call(method, path, None).await {
                Ok(value) => return Ok(value),
                Err(error) if attempt + 1 < self.retry.attempts && is_retryable(&error) => {
                    tokio::time::sleep(self.retry.base_delay * 2u32.pow(attempt)).await;
                    attempt += 1;
                }
                Err(error) => return Err(error),
            }
        }
    }

    async fn entity<T: DeserializeOwned>(
        &self,
        method: &str,
        path: &str,
        body: Option<&Value>,
        keys: &[&str],
    ) -> Result<T, ServerApiError> {
        let value = self.call(method, path, body).await?;
        decode(value, keys)
    }

    async fn entity_retry<T: DeserializeOwned>(&self, path: &str, keys: &[&str]) -> Result<T, ServerApiError> {
        let value = self.call_retry("GET", path).await?;
        decode(value, keys)
    }

    async fn list_retry<T: DeserializeOwned>(&self, path: &str, keys: &[&str]) -> Result<Vec<T>, ServerApiError> {
        let value = self.call_retry("GET", path).await?;
        decode_list(value, keys)
    }

    /// Запись с fallback на операционный стиль mock-сервера (`404` маршрута).
    async fn entity_fallback<T: DeserializeOwned>(
        &self,
        method: &str,
        path: &str,
        body: Option<&Value>,
        keys: &[&str],
        operation: &str,
    ) -> Result<T, ServerApiError> {
        match self.entity(method, path, body, keys).await {
            Err(ServerApiError::NotFound(_)) => {
                let value = self.call("POST", &format!("/v1/desktop/{operation}"), body).await?;
                decode(value, keys)
            }
            other => other,
        }
    }

    async fn fire(&self, method: &str, path: &str, body: Option<&Value>) -> Result<(), ServerApiError> {
        self.call(method, path, body).await.map(|_| ())
    }

    // -- Auth ---------------------------------------------------------------

    /// `POST /v1/auth/login` → bearer-токен (OIDC покрывается тем же токеном из настроек).
    pub async fn login(&self, login: &str, password: &str) -> Result<LoginResponse, ServerApiError> {
        let body = serde_json::json!({ "login": login, "password": password });
        self.entity("POST", "/v1/auth/login", Some(&body), &[]).await
    }

    /// `GET /v1/desktop/ping` — версия протокола и серверное время.
    pub async fn ping(&self) -> Result<PingResponse, ServerApiError> {
        self.entity_retry("/v1/desktop/ping", &[]).await
    }

    /// `GET /v1/desktop/state` — снимок всех сущностей (начальная загрузка / gap).
    pub async fn fetch_state(&self) -> Result<protocol::UserStateSnapshot, ServerApiError> {
        self.entity_retry("/v1/desktop/state", &[]).await
    }

    // -- Задачи -------------------------------------------------------------

    /// `POST /v1/desktop/tasks`.
    pub async fn create_task(&self, cmd: &protocol::api::CreateTaskCommand) -> Result<protocol::Task, ServerApiError> {
        let body = to_value(cmd)?;
        self.entity_fallback("POST", "/v1/desktop/tasks", Some(&body), &["task"], "tasks.create")
            .await
    }

    /// `PATCH /v1/desktop/tasks/{id}`.
    pub async fn update_task(&self, cmd: &protocol::api::UpdateTaskCommand) -> Result<protocol::Task, ServerApiError> {
        let body = to_value(cmd)?;
        let path = format!("/v1/desktop/tasks/{}", cmd.task_id.as_str());
        self.entity_fallback("PATCH", &path, Some(&body), &["task"], "tasks.update")
            .await
    }

    /// `DELETE /v1/desktop/tasks/{id}`.
    pub async fn delete_task(&self, task_id: &str) -> Result<(), ServerApiError> {
        self.fire("DELETE", &format!("/v1/desktop/tasks/{task_id}"), None).await
    }

    /// `PUT /v1/desktop/tasks/{id}/recurrence` — правило повторяющейся задачи.
    pub async fn set_recurrence(&self, cmd: &protocol::api::SetRecurrenceCommand) -> Result<(), ServerApiError> {
        let body = to_value(&cmd.rule)?;
        self.fire(
            "PUT",
            &format!("/v1/desktop/tasks/{}/recurrence", cmd.task_id.as_str()),
            Some(&body),
        )
        .await
    }

    /// `DELETE /v1/desktop/tasks/{id}/recurrence` — остановить серию.
    pub async fn clear_recurrence(&self, task_id: &str) -> Result<(), ServerApiError> {
        self.fire("DELETE", &format!("/v1/desktop/tasks/{task_id}/recurrence"), None)
            .await
    }

    /// `DELETE /v1/desktop/tasks/{id}/delegation` — отмена делегирования.
    pub async fn undelegate_task(&self, task_id: &str) -> Result<protocol::Task, ServerApiError> {
        self.entity("DELETE", &format!("/v1/desktop/tasks/{task_id}/delegation"), None, &["task"])
            .await
    }

    /// `POST /v1/desktop/tasks/{id}/delegate` → задача агента.
    pub async fn delegate_task(
        &self,
        cmd: &protocol::api::DelegateTaskCommand,
    ) -> Result<protocol::AgentTask, ServerApiError> {
        let body = to_value(cmd)?;
        let path = format!("/v1/desktop/tasks/{}/delegate", cmd.task_id.as_str());
        self.entity_fallback("POST", &path, Some(&body), &["agent_task"], "tasks.delegate")
            .await
    }

    // -- Inbox ---------------------------------------------------------------

    /// `POST /v1/desktop/inbox`.
    pub async fn create_inbox_item(&self, text: &str) -> Result<protocol::InboxItem, ServerApiError> {
        let body = serde_json::json!({ "text": text });
        self.entity_fallback("POST", "/v1/desktop/inbox", Some(&body), &["inbox_item", "item"], "inbox.create")
            .await
    }

    /// `POST /v1/desktop/inbox/{id}/triage`.
    ///
    /// Клиентский словарь действий (`process`/`dismiss`/`reopen`) нормализуется
    /// к серверному (`create_task`/`dismiss`/`defer`); серверные значения
    /// проходят без изменений.
    pub async fn triage_inbox_item(
        &self,
        item_id: &str,
        body: &Value,
    ) -> Result<(), ServerApiError> {
        let mut body = body.clone();
        if let Some(obj) = body.as_object_mut() {
            if let Some(action) = obj.get("action").and_then(|a| a.as_str()) {
                let normalized = match action {
                    "process" | "accept" | "create_task" => "create_task",
                    "dismiss" | "reject" => "dismiss",
                    "reopen" | "defer" => "defer",
                    other => other,
                };
                obj.insert("action".into(), Value::String(normalized.into()));
            }
        }
        self.fire("POST", &format!("/v1/desktop/inbox/{item_id}/triage"), Some(&body))
            .await
    }

    // -- Календарь и time blocks --------------------------------------------

    /// `POST /v1/desktop/time-blocks`.
    pub async fn create_time_block(
        &self,
        cmd: &protocol::api::CreateTimeBlockCommand,
    ) -> Result<protocol::TimeBlock, ServerApiError> {
        let body = to_value(cmd)?;
        self.entity_fallback(
            "POST",
            "/v1/desktop/time-blocks",
            Some(&body),
            &["time_block"],
            "timeblocks.create",
        )
        .await
    }

    /// `PATCH /v1/desktop/time-blocks/{id}` (перенос/уточнение блока).
    pub async fn update_time_block(
        &self,
        block_id: &str,
        body: &Value,
    ) -> Result<protocol::TimeBlock, ServerApiError> {
        self.entity_fallback(
            "PATCH",
            &format!("/v1/desktop/time-blocks/{block_id}"),
            Some(body),
            &["time_block"],
            "timeblocks.update",
        )
        .await
    }

    /// `DELETE /v1/desktop/time-blocks/{id}`.
    pub async fn delete_time_block(&self, block_id: &str) -> Result<(), ServerApiError> {
        self.fire("DELETE", &format!("/v1/desktop/time-blocks/{block_id}"), None)
            .await
    }

    /// `GET /v1/desktop/calendar/conflicts?date=`.
    pub async fn calendar_conflicts(&self, date: &str) -> Result<Vec<protocol::CalendarConflict>, ServerApiError> {
        self.list_retry(
            &format!("/v1/desktop/calendar/conflicts?date={}", encode_query(day_param(date))),
            &["conflicts", "calendar_conflicts"],
        )
        .await
    }

    /// `GET /v1/desktop/calendar/planning-suggestions?date=`.
    pub async fn planning_suggestions(
        &self,
        date: &str,
    ) -> Result<Vec<protocol::PlanningSuggestion>, ServerApiError> {
        self.list_retry(
            &format!(
                "/v1/desktop/calendar/planning-suggestions?date={}",
                encode_query(day_param(date))
            ),
            &["suggestions", "planning_suggestions"],
        )
        .await
    }

    // -- Агенты и диалоги ----------------------------------------------------

    /// `GET /v1/desktop/agents`.
    pub async fn list_agents(&self) -> Result<Vec<protocol::Agent>, ServerApiError> {
        self.list_retry("/v1/desktop/agents", &["agents"]).await
    }

    /// `GET /v1/desktop/agent-tasks`.
    pub async fn list_agent_tasks(&self) -> Result<Vec<protocol::AgentTask>, ServerApiError> {
        self.list_retry("/v1/desktop/agent-tasks", &["agent_tasks"]).await
    }

    /// `GET /v1/desktop/agents/activity`.
    pub async fn agent_activity(&self) -> Result<Vec<protocol::AgentActivity>, ServerApiError> {
        self.list_retry("/v1/desktop/agents/activity", &["activity", "agents_activity"])
            .await
    }

    /// `POST /v1/desktop/messages` → сообщение диалога.
    pub async fn send_message(
        &self,
        cmd: &protocol::api::SendMessageCommand,
    ) -> Result<protocol::DialogMessage, ServerApiError> {
        let body = to_value(cmd)?;
        self.entity_fallback("POST", "/v1/desktop/messages", Some(&body), &["message"], "messages.send")
            .await
    }

    /// `POST /v1/desktop/agent-tasks/{id}/cancel` — остановка текущей
    /// генерации или операции потока (§4.6 плана UX). false — в полёте
    /// ничего нет (уже завершилось или неизвестно).
    pub async fn cancel_agent_task(&self, task_id: &str, message_id: &str) -> Result<bool, ServerApiError> {
        let body = serde_json::json!({ "message_id": message_id });
        self.entity(
            "POST",
            &format!("/v1/desktop/agent-tasks/{task_id}/cancel"),
            Some(&body),
            &["cancelled"],
        )
        .await
    }

    /// `GET /v1/workspace/artifacts/{id}/annotations?version=` — замечания
    /// к фрагментам версии документа (§6.4 плана UX).
    pub async fn artifact_annotations(
        &self,
        artifact_id: &str,
        version: i32,
    ) -> Result<Vec<protocol::ArtifactAnnotation>, ServerApiError> {
        self.list_retry(
            &format!("/v1/workspace/artifacts/{artifact_id}/annotations?version={version}"),
            &["annotations"],
        )
        .await
    }

    /// `POST /v1/workspace/artifacts/{id}/annotations` → созданное замечание
    /// (сервер отдаёт сущность без обёртки).
    pub async fn add_artifact_annotation(
        &self,
        artifact_id: &str,
        body: &Value,
    ) -> Result<protocol::ArtifactAnnotation, ServerApiError> {
        self.entity(
            "POST",
            &format!("/v1/workspace/artifacts/{artifact_id}/annotations"),
            Some(body),
            &["annotation"],
        )
        .await
    }

    /// `DELETE /v1/workspace/artifacts/{id}/annotations/{annotation_id}`.
    pub async fn delete_artifact_annotation(
        &self,
        artifact_id: &str,
        annotation_id: &str,
    ) -> Result<(), ServerApiError> {
        self.fire(
            "DELETE",
            &format!("/v1/workspace/artifacts/{artifact_id}/annotations/{annotation_id}"),
            None,
        )
        .await
    }

    /// `GET /v1/desktop/agents/{id}/dialog`.
    pub async fn agent_dialog(&self, agent_id: &str) -> Result<Vec<protocol::DialogMessage>, ServerApiError> {
        self.list_retry(
            &format!("/v1/desktop/agents/{agent_id}/dialog"),
            &["dialog", "messages"],
        )
        .await
    }

    // -- Артефакты -----------------------------------------------------------

    /// `GET /v1/desktop/artifacts`.
    pub async fn list_artifacts(&self) -> Result<Vec<protocol::Artifact>, ServerApiError> {
        self.list_retry("/v1/desktop/artifacts", &["artifacts"]).await
    }

    /// `GET /v1/desktop/artifacts/{id}`.
    pub async fn get_artifact(&self, artifact_id: &str) -> Result<protocol::Artifact, ServerApiError> {
        self.entity_retry(&format!("/v1/desktop/artifacts/{artifact_id}"), &["artifact"])
            .await
    }

    /// `POST /v1/desktop/artifacts` — создание артефакта (файл для агента).
    pub async fn create_artifact(
        &self,
        title: &str,
        description: &str,
        content: &str,
        mime_type: &str,
    ) -> Result<protocol::Artifact, ServerApiError> {
        let body = serde_json::json!({
            "title": title,
            "description": description,
            "content": content,
            "mime_type": mime_type,
        });
        self.entity("POST", "/v1/desktop/artifacts", Some(&body), &["artifact"])
            .await
    }

    /// `POST /v1/desktop/artifacts/{id}/review`.
    pub async fn review_artifact(
        &self,
        cmd: &protocol::api::ArtifactReviewCommand,
    ) -> Result<protocol::Artifact, ServerApiError> {
        let body = to_value(cmd)?;
        let path = format!("/v1/desktop/artifacts/{}/review", cmd.artifact_id.as_str());
        self.entity_fallback("POST", &path, Some(&body), &["artifact"], "artifacts.review")
            .await
    }

    /// `POST /v1/desktop/goals` — создание цели (сага проекта).
    pub async fn create_goal(&self, cmd: &protocol::api::CreateGoalCommand) -> Result<protocol::Goal, ServerApiError> {
        let body = to_value(cmd)?;
        self.entity_fallback("POST", "/v1/desktop/goals", Some(&body), &["goal"], "goals.create")
            .await
    }

    /// `GET /v1/desktop/users` — каталог людей (выбор исполнителя).
    pub async fn list_users(&self) -> Result<Vec<protocol::Person>, ServerApiError> {
        self.list_retry("/v1/desktop/users", &["users"]).await
    }

    /// `PATCH /v1/desktop/artifacts/{id}` — правка (approved → новая редакция).
    pub async fn update_artifact(
        &self,
        cmd: &protocol::api::UpdateArtifactCommand,
    ) -> Result<protocol::Artifact, ServerApiError> {
        let body = to_value(cmd)?;
        let path = format!("/v1/desktop/artifacts/{}", cmd.artifact_id.as_str());
        self.entity_fallback("PATCH", &path, Some(&body), &["artifact"], "artifacts.update")
            .await
    }

    // -- HITL ---------------------------------------------------------------

    /// `GET /v1/desktop/hitl`.
    pub async fn list_hitl(&self) -> Result<Vec<protocol::HITLRequestWithContext>, ServerApiError> {
        self.list_retry("/v1/desktop/hitl", &["hitl_requests", "requests", "hitl"])
            .await
    }

    /// `POST /v1/desktop/hitl/{id}/decision`.
    pub async fn hitl_decision(
        &self,
        cmd: &protocol::api::HITLDecisionCommand,
    ) -> Result<(), ServerApiError> {
        let body = to_value(cmd)?;
        let path = format!("/v1/desktop/hitl/{}/decision", cmd.decision.request_id.as_str());
        match self.fire("POST", &path, Some(&body)).await {
            Err(ServerApiError::NotFound(_)) => {
                self.fire("POST", "/v1/desktop/hitl.decide", Some(&body)).await
            }
            other => other,
        }
    }

    // -- Узлы исполнения -----------------------------------------------------

    /// `POST /v1/desktop/nodes` (регистрация Local Execution Node).
    pub async fn register_node(
        &self,
        cmd: &protocol::api::RegisterNodeCommand,
    ) -> Result<(), ServerApiError> {
        let body = to_value(cmd)?;
        match self.fire("POST", "/v1/desktop/nodes", Some(&body)).await {
            Err(ServerApiError::NotFound(_)) => {
                self.fire("POST", "/v1/desktop/nodes.register", Some(&body)).await
            }
            other => other,
        }
    }

    /// `GET /v1/desktop/nodes`.
    pub async fn list_nodes(&self) -> Result<Vec<protocol::ExecutionNode>, ServerApiError> {
        self.list_retry("/v1/desktop/nodes", &["nodes"]).await
    }

    /// `DELETE /v1/desktop/nodes/{id}`.
    pub async fn delete_node(&self, node_id: &str) -> Result<(), ServerApiError> {
        self.fire("DELETE", &format!("/v1/desktop/nodes/{node_id}"), None)
            .await
    }

    /// `POST /v1/desktop/nodes/{id}/heartbeat`.
    pub async fn node_heartbeat(&self, node_id: &str, body: &Value) -> Result<(), ServerApiError> {
        self.fire("POST", &format!("/v1/desktop/nodes/{node_id}/heartbeat"), Some(body))
            .await
    }

    // -- Tool Requests --------------------------------------------------------

    /// `POST /v1/desktop/tool-requests`.
    pub async fn create_tool_request(&self, request: &protocol::ToolRequest) -> Result<(), ServerApiError> {
        let body = to_value(request)?;
        self.fire("POST", "/v1/desktop/tool-requests", Some(&body)).await
    }

    /// `GET /v1/desktop/tool-requests`.
    pub async fn list_tool_requests(&self) -> Result<Vec<protocol::ToolRequest>, ServerApiError> {
        self.list_retry("/v1/desktop/tool-requests", &["tool_requests", "requests"])
            .await
    }

    /// `POST /v1/desktop/tool-requests/{id}/result` — тело: «голый» ToolResult.
    pub async fn submit_tool_result(
        &self,
        cmd: &protocol::api::SubmitToolResultCommand,
    ) -> Result<(), ServerApiError> {
        let body = to_value(&cmd.result)?;
        let path = format!("/v1/desktop/tool-requests/{}/result", cmd.result.request_id.as_str());
        match self.fire("POST", &path, Some(&body)).await {
            Err(ServerApiError::NotFound(_)) => {
                let wrapped = serde_json::json!({ "request_id": cmd.result.request_id.as_str(), "result": body });
                self.fire("POST", "/v1/desktop/results.submit", Some(&wrapped)).await
            }
            other => other,
        }
    }

    /// `POST /v1/desktop/tool-requests/{id}/cancel`.
    pub async fn cancel_tool_request(&self, request_id: &str) -> Result<(), ServerApiError> {
        self.fire("POST", &format!("/v1/desktop/tool-requests/{request_id}/cancel"), None)
            .await
    }

    /// `POST /v1/desktop/tool-requests/{id}/stream` — включает потоковый вывод.
    pub async fn stream_tool_request(&self, request_id: &str, body: &Value) -> Result<(), ServerApiError> {
        self.fire(
            "POST",
            &format!("/v1/desktop/tool-requests/{request_id}/stream"),
            Some(body),
        )
        .await
    }

    // -- WS: потоковый вывод исполнения ----------------------------------------

    /// WS `GET /v1/desktop/execution`: рукопожатие `hello` → `hello_ack`, затем
    /// чанки [`protocol::ExecutionStreamChunk`] до терминального статуса или
    /// закрытия канала (mock-server чанкует без рукопожатия — обе формы читаются).
    pub async fn execution_stream(
        &self,
        tool_request_id: &str,
    ) -> Result<Vec<protocol::ExecutionStreamChunk>, ServerApiError> {
        use futures_util::{SinkExt, StreamExt};
        use tokio_tungstenite::tungstenite::Message;

        let url = format!(
            "{}/v1/desktop/execution?tool_request_id={}",
            ws_base(&self.base_url),
            encode_query(tool_request_id)
        );
        let (ws, _) = tokio_tungstenite::connect_async(&url)
            .await
            .map_err(|error| ServerApiError::Unavailable(error.to_string()))?;
        let (mut tx, mut rx) = ws.split();

        let hello = protocol::ClientMessage::Hello(protocol::HelloRequest {
            protocol_version: protocol::PROTOCOL_VERSION.to_string(),
            client_id: self.client_id.clone(),
            client_version: env!("CARGO_PKG_VERSION").to_string(),
            last_event_cursor: None,
        });
        let text = serde_json::to_string(&hello).map_err(|error| ServerApiError::Protocol(error.to_string()))?;
        tx.send(Message::Text(text.into()))
            .await
            .map_err(|error| ServerApiError::Unavailable(error.to_string()))?;

        let mut chunks = Vec::new();
        while let Some(message) = rx.next().await {
            match message {
                Ok(Message::Text(text)) => {
                    let value: Value =
                        serde_json::from_str(&text).map_err(|error| ServerApiError::Protocol(error.to_string()))?;
                    if value.get("tool_request_id").is_some() {
                        let chunk: protocol::ExecutionStreamChunk = serde_json::from_value(value)
                            .map_err(|error| ServerApiError::Protocol(error.to_string()))?;
                        let finished = matches!(chunk.chunk.as_str(), "completed" | "failed" | "cancelled");
                        chunks.push(chunk);
                        if finished {
                            break;
                        }
                    } else if value.get("type").and_then(Value::as_str) == Some("error") {
                        return Err(ServerApiError::Protocol(value.to_string()));
                    }
                    // hello_ack и прочие служебные кадры пропускаются.
                }
                Ok(Message::Close(_)) | Err(_) => break,
                Ok(_) => {}
            }
        }
        let _ = tx.close().await;
        Ok(chunks)
    }

    // -- Offline-очередь --------------------------------------------------------

    /// Применение мутации offline-очереди: REST-маршрут, при 404 маршрута —
    /// операционный стиль mock-сервера (`POST /v1/desktop/{operation}`).
    pub async fn apply_operation(&self, operation: &str, payload: &Value) -> Result<(), ServerApiError> {
        if let Some((method, path)) = route_mutation(operation, payload) {
            match self.call(&method, &path, Some(payload)).await {
                Err(ServerApiError::NotFound(_)) => {
                    self.fire("POST", &format!("/v1/desktop/{operation}"), Some(payload)).await
                }
                other => other.map(|_| ()),
            }
        } else {
            self.fire("POST", &format!("/v1/desktop/{operation}"), Some(payload)).await
        }
    }
}

impl MutationExecutor for ServerApiClient {
    fn current_version(&self, _entity_type: &str, _entity_id: &str) -> BoxFuture<'_, Option<u64>> {
        Box::pin(async { None })
    }

    fn apply(&self, mutation: &QueuedMutation) -> BoxFuture<'_, Result<(), MutationError>> {
        let operation = mutation.operation.clone();
        let payload = mutation.payload.clone();
        Box::pin(async move {
            self.apply_operation(&operation, &payload)
                .await
                .map_err(|error| MutationError {
                    message: error.to_string(),
                    server_version: match error {
                        ServerApiError::Conflict { server_version, .. } => server_version,
                        _ => None,
                    },
                })
        })
    }
}

// ---------------------------------------------------------------------------
// Маршрутизация offline-очереди
// ---------------------------------------------------------------------------

/// REST-маршрут операции offline-очереди (`POST /v1/desktop/tasks` и т.п.).
fn route_mutation(operation: &str, payload: &Value) -> Option<(String, String)> {
    let id = |key: &str| -> Option<String> {
        let source = payload
            .get(key)
            .or_else(|| payload.get("decision").and_then(|decision| decision.get(key)))
            .or_else(|| payload.get("result").and_then(|result| result.get(key)));
        source
            .and_then(Value::as_str)
            .map(str::to_string)
            .or_else(|| source.map(|value| value.to_string().trim_matches('"').to_string()))
    };
    match operation {
        "tasks.create" | "create_task" => Some(("POST".into(), "/v1/desktop/tasks".into())),
        "tasks.update" | "update_task" => Some(("PATCH".into(), format!("/v1/desktop/tasks/{}", id("task_id")?))),
        "tasks.delete" | "delete_task" => Some(("DELETE".into(), format!("/v1/desktop/tasks/{}", id("task_id")?))),
        "tasks.delegate" | "delegate_task" => Some((
            "POST".into(),
            format!("/v1/desktop/tasks/{}/delegate", id("task_id")?),
        )),
        "inbox.create" | "create_inbox_item" => Some(("POST".into(), "/v1/desktop/inbox".into())),
        "inbox.triage" | "triage_inbox_item" => Some((
            "POST".into(),
            format!("/v1/desktop/inbox/{}/triage", id("item_id")?),
        )),
        "timeblocks.create" | "create_time_block" => Some(("POST".into(), "/v1/desktop/time-blocks".into())),
        "timeblocks.update" | "move_time_block" => Some((
            "PATCH".into(),
            format!("/v1/desktop/time-blocks/{}", id("block_id").or_else(|| id("id"))?),
        )),
        "timeblocks.delete" => Some((
            "DELETE".into(),
            format!("/v1/desktop/time-blocks/{}", id("block_id").or_else(|| id("id"))?),
        )),
        "messages.send" | "send_message" => Some(("POST".into(), "/v1/desktop/messages".into())),
        "hitl.decide" | "decide_hitl" | "defer_hitl" => Some((
            "POST".into(),
            format!("/v1/desktop/hitl/{}/decision", id("request_id")?),
        )),
        "artifacts.review" | "review_artifact" => Some((
            "POST".into(),
            format!("/v1/desktop/artifacts/{}/review", id("artifact_id")?),
        )),
        "artifacts.update" | "update_artifact" => Some((
            "PATCH".into(),
            format!("/v1/desktop/artifacts/{}", id("artifact_id")?),
        )),
        "goals.create" | "create_goal" => Some(("POST".into(), "/v1/desktop/goals".into())),
        "tasks.recurrence" | "set_task_recurrence" => Some((
            "PUT".into(),
            format!("/v1/desktop/tasks/{}/recurrence", id("task_id")?),
        )),
        "tasks.recurrence.clear" | "clear_task_recurrence" => Some((
            "DELETE".into(),
            format!("/v1/desktop/tasks/{}/recurrence", id("task_id")?),
        )),
        "tasks.undelegate" | "undelegate_task" => Some((
            "DELETE".into(),
            format!("/v1/desktop/tasks/{}/delegation", id("task_id")?),
        )),
        "nodes.register" => Some(("POST".into(), "/v1/desktop/nodes".into())),
        "results.submit" => Some((
            "POST".into(),
            format!("/v1/desktop/tool-requests/{}/result", id("request_id")?),
        )),
        "tool_requests.cancel" => Some((
            "POST".into(),
            format!("/v1/desktop/tool-requests/{}/cancel", id("request_id")?),
        )),
        _ => None,
    }
}

// ---------------------------------------------------------------------------
// Разбор ответов
// ---------------------------------------------------------------------------

fn to_value<T: Serialize>(value: &T) -> Result<Value, ServerApiError> {
    serde_json::to_value(value).map_err(|error| ServerApiError::Protocol(error.to_string()))
}

/// Сущность из ответа: обёртка `{ "<key>": {...} }` или «голый» JSON сущности.
fn decode<T: DeserializeOwned>(value: Value, keys: &[&str]) -> Result<T, ServerApiError> {
    let mut value = value;
    crate::wire_compat::normalize_wire(&mut value);
    for key in keys {
        if let Some(inner) = value.get(key) {
            if !inner.is_null() {
                return serde_json::from_value(inner.clone())
                    .map_err(|error| ServerApiError::Protocol(format!("{key}: {error}")));
            }
        }
    }
    serde_json::from_value(value).map_err(|error| ServerApiError::Protocol(error.to_string()))
}

/// Список из ответа: JSON-массив или обёртка `{ "<key>": [...] }`.
fn decode_list<T: DeserializeOwned>(value: Value, keys: &[&str]) -> Result<Vec<T>, ServerApiError> {
    let mut value = value;
    crate::wire_compat::normalize_wire(&mut value);
    if value.is_array() {
        return serde_json::from_value(value).map_err(|error| ServerApiError::Protocol(error.to_string()));
    }
    for key in keys {
        if let Some(inner) = value.get(key) {
            if inner.is_array() {
                return serde_json::from_value(inner.clone())
                    .map_err(|error| ServerApiError::Protocol(format!("{key}: {error}")));
            }
        }
    }
    if value.is_null() {
        return Ok(Vec::new());
    }
    Err(ServerApiError::Protocol(format!(
        "ожидался список ({keys:?}), получен: {value}"
    )))
}

fn status_error(status: u16, value: &Value) -> ServerApiError {
    let code = value.get("code").and_then(Value::as_str).unwrap_or_default();
    let message = value
        .get("message")
        .or_else(|| value.get("error"))
        .and_then(Value::as_str)
        .map(str::to_string)
        .filter(|text| !text.is_empty())
        .unwrap_or_else(|| format!("http status {status}"));
    match status {
        401 => ServerApiError::Unauthorized(message),
        403 => ServerApiError::Forbidden(message),
        404 => ServerApiError::NotFound(message),
        409 => ServerApiError::Conflict {
            message,
            server_version: value
                .get("server_version")
                .or_else(|| value.get("version"))
                .and_then(Value::as_u64),
        },
        400 | 422 => ServerApiError::Validation(if code.is_empty() { message } else { format!("{code}: {message}") }),
        _ => ServerApiError::Server { status, message },
    }
}

fn is_retryable(error: &ServerApiError) -> bool {
    matches!(error, ServerApiError::Unavailable(_) | ServerApiError::Server { .. })
}

/// Сервер календаря принимает день в YYYY-MM-DD; полные ISO-даты клиентов
/// сводятся к дню.
fn day_param(date: &str) -> &str {
    if date.len() > 10 {
        &date[..10]
    } else {
        date
    }
}

fn encode_query(value: &str) -> String {
    let mut out = String::with_capacity(value.len());
    for byte in value.bytes() {
        match byte {
            b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'-' | b'_' | b'.' | b'~' => out.push(byte as char),
            _ => out.push_str(&format!("%{byte:02X}")),
        }
    }
    out
}

fn ws_base(base_url: &str) -> String {
    let (scheme, rest) = match base_url.strip_prefix("https://") {
        Some(rest) => ("wss", rest),
        None => ("ws", base_url.strip_prefix("http://").unwrap_or(base_url)),
    };
    format!("{scheme}://{}", rest.trim_end_matches('/'))
}

#[cfg(test)]
mod tests {
    use std::sync::Mutex;

    use serde_json::json;
    use tokio::io::{AsyncReadExt, AsyncWriteExt};

    use super::*;

    /// Одноразовый HTTP-сервер: фиксирует запросы и отвечает заготовкой.
    async fn fake_server(responses: Vec<String>) -> (u16, Arc<Mutex<Vec<String>>>) {
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        let requests = Arc::new(Mutex::new(Vec::new()));
        let captured = Arc::clone(&requests);
        tokio::spawn(async move {
            for response in responses {
                let Ok((mut socket, _)) = listener.accept().await else {
                    return;
                };
                let mut buf = vec![0u8; 16384];
                let mut request = Vec::new();
                loop {
                    let Ok(n) = socket.read(&mut buf).await else {
                        return;
                    };
                    if n == 0 {
                        break;
                    }
                    request.extend_from_slice(&buf[..n]);
                    let done = request
                        .windows(4)
                        .position(|w| w == b"\r\n\r\n")
                        .and_then(|split| {
                            let head = String::from_utf8_lossy(&request[..split]).to_ascii_lowercase();
                            let length = head
                                .lines()
                                .find(|line| line.starts_with("content-length:"))
                                .and_then(|line| line.split(':').nth(1))
                                .and_then(|value| value.trim().parse::<usize>().ok())
                                .unwrap_or(0);
                            Some(request.len() >= split + 4 + length)
                        })
                        .unwrap_or(false);
                    if done {
                        break;
                    }
                }
                captured
                    .lock()
                    .unwrap()
                    .push(String::from_utf8_lossy(&request).to_string());
                let _ = socket.write_all(response.as_bytes()).await;
                let _ = socket.shutdown().await;
            }
        });
        (port, requests)
    }

    fn response(status: &str, body: &str) -> String {
        format!(
            "HTTP/1.1 {status}\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}",
            body.len()
        )
    }

    fn task_body() -> String {
        r#"{"id":"task-9","title":"Из сервера","status":"planned","priority":"normal","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}"#.into()
    }

    #[tokio::test]
    async fn create_task_posts_rest_route_and_parses_entity() {
        let (port, requests) = fake_server(vec![response("200 OK", &task_body())]).await;
        let api = ServerApiClient::new(&format!("http://127.0.0.1:{port}")).unwrap();
        let cmd = protocol::api::CreateTaskCommand {
            text: "Из сервера".into(),
            title: None,
            description: None,
            project_id: None,
            due_at: None,
            scheduled_at: None,
            priority: None,
            estimate_minutes: None,
            source_inbox_item_id: None,
        };
        let task = api.create_task(&cmd).await.unwrap();
        assert_eq!(task.title, "Из сервера");
        let request = requests.lock().unwrap()[0].clone();
        assert!(request.starts_with("POST /v1/desktop/tasks HTTP/1.1"), "{request}");
        assert!(request.contains("\"text\":\"Из сервера\""), "{request}");
    }

    #[tokio::test]
    async fn wrapped_entities_and_lists_are_decoded() {
        let (port, requests) = fake_server(vec![
            response("200 OK", r#"{"ok":true,"task":{"id":"t1","title":"Обёртка","status":"inbox","priority":"low","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"},"server_version":2}"#),
            response("200 OK", r#"{"agents":[{"id":"agent-1","name":"A","description":null,"status":"idle"}]}"#),
        ])
        .await;
        let api = ServerApiClient::new(&format!("http://127.0.0.1:{port}")).unwrap();
        let cmd = protocol::api::CreateTaskCommand {
            text: "x".into(),
            title: None,
            description: None,
            project_id: None,
            due_at: None,
            scheduled_at: None,
            priority: None,
            estimate_minutes: None,
            source_inbox_item_id: None,
        };
        let task = api.create_task(&cmd).await.unwrap();
        assert_eq!(task.id.as_str(), "t1");
        let agents = api.list_agents().await.unwrap();
        assert_eq!(agents.len(), 1);
        assert!(requests.lock().unwrap()[1].starts_with("GET /v1/desktop/agents "));
    }

    #[tokio::test]
    async fn typed_errors_map_status_codes() {
        let (port, _) = fake_server(vec![
            response("401 Unauthorized", r#"{"ok":false,"code":"unauthorized","message":"bad token"}"#),
            response("404 Not Found", r#"{"ok":false,"code":"not_found","message":"no task"}"#),
            response("409 Conflict", r#"{"ok":false,"code":"version_conflict","message":"stale","conflict":true,"server_version":7}"#),
            response("422 Unprocessable Entity", r#"{"ok":false,"code":"invalid","message":"empty title"}"#),
        ])
        .await;
        let api = ServerApiClient::new(&format!("http://127.0.0.1:{port}")).unwrap();

        assert!(matches!(
            api.fetch_state().await,
            Err(ServerApiError::Unauthorized(message)) if message == "bad token"
        ));
        assert!(matches!(api.delete_task("t1").await, Err(ServerApiError::NotFound(_))));
        match api.delete_task("t1").await {
            Err(ServerApiError::Conflict { server_version, .. }) => assert_eq!(server_version, Some(7)),
            other => panic!("ожидался конфликт: {other:?}"),
        }
        match api.delete_task("t1").await {
            Err(ServerApiError::Validation(message)) => assert!(message.contains("empty title")),
            other => panic!("ожидалась ошибка валидации: {other:?}"),
        }
    }

    #[tokio::test]
    async fn get_retries_transient_failures() {
        let (port, requests) = fake_server(vec![
            response("503 Service Unavailable", r#"{"ok":false,"message":"starting"}"#),
            response("200 OK", r#"{"taken_at":"2026-01-01T00:00:00Z","tasks":[]}"#),
        ])
        .await;
        let api = ServerApiClient::new(&format!("http://127.0.0.1:{port}"))
            .unwrap()
            .with_retry(RetryPolicy {
                attempts: 2,
                base_delay: Duration::from_millis(1),
            });
        // fetch_state: 503 → повтор → успешный ответ (в протоколе сущность не сверяется).
        assert!(api.fetch_state().await.is_ok());
        assert_eq!(requests.lock().unwrap().len(), 2);
    }

    #[tokio::test]
    async fn mutation_replays_to_rest_route_with_operation_fallback() {
        let (port, requests) = fake_server(vec![
            response("404 Not Found", r#"{"ok":false,"code":"unknown_operation","message":"no route"}"#),
            response("200 OK", r#"{"ok":true,"task":{"id":"task-9","title":"Из очереди","status":"planned","priority":"normal","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}}"#),
        ])
        .await;
        let api = ServerApiClient::new(&format!("http://127.0.0.1:{port}")).unwrap();
        let mutation = QueuedMutation::new(
            "task",
            "task-9",
            "tasks.create",
            json!({"text": "Из очереди"}),
        );
        let executor: &dyn MutationExecutor = &api;
        executor.apply(&mutation).await.unwrap();
        let requests = requests.lock().unwrap();
        assert!(requests[0].starts_with("POST /v1/desktop/tasks "), "{:?}", requests[0]);
        assert!(requests[1].starts_with("POST /v1/desktop/tasks.create "), "{:?}", requests[1]);
    }

    #[tokio::test]
    async fn conflict_mutation_reports_server_version() {
        let (port, _) = fake_server(vec![
            response("404 Not Found", r#"{"ok":false,"code":"unknown_operation"}"#),
            response("409 Conflict", r#"{"ok":false,"code":"version_conflict","message":"stale","server_version":3}"#),
        ])
        .await;
        let api = ServerApiClient::new(&format!("http://127.0.0.1:{port}")).unwrap();
        let mutation = QueuedMutation::new(
            "task",
            "t1",
            "tasks.update",
            json!({"task_id": "t1", "expected_version": 1}),
        );
        let error = api.apply(&mutation).await.unwrap_err();
        assert_eq!(error.server_version, Some(3));
    }

    #[tokio::test]
    async fn login_parses_token_and_access_token_shapes() {
        let (port, requests) = fake_server(vec![
            response("200 OK", r#"{"token":"abc","user_id":"u1","subject":"person-1"}"#),
            response("200 OK", r#"{"access_token":"def"}"#),
        ])
        .await;
        let api = ServerApiClient::new(&format!("http://127.0.0.1:{port}")).unwrap();
        let first = api.login("demo", "pw").await.unwrap();
        assert_eq!((first.token.as_str(), first.user_id.as_str()), ("abc", "u1"));
        let second = api.login("demo", "pw").await.unwrap();
        assert_eq!(second.token, "def");
        let requests = requests.lock().unwrap();
        assert!(requests[0].starts_with("POST /v1/auth/login "));
        assert!(requests[0].contains("\"login\":\"demo\""), "{}", requests[0]);
    }

    #[tokio::test]
    async fn unreachable_server_is_unavailable_and_recoverable() {
        let api = ServerApiClient::new("http://127.0.0.1:1").unwrap();
        let error = api.ping().await.unwrap_err();
        assert!(error.is_recoverable(), "{error:?}");
    }

    #[test]
    fn mutation_routing_covers_queued_operations() {
        let payload = json!({"task_id": "t1", "item_id": "i1", "block_id": "b1", "artifact_id": "a1", "request_id": "r1"});
        assert_eq!(
            route_mutation("tasks.update", &payload),
            Some(("PATCH".into(), "/v1/desktop/tasks/t1".into()))
        );
        assert_eq!(
            route_mutation("inbox.triage", &payload),
            Some(("POST".into(), "/v1/desktop/inbox/i1/triage".into()))
        );
        assert_eq!(
            route_mutation("artifacts.review", &payload),
            Some(("POST".into(), "/v1/desktop/artifacts/a1/review".into()))
        );
        assert_eq!(
            route_mutation("results.submit", &payload),
            Some(("POST".into(), "/v1/desktop/tool-requests/r1/result".into()))
        );
        assert_eq!(route_mutation("unknown.op", &payload), None);
    }

    #[test]
    fn ws_base_maps_http_to_ws_and_https_to_wss() {
        assert_eq!(ws_base("http://localhost:8090"), "ws://localhost:8090");
        assert_eq!(ws_base("https://server.example.com/"), "wss://server.example.com");
        assert_eq!(ws_base("https://server.example.com:8443"), "wss://server.example.com:8443");
    }

    #[test]
    fn normalize_base_url_accepts_http_and_https_only() {
        assert_eq!(normalize_base_url("https://example.com/").unwrap(), "https://example.com");
        assert_eq!(normalize_base_url("http://example.com:8090///").unwrap(), "http://example.com:8090");
        assert_eq!(normalize_base_url("  ").unwrap(), DEFAULT_SERVER_URL);
        assert!(normalize_base_url("ws://example.com").is_err());
        assert!(normalize_base_url("example.com").is_err());
    }

    #[test]
    fn server_api_client_accepts_https_base_url() {
        assert!(ServerApiClient::new("https://example.com").is_ok());
    }
}
