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
        /// Тело ответа сервера (§9.5): отказ HITL называет причину и того,
        /// кто уже разобрал запрос. Раньше тело терялось, и клиент мог
        /// показать только общий текст ошибки.
        body: Option<Value>,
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
// Unified Execution Environment (§2–3 ТЗ): реестр сред и мандаты
// ---------------------------------------------------------------------------

/// Метаданные учётной записи Credential Broker (`GET /v1/workspace/secrets`,
/// §9). Значение секрета write-only: вводится один раз и никогда не
/// возвращается клиенту (§9.1) — здесь только признак его наличия.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct SecretRow {
    pub id: String,
    pub name: String,
    /// builtin — значение хранит сервер; env — внешний источник.
    pub provider: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub external_ref: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub description: Option<String>,
    #[serde(default)]
    pub has_value: bool,
}

/// Создание учётной записи (§9.2): значение передаётся только на запись.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct SecretCreateCommand {
    pub name: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub provider: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub description: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub value: Option<String>,
}

/// Запись значения секрета (write-only by design).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct SecretValueCommand {
    pub value: String,
}

/// Строка реестра сред исполнения (`GET /v1/desktop/execution-targets`, §3.1).
/// Секреты и чувствительные параметры подключения сервер не отдаёт (§3.4).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct ExecutionTargetRow {
    pub id: String,
    pub owner_id: String,
    pub name: String,
    /// native | workstation | server | vm | container (§2.1).
    #[serde(rename = "type")]
    pub target_type: String,
    pub adapter: String,
    pub trust_level: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub org_unit_id: Option<String>,
    pub enabled: bool,
    #[serde(default)]
    pub capabilities: Vec<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub node_id: Option<String>,
    pub registered_at: DateTime<Utc>,
    pub updated_at: DateTime<Utc>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub revoked_at: Option<DateTime<Utc>>,
    /// Производное состояние доступности (§3.3): online | unavailable |
    /// disabled | revoked. Состояние доступности не является авторизацией.
    pub connection_state: String,
    pub workspaces_count: u32,
}

/// Рабочая область среды исполнения (§2.2).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct ExecutionWorkspaceRow {
    pub id: String,
    pub target_id: String,
    pub owner_id: String,
    pub name: String,
    /// repository | directory | project | native.
    pub kind: String,
    #[serde(default)]
    pub root_path: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub project_id: Option<String>,
    /// Метаданные подключения (§2.2, §4.3): это НЕ секреты (§9) — значения
    /// секретов живут в Credential Broker и через интерфейс не возвращаются.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub connection: Option<ExecutionWorkspaceConnection>,
    pub created_at: DateTime<Utc>,
    pub updated_at: DateTime<Utc>,
}

/// Видимые параметры подключения рабочей области (§4.3): только известные
/// ключи ssh-подключения, без сырых настроек и без секретов (§9).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize, Default)]
pub struct ExecutionWorkspaceConnection {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub host: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub port: Option<u16>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub user: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub credential_ref: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub host_key_fingerprint: Option<String>,
}

/// Карточка среды (§3.4): рабочие области, активные сессии, последняя активность.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct ExecutionTargetDetail {
    pub target: ExecutionTargetRow,
    #[serde(default)]
    pub workspaces: Vec<ExecutionWorkspaceRow>,
    #[serde(default)]
    pub active_sessions: u32,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub last_seen_at: Option<DateTime<Utc>>,
}

/// Действительный мандат пользователя (`GET /v1/desktop/mandates`, §6).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct DesktopMandateRow {
    pub id: String,
    /// Область действия формы протокола ({kind, agent_id?, task_id?, ...}).
    #[serde(default)]
    pub scope: Value,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub scope_kind: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub scope_id: Option<String>,
    #[serde(default)]
    pub limits: Value,
    pub issued_by: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub parent_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub expires_at: Option<DateTime<Utc>>,
    #[serde(default)]
    pub revoked: bool,
}

/// Команда регистрации среды (`POST /v1/desktop/execution-targets`, §3.1).
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct CreateExecutionTargetCommand {
    pub name: String,
    #[serde(rename = "type")]
    pub target_type: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub adapter: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub trust_level: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub org_unit_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub node_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub capabilities: Option<Vec<String>>,
    /// Параметры подключения адаптера (ssh: host, port, user, credential_ref,
    /// host_key_fingerprint). Секреты не передаются и не хранятся (§3.4).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub settings: Option<Value>,
}

/// Команда изменения среды (`PATCH /v1/desktop/execution-targets/{id}`, §3.5):
/// availability `paused`/`enabled` — тот же флаг, что и enabled.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct UpdateExecutionTargetCommand {
    pub target_id: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub name: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub trust_level: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub enabled: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub availability: Option<String>,
}

/// Команда регистрации рабочей области (`POST .../workspaces`, §2.2).
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct CreateExecutionWorkspaceCommand {
    pub target_id: String,
    pub name: String,
    /// repository | directory | project | native.
    pub kind: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub root_path: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub project_id: Option<String>,
    /// Настройки подключения (§2.2): ssh — host/port/user/credential_ref/
    /// host_key_fingerprint. Секреты не передаются (§9) — только ссылки.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub settings: Option<serde_json::Value>,
}

// ---------------------------------------------------------------------------
// Клиент
// ---------------------------------------------------------------------------

pub struct ServerApiClient {
    http: Arc<HttpClient>,
    base_url: String,
    client_id: String,
    retry: RetryPolicy,
    /// Хук успешного запроса (любой 2xx): возвращает индикатор соединения в
    /// «connected» — одиночный сбой не «залипает» красным (§16.3).
    on_success: Option<Arc<dyn Fn() + Send + Sync>>,
}

impl ServerApiClient {
    pub fn new(base_url: &str) -> Result<Self, ConnectionError> {
        Ok(Self {
            http: Arc::new(HttpClient::new(base_url)?),
            base_url: base_url.trim_end_matches('/').to_string(),
            client_id: "temporality-desktop".to_string(),
            retry: RetryPolicy::default(),
            on_success: None,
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

    /// Хук, вызываемый после каждого успешного запроса (§16.3).
    pub fn with_on_success(self, on_success: Arc<dyn Fn() + Send + Sync>) -> Self {
        Self {
            on_success: Some(on_success),
            ..self
        }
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
            if let Some(hook) = &self.on_success {
                hook();
            }
            return Ok(value);
        }
        Err(status_error(status, &value))
    }

    /// Сырой бинарный вызов (файлы хранилища песочниц, архивы): тело ответа
    /// не разбирается; не-2xx возвращает статус и тело на классификацию
    /// вызывающему. Успех фиксируется хуком живости, как у [`Self::call`].
    pub async fn call_bytes(
        &self,
        method: &str,
        path: &str,
        body: Option<(&[u8], &str)>,
    ) -> Result<(u16, Vec<u8>), ServerApiError> {
        let (status, bytes) = self
            .http
            .request_bytes(method, path, body)
            .await
            .map_err(|error| match error {
                ConnectionError::Transport(message) => ServerApiError::Unavailable(message),
                other => ServerApiError::Protocol(other.to_string()),
            })?;
        if (200..300).contains(&status) {
            if let Some(hook) = &self.on_success {
                hook();
            }
        }
        Ok((status, bytes))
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
    ///
    /// Секции разбираются независимо (§15.2 «недоступные разделы дают пустой
    /// список, а не ошибку»): одна испорченная запись не должна обнулять
    /// остальные списки (списки проектов/агентов пустели целиком из-за
    /// несовпадения одной строки схемы).
    pub async fn fetch_state(&self) -> Result<protocol::UserStateSnapshot, ServerApiError> {
        let mut value = self.call_retry("GET", "/v1/desktop/state").await?;
        crate::wire_compat::normalize_wire(&mut value);
        Ok(decode_state_snapshot(value))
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

    /// `GET /v1/desktop/agent-runs` — фоновые раны пользователя из журнала
    /// наблюдений (в том числе conversation-запуски, невидимые в agent-tasks).
    pub async fn list_agent_runs(&self) -> Result<Vec<protocol::AgentRun>, ServerApiError> {
        self.list_retry("/v1/desktop/agent-runs", &["agent_runs"]).await
    }

    /// `GET /v1/desktop/agent-runs/{run_id}` — карточка рана: статус, итог
    /// (agent.summary) и компактный трейс. Ответ приходит без обёртки.
    pub async fn agent_run_detail(&self, run_id: &str) -> Result<protocol::AgentRunDetail, ServerApiError> {
        self.entity("GET", &format!("/v1/desktop/agent-runs/{run_id}"), None, &[])
            .await
    }

    /// `GET /v1/desktop/agent-runs/{run_id}/activity` — Activity UI карточки
    /// рана (docs/agent-observability.md §4.3, §12): снапшот и события
    /// Unified Activity Protocol из журнала.
    pub async fn agent_run_activity(&self, run_id: &str) -> Result<protocol::AgentRunActivity, ServerApiError> {
        self.entity("GET", &format!("/v1/desktop/agent-runs/{run_id}/activity"), None, &[])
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

    // -- Операции жизненного цикла Run (контракт паритета §5.2) --------------
    //
    // Те же серверные маршруты, что использует web-клиент (debugger): разные
    // команды пользователя обязаны идти разными операциями (C-04/R-05).

    /// `POST /v1/agent/runs/{run_id}/note` — `add_run_instruction`: инструкция
    /// АКТИВНОМУ Run (сигнал kernel.user_note). Сервер принимает инструкцию
    /// только для живого Run; 409 терминального Run отражается статусом
    /// `stale` — вызывающий честно предлагает новый Run, а не «успех».
    pub async fn run_note(
        &self,
        run_id: &str,
        project: &str,
        text: &str,
        message_id: &str,
    ) -> Result<protocol::api::RunOpResult, ServerApiError> {
        let body = serde_json::json!({
            "text": text,
            "message_id": message_id,
        });
        let path = query_path(
            &format!("/v1/agent/runs/{run_id}/note"),
            &[("project", Some(project.to_string()))],
        );
        match self.call("POST", &path, Some(&body)).await {
            Ok(_) => Ok(run_op(run_id, "accepted", None)),
            Err(ServerApiError::Conflict { message, .. }) => Ok(run_op(run_id, "stale", Some(message))),
            Err(ServerApiError::NotFound(message)) => Ok(run_op(run_id, "not_found", Some(message))),
            Err(error) => Err(error),
        }
    }

    /// `POST /v1/agent/runs/{run_id}/nudge` — `continue_run`/перезапуск
    /// зависшего хода (сигнал kernel.nudge): отменяет вызов модели в полёте и
    /// повторяет ход. 200 `already_gone` — workflow уже нет, сервер залечил
    /// состояние; 409 — сигнал не дошёл (обычно Run уже терминален).
    pub async fn run_nudge(
        &self,
        run_id: &str,
        project: &str,
        turn: u32,
    ) -> Result<protocol::api::RunOpResult, ServerApiError> {
        let body = serde_json::json!({ "turn": turn });
        let path = query_path(
            &format!("/v1/agent/runs/{run_id}/nudge"),
            &[("project", Some(project.to_string()))],
        );
        match self.call("POST", &path, Some(&body)).await {
            Ok(value) => {
                let status = value
                    .get("status")
                    .and_then(Value::as_str)
                    .unwrap_or("accepted");
                Ok(run_op(run_id, status, None))
            }
            Err(ServerApiError::Conflict { message, .. }) => Ok(run_op(run_id, "stale", Some(message))),
            Err(ServerApiError::NotFound(message)) => Ok(run_op(run_id, "not_found", Some(message))),
            Err(error) => Err(error),
        }
    }

    /// `POST /v1/agent/runs/{run_id}/cancel` — `stop_run`: остановка всего Run
    /// (не путать с отменой хода). Ответ — `cancel_requested`: Run ещё
    /// останавливается, терминальный статус придёт событием журнала.
    pub async fn run_cancel(&self, run_id: &str, project: &str) -> Result<protocol::api::RunOpResult, ServerApiError> {
        let path = query_path(
            &format!("/v1/agent/runs/{run_id}/cancel"),
            &[("project", Some(project.to_string()))],
        );
        let value = self.call("POST", &path, None).await?;
        let status = value
            .get("status")
            .and_then(Value::as_str)
            .unwrap_or("cancel_requested");
        Ok(run_op(run_id, status, None))
    }

    /// `POST /v1/workspace/tasks` — задача для запуска Run (первая половина
    /// web-сценария launchRun: поручение → задача → Run).
    pub async fn create_workspace_task(
        &self,
        project_id: &str,
        agent_id: Option<&str>,
        title: &str,
        prompt: &str,
    ) -> Result<protocol::api::StartedRun, ServerApiError> {
        let body = serde_json::json!({
            "project_id": project_id,
            "agent_id": agent_id.unwrap_or(""),
            "title": title,
            "prompt": prompt,
        });
        let value = self.call("POST", "/v1/workspace/tasks", Some(&body)).await?;
        let task_id = value
            .get("id")
            .and_then(Value::as_str)
            .unwrap_or_default()
            .to_string();
        Ok(protocol::api::StartedRun {
            run_id: String::new(),
            task_id,
            project: project_id.to_string(),
            status: "task_created".to_string(),
        })
    }

    /// `POST /v1/workspace/tasks/{task_id}/runs` — `start_run`: новый Run по
    /// задаче. Сервер подтверждает запуск ответом 202; для прерванного
    /// прошлого запуска той же задачи он сам подставляет хвост журнала
    /// (PriorTail) — «Продолжить» = новый заход с места остановки.
    pub async fn start_task_run(
        &self,
        task_id: &str,
        cmd: &protocol::api::StartRunCommand,
    ) -> Result<protocol::api::StartedRun, ServerApiError> {
        // Запуск из десктоп-приложения — контекст рабочей станции: внешнее
        // исполнение (local_shell/тулы стенда) здесь уместно автоматически.
        let body = serde_json::json!({
            "agent_id": cmd.agent_id.clone().unwrap_or_default(),
            "hint_query": cmd.hint_query.clone().unwrap_or_default(),
            "external_execution": true,
        });
        self.entity(
            "POST",
            &format!("/v1/workspace/tasks/{task_id}/runs"),
            Some(&body),
            &["run"],
        )
        .await
    }

    /// `POST /v1/conversations/{id}/messages/{message_id}/cancel` —
    /// `cancel_turn`: прерывание текущего хода ответа conversation-движка
    /// (не остановка Run). false — ход уже не в полёте.
    pub async fn cancel_conversation_turn(
        &self,
        conversation_id: &str,
        message_id: &str,
    ) -> Result<bool, ServerApiError> {
        self.entity(
            "POST",
            &format!(
                "/v1/conversations/{conversation_id}/messages/{message_id}/cancel"
            ),
            None,
            &["cancelled"],
        )
        .await
    }

    /// `GET /v1/workspace/sagas?project=` — живые саги (эпики) проекта.
    /// Событийный реестр на сервере: карточка репозитория показывает эпики
    /// связанного проекта (§20), поэтому список запрашивается по проекту.
    pub async fn list_sagas(&self, project_id: &str) -> Result<Value, ServerApiError> {
        self.call(
            "GET",
            &format!("/v1/workspace/sagas?project={}", encode_query(project_id)),
            None,
        )
        .await
    }

    /// `GET /v1/workspace/projects/{id}/repositories` — ОБЩИЕ репозитории
    /// проекта (§20.2): канонические записи команды. Локальные копии в ответ
    /// не входят — они живут на машинах разработчиков.
    pub async fn list_project_repositories(&self, project_id: &str) -> Result<Value, ServerApiError> {
        self.call(
            "GET",
            &format!("/v1/workspace/projects/{}/repositories", encode_query(project_id)),
            None,
        )
        .await
    }

    /// `POST /v1/workspace/projects/{id}/repositories` — завести общий
    /// репозиторий проекта.
    pub async fn create_project_repository(&self, project_id: &str, body: &Value) -> Result<Value, ServerApiError> {
        self.call(
            "POST",
            &format!("/v1/workspace/projects/{}/repositories", encode_query(project_id)),
            Some(body),
        )
        .await
    }

    /// `PATCH /v1/workspace/repositories/{id}` — правка канонических полей.
    pub async fn update_project_repository(&self, id: &str, body: &Value) -> Result<Value, ServerApiError> {
        self.call(
            "PATCH",
            &format!("/v1/workspace/repositories/{}", encode_query(id)),
            Some(body),
        )
        .await
    }

    /// `DELETE /v1/workspace/repositories/{id}` — убрать репозиторий проекта.
    pub async fn delete_project_repository(&self, id: &str) -> Result<Value, ServerApiError> {
        self.call(
            "DELETE",
            &format!("/v1/workspace/repositories/{}", encode_query(id)),
            None,
        )
        .await
    }

    /// `GET /v1/workspace/sessions` — рабочие сессии (§12 этап 1): список
    /// недавних, поиск, архив. Сессия — общее пространство команды, поэтому
    /// источник истины — сервер, а не локальный список.
    pub async fn list_work_sessions(&self, query: &str) -> Result<Value, ServerApiError> {
        let path = if query.trim().is_empty() {
            "/v1/workspace/sessions".to_string()
        } else {
            format!("/v1/workspace/sessions?{}", query.trim_start_matches('?'))
        };
        self.call("GET", &path, None).await
    }

    /// `POST /v1/workspace/sessions` — создать рабочую сессию.
    pub async fn create_work_session(&self, body: &Value) -> Result<Value, ServerApiError> {
        self.call("POST", "/v1/workspace/sessions", Some(body)).await
    }

    /// `GET /v1/workspace/sessions/{id}` — сессия со связями.
    pub async fn get_work_session(&self, id: &str) -> Result<Value, ServerApiError> {
        self.call(
            "GET",
            &format!("/v1/workspace/sessions/{}", encode_query(id)),
            None,
        )
        .await
    }

    /// `PATCH /v1/workspace/sessions/{id}` — правка сессии, в том числе архив.
    pub async fn update_work_session(&self, id: &str, body: &Value) -> Result<Value, ServerApiError> {
        self.call(
            "PATCH",
            &format!("/v1/workspace/sessions/{}", encode_query(id)),
            Some(body),
        )
        .await
    }

    /// `DELETE /v1/workspace/sessions/{id}` — удалить сессию.
    pub async fn delete_work_session(&self, id: &str) -> Result<Value, ServerApiError> {
        self.call(
            "DELETE",
            &format!("/v1/workspace/sessions/{}", encode_query(id)),
            None,
        )
        .await
    }

    /// `POST /v1/workspace/sessions/{id}/links` — связать сессию с диалогом,
    /// work item, запуском или репозиторием.
    pub async fn add_work_session_link(&self, id: &str, body: &Value) -> Result<Value, ServerApiError> {
        self.call(
            "POST",
            &format!("/v1/workspace/sessions/{}/links", encode_query(id)),
            Some(body),
        )
        .await
    }

    /// `DELETE /v1/workspace/sessions/{id}/links?kind=&ref_id=` — убрать связь.
    pub async fn remove_work_session_link(
        &self,
        id: &str,
        kind: &str,
        ref_id: &str,
    ) -> Result<Value, ServerApiError> {
        self.call(
            "DELETE",
            &format!(
                "/v1/workspace/sessions/{}/links?kind={}&ref_id={}",
                encode_query(id),
                encode_query(kind),
                encode_query(ref_id)
            ),
            None,
        )
        .await
    }

    /// `GET /v1/workspace/sessions/{id}/members` — участники сессии (§2.2).
    pub async fn list_work_session_members(&self, id: &str) -> Result<Value, ServerApiError> {
        self.call(
            "GET",
            &format!("/v1/workspace/sessions/{}/members", encode_query(id)),
            None,
        )
        .await
    }

    /// `POST /v1/workspace/sessions/{id}/members` — добавить участника.
    pub async fn add_work_session_member(&self, id: &str, body: &Value) -> Result<Value, ServerApiError> {
        self.call(
            "POST",
            &format!("/v1/workspace/sessions/{}/members", encode_query(id)),
            Some(body),
        )
        .await
    }

    /// `DELETE /v1/workspace/sessions/{id}/members?user_id=` — убрать участника.
    pub async fn remove_work_session_member(&self, id: &str, user_id: &str) -> Result<Value, ServerApiError> {
        self.call(
            "DELETE",
            &format!(
                "/v1/workspace/sessions/{}/members?user_id={}",
                encode_query(id),
                encode_query(user_id)
            ),
            None,
        )
        .await
    }

    /// `GET /v1/desktop/work-sessions/{id}/git-activity` — git-активность
    /// агентов в сессии (§6.4): что изменили, в какой копии и ветке, какие
    /// коммиты создали, где упёрлись в конфликт.
    pub async fn session_git_activity(&self, id: &str) -> Result<Value, ServerApiError> {
        self.call(
            "GET",
            &format!("/v1/desktop/work-sessions/{}/git-activity", encode_query(id)),
            None,
        )
        .await
    }

    /// `POST /v1/desktop/work-sessions/{id}/summary` — смысловое обобщение
    /// состояния сессии моделью (§8.1). Поверхность — формальные факты; вывод
    /// модели помечен как вывод модели, предположения отделены от фактов.
    pub async fn summarize_work_session(&self, id: &str, body: &Value) -> Result<Value, ServerApiError> {
        self.call(
            "POST",
            &format!("/v1/desktop/work-sessions/{}/summary", encode_query(id)),
            Some(body),
        )
        .await
    }

    /// `GET /v1/desktop/work-sessions/{id}/member-changes?since=` — что
    /// изменили другие участники команды (§4.1).
    pub async fn session_member_changes(&self, id: &str, since: &str) -> Result<Value, ServerApiError> {
        let path = if since.trim().is_empty() {
            format!("/v1/desktop/work-sessions/{}/member-changes", encode_query(id))
        } else {
            format!(
                "/v1/desktop/work-sessions/{}/member-changes?since={}",
                encode_query(id),
                encode_query(since)
            )
        };
        self.call("GET", &path, None).await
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

    /// `PATCH /v1/desktop/messages/{id}` — правка отправленного сообщения
    /// человеком и перезапуск разговора с этого шага. Всё, что было после
    /// сообщения, сервер выводит из активной ветки (и из контекста модели), и
    /// ход запускается заново.
    pub async fn edit_message(
        &self,
        cmd: &protocol::api::EditMessageCommand,
    ) -> Result<protocol::DialogMessage, ServerApiError> {
        let body = to_value(cmd)?;
        self.entity(
            "PATCH",
            &format!("/v1/desktop/messages/{}", cmd.message_id),
            Some(&body),
            &["message"],
        )
        .await
    }

    /// `DELETE /v1/desktop/agent-dialogs/{id}` — удаление потока диалога (§3.2
    /// редизайна UX): разговор удаляется физически, ран/делегирование
    /// архивируется из списка.
    pub async fn delete_dialog(&self, thread_id: &str) -> Result<protocol::api::DeleteDialogResult, ServerApiError> {
        self.entity("DELETE", &format!("/v1/desktop/agent-dialogs/{thread_id}"), None, &[])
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

    /// `DELETE /v1/desktop/artifacts/{id}` — удаление артефакта (§3.2
    /// редизайна UX). Ссылки манифестов скиллов блокируют удаление (409).
    pub async fn delete_artifact(&self, artifact_id: &str) -> Result<(), ServerApiError> {
        self.fire("DELETE", &format!("/v1/desktop/artifacts/{artifact_id}"), None)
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
        // id запроса кодируется, как и везде в путях: он приходит от ядра
        // составным — «trigger-…/turn/26/call_…» — и слэши в нём без
        // кодирования превращали путь в несколько сегментов. Маршрут
        // /v1/desktop/hitl/{id}/decision на такой путь не отвечал, сервер
        // отдавал текстовый 404, а клиент принимал его за обрыв связи и
        // сообщал «ответ уйдёт при восстановлении связи» — при живой связи.
        let path = format!("/v1/desktop/hitl/{}/decision", encode_query(cmd.decision.request_id.as_str()));
        self.fire("POST", &path, Some(&body)).await
    }

    /// `GET /v1/desktop/workspaces` — workspace владельца/участника.
    pub async fn list_workspaces(&self) -> Result<Vec<protocol::Workspace>, ServerApiError> {
        self.list_retry("/v1/desktop/workspaces", &["workspaces"]).await
    }

    /// `POST /v1/desktop/workspaces` → `{workspace_id, name}`.
    pub async fn create_workspace(
        &self,
        name: &str,
        description: Option<&str>,
    ) -> Result<Value, ServerApiError> {
        let mut body = serde_json::json!({ "name": name });
        if let Some(description) = description {
            body["description"] = Value::String(description.to_string());
        }
        self.call("POST", "/v1/desktop/workspaces", Some(&body)).await
    }

    /// `PATCH /v1/desktop/workspaces/{id}` — name/description/archived.
    pub async fn update_workspace(&self, id: &str, body: &Value) -> Result<Value, ServerApiError> {
        self.call("PATCH", &format!("/v1/desktop/workspaces/{id}"), Some(body))
            .await
    }

    /// `GET /v1/desktop/workspaces/{id}/members`.
    pub async fn workspace_members(
        &self,
        id: &str,
    ) -> Result<Vec<protocol::WorkspaceMember>, ServerApiError> {
        self.list_retry(
            &format!("/v1/desktop/workspaces/{id}/members"),
            &["members"],
        )
        .await
    }

    /// `POST /v1/desktop/workspaces/{id}/members` {user_id, role?}.
    pub async fn add_workspace_member(
        &self,
        id: &str,
        user_id: &str,
        role: Option<&str>,
    ) -> Result<(), ServerApiError> {
        let mut body = serde_json::json!({ "user_id": user_id });
        if let Some(role) = role {
            body["role"] = Value::String(role.to_string());
        }
        self.fire(
            "POST",
            &format!("/v1/desktop/workspaces/{id}/members"),
            Some(&body),
        )
        .await
    }

    /// `DELETE /v1/desktop/workspaces/{id}/members/{user_id}`.
    pub async fn remove_workspace_member(&self, id: &str, user_id: &str) -> Result<(), ServerApiError> {
        self.fire(
            "DELETE",
            &format!("/v1/desktop/workspaces/{id}/members/{user_id}"),
            None,
        )
        .await
    }

    /// `GET /v1/desktop/workspaces/{id}/overview` (schema teamos.workspace_overview/1).
    pub async fn workspace_overview(&self, id: &str) -> Result<Value, ServerApiError> {
        self.call_retry("GET", &format!("/v1/desktop/workspaces/{id}/overview"))
            .await
    }

    /// `GET /v1/desktop/workspaces/{id}/dependencies` — граф рёбер workspace.
    pub async fn workspace_dependencies(&self, id: &str) -> Result<Value, ServerApiError> {
        self.call_retry("GET", &format!("/v1/desktop/workspaces/{id}/dependencies"))
            .await
    }

    // -- Team OS: этапы (§8) -------------------------------------------------

    /// `GET /v1/desktop/workspaces/{id}/stages` — в порядке позиции.
    pub async fn list_stages(
        &self,
        workspace_id: &str,
    ) -> Result<Vec<protocol::WorkspaceStage>, ServerApiError> {
        self.list_retry(
            &format!("/v1/desktop/workspaces/{workspace_id}/stages"),
            &["stages"],
        )
        .await
    }

    /// `POST /v1/desktop/workspaces/{id}/stages` {title, goal_id?, description?, entry_criteria?}.
    pub async fn create_stage(
        &self,
        workspace_id: &str,
        body: &Value,
    ) -> Result<protocol::WorkspaceStage, ServerApiError> {
        self.entity(
            "POST",
            &format!("/v1/desktop/workspaces/{workspace_id}/stages"),
            Some(body),
            &["stage"],
        )
        .await
    }

    /// `POST /v1/desktop/workspaces/{id}/stages/reorder` {stage_ids} — полный порядок.
    pub async fn reorder_stages(&self, workspace_id: &str, stage_ids: &[String]) -> Result<(), ServerApiError> {
        let body = serde_json::json!({ "stage_ids": stage_ids });
        self.fire(
            "POST",
            &format!("/v1/desktop/workspaces/{workspace_id}/stages/reorder"),
            Some(&body),
        )
        .await
    }

    /// `PATCH /v1/desktop/stages/{id}` — title/description/даты; статус в обход
    /// машины — 422.
    pub async fn update_stage(
        &self,
        stage_id: &str,
        body: &Value,
    ) -> Result<protocol::WorkspaceStage, ServerApiError> {
        self.entity("PATCH", &format!("/v1/desktop/stages/{stage_id}"), Some(body), &["stage"])
            .await
    }

    /// `POST /v1/desktop/stages/{id}/transition` {status} — машина §8.2.
    pub async fn transition_stage(
        &self,
        stage_id: &str,
        status: &str,
    ) -> Result<protocol::WorkspaceStage, ServerApiError> {
        let body = serde_json::json!({ "status": status });
        self.entity(
            "POST",
            &format!("/v1/desktop/stages/{stage_id}/transition"),
            Some(&body),
            &["stage"],
        )
        .await
    }

    /// `DELETE /v1/desktop/stages/{id}` — архивирование этапа.
    pub async fn archive_stage(&self, stage_id: &str) -> Result<(), ServerApiError> {
        self.fire("DELETE", &format!("/v1/desktop/stages/{stage_id}"), None)
            .await
    }

    // -- Team OS: цели (§5) --------------------------------------------------

    /// `GET /v1/desktop/goals?workspace_id=&status=&include_archived=`.
    pub async fn list_goals(
        &self,
        workspace_id: Option<&str>,
        status: Option<&str>,
        include_archived: bool,
    ) -> Result<Vec<protocol::Goal>, ServerApiError> {
        let path = query_path(
            "/v1/desktop/goals",
            &[
                ("workspace_id", workspace_id.map(str::to_string)),
                ("status", status.map(str::to_string)),
                (
                    "include_archived",
                    if include_archived { Some("true".into()) } else { None },
                ),
            ],
        );
        self.list_retry(&path, &["goals"]).await
    }

    /// `GET /v1/desktop/goals/{id}`.
    pub async fn get_goal(&self, goal_id: &str) -> Result<protocol::Goal, ServerApiError> {
        self.entity_retry(&format!("/v1/desktop/goals/{goal_id}"), &["goal"])
            .await
    }

    /// `PATCH /v1/desktop/goals/{id}` — title/description/owner/priority/due_at/criteria.
    pub async fn update_goal(&self, goal_id: &str, body: &Value) -> Result<protocol::Goal, ServerApiError> {
        self.entity("PATCH", &format!("/v1/desktop/goals/{goal_id}"), Some(body), &["goal"])
            .await
    }

    /// `DELETE /v1/desktop/goals/{id}` — архивирование (не из списка по умолчанию).
    pub async fn archive_goal(&self, goal_id: &str) -> Result<(), ServerApiError> {
        self.fire("DELETE", &format!("/v1/desktop/goals/{goal_id}"), None)
            .await
    }

    /// `POST /v1/desktop/goals/{id}/status` {status} — машина §5.3, невалидный
    /// переход — 422.
    pub async fn set_goal_status(&self, goal_id: &str, status: &str) -> Result<protocol::Goal, ServerApiError> {
        let body = serde_json::json!({ "status": status });
        self.entity(
            "POST",
            &format!("/v1/desktop/goals/{goal_id}/status"),
            Some(&body),
            &["goal"],
        )
        .await
    }

    /// `GET /v1/desktop/goals/{id}/history?cursor=&limit=` — лента цели
    /// ({items, next_cursor, has_more}).
    pub async fn goal_history(
        &self,
        goal_id: &str,
        cursor: Option<&str>,
        limit: Option<u32>,
    ) -> Result<protocol::ActivityPage, ServerApiError> {
        let path = query_path(
            &format!("/v1/desktop/goals/{goal_id}/history"),
            &[
                ("cursor", cursor.map(str::to_string)),
                ("limit", limit.map(|value| value.to_string())),
            ],
        );
        self.entity_retry(&path, &[]).await
    }

    /// `GET /v1/desktop/goals/{id}/overview` (schema teamos.goal_overview/1).
    pub async fn goal_overview(&self, goal_id: &str) -> Result<Value, ServerApiError> {
        self.call_retry("GET", &format!("/v1/desktop/goals/{goal_id}/overview"))
            .await
    }

    // -- Team OS: обсуждения (§9) ---------------------------------------------

    /// `GET /v1/desktop/discussions?workspace_id=` — с message_count.
    pub async fn list_discussions(
        &self,
        workspace_id: &str,
    ) -> Result<Vec<protocol::WorkspaceDiscussion>, ServerApiError> {
        let path = query_path(
            "/v1/desktop/discussions",
            &[("workspace_id", Some(workspace_id.to_string()))],
        );
        self.list_retry(&path, &["discussions"]).await
    }

    /// `POST /v1/desktop/discussions` {workspace_id, title, body?}.
    pub async fn create_discussion(
        &self,
        workspace_id: &str,
        title: &str,
        body: Option<&str>,
    ) -> Result<protocol::WorkspaceDiscussion, ServerApiError> {
        let mut payload = serde_json::json!({ "workspace_id": workspace_id, "title": title });
        if let Some(body) = body {
            payload["body"] = Value::String(body.to_string());
        }
        self.entity("POST", "/v1/desktop/discussions", Some(&payload), &["discussion"])
            .await
    }

    /// `GET /v1/desktop/discussions/{id}`.
    pub async fn get_discussion(
        &self,
        id: &str,
    ) -> Result<protocol::WorkspaceDiscussion, ServerApiError> {
        self.entity_retry(&format!("/v1/desktop/discussions/{id}"), &["discussion"])
            .await
    }

    /// `PATCH /v1/desktop/discussions/{id}` — title/goal_id/task_id/artifact_id.
    pub async fn update_discussion(
        &self,
        id: &str,
        body: &Value,
    ) -> Result<protocol::WorkspaceDiscussion, ServerApiError> {
        self.entity(
            "PATCH",
            &format!("/v1/desktop/discussions/{id}"),
            Some(body),
            &["discussion"],
        )
        .await
    }

    /// `GET /v1/desktop/discussions/{id}/messages`.
    pub async fn discussion_messages(
        &self,
        id: &str,
    ) -> Result<Vec<protocol::DiscussionMessage>, ServerApiError> {
        self.list_retry(
            &format!("/v1/desktop/discussions/{id}/messages"),
            &["messages"],
        )
        .await
    }

    /// `POST /v1/desktop/discussions/{id}/messages` {body, author_kind?}
    /// — 409 для закрытого обсуждения.
    pub async fn post_discussion_message(
        &self,
        id: &str,
        body: &str,
        author_kind: Option<&str>,
    ) -> Result<protocol::DiscussionMessage, ServerApiError> {
        let mut payload = serde_json::json!({ "body": body });
        if let Some(author_kind) = author_kind {
            payload["author_kind"] = Value::String(author_kind.to_string());
        }
        self.entity(
            "POST",
            &format!("/v1/desktop/discussions/{id}/messages"),
            Some(&payload),
            &["message"],
        )
        .await
    }

    /// `POST /v1/desktop/discussions/{id}/close`.
    pub async fn close_discussion(
        &self,
        id: &str,
    ) -> Result<protocol::WorkspaceDiscussion, ServerApiError> {
        self.entity(
            "POST",
            &format!("/v1/desktop/discussions/{id}/close"),
            Some(&serde_json::json!({})),
            &["discussion"],
        )
        .await
    }

    /// `POST /v1/desktop/discussions/{id}/reopen`.
    pub async fn reopen_discussion(
        &self,
        id: &str,
    ) -> Result<protocol::WorkspaceDiscussion, ServerApiError> {
        self.entity(
            "POST",
            &format!("/v1/desktop/discussions/{id}/reopen"),
            Some(&serde_json::json!({})),
            &["discussion"],
        )
        .await
    }

    // -- Team OS: активность (§10) --------------------------------------------

    /// `GET /v1/desktop/activity` — лента; нужен хотя бы один scope
    /// (workspace_id/goal_id/task_id), иначе 422. Пагинация назад по
    /// `cursor` (next_cursor), инкрементально — `since`.
    #[allow(clippy::too_many_arguments)]
    pub async fn team_activity(
        &self,
        workspace_id: Option<&str>,
        goal_id: Option<&str>,
        task_id: Option<&str>,
        kinds: Option<&str>,
        actor: Option<&str>,
        from: Option<&str>,
        to: Option<&str>,
        cursor: Option<&str>,
        since: Option<&str>,
        limit: Option<u32>,
    ) -> Result<protocol::ActivityPage, ServerApiError> {
        let path = query_path(
            "/v1/desktop/activity",
            &[
                ("workspace_id", workspace_id.map(str::to_string)),
                ("goal_id", goal_id.map(str::to_string)),
                ("task_id", task_id.map(str::to_string)),
                ("kinds", kinds.map(str::to_string)),
                ("actor", actor.map(str::to_string)),
                ("from", from.map(str::to_string)),
                ("to", to.map(str::to_string)),
                ("cursor", cursor.map(str::to_string)),
                ("since", since.map(str::to_string)),
                ("limit", limit.map(|value| value.to_string())),
            ],
        );
        self.entity_retry(&path, &[]).await
    }

    // -- Team OS: бюджеты и затраты (§12) --------------------------------------

    /// `GET /v1/desktop/budgets?scope_kind=&scope_id=` (scope_kind: workspace|goal|task).
    pub async fn list_budgets(
        &self,
        scope_kind: &str,
        scope_id: &str,
    ) -> Result<Vec<protocol::WorkBudget>, ServerApiError> {
        let path = query_path(
            "/v1/desktop/budgets",
            &[
                ("scope_kind", Some(scope_kind.to_string())),
                ("scope_id", Some(scope_id.to_string())),
            ],
        );
        self.list_retry(&path, &["budgets"]).await
    }

    /// `POST /v1/desktop/budgets` — {scope_kind, scope_id, limit_usd?/limit_tokens?,
    /// period_kind?, warn_threshold_pct?, on_exceed?}; без лимита или с
    /// отрицательным — 422.
    pub async fn create_budget(&self, body: &Value) -> Result<protocol::WorkBudget, ServerApiError> {
        self.entity("POST", "/v1/desktop/budgets", Some(body), &["budget"])
            .await
    }

    /// `PATCH /v1/desktop/budgets/{id}` — лимиты/порог/действие.
    pub async fn update_budget(&self, id: &str, body: &Value) -> Result<protocol::WorkBudget, ServerApiError> {
        self.entity("PATCH", &format!("/v1/desktop/budgets/{id}"), Some(body), &["budget"])
            .await
    }

    /// `DELETE /v1/desktop/budgets/{id}` — архивирование.
    pub async fn archive_budget(&self, id: &str) -> Result<(), ServerApiError> {
        self.fire("DELETE", &format!("/v1/desktop/budgets/{id}"), None)
            .await
    }

    /// `GET /v1/desktop/cost/summary?scope=&scope_id=` — затраты + бюджеты
    /// scope; `complete: false` + `note`, если журнал стоимости неполон.
    pub async fn cost_summary(&self, scope: &str, scope_id: &str) -> Result<protocol::CostSummary, ServerApiError> {
        let path = query_path(
            "/v1/desktop/cost/summary",
            &[
                ("scope", Some(scope.to_string())),
                ("scope_id", Some(scope_id.to_string())),
            ],
        );
        self.entity_retry(&path, &[]).await
    }

    // -- Team OS: задачи и артефакты (§7, §13) ----------------------------------

    /// `GET /v1/desktop/tasks/{id}/overview` (schema teamos.task_overview/1).
    pub async fn task_overview(&self, task_id: &str) -> Result<Value, ServerApiError> {
        self.call_retry("GET", &format!("/v1/desktop/tasks/{task_id}/overview"))
            .await
    }

    /// `POST /v1/desktop/tasks/{id}/dependencies` {linked_task_id, kind} —
    /// цикл → 409, самоссылка → 422.
    pub async fn add_task_dependency(
        &self,
        task_id: &str,
        linked_task_id: &str,
        kind: &str,
    ) -> Result<Value, ServerApiError> {
        let body = serde_json::json!({ "linked_task_id": linked_task_id, "kind": kind });
        self.call(
            "POST",
            &format!("/v1/desktop/tasks/{task_id}/dependencies"),
            Some(&body),
        )
        .await
    }

    /// `DELETE /v1/desktop/tasks/{id}/dependencies/{linked_task_id}?kind=`.
    pub async fn remove_task_dependency(
        &self,
        task_id: &str,
        linked_task_id: &str,
        kind: Option<&str>,
    ) -> Result<(), ServerApiError> {
        let path = query_path(
            &format!("/v1/desktop/tasks/{task_id}/dependencies/{linked_task_id}"),
            &[("kind", kind.map(str::to_string))],
        );
        self.fire("DELETE", &path, None).await
    }

    /// `GET /v1/desktop/tasks/{id}/artifacts` → `{artifact_ids}`.
    pub async fn task_artifacts(&self, task_id: &str) -> Result<Vec<String>, ServerApiError> {
        let value = self
            .call_retry("GET", &format!("/v1/desktop/tasks/{task_id}/artifacts"))
            .await?;
        Ok(value
            .get("artifact_ids")
            .and_then(Value::as_array)
            .map(|items| {
                items
                    .iter()
                    .filter_map(|item| item.as_str().map(str::to_string))
                    .collect()
            })
            .unwrap_or_default())
    }

    /// `POST /v1/desktop/tasks/{id}/artifacts` {artifact_id?}.
    pub async fn link_task_artifact(&self, task_id: &str, artifact_id: Option<&str>) -> Result<(), ServerApiError> {
        let mut body = serde_json::json!({});
        if let Some(artifact_id) = artifact_id {
            body["artifact_id"] = Value::String(artifact_id.to_string());
        }
        self.fire(
            "POST",
            &format!("/v1/desktop/tasks/{task_id}/artifacts"),
            Some(&body),
        )
        .await
    }

    /// `DELETE /v1/desktop/tasks/{id}/artifacts/{artifact_id}`.
    pub async fn unlink_task_artifact(&self, task_id: &str, artifact_id: &str) -> Result<(), ServerApiError> {
        self.fire(
            "DELETE",
            &format!("/v1/desktop/tasks/{task_id}/artifacts/{artifact_id}"),
            None,
        )
        .await
    }

    /// `POST /v1/desktop/artifacts/{id}/annotations/{annotation_id}/resolve` {resolved}.
    pub async fn resolve_artifact_annotation(
        &self,
        artifact_id: &str,
        annotation_id: &str,
        resolved: bool,
    ) -> Result<Value, ServerApiError> {
        let body = serde_json::json!({ "resolved": resolved });
        self.call(
            "POST",
            &format!(
                "/v1/desktop/artifacts/{artifact_id}/annotations/{annotation_id}/resolve"
            ),
            Some(&body),
        )
        .await
    }

    // -- Team OS: HITL-контекст и фильтры (§11) ----------------------------------

    /// `PATCH /v1/desktop/hitl/{id}/context` {workspace_id?, goal_id?, task_id?, artifact_id?}.
    pub async fn update_hitl_context(
        &self,
        request_id: &str,
        workspace_id: Option<&str>,
        goal_id: Option<&str>,
        task_id: Option<&str>,
        artifact_id: Option<&str>,
    ) -> Result<Value, ServerApiError> {
        let mut body = serde_json::json!({});
        if let Some(value) = workspace_id {
            body["workspace_id"] = Value::String(value.to_string());
        }
        if let Some(value) = goal_id {
            body["goal_id"] = Value::String(value.to_string());
        }
        if let Some(value) = task_id {
            body["task_id"] = Value::String(value.to_string());
        }
        if let Some(value) = artifact_id {
            body["artifact_id"] = Value::String(value.to_string());
        }
        self.call(
            "PATCH",
            &format!("/v1/desktop/hitl/{request_id}/context"),
            Some(&body),
        )
        .await
    }

    /// `GET /v1/desktop/hitl` с фильтрами workspace_id/goal_id/task_id/state.
    pub async fn list_hitl_filtered(
        &self,
        workspace_id: Option<&str>,
        goal_id: Option<&str>,
        task_id: Option<&str>,
        state: Option<&str>,
    ) -> Result<Vec<protocol::HITLRequestWithContext>, ServerApiError> {
        let path = query_path(
            "/v1/desktop/hitl",
            &[
                ("workspace_id", workspace_id.map(str::to_string)),
                ("goal_id", goal_id.map(str::to_string)),
                ("task_id", task_id.map(str::to_string)),
                ("state", state.map(str::to_string)),
            ],
        );
        self.list_retry(&path, &["hitl_requests", "requests", "hitl"])
            .await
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

    /// `GET /v1/desktop/tool-requests` со статусом — очередь автоисполнения
    /// узла (§5.2 плана UX): канонический запрос + его серверный статус.
    pub async fn list_tool_request_views(&self) -> Result<Vec<ToolRequestView>, ServerApiError> {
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

    // -- Среды исполнения (§3): реестр, рабочие области, мандаты --------------

    /// `GET /v1/desktop/execution-targets` — реестр сред пользователя (§3.1).
    pub async fn list_execution_targets(&self) -> Result<Vec<ExecutionTargetRow>, ServerApiError> {
        self.list_retry("/v1/desktop/execution-targets", &["targets"]).await
    }

    /// `GET /v1/desktop/execution-targets/{id}` — карточка среды (§3.4).
    pub async fn get_execution_target(&self, target_id: &str) -> Result<ExecutionTargetDetail, ServerApiError> {
        self.entity_retry(&format!("/v1/desktop/execution-targets/{target_id}"), &[])
            .await
    }

    /// `POST /v1/desktop/execution-targets` — регистрация среды (§3.1).
    pub async fn create_execution_target(
        &self,
        cmd: &CreateExecutionTargetCommand,
    ) -> Result<ExecutionTargetRow, ServerApiError> {
        let body = to_value(cmd)?;
        self.entity("POST", "/v1/desktop/execution-targets", Some(&body), &["target"])
            .await
    }

    /// `PATCH /v1/desktop/execution-targets/{id}` — имя, доверие, доступность (§3.5).
    pub async fn update_execution_target(
        &self,
        cmd: &UpdateExecutionTargetCommand,
    ) -> Result<ExecutionTargetRow, ServerApiError> {
        let body = to_value(cmd)?;
        self.entity(
            "PATCH",
            &format!("/v1/desktop/execution-targets/{}", cmd.target_id),
            Some(&body),
            &["target"],
        )
        .await
    }

    /// `DELETE /v1/desktop/execution-targets/{id}` — отзыв регистрации (§3.5).
    /// Идемпотентно: повторный отзыв возвращает ту же строку реестра.
    pub async fn revoke_execution_target(&self, target_id: &str) -> Result<ExecutionTargetRow, ServerApiError> {
        self.entity(
            "DELETE",
            &format!("/v1/desktop/execution-targets/{target_id}"),
            None,
            &["target"],
        )
        .await
    }

    /// `DELETE /v1/desktop/execution-targets/{id}/permanent` — безвозвратное
    /// удаление отозванной среды из реестра (только для отозванных: активную
    /// сначала отзывают).
    pub async fn delete_execution_target(&self, target_id: &str) -> Result<(), ServerApiError> {
        self.entity::<Value>(
            "DELETE",
            &format!("/v1/desktop/execution-targets/{target_id}/permanent"),
            None,
            &[],
        )
        .await?;
        Ok(())
    }

    /// `POST /v1/desktop/nodes/{id}/reinstate` — возврат машины в строй (§3.5):
    /// снимает отзыв узла и (пере)создаёт workstation-цель.
    pub async fn reinstate_workstation_node(&self, node_id: &str) -> Result<(), ServerApiError> {
        self.entity::<Value>(
            "POST",
            &format!("/v1/desktop/nodes/{node_id}/reinstate"),
            Some(&to_value(&serde_json::json!({}))?),
            &[],
        )
        .await?;
        Ok(())
    }

    /// `POST /v1/desktop/ssh/host-key` — отпечаток host key SSH-сервера (§15.1):
    /// проба рукопожатия без аутентификации (пиннинг остаётся обязательным).
    pub async fn probe_ssh_host_key(&self, host: &str, port: u16) -> Result<String, ServerApiError> {
        let body = to_value(&serde_json::json!({ "host": host, "port": port }))?;
        let value = self.call("POST", "/v1/desktop/ssh/host-key", Some(&body)).await?;
        decode(value, &["fingerprint"])
    }

    // -- Учётные данные Credential Broker (§9) ------------------------------

    /// `GET /v1/workspace/secrets` — метаданные учётных данных. Значения
    /// секретов write-only и в ответах не возвращаются никогда (§9.1).
    pub async fn list_secrets(&self) -> Result<Vec<SecretRow>, ServerApiError> {
        self.list_retry("/v1/workspace/secrets", &["secrets"]).await
    }

    /// `POST /v1/workspace/secrets` — создать учётную запись (значение —
    /// только на запись, в ответе сервер его не отдаёт).
    pub async fn create_secret(&self, cmd: &SecretCreateCommand) -> Result<SecretRow, ServerApiError> {
        let body = to_value(cmd)?;
        self.entity("POST", "/v1/workspace/secrets", Some(&body), &["secret"]).await
    }

    /// `POST /v1/workspace/secrets/{id}/value` — записать или сменить
    /// значение (write-only by design).
    pub async fn set_secret_value(&self, secret_id: &str, value: &str) -> Result<(), ServerApiError> {
        let body = to_value(&SecretValueCommand { value: value.to_owned() })?;
        self.entity::<Value>(
            "POST",
            &format!("/v1/workspace/secrets/{secret_id}/value"),
            Some(&body),
            &[],
        )
        .await?;
        Ok(())
    }

    /// `DELETE /v1/workspace/secrets/{id}` — удаление учётной записи.
    pub async fn delete_secret(&self, secret_id: &str) -> Result<(), ServerApiError> {
        self.entity::<Value>(
            "DELETE",
            &format!("/v1/workspace/secrets/{secret_id}"),
            None,
            &[],
        )
        .await?;
        Ok(())
    }

    /// `POST /v1/desktop/execution-targets/{id}/workspaces` — рабочая область (§2.2).
    pub async fn create_execution_workspace(
        &self,
        cmd: &CreateExecutionWorkspaceCommand,
    ) -> Result<ExecutionWorkspaceRow, ServerApiError> {
        let body = to_value(cmd)?;
        self.entity(
            "POST",
            &format!("/v1/desktop/execution-targets/{}/workspaces", cmd.target_id),
            Some(&body),
            &["workspace"],
        )
        .await
    }

    /// `DELETE /v1/desktop/execution-workspaces/{id}` — удаление рабочей области.
    pub async fn delete_execution_workspace(&self, workspace_id: &str) -> Result<ExecutionWorkspaceRow, ServerApiError> {
        self.entity(
            "DELETE",
            &format!("/v1/desktop/execution-workspaces/{workspace_id}"),
            None,
            &["workspace"],
        )
        .await
    }

    /// `GET /v1/desktop/mandates` — действительные мандаты пользователя (§6).
    pub async fn list_execution_mandates(&self) -> Result<Vec<DesktopMandateRow>, ServerApiError> {
        self.list_retry("/v1/desktop/mandates", &["mandates"]).await
    }

    /// `POST /v1/desktop/mandates/{id}/revoke` — отзыв мандата одним действием (§13.4).
    pub async fn revoke_execution_mandate(&self, mandate_id: &str) -> Result<DesktopMandateRow, ServerApiError> {
        let body = serde_json::json!({});
        self.entity(
            "POST",
            &format!("/v1/desktop/mandates/{mandate_id}/revoke"),
            Some(&body),
            &["mandate"],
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
                    // Повторяем только то, что имеет смысл повторять: сервер
                    // недоступен или ответил 5xx. Отказ по существу (4xx,
                    // неподдерживаемая операция) от повтора не изменится —
                    // такое изменение снимается с очереди и показывается
                    // пользователю как непринятое.
                    retryable: matches!(
                        error,
                        ServerApiError::Unavailable(_) | ServerApiError::Server { .. }
                    ),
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
        "artifacts.delete" | "delete_artifact" => Some((
            "DELETE".into(),
            format!(
                "/v1/desktop/artifacts/{}",
                id("artifact_id").or_else(|| id("artifactId")).or_else(|| id("id"))?
            ),
        )),
        "dialogs.delete" | "delete_dialog" => Some((
            "DELETE".into(),
            format!(
                "/v1/desktop/agent-dialogs/{}",
                id("agent_task_id")
                    .or_else(|| id("agentTaskId"))
                    .or_else(|| id("thread_id"))
                    .or_else(|| id("threadId"))
                    .or_else(|| id("id"))?
            ),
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
        "targets.update" | "update_execution_target" => Some((
            "PATCH".into(),
            format!(
                "/v1/desktop/execution-targets/{}",
                id("target_id").or_else(|| id("targetId")).or_else(|| id("id"))?
            ),
        )),
        "targets.revoke" | "revoke_execution_target" => Some((
            "DELETE".into(),
            format!(
                "/v1/desktop/execution-targets/{}",
                id("target_id").or_else(|| id("targetId")).or_else(|| id("id"))?
            ),
        )),
        "targets.workspaces.create" | "create_execution_workspace" => Some((
            "POST".into(),
            format!(
                "/v1/desktop/execution-targets/{}/workspaces",
                id("target_id").or_else(|| id("targetId"))?
            ),
        )),
        "targets.workspaces.delete" | "delete_execution_workspace" => Some((
            "DELETE".into(),
            format!(
                "/v1/desktop/execution-workspaces/{}",
                id("workspace_id").or_else(|| id("workspaceId")).or_else(|| id("id"))?
            ),
        )),
        "mandates.revoke" | "revoke_execution_mandate" => Some((
            "POST".into(),
            format!(
                "/v1/desktop/mandates/{}/revoke",
                id("mandate_id").or_else(|| id("mandateId"))?
            ),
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

/// Итог операции над Run (§5.4): только серверный ответ определяет статус.
fn run_op(run_id: &str, status: &str, detail: Option<String>) -> protocol::api::RunOpResult {
    protocol::api::RunOpResult {
        status: status.to_string(),
        run_id: run_id.to_string(),
        detail,
    }
}

/// Строка очереди запросов локального исполнения: канонический запрос и его
/// серверный статус (authorized / awaiting_human / running / терминальные).
#[derive(Debug, Clone, Deserialize)]
pub struct ToolRequestView {
    #[serde(flatten)]
    pub request: protocol::ToolRequest,
    pub status: String,
}

/// Сущность из ответа: обёртка `{ "<key>": {...} }` или «голый» JSON сущности.
/// Разбор снимка состояния с независимыми секциями (§15.2): быстрый путь —
/// полный разбор; при несовпадении схемы каждая секция и каждая строка
/// разбираются отдельно — битая запись пропускается с предупреждением,
/// остальные списки сохраняются (одна строка не обнуляет снимок целиком).
fn decode_state_snapshot(value: Value) -> protocol::UserStateSnapshot {
    use serde::de::DeserializeOwned;

    fn rows<T: DeserializeOwned>(map: &serde_json::Map<String, Value>, key: &str) -> Vec<T> {
        let Some(Value::Array(items)) = map.get(key) else {
            return Vec::new();
        };
        let mut out = Vec::with_capacity(items.len());
        for item in items {
            match serde_json::from_value::<T>(item.clone()) {
                Ok(parsed) => out.push(parsed),
                Err(error) => tracing::warn!("state snapshot: {key} row skipped: {error}"),
            }
        }
        out
    }

    fn field<T: DeserializeOwned>(map: &serde_json::Map<String, Value>, key: &str) -> Option<T> {
        match map.get(key).cloned().map(serde_json::from_value::<T>) {
            Some(Ok(parsed)) => Some(parsed),
            Some(Err(error)) => {
                tracing::warn!("state snapshot: {key} skipped: {error}");
                None
            }
            None => None,
        }
    }

    let map = match &value {
        Value::Object(map) => map,
        _ => {
            tracing::warn!("state snapshot: unexpected payload shape");
            return protocol::UserStateSnapshot {
                taken_at: chrono::Utc::now(),
                ..Default::default()
            };
        }
    };
    protocol::UserStateSnapshot {
        taken_at: field(map, "taken_at").unwrap_or_else(chrono::Utc::now),
        person: field(map, "person"),
        tasks: rows(map, "tasks"),
        projects: rows(map, "projects"),
        workspaces: rows(map, "workspaces"),
        goals: rows(map, "goals"),
        calendar_events: rows(map, "calendar_events"),
        time_blocks: rows(map, "time_blocks"),
        inbox: rows(map, "inbox"),
        agent_tasks: rows(map, "agent_tasks"),
        agents: rows(map, "agents"),
        artifacts: rows(map, "artifacts"),
        hitl_requests: rows(map, "hitl_requests"),
        mandates: rows(map, "mandates"),
        execution_nodes: rows(map, "execution_nodes"),
        execution_sessions: rows(map, "execution_sessions"),
        notifications: rows(map, "notifications"),
        event_cursor: field(map, "event_cursor").unwrap_or_default(),
    }
}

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

/// Обёртка для тестов: классификация ответа по коду снаружи модуля.
#[cfg(test)]
pub(crate) fn status_error_for_tests(status: u16, value: &Value) -> ServerApiError {
    status_error(status, value)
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
            body: Some(value.clone()),
        },
        400 | 422 => ServerApiError::Validation(if code.is_empty() { message } else { format!("{code}: {message}") }),
        _ => ServerApiError::Server { status, message },
    }
}

fn is_retryable(error: &ServerApiError) -> bool {
    matches!(error, ServerApiError::Unavailable(_) | ServerApiError::Server { .. })
}

/// Отказ сервера на решение HITL (§9.5 «совместная обработка»): почему
/// решение не принято и кто уже разобрал запрос.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct HitlStale {
    /// Машиночитаемая причина: already_decided, cancelled, expired, run_finished.
    pub reason: Option<String>,
    /// Состояние запроса на сервере: decided, cancelled, expired, pending.
    pub state: Option<String>,
    /// Участник, который уже разобрал запрос.
    pub answered_by: Option<String>,
    pub answered_at: Option<String>,
}

/// Разбирает тело 409 `stale_request` (§9.5). Тело может отсутствовать или
/// быть другой формы — тогда поля пустые, и клиент показывает общий текст
/// отказа, а не выдумывает имя участника.
pub fn hitl_stale_from(error: &ServerApiError) -> HitlStale {
    let ServerApiError::Conflict { body, .. } = error else {
        return HitlStale::default();
    };
    let Some(body) = body else {
        return HitlStale::default();
    };
    let text = |value: Option<&Value>| {
        value
            .and_then(Value::as_str)
            .filter(|text| !text.is_empty())
            .map(str::to_string)
    };
    // Имя разобравшего лежит и в корне отказа, и внутри конверта запроса —
    // берём то, что сервер прислал.
    let request = body.get("request").and_then(|ctx| ctx.get("request"));
    HitlStale {
        reason: text(body.get("reason")),
        state: text(body.get("state")),
        answered_by: text(body.get("answered_by"))
            .or_else(|| text(request.and_then(|request| request.get("answered_by")))),
        answered_at: text(body.get("answered_at"))
            .or_else(|| text(request.and_then(|request| request.get("answered_at")))),
    }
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

/// Путь с query-параметрами: пустые/отсутствующие значения пропускаются.
fn query_path(path: &str, params: &[(&str, Option<String>)]) -> String {
    let mut out = String::from(path);
    let mut separator = if path.contains('?') { "&" } else { "?" };
    for (key, value) in params {
        if let Some(value) = value.as_deref().filter(|value| !value.is_empty()) {
            out.push_str(separator);
            out.push_str(key);
            out.push('=');
            out.push_str(&encode_query(value));
            separator = "&";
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
    async fn hitl_decision_encodes_request_id_in_the_path() {
        // Ядро отдаёт составной id: «trigger-…/turn/26/call_…». Без
        // кодирования слэшей путь распадался на несколько сегментов, маршрут
        // /v1/desktop/hitl/{id}/decision не совпадал, и сервер отвечал
        // текстовым 404. Клиент принимал это за обрыв связи и сообщал «ответ
        // уйдёт при восстановлении связи» — при живой связи.
        let (port, requests) = fake_server(vec![response("200 OK", r#"{"ok":true}"#)]).await;
        let api = ServerApiClient::new(&format!("http://127.0.0.1:{port}")).unwrap();
        let request_id = "trigger-azure-pr-update-20261021-120934-be5050a4f388/turn/26/call_499fcf26f8174a64a75cbc15";
        let cmd = protocol::api::HITLDecisionCommand {
            decision: protocol::hitl::HITLDecision {
                request_id: protocol::ids::ApprovalId::new(request_id),
                decision: protocol::hitl::HITLDecisionKind::Approve,
                decided_by: "user".into(),
                decided_at: chrono::Utc::now(),
                comment: None,
                granted_mandate_id: None,
                requested_changes: None,
                response: Some("−5 остаётся: добавить тесты".into()),
            },
        };
        api.hitl_decision(&cmd).await.expect("решение должно уйти");

        let request = requests.lock().unwrap()[0].clone();
        assert!(
            request.starts_with(
                "POST /v1/desktop/hitl/trigger-azure-pr-update-20261021-120934-be5050a4f388%2Fturn%2F26%2Fcall_499fcf26f8174a64a75cbc15/decision HTTP/1.1"
            ),
            "слэши в id должны быть закодированы: {request}",
        );
    }

    #[tokio::test]
    async fn hitl_decision_with_slashes_is_not_reported_as_offline() {
        // Даже когда сервер отвечает текстовым 404, решение не должно
        // превращаться в «нет связи»: ответ получен.
        let (port, _requests) =
            fake_server(vec![response("404 Not Found", "404 page not found")]).await;
        let api = ServerApiClient::new(&format!("http://127.0.0.1:{port}")).unwrap();
        let cmd = protocol::api::HITLDecisionCommand {
            decision: protocol::hitl::HITLDecision {
                request_id: protocol::ids::ApprovalId::new("a/b"),
                decision: protocol::hitl::HITLDecisionKind::Reject,
                decided_by: "user".into(),
                decided_at: chrono::Utc::now(),
                comment: None,
                granted_mandate_id: None,
                requested_changes: None,
                response: None,
            },
        };
        let error = api.hitl_decision(&cmd).await.expect_err("404 — это отказ");
        assert!(
            !error.is_offline(),
            "полученный ответ сервера не означает отсутствие связи: {error:?}",
        );
        assert!(
            matches!(error, ServerApiError::NotFound(_)),
            "текстовый 404 — это «не найдено»: {error:?}",
        );
    }

    #[tokio::test]
    async fn run_note_is_accepted_or_honestly_stale() {
        let (port, requests) = fake_server(vec![
            response("202 Accepted", r#"{"accepted":true}"#),
            response("409 Conflict", r#"{"ok":false,"code":"conflict","message":"the run is already finished"}"#),
            response("404 Not Found", r#"{"ok":false,"code":"not_found","message":"unknown run"}"#),
        ])
        .await;
        let api = ServerApiClient::new(&format!("http://127.0.0.1:{port}")).unwrap();

        let accepted = api.run_note("run-1", "proj", "учти новое", "msg-1").await.unwrap();
        assert_eq!(accepted.status, "accepted");
        let stale = api.run_note("run-1", "proj", "ещё", "msg-2").await.unwrap();
        assert_eq!(stale.status, "stale");
        assert!(stale.detail.unwrap().contains("already finished"));
        let missing = api.run_note("run-1", "proj", "ещё", "msg-3").await.unwrap();
        assert_eq!(missing.status, "not_found");

        let requests = requests.lock().unwrap();
        // Инструкция идёт отдельным маршрутом run.note (kernel.user_note),
        // а не через send_message (C-04/R-05).
        assert!(requests[0].starts_with("POST /v1/agent/runs/run-1/note?project=proj "), "{}", requests[0]);
        assert!(requests[0].contains("\"text\":\"учти новое\""), "{}", requests[0]);
    }

    #[tokio::test]
    async fn run_nudge_distinguishes_gone_stale_and_accepted() {
        let (port, requests) = fake_server(vec![
            response("202 Accepted", r#"{"accepted":true}"#),
            response("200 OK", r#"{"run_id":"run-1","status":"already_gone"}"#),
            response("409 Conflict", r#"{"run_id":"run-1","error":"the run may already be finished"}"#),
        ])
        .await;
        let api = ServerApiClient::new(&format!("http://127.0.0.1:{port}")).unwrap();

        assert_eq!(api.run_nudge("run-1", "proj", 0).await.unwrap().status, "accepted");
        assert_eq!(api.run_nudge("run-1", "proj", 3).await.unwrap().status, "already_gone");
        let stale = api.run_nudge("run-1", "proj", 0).await.unwrap();
        assert_eq!(stale.status, "stale");
        assert!(stale.detail.unwrap().contains("already be finished"));

        let requests = requests.lock().unwrap();
        assert!(requests[0].starts_with("POST /v1/agent/runs/run-1/nudge?project=proj "), "{}", requests[0]);
        assert!(requests[0].contains("\"turn\":0"), "{}", requests[0]);
    }

    #[tokio::test]
    async fn run_cancel_reports_requested_state() {
        let (port, requests) = fake_server(vec![response(
            "200 OK",
            r#"{"run_id":"run-1","status":"cancel_requested"}"#,
        )])
        .await;
        let api = ServerApiClient::new(&format!("http://127.0.0.1:{port}")).unwrap();

        let outcome = api.run_cancel("run-1", "proj").await.unwrap();
        assert_eq!(outcome.status, "cancel_requested");
        assert!(requests.lock().unwrap()[0].starts_with("POST /v1/agent/runs/run-1/cancel?project=proj "));
    }

    #[tokio::test]
    async fn start_run_uses_workspace_task_routes() {
        let (port, requests) = fake_server(vec![
            response(
                "201 Created",
                r#"{"id":"task-7","project_id":"proj","title":"Т","prompt":"П"}"#,
            ),
            response(
                "202 Accepted",
                r#"{"run_id":"run-7","task_id":"task-7","project":"proj","status":"started"}"#,
            ),
        ])
        .await;
        let api = ServerApiClient::new(&format!("http://127.0.0.1:{port}")).unwrap();

        let task = api
            .create_workspace_task("proj", Some("agent-1"), "Т", "П")
            .await
            .unwrap();
        assert_eq!(task.task_id, "task-7");
        let cmd = protocol::api::StartRunCommand {
            task_id: Some("task-7".into()),
            project_id: Some("proj".into()),
            agent_id: Some("agent-1".into()),
            title: None,
            prompt: None,
            hint_query: Some("новое поручение".into()),
        };
        let started = api.start_task_run("task-7", &cmd).await.unwrap();
        assert_eq!(started.run_id, "run-7");
        assert_eq!(started.status, "started");

        let requests = requests.lock().unwrap();
        assert!(requests[0].starts_with("POST /v1/workspace/tasks "), "{}", requests[0]);
        assert!(requests[1].starts_with("POST /v1/workspace/tasks/task-7/runs "), "{}", requests[1]);
        assert!(requests[1].contains("\"hint_query\":\"новое поручение\""), "{}", requests[1]);
    }

    #[tokio::test]
    async fn cancel_turn_answers_honestly() {
        let (port, requests) = fake_server(vec![
            response("200 OK", r#"{"cancelled":true}"#),
            response("200 OK", r#"{"cancelled":false}"#),
        ])
        .await;
        let api = ServerApiClient::new(&format!("http://127.0.0.1:{port}")).unwrap();

        assert!(api.cancel_conversation_turn("conv-1", "msg-1").await.unwrap());
        assert!(!api.cancel_conversation_turn("conv-1", "msg-2").await.unwrap());
        assert!(requests.lock().unwrap()[0]
            .starts_with("POST /v1/conversations/conv-1/messages/msg-1/cancel "));
    }

    #[tokio::test]
    async fn success_hook_fires_only_on_ok_responses() {
        use std::sync::atomic::{AtomicU32, Ordering};

        let (port, _requests) = fake_server(vec![
            response("200 OK", r#"{"server_time":"2026-01-01T00:00:00Z"}"#),
            response("500 Internal Server Error", "{}"),
        ])
        .await;
        let fired = Arc::new(AtomicU32::new(0));
        let counter = Arc::clone(&fired);
        let api = ServerApiClient::new(&format!("http://127.0.0.1:{port}"))
            .unwrap()
            .with_on_success(Arc::new(move || {
                counter.fetch_add(1, Ordering::SeqCst);
            }));
        assert!(api.call("GET", "/v1/desktop/ping", None).await.is_ok());
        assert_eq!(fired.load(Ordering::SeqCst), 1);
        assert!(api.call("GET", "/v1/desktop/ping", None).await.is_err());
        assert_eq!(fired.load(Ordering::SeqCst), 1, "сбой не должен возвращать соединение");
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
        assert_eq!(
            route_mutation("artifacts.delete", &payload),
            Some(("DELETE".into(), "/v1/desktop/artifacts/a1".into()))
        );
        assert_eq!(
            route_mutation("delete_dialog", &json!({"agent_task_id": "t1"})),
            Some(("DELETE".into(), "/v1/desktop/agent-dialogs/t1".into()))
        );
        // snake/camel/id-варианты ключа аргумента — как шлёт UI.
        assert_eq!(
            route_mutation("dialogs.delete", &json!({"agentTaskId": "t2"})),
            Some(("DELETE".into(), "/v1/desktop/agent-dialogs/t2".into()))
        );
        assert_eq!(
            route_mutation("delete_artifact", &json!({"id": "a2"})),
            Some(("DELETE".into(), "/v1/desktop/artifacts/a2".into()))
        );
        // Среды исполнения (§3): доступность, отзыв, рабочие области, мандаты.
        assert_eq!(
            route_mutation("targets.update", &json!({"target_id": "t1", "availability": "paused"})),
            Some(("PATCH".into(), "/v1/desktop/execution-targets/t1".into()))
        );
        assert_eq!(
            route_mutation("targets.revoke", &json!({"targetId": "t1"})),
            Some(("DELETE".into(), "/v1/desktop/execution-targets/t1".into()))
        );
        assert_eq!(
            route_mutation("targets.workspaces.create", &json!({"target_id": "t1", "name": "repo"})),
            Some(("POST".into(), "/v1/desktop/execution-targets/t1/workspaces".into()))
        );
        assert_eq!(
            route_mutation("targets.workspaces.delete", &json!({"workspace_id": "w1"})),
            Some(("DELETE".into(), "/v1/desktop/execution-workspaces/w1".into()))
        );
        assert_eq!(
            route_mutation("mandates.revoke", &json!({"mandate_id": "m1"})),
            Some(("POST".into(), "/v1/desktop/mandates/m1/revoke".into()))
        );
        assert_eq!(route_mutation("unknown.op", &payload), None);
    }

    #[tokio::test]
    async fn delete_artifact_and_dialog_hit_desktop_routes() {
        let (port, requests) = fake_server(vec![
            response("200 OK", r#"{"deleted":true}"#),
            response("200 OK", r#"{"deleted":false,"archived":true}"#),
        ])
        .await;
        let api = ServerApiClient::new(&format!("http://127.0.0.1:{port}")).unwrap();

        api.delete_artifact("art-1").await.unwrap();
        let deletion = api.delete_dialog("run-1").await.unwrap();
        assert!(!deletion.deleted);
        assert!(deletion.archived);

        let requests = requests.lock().unwrap();
        assert!(
            requests[0].starts_with("DELETE /v1/desktop/artifacts/art-1 "),
            "{:?}",
            requests[0]
        );
        assert!(
            requests[1].starts_with("DELETE /v1/desktop/agent-dialogs/run-1 "),
            "{:?}",
            requests[1]
        );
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

    // -- Team OS (§4–§13) -----------------------------------------------------

    fn workspace_body() -> String {
        r#"{"workspaces":[{"id":"ws-1","name":"Команда","status":"active","owner_id":"person-1","progress":42.5,"stage_ids":["st-1"],"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}]}"#.into()
    }

    fn stage_body() -> String {
        r#"{"id":"st-1","workspace_id":"ws-1","title":"Подготовка","position":0,"status":"planned","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}"#.into()
    }

    fn goal_body(status: &str) -> String {
        format!(
            r#"{{"id":"g-1","workspace_id":"ws-1","title":"Запуск","status":"{status}","owner_id":"person-1","priority":"high","progress_kind":"criteria","progress":60,"criteria":[{{"id":"c-1","kind":"percent","title":"Готовность","weight":1,"current":60}}],"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}}"#
        )
    }

    fn discussion_body(state: &str) -> String {
        format!(
            r#"{{"id":"d-1","workspace_id":"ws-1","title":"Релиз","state":"{state}","message_count":2,"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}}"#
        )
    }

    #[tokio::test]
    async fn teamos_workspace_routes_and_wrappers() {
        let (port, requests) = fake_server(vec![
            response("200 OK", &workspace_body()),
            response("200 OK", r#"{"workspace_id":"ws-2","name":"Новый"}"#),
            response("200 OK", r#"{"workspace_id":"ws-1","name":"Переименована"}"#),
            response("200 OK", r#"{"members":[{"person_id":"person-1","role":"owner","display_name":"Аня"}]}"#),
            response("200 OK", r#"{"ok":true}"#),
            response("200 OK", r#"{"ok":true}"#),
        ])
        .await;
        let api = ServerApiClient::new(&format!("http://127.0.0.1:{port}")).unwrap();

        let workspaces = api.list_workspaces().await.unwrap();
        assert_eq!(workspaces.len(), 1);
        assert_eq!(workspaces[0].status.as_deref(), Some("active"));
        assert_eq!(workspaces[0].progress, Some(42.5));
        assert_eq!(workspaces[0].stage_ids, vec!["st-1".to_string()]);

        let created = api.create_workspace("Новый", Some("описание")).await.unwrap();
        assert_eq!(created["workspace_id"], "ws-2");
        api.update_workspace("ws-1", &json!({"name": "Переименована"})).await.unwrap();
        let members = api.workspace_members("ws-1").await.unwrap();
        assert_eq!(members.len(), 1);
        assert_eq!(members[0].person_id.as_str(), "person-1");
        api.add_workspace_member("ws-1", "person-2", Some("member")).await.unwrap();
        api.remove_workspace_member("ws-1", "person-2").await.unwrap();

        let requests = requests.lock().unwrap();
        assert!(requests[0].starts_with("GET /v1/desktop/workspaces "), "{}", requests[0]);
        assert!(requests[1].starts_with("POST /v1/desktop/workspaces "));
        assert!(requests[1].contains("\"description\":\"описание\""));
        assert!(requests[2].starts_with("PATCH /v1/desktop/workspaces/ws-1 "));
        assert!(requests[3].starts_with("GET /v1/desktop/workspaces/ws-1/members "));
        assert!(requests[4].starts_with("POST /v1/desktop/workspaces/ws-1/members "));
        assert!(requests[4].contains("\"role\":\"member\""));
        assert!(requests[5].starts_with("DELETE /v1/desktop/workspaces/ws-1/members/person-2 "));
    }

    #[tokio::test]
    async fn teamos_stage_routes_reorder_transition_archive() {
        let (port, requests) = fake_server(vec![
            response("200 OK", r#"{"stages":[{"id":"st-1","workspace_id":"ws-1","title":"Подготовка","position":0,"status":"planned"}]}"#),
            response("200 OK", &format!(r#"{{"stage":{}}}"#, stage_body())),
            response("200 OK", r#"{"ok":true}"#),
            response("200 OK", &format!(r#"{{"stage":{{"id":"st-1","title":"Подготовка","position":0,"status":"active"}}}}"#)),
            response("200 OK", r#"{"ok":true}"#),
        ])
        .await;
        let api = ServerApiClient::new(&format!("http://127.0.0.1:{port}")).unwrap();

        let stages = api.list_stages("ws-1").await.unwrap();
        assert_eq!(stages.len(), 1);
        assert_eq!(stages[0].status, "planned");
        let created = api
            .create_stage("ws-1", &json!({"title": "Подготовка", "goal_id": "g-1"}))
            .await
            .unwrap();
        assert_eq!(created.id.as_str(), "st-1");
        api.reorder_stages("ws-1", &["st-1".to_string(), "st-2".to_string()])
            .await
            .unwrap();
        let active = api.transition_stage("st-1", "active").await.unwrap();
        assert_eq!(active.status, "active");
        api.archive_stage("st-1").await.unwrap();

        let requests = requests.lock().unwrap();
        assert!(requests[0].starts_with("GET /v1/desktop/workspaces/ws-1/stages "));
        assert!(requests[1].starts_with("POST /v1/desktop/workspaces/ws-1/stages "));
        assert!(requests[1].contains("\"goal_id\":\"g-1\""));
        assert!(requests[2].starts_with("POST /v1/desktop/workspaces/ws-1/stages/reorder "));
        assert!(requests[2].contains("\"stage_ids\":[\"st-1\",\"st-2\"]"));
        assert!(requests[3].starts_with("POST /v1/desktop/stages/st-1/transition "));
        assert!(requests[3].contains("\"status\":\"active\""));
        assert!(requests[4].starts_with("DELETE /v1/desktop/stages/st-1 "));
    }

    #[tokio::test]
    async fn teamos_goal_routes_parse_percent_progress_and_criteria() {
        let (port, requests) = fake_server(vec![
            response("200 OK", &format!(r#"{{"goals":[{}]}}"#, goal_body("active"))),
            response("200 OK", &format!(r#"{{"goal":{}}}"#, goal_body("achieved"))),
            response("200 OK", r#"{"ok":true}"#),
            response("200 OK", &format!(r#"{{"goal":{}}}"#, goal_body("paused"))),
        ])
        .await;
        let api = ServerApiClient::new(&format!("http://127.0.0.1:{port}")).unwrap();

        let goals = api.list_goals(Some("ws-1"), Some("active"), true).await.unwrap();
        assert_eq!(goals.len(), 1);
        assert_eq!(goals[0].progress, Some(60.0));
        assert_eq!(goals[0].status, protocol::GoalStatus::Active);
        assert_eq!(goals[0].criteria.len(), 1);
        assert_eq!(goals[0].criteria[0].kind, "percent");

        let achieved = api.set_goal_status("g-1", "achieved").await.unwrap();
        assert_eq!(achieved.status, protocol::GoalStatus::Achieved);
        api.archive_goal("g-1").await.unwrap();
        api.update_goal("g-1", &json!({"title": "Переименована"})).await.unwrap();

        let requests = requests.lock().unwrap();
        assert!(requests[0].contains(
            "GET /v1/desktop/goals?workspace_id=ws-1&status=active&include_archived=true "
        ));
        assert!(requests[1].starts_with("POST /v1/desktop/goals/g-1/status "));
        assert!(requests[1].contains("\"status\":\"achieved\""));
        assert!(requests[2].starts_with("DELETE /v1/desktop/goals/g-1 "));
        assert!(requests[3].starts_with("PATCH /v1/desktop/goals/g-1 "));
    }

    #[tokio::test]
    async fn teamos_goal_history_and_activity_pages_parse_cursor() {
        let activity = r#"{"items":[{"id":5,"kind":"goal.created","actor":"person-1","workspace_id":"ws-1","goal_id":"g-1","summary":"Цель создана","occurred_at":"2026-01-01T00:00:00Z"}],"next_cursor":"3","has_more":true}"#;
        let (port, requests) = fake_server(vec![
            response("200 OK", activity),
            response("200 OK", activity),
        ])
        .await;
        let api = ServerApiClient::new(&format!("http://127.0.0.1:{port}")).unwrap();

        let page = api
            .team_activity(Some("ws-1"), None, None, None, None, None, None, Some("3"), None, Some(20))
            .await
            .unwrap();
        assert_eq!(page.items.len(), 1);
        assert_eq!(page.items[0].kind, "goal.created");
        assert_eq!(page.next_cursor, "3");
        assert!(page.has_more);

        let history = api.goal_history("g-1", Some("7"), Some(10)).await.unwrap();
        assert_eq!(history.items.len(), 1);

        let requests = requests.lock().unwrap();
        assert!(requests[0].contains(
            "GET /v1/desktop/activity?workspace_id=ws-1&cursor=3&limit=20 "
        ));
        assert!(requests[1].contains("GET /v1/desktop/goals/g-1/history?cursor=7&limit=10 "));
    }

    #[tokio::test]
    async fn teamos_discussions_flow_and_conflict_mapping() {
        let (port, requests) = fake_server(vec![
            response("200 OK", &format!(r#"{{"discussions":[{}]}}"#, discussion_body("open"))),
            response("200 OK", &format!(r#"{{"discussion":{}}}"#, discussion_body("open"))),
            response("200 OK", r#"{"messages":[{"id":1,"discussion_id":"d-1","author_id":"person-1","author_kind":"human","body":"Привет","created_at":"2026-01-01T00:00:00Z"}]}"#),
            response("200 OK", r#"{"message":{"id":2,"discussion_id":"d-1","author_id":"person-1","author_kind":"human","body":"Готово"}}"#),
            response("200 OK", &format!(r#"{{"discussion":{}}}"#, discussion_body("closed"))),
            response("409 Conflict", r#"{"ok":false,"code":"discussion_closed","message":"closed"}"#),
            response("200 OK", &format!(r#"{{"discussion":{}}}"#, discussion_body("open"))),
        ])
        .await;
        let api = ServerApiClient::new(&format!("http://127.0.0.1:{port}")).unwrap();

        let discussions = api.list_discussions("ws-1").await.unwrap();
        assert_eq!(discussions.len(), 1);
        assert_eq!(discussions[0].state, "open");
        assert_eq!(discussions[0].message_count, Some(2));

        let created = api.create_discussion("ws-1", "Релиз", Some("первое сообщение")).await.unwrap();
        assert_eq!(created.id.as_str(), "d-1");
        let messages = api.discussion_messages("d-1").await.unwrap();
        assert_eq!(messages.len(), 1);
        let posted = api.post_discussion_message("d-1", "Готово", Some("human")).await.unwrap();
        assert_eq!(posted.body, "Готово");
        let closed = api.close_discussion("d-1").await.unwrap();
        assert_eq!(closed.state, "closed");
        // Сообщение в закрытое обсуждение — 409.
        assert!(matches!(
            api.post_discussion_message("d-1", "поздно", None).await,
            Err(ServerApiError::Conflict { .. })
        ));
        let reopened = api.reopen_discussion("d-1").await.unwrap();
        assert_eq!(reopened.state, "open");

        let requests = requests.lock().unwrap();
        assert!(requests[0].contains("GET /v1/desktop/discussions?workspace_id=ws-1 "));
        assert!(requests[1].starts_with("POST /v1/desktop/discussions "));
        assert!(requests[1].contains("\"body\":\"первое сообщение\""));
        assert!(requests[2].starts_with("GET /v1/desktop/discussions/d-1/messages "));
        assert!(requests[3].starts_with("POST /v1/desktop/discussions/d-1/messages "));
        assert!(requests[4].starts_with("POST /v1/desktop/discussions/d-1/close "));
        assert!(requests[6].starts_with("POST /v1/desktop/discussions/d-1/reopen "));
    }

    #[tokio::test]
    async fn teamos_budgets_and_cost_summary_parse() {
        let budget = r#"{"id":"b-1","scope_kind":"workspace","scope_id":"ws-1","limit_usd":50.0,"period_kind":"total","warn_threshold_pct":80,"on_exceed":"warn"}"#;
        let summary = format!(
            r#"{{"scope":"workspace","scope_id":"ws-1","workspace_id":"ws-1","complete":false,"note":"журнал не запечатан","spend":{{"total_cost_usd":12.5,"total_tokens":1500,"prompt_tokens":1000,"completion_tokens":500,"cached_tokens":100,"run_count":3,"model_calls":5,"elapsed_ms":9000,"active_ms":600}},"budgets":[{budget}]}}"#
        );
        let (port, requests) = fake_server(vec![
            response("200 OK", &format!(r#"{{"budgets":[{budget}]}}"#)),
            response("200 OK", &format!(r#"{{"budget":{budget}}}"#)),
            response("200 OK", r#"{"ok":true}"#),
            response("200 OK", &summary),
        ])
        .await;
        let api = ServerApiClient::new(&format!("http://127.0.0.1:{port}")).unwrap();

        let budgets = api.list_budgets("workspace", "ws-1").await.unwrap();
        assert_eq!(budgets.len(), 1);
        assert_eq!(budgets[0].limit_usd, Some(50.0));

        let created = api
            .create_budget(&json!({"scope_kind": "workspace", "scope_id": "ws-1", "limit_usd": 50.0, "on_exceed": "warn"}))
            .await
            .unwrap();
        assert_eq!(created.id.as_str(), "b-1");
        api.archive_budget("b-1").await.unwrap();

        let summary = api.cost_summary("workspace", "ws-1").await.unwrap();
        assert_eq!(summary.scope, "workspace");
        assert!(!summary.complete);
        assert_eq!(summary.spend.total_cost_usd, 12.5);
        assert_eq!(summary.spend.total_tokens, 1500);
        assert_eq!(summary.budgets.len(), 1);

        let requests = requests.lock().unwrap();
        assert!(requests[0].contains("GET /v1/desktop/budgets?scope_kind=workspace&scope_id=ws-1 "));
        assert!(requests[1].starts_with("POST /v1/desktop/budgets "));
        assert!(requests[2].starts_with("DELETE /v1/desktop/budgets/b-1 "));
        assert!(requests[3].contains("GET /v1/desktop/cost/summary?scope=workspace&scope_id=ws-1 "));
    }

    #[tokio::test]
    async fn teamos_task_dependencies_artifacts_and_hitl_context() {
        let (port, requests) = fake_server(vec![
            response("200 OK", r#"{"ok":true,"linked":2}"#),
            response("200 OK", r#"{"ok":true}"#),
            response("200 OK", r#"{"artifact_ids":["a-1","a-2"]}"#),
            response("200 OK", r#"{"ok":true}"#),
            response("200 OK", r#"{"ok":true,"context":{}}"#),
            response("200 OK", r#"{"hitl_requests":[]}"#),
        ])
        .await;
        let api = ServerApiClient::new(&format!("http://127.0.0.1:{port}")).unwrap();

        api.add_task_dependency("t-9", "t-2", "blocks").await.unwrap();
        api.remove_task_dependency("t-9", "t-2", Some("blocks")).await.unwrap();
        let artifacts = api.task_artifacts("t-9").await.unwrap();
        assert_eq!(artifacts, vec!["a-1".to_string(), "a-2".to_string()]);
        api.link_task_artifact("t-9", Some("a-3")).await.unwrap();
        api.update_hitl_context("h-1", Some("ws-1"), Some("g-1"), None, None).await.unwrap();
        let hitl = api.list_hitl_filtered(Some("ws-1"), None, None, Some("pending")).await.unwrap();
        assert!(hitl.is_empty());

        let requests = requests.lock().unwrap();
        assert!(requests[0].starts_with("POST /v1/desktop/tasks/t-9/dependencies "));
        assert!(requests[0].contains("\"kind\":\"blocks\""));
        assert!(requests[1].starts_with("DELETE /v1/desktop/tasks/t-9/dependencies/t-2?kind=blocks "));
        assert!(requests[2].starts_with("GET /v1/desktop/tasks/t-9/artifacts "));
        assert!(requests[3].starts_with("POST /v1/desktop/tasks/t-9/artifacts "));
        assert!(requests[4].starts_with("PATCH /v1/desktop/hitl/h-1/context "));
        assert!(requests[4].contains("\"workspace_id\":\"ws-1\""));
        assert!(requests[4].contains("\"goal_id\":\"g-1\""));
        assert!(requests[5].contains("GET /v1/desktop/hitl?workspace_id=ws-1&state=pending "));
    }

    #[test]
    fn query_path_skips_empty_values_and_encodes() {
        assert_eq!(
            query_path("/v1/desktop/goals", &[
                ("workspace_id", Some("ws 1".into())),
                ("status", None),
                ("include_archived", Some("".into())),
            ]),
            "/v1/desktop/goals?workspace_id=ws%201"
        );
        assert_eq!(
            query_path("/x?a=1", &[("b", Some("2".into()))]),
            "/x?a=1&b=2"
        );
    }

    #[test]
    fn hitl_stale_names_the_participant_who_answered() {
        // §9.5 «совместная обработка»: отказ 409 stale_request называет причину
        // и того, кто уже разобрал запрос, — иначе человек не понимает, почему
        // его ответ не принят.
        let error = status_error(
            409,
            &json!({
                "code": "stale_request",
                "error": "stale_request: the request is already decided",
                "reason": "already_decided",
                "state": "decided",
                "answered_by": "carol",
                "answered_at": "2026-12-07T10:05:00Z",
            }),
        );
        let stale = hitl_stale_from(&error);
        assert_eq!(stale.reason.as_deref(), Some("already_decided"));
        assert_eq!(stale.state.as_deref(), Some("decided"));
        assert_eq!(stale.answered_by.as_deref(), Some("carol"));
        assert_eq!(stale.answered_at.as_deref(), Some("2026-12-07T10:05:00Z"));

        // Имя может прийти только внутри конверта запроса — тоже читаем его.
        let nested = status_error(
            409,
            &json!({
                "code": "stale_request",
                "request": {"request": {"id": "ask-1", "answered_by": "bob"}},
            }),
        );
        assert_eq!(hitl_stale_from(&nested).answered_by.as_deref(), Some("bob"));

        // Неизвестное тело — пустой разбор: клиент не выдумывает имя.
        let plain = status_error(409, &json!({"error": "already decided"}));
        assert_eq!(hitl_stale_from(&plain), HitlStale::default());
        // Не конфликт — тоже пусто.
        assert_eq!(
            hitl_stale_from(&ServerApiError::NotFound("нет".into())),
            HitlStale::default()
        );
    }

    #[test]
    fn state_snapshot_sections_are_independent() {
        // Формы секций — реальные json-теги Go-снимка (cmd/agent-kernel/
        // desktopmodel.go). Две битые строки не должны обнулять остальные
        // списки: проекты и агенты переживают порчу других секций (§15.2).
        let payload = serde_json::json!({
            "taken_at": "2026-12-17T10:00:00Z",
            "tasks": [
                {"id":"t1","title":"Задача","status":"in_progress","priority":"normal","workspace_ids":[],"created_at":"2026-12-17T09:00:00Z","updated_at":"2026-12-17T09:00:00Z"},
                {"id":"t2","title":"Битый статус","status":"no_such_status","priority":"normal","workspace_ids":[],"created_at":"2026-12-17T09:00:00Z","updated_at":"2026-12-17T09:00:00Z"}
            ],
            "projects": [
                {"id":"omni","name":"Omni","members":[],"created_at":"2026-12-17T09:00:00Z","updated_at":"2026-12-17T09:00:00Z"}
            ],
            "agents": [
                {"id":"agent-1","name":"Reviewer","status":"idle"},
                {"id":"agent-2","name":"Битый статус","status":"no_such_status"}
            ],
            "hitl_requests": [
                {"request":{"id":"h1","requester":"agent-1","reason":"r","effect_summary":"e","risk":"R2","created_at":"2026-12-17T09:00:00Z","critical":false},"state":"pending"},
                {"request":{"id":"h2","requester":"agent-1","reason":"r","effect_summary":"e","risk":"no_such_risk","created_at":"2026-12-17T09:00:00Z","critical":false},"state":"pending"}
            ],
            "event_cursor": "c-1"
        });
        let snapshot = decode_state_snapshot(payload);
        assert_eq!(snapshot.projects.len(), 1, "проекты читаются");
        assert_eq!(snapshot.agents.len(), 1, "битая строка агента пропущена, список жив");
        assert_eq!(snapshot.tasks.len(), 1, "битая строка задачи пропущена");
        assert_eq!(snapshot.hitl_requests.len(), 1, "битая строка HITL пропущена");
        assert_eq!(snapshot.event_cursor.as_deref(), Some("c-1"));
    }

    #[test]
    fn state_snapshot_keeps_lists_when_sections_are_broken() {
        // Совсем чужая схема одной секции (например, mandat-расширение без
        // обновления протокола) не должна ронять остальные списки.
        let payload = serde_json::json!({
            "taken_at": "2026-12-17T10:00:00Z",
            "mandates": [{"unexpected": "shape"}],
            "projects": [
                {"id":"rd","name":"R&D","members":[],"created_at":"2026-12-17T09:00:00Z","updated_at":"2026-12-17T09:00:00Z"}
            ],
            "agents": [{"id":"agent-1","name":"Reviewer"}]
        });
        let snapshot = decode_state_snapshot(payload);
        assert_eq!(snapshot.projects.len(), 1);
        assert_eq!(snapshot.agents.len(), 1);
        assert!(snapshot.mandates.is_empty(), "непонятная секция пуста, но не ломает снимок");
    }
}
