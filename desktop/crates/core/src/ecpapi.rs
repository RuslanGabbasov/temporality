//! Execution Control Plane: клиент HTTP-поверхности ECP (§15.3 ТЗ).
//!
//! Маршруты agent-kernel (см. cmd/agent-kernel/execution_control.go,
//! executionevents.go, execution_analytics.go, execution_alerts.go,
//! consoleapi.go):
//! `GET /v1/desktop/control-room`, `POST /v1/desktop/runs/{id}/pause|resume|stop`,
//! `POST /v1/desktop/operations/{id}/stop`, `POST /v1/desktop/targets/{id}/emergency-stop`,
//! `POST /v1/desktop/interventions`, `GET /v1/desktop/interventions[/{id}]`,
//! `POST /v1/desktop/interventions/{id}/acknowledge|cancel`,
//! `GET /v1/desktop/execution-events`,
//! `GET /v1/desktop/alerts[/{id}]`, `POST /v1/desktop/alerts/{id}/acknowledge|resolve|react`,
//! `GET|POST /v1/desktop/watches`, `PATCH|DELETE /v1/desktop/watches/{id}`,
//! `GET /v1/desktop/execution/analytics/runs/{id}/intent-map|deviations|operations`,
//! `GET /v1/agent/console/{operationID}`.
//!
//! Отличие от [`crate::serverapi`]: ответ с ошибкой сохраняется целиком.
//! Управляющие действия без `"confirm": true` отвечают `409
//! {"code":"confirmation_required","affected":{...}}` (§16.3), и UI обязан
//! показать анонс затрагиваемых объектов ДО применения (§9.5) — поэтому тело
//! ошибки здесь является данными, а не только текстом.

use std::fmt;

use serde::de::DeserializeOwned;
use serde_json::Value;

use crate::connection::ConnectionError;
use crate::http::{HttpClient, HttpStreamError, HttpSseStream};
use protocol::{
    EcpAcknowledgeBody, EcpActionResult, EcpAffected, EcpAffectedOperation, EcpAlert,
    EcpAlertReactBody, EcpConfirmation, EcpConsoleTail, EcpControlBody, EcpControlRoom,
    EcpDeviationReport, EcpEventsPage, EcpIntervention, EcpInterventionDraft, EcpIntentMap,
    EcpOperationReport, EcpSession, EcpTargetPauseResult, EcpWatch, EcpWatchDeletion, EcpWatchDraft,
};

/// Ошибка ECP API с сохранённым телом ответа.
#[derive(Debug, Clone, PartialEq)]
pub struct EcpApiError {
    /// HTTP-статус; 0 — транспортная ошибка (сервер недоступен).
    pub status: u16,
    pub code: String,
    pub message: String,
    pub body: Value,
    /// Сервер недоступен (офлайн): мутации не повторяются молча (§16.3).
    pub offline: bool,
}

impl EcpApiError {
    /// 409 `confirmation_required` — действие НЕ выполнено, нужен повтор
    /// с `confirm: true` после подтверждения пользователем (§16.3).
    pub fn is_confirmation_required(&self) -> bool {
        self.status == 409 && self.code == "confirmation_required"
    }

    /// Анонс затрагиваемых объектов из 409 (§9.5): Target, Run, сессии, операции.
    /// Реакции на Alert (§12.6) несут анонс во вкладке `alert` — привязки
    /// берутся и из неё, чтобы подтверждение показывало адресатов действия.
    pub fn confirmation(&self) -> EcpConfirmation {
        let raw = self.body.get("affected").cloned().unwrap_or(Value::Null);
        let mut affected: EcpAffected = serde_json::from_value(raw.clone()).unwrap_or_default();
        let alert_raw = self.body.get("alert").cloned().unwrap_or(Value::Null);
        // Частичный/неожиданный формат не теряем: идентификаторы берём из сырого тела.
        for (field, slot) in [
            ("run_id", &mut affected.run_id),
            ("target_id", &mut affected.target_id),
            ("mandate_id", &mut affected.mandate_id),
        ] {
            if slot.is_empty() {
                *slot = raw
                    .get(field)
                    .or_else(|| alert_raw.get(field))
                    .and_then(Value::as_str)
                    .unwrap_or_default()
                    .to_string();
            }
        }
        // Операция алерта попадает в анонс операций (§16.5 — без аргументов и вывода).
        if let Some(operation_id) = alert_raw.get("operation_id").and_then(Value::as_str) {
            if !operation_id.is_empty() && affected.operations.is_empty() {
                affected.operations.push(EcpAffectedOperation {
                    operation_id: operation_id.to_string(),
                    run_id: affected.run_id.clone(),
                    ..Default::default()
                });
            }
        }
        EcpConfirmation {
            code: self.code.clone(),
            message: self.message.clone(),
            affected,
        }
    }

    /// Сервер недоступен или не принял учётные данные (offline-индикатор §16.3).
    pub fn is_recoverable(&self) -> bool {
        self.offline || self.status == 401
    }

    pub fn is_unauthenticated(&self) -> bool {
        self.status == 401
    }
}

impl fmt::Display for EcpApiError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        if self.status == 0 {
            write!(f, "сервер недоступен: {}", self.message)
        } else if self.code.is_empty() {
            write!(f, "сервер вернул {}: {}", self.status, self.message)
        } else {
            write!(f, "сервер вернул {} ({}): {}", self.status, self.code, self.message)
        }
    }
}

impl std::error::Error for EcpApiError {}

/// Клиент HTTP-поверхности Execution Control Plane.
pub struct EcpApi {
    http: HttpClient,
    base_url: String,
}

fn encode_query(value: &str) -> String {
    let mut out = String::with_capacity(value.len());
    for byte in value.bytes() {
        match byte {
            b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'-' | b'_' | b'.' | b'~' => out.push(byte as char),
            b' ' => out.push('+'),
            _ => out.push_str(&format!("%{byte:02X}")),
        }
    }
    out
}

fn with_query(path: &str, query: &[(&str, &str)]) -> String {
    if query.is_empty() {
        return path.to_string();
    }
    let mut out = String::from(path);
    let mut first = true;
    for (key, value) in query {
        if value.is_empty() {
            continue;
        }
        out.push(if first { '?' } else { '&' });
        first = false;
        out.push_str(&encode_query(key));
        out.push('=');
        out.push_str(&encode_query(value));
    }
    out
}

/// Сущность из ответа: обёртка `{ "<key>": {...} }` или «голый» JSON.
fn decode<T: DeserializeOwned>(value: Value, keys: &[&str]) -> Result<T, EcpApiError> {
    for key in keys {
        if let Some(inner) = value.get(key) {
            if !inner.is_null() {
                return serde_json::from_value(inner.clone()).map_err(|error| EcpApiError {
                    status: 0,
                    code: "protocol".into(),
                    message: format!("{key}: {error}"),
                    body: Value::Null,
                    offline: false,
                });
            }
        }
    }
    serde_json::from_value(value).map_err(|error| EcpApiError {
        status: 0,
        code: "protocol".into(),
        message: error.to_string(),
        body: Value::Null,
        offline: false,
    })
}

impl EcpApi {
    /// Клиент для адреса сервера; токен — bearer из Secure Storage.
    pub fn new(base_url: &str, token: Option<String>) -> Result<Self, ConnectionError> {
        Ok(Self {
            http: HttpClient::new(base_url)?.with_token(token),
            base_url: base_url.trim_end_matches('/').to_string(),
        })
    }

    pub fn base_url(&self) -> &str {
        &self.base_url
    }

    /// Сырой вызов: тело ответа сохраняется и при ошибке (§16.3).
    pub async fn call(
        &self,
        method: &str,
        path: &str,
        body: Option<&Value>,
    ) -> Result<Value, EcpApiError> {
        let (status, value) = self
            .http
            .request_status(method, path, body)
            .await
            .map_err(|error| {
                let message = match error {
                    ConnectionError::Transport(message) => message,
                    other => other.to_string(),
                };
                EcpApiError {
                    status: 0,
                    code: String::new(),
                    message,
                    body: Value::Null,
                    offline: true,
                }
            })?;
        if (200..300).contains(&status) {
            return Ok(value);
        }
        let code = value
            .get("code")
            .and_then(Value::as_str)
            .unwrap_or_default()
            .to_string();
        let message = value
            .get("message")
            .or_else(|| value.get("error"))
            .and_then(Value::as_str)
            .filter(|text| !text.is_empty())
            .map(str::to_string)
            .unwrap_or_else(|| format!("http status {status}"));
        Err(EcpApiError {
            status,
            code,
            message,
            body: value,
            offline: false,
        })
    }

    /// Управляющее действие (§7): ответ всегда несёт статус применения; 409
    /// `confirmation_required` возвращается КАК ДАННЫЕ — действие не выполнено,
    /// UI показывает анонс и повторяет запрос с `confirm: true` (§16.3).
    async fn call_action(
        &self,
        method: &str,
        path: &str,
        body: Option<&Value>,
    ) -> Result<EcpActionResult, EcpApiError> {
        match self.call(method, path, body).await {
            Ok(value) => decode(value, &[]),
            Err(error) if error.is_confirmation_required() => Ok(EcpActionResult {
                confirmation: Some(error.confirmation()),
                ..Default::default()
            }),
            Err(error) => Err(error),
        }
    }

    // -- Control Room (§8) --------------------------------------------------

    /// `GET /v1/desktop/control-room` — список исполнений (§8.2).
    pub async fn control_room(&self) -> Result<EcpControlRoom, EcpApiError> {
        let value = self.call("GET", "/v1/desktop/control-room", None).await?;
        decode(value, &["control_room"])
    }

    // -- Runtime Control (§7) -----------------------------------------------

    /// `POST /v1/desktop/runs/{id}/pause|resume|stop` (§7.1–7.4).
    pub async fn run_control(
        &self,
        run_id: &str,
        action: &str,
        body: &EcpControlBody,
    ) -> Result<EcpActionResult, EcpApiError> {
        let payload = serde_json::to_value(body).unwrap_or(Value::Null);
        self.call_action(
            "POST",
            &format!("/v1/desktop/runs/{run_id}/{action}"),
            Some(&payload),
        )
        .await
    }

    /// `POST /v1/desktop/operations/{id}/stop` — Stop Operation (§7.3).
    pub async fn stop_operation(
        &self,
        operation_id: &str,
        body: &EcpControlBody,
    ) -> Result<EcpActionResult, EcpApiError> {
        let payload = serde_json::to_value(body).unwrap_or(Value::Null);
        self.call_action(
            "POST",
            &format!("/v1/desktop/operations/{operation_id}/stop"),
            Some(&payload),
        )
        .await
    }

    /// `POST /v1/desktop/targets/{id}/emergency-stop` — Emergency Stop (§7.8).
    pub async fn emergency_stop_target(
        &self,
        target_id: &str,
        body: &EcpControlBody,
    ) -> Result<EcpActionResult, EcpApiError> {
        let payload = serde_json::to_value(body).unwrap_or(Value::Null);
        self.call_action(
            "POST",
            &format!("/v1/desktop/targets/{target_id}/emergency-stop"),
            Some(&payload),
        )
        .await
    }

    /// `POST /v1/desktop/targets/{id}/pause` — составное управление (§7.9):
    /// сервер приостанавливает все активные Run среды и возвращает результат
    /// по каждому Run (§22.5). Действие не деструктивно — без confirm.
    pub async fn pause_target(
        &self,
        target_id: &str,
        body: &EcpControlBody,
    ) -> Result<EcpTargetPauseResult, EcpApiError> {
        let payload = serde_json::to_value(body).unwrap_or(Value::Null);
        let value = self
            .call(
                "POST",
                &format!("/v1/desktop/targets/{target_id}/pause"),
                Some(&payload),
            )
            .await?;
        decode(value, &[])
    }

    // -- Sessions (§3.5/§15.3) ----------------------------------------------

    /// `GET /v1/desktop/sessions?...` — сессии адаптеров (§3.5): состояние
    /// §14.3 деривативно, закрытые несут причину разрыва.
    pub async fn list_sessions(&self, query: &[(&str, &str)]) -> Result<Vec<EcpSession>, EcpApiError> {
        let value = self
            .call("GET", &with_query("/v1/desktop/sessions", query), None)
            .await?;
        match value.get("sessions") {
            Some(inner) if inner.is_array() => decode(value, &["sessions"]),
            _ => Ok(Vec::new()),
        }
    }

    /// `POST /v1/desktop/mandates/{id}/suspend|resume|restrict` (§7.5–7.6).
    pub async fn mandate_control(
        &self,
        mandate_id: &str,
        action: &str,
        body: &EcpControlBody,
    ) -> Result<EcpActionResult, EcpApiError> {
        let payload = serde_json::to_value(body).unwrap_or(Value::Null);
        self.call_action(
            "POST",
            &format!("/v1/desktop/mandates/{mandate_id}/{action}"),
            Some(&payload),
        )
        .await
    }

    // -- Intervention Management (§6) --------------------------------------

    /// `POST /v1/desktop/interventions` — инструкции и смешанные (§6.4/§11.2).
    pub async fn create_intervention(
        &self,
        draft: &EcpInterventionDraft,
    ) -> Result<EcpActionResult, EcpApiError> {
        let payload = serde_json::to_value(draft).unwrap_or(Value::Null);
        self.call_action("POST", "/v1/desktop/interventions", Some(&payload))
            .await
    }

    /// `GET /v1/desktop/interventions?...` — список по адресации (§6.2).
    pub async fn list_interventions(
        &self,
        query: &[(&str, &str)],
    ) -> Result<Vec<EcpIntervention>, EcpApiError> {
        let value = self
            .call("GET", &with_query("/v1/desktop/interventions", query), None)
            .await?;
        match value.get("interventions") {
            Some(inner) if inner.is_array() => decode(value, &["interventions"]),
            _ => Ok(Vec::new()),
        }
    }

    /// `GET /v1/desktop/interventions/{id}` — жизненный цикл (§6.5) + обоснование.
    pub async fn get_intervention(&self, intervention_id: &str) -> Result<EcpActionResult, EcpApiError> {
        let value = self
            .call("GET", &format!("/v1/desktop/interventions/{intervention_id}"), None)
            .await?;
        decode(value, &[])
    }

    /// `POST /v1/desktop/interventions/{id}/acknowledge` (§6.7).
    pub async fn acknowledge_intervention(
        &self,
        intervention_id: &str,
        body: &EcpAcknowledgeBody,
    ) -> Result<EcpActionResult, EcpApiError> {
        let payload = serde_json::to_value(body).unwrap_or(Value::Null);
        self.call_action(
            "POST",
            &format!("/v1/desktop/interventions/{intervention_id}/acknowledge"),
            Some(&payload),
        )
        .await
    }

    /// `POST /v1/desktop/interventions/{id}/cancel` — отмена автором (§6.5).
    pub async fn cancel_intervention(
        &self,
        intervention_id: &str,
        body: &EcpControlBody,
    ) -> Result<EcpActionResult, EcpApiError> {
        let payload = serde_json::to_value(body).unwrap_or(Value::Null);
        self.call_action(
            "POST",
            &format!("/v1/desktop/interventions/{intervention_id}/cancel"),
            Some(&payload),
        )
        .await
    }

    // -- Execution Events (§4) ---------------------------------------------

    /// `GET /v1/desktop/execution-events?...` — курсорная выборка (§15.3).
    pub async fn execution_events(&self, query: &[(&str, &str)]) -> Result<EcpEventsPage, EcpApiError> {
        let value = self
            .call("GET", &with_query("/v1/desktop/execution-events", query), None)
            .await?;
        decode(value, &["events_page"])
    }

    // -- Operation Details (§5.3) -------------------------------------------

    /// `GET /v1/desktop/execution/analytics/runs/{id}/operations` (§5.3).
    pub async fn run_operations(&self, run_id: &str) -> Result<EcpOperationReport, EcpApiError> {
        let value = self
            .call(
                "GET",
                &format!("/v1/desktop/execution/analytics/runs/{run_id}/operations"),
                None,
            )
            .await?;
        decode(value, &["operations_report"])
    }

    // -- Analytics (§5.2) ------------------------------------------------------

    /// `GET /v1/desktop/execution/analytics/runs/{id}/intent-map` (§5.2).
    pub async fn run_intent_map(&self, run_id: &str) -> Result<EcpIntentMap, EcpApiError> {
        let value = self
            .call(
                "GET",
                &format!("/v1/desktop/execution/analytics/runs/{run_id}/intent-map"),
                None,
            )
            .await?;
        decode(value, &["intent_map"])
    }

    /// `GET /v1/desktop/execution/analytics/runs/{id}/deviations` (§5.2/§12.4).
    pub async fn run_deviations(&self, run_id: &str) -> Result<EcpDeviationReport, EcpApiError> {
        let value = self
            .call(
                "GET",
                &format!("/v1/desktop/execution/analytics/runs/{run_id}/deviations"),
                None,
            )
            .await?;
        decode(value, &["deviations_report"])
    }

    // -- Alerts (§12) ---------------------------------------------------------

    /// `GET /v1/desktop/alerts?...` — карточки алертов с фильтрами (§15.3).
    pub async fn list_alerts(&self, query: &[(&str, &str)]) -> Result<Vec<EcpAlert>, EcpApiError> {
        let value = self
            .call("GET", &with_query("/v1/desktop/alerts", query), None)
            .await?;
        match value.get("alerts") {
            Some(inner) if inner.is_array() => decode(value, &["alerts"]),
            _ => Ok(Vec::new()),
        }
    }

    /// `GET /v1/desktop/alerts/{id}` — карточка с обоснованием (§12.4).
    pub async fn get_alert(&self, alert_id: &str) -> Result<EcpAlert, EcpApiError> {
        let value = self
            .call("GET", &format!("/v1/desktop/alerts/{alert_id}"), None)
            .await?;
        decode(value, &["alert"])
    }

    /// `POST /v1/desktop/alerts/{id}/acknowledge|resolve` — переход статуса.
    /// Повтор идемпотентен (§15.5); закрытый алерт — 409 `already_closed`.
    pub async fn alert_transition(
        &self,
        alert_id: &str,
        action: &str,
        reason: &str,
    ) -> Result<EcpAlert, EcpApiError> {
        let payload = serde_json::json!({ "reason": reason });
        let value = self
            .call(
                "POST",
                &format!("/v1/desktop/alerts/{alert_id}/{action}"),
                Some(&payload),
            )
            .await?;
        decode(value, &["alert"])
    }

    /// `POST /v1/desktop/alerts/{id}/react` — реакция на алерт (§12.6).
    /// Деструктивные реакции без `confirm` возвращают 409
    /// `confirmation_required` КАК ДАННЫЕ (§16.3) — реакция НЕ применена.
    pub async fn react_alert(
        &self,
        alert_id: &str,
        body: &EcpAlertReactBody,
    ) -> Result<EcpActionResult, EcpApiError> {
        let payload = serde_json::to_value(body).unwrap_or(Value::Null);
        match self
            .call(
                "POST",
                &format!("/v1/desktop/alerts/{alert_id}/react"),
                Some(&payload),
            )
            .await
        {
            Ok(value) => decode(value, &[]),
            Err(error) if error.is_confirmation_required() => Ok(EcpActionResult {
                confirmation: Some(error.confirmation()),
                alert: serde_json::from_value(
                    error.body.get("alert").cloned().unwrap_or(Value::Null),
                )
                .ok(),
                ..Default::default()
            }),
            Err(error) => Err(error),
        }
    }

    // -- Watch (§13) -----------------------------------------------------------

    /// `GET /v1/desktop/watches` — подписки пользователя (self-scope §13.1).
    pub async fn list_watches(&self) -> Result<Vec<EcpWatch>, EcpApiError> {
        let value = self.call("GET", "/v1/desktop/watches", None).await?;
        match value.get("watches") {
            Some(inner) if inner.is_array() => decode(value, &["watches"]),
            _ => Ok(Vec::new()),
        }
    }

    /// `POST /v1/desktop/watches` — создание подписки (§13.2). Сервер принимает
    /// и обёртку `{"watch": {...}}`, и плоское тело; 422 — validation_failed.
    pub async fn create_watch(&self, draft: &EcpWatchDraft) -> Result<EcpWatch, EcpApiError> {
        let payload = serde_json::json!({
            "watch": serde_json::to_value(draft).unwrap_or(Value::Null)
        });
        let value = self
            .call("POST", "/v1/desktop/watches", Some(&payload))
            .await?;
        decode(value, &["watch"])
    }

    /// `PATCH /v1/desktop/watches/{id}` — частичное обновление (§13.2):
    /// `None` — поле не меняется, `clear_expires_at` снимает срок действия.
    pub async fn update_watch(
        &self,
        watch_id: &str,
        draft: &EcpWatchDraft,
    ) -> Result<EcpWatch, EcpApiError> {
        let payload = serde_json::json!({
            "watch": serde_json::to_value(draft).unwrap_or(Value::Null)
        });
        let value = self
            .call(
                "PATCH",
                &format!("/v1/desktop/watches/{watch_id}"),
                Some(&payload),
            )
            .await?;
        decode(value, &["watch"])
    }

    /// `DELETE /v1/desktop/watches/{id}` — удаление подписки (§13.2).
    pub async fn delete_watch(&self, watch_id: &str) -> Result<EcpWatchDeletion, EcpApiError> {
        let value = self
            .call("DELETE", &format!("/v1/desktop/watches/{watch_id}"), None)
            .await?;
        decode(value, &[])
    }

    // -- Terminal Output (§5.5) --------------------------------------------

    /// `GET /v1/agent/console/{operationID}?project=` — снапшот вывода операции.
    /// 404 — консоли нет (в памяти ядра, §11.1): UI честно показывает «нет данных».
    pub async fn console_tail(
        &self,
        operation_id: &str,
        project: &str,
    ) -> Result<EcpConsoleTail, EcpApiError> {
        let value = self
            .call(
                "GET",
                &with_query(
                    &format!("/v1/agent/console/{operation_id}"),
                    &[("project", project)],
                ),
                None,
            )
            .await?;
        decode(value, &["console", "state"])
    }

    /// `GET /v1/agent/console/{operationID}/stream?project=&from_seq=` (§9.1):
    /// потоковая передача stdout/stderr c sequence. `from_seq` — продолжение
    /// потока с курсора после переподключения; 0 — весь доступный backlog.
    pub async fn console_stream(
        &self,
        operation_id: &str,
        project: &str,
        from_seq: u64,
    ) -> Result<ConsoleStream, EcpApiError> {
        let path = with_query(
            &format!("/v1/agent/console/{operation_id}/stream"),
            &[("project", project), ("from_seq", &from_seq.to_string())],
        );
        let inner = self.http.stream_sse("GET", &path).await.map_err(|error| match error {
            HttpStreamError::Http { status, body } => {
                let code = body.get("code").and_then(Value::as_str).unwrap_or_default().to_string();
                let message = body
                    .get("error")
                    .or_else(|| body.get("message"))
                    .and_then(Value::as_str)
                    .filter(|text| !text.is_empty())
                    .map(str::to_string)
                    .unwrap_or_else(|| format!("http status {status}"));
                EcpApiError { status, code, message, body, offline: false }
            }
            HttpStreamError::Transport(message) => EcpApiError {
                status: 0,
                code: String::new(),
                message,
                body: Value::Null,
                offline: true,
            },
        })?;
        Ok(ConsoleStream { inner })
    }
}


// ---------------------------------------------------------------------------
// Поток консоли (§9 Terminal Output)
// ---------------------------------------------------------------------------

/// Событие потока консоли для UI (§9.1): терминальный вывод, честные маркеры
/// потери и события жизненного цикла операции — раздельно, не смешивая.
#[derive(Debug, Clone, PartialEq, serde::Serialize)]
#[serde(tag = "kind", rename_all = "snake_case")]
pub enum ConsoleStreamEvent {
    /// stdout/stderr: текст и sequence (продолжение — строго после него).
    Chunk { stream: String, seq: u64, text: String },
    /// Потеря части вывода: чанки from_seq..=to_seq не доставлены (§9.1).
    Dropped { from_seq: u64, to_seq: u64, dropped: u64 },
    /// Завершение операции (событие жизненного цикла, §9.1).
    Done { exit_code: Option<i64>, last_seq: u64 },
    /// Переподключение после потери связи (§9.2).
    Reconnecting { attempt: u32 },
    /// Финальная ошибка (например, консоли нет — операция завершилась).
    Error { message: String },
}

/// Поток SSE-фреймов консоли: читает до done/ошибки/закрытия соединения.
pub struct ConsoleStream {
    inner: HttpSseStream,
}

impl ConsoleStream {
    /// Следующее событие потока; None — соединение закрылось (переподключение
    /// — забота вызывающего, см. [`pump_console_stream`]).
    pub async fn next_event(&mut self) -> Result<Option<ConsoleStreamEvent>, EcpApiError> {
        loop {
            let Some(frame) = self.inner.next_event().await.map_err(|error| EcpApiError {
                status: 0,
                code: String::new(),
                message: error.to_string(),
                body: Value::Null,
                offline: true,
            })?
            else {
                return Ok(None);
            };
            let Some(event) = parse_console_frame(&frame) else {
                continue; // неизвестный фрейм пропускаем, но не ломаем поток
            };
            return Ok(Some(event));
        }
    }
}

/// Разбор SSE-фрейма ядра (данные stdout/stderr с seq, dropped-маркер,
/// done-фрейм) в событие потока.
fn parse_console_frame(frame: &crate::http::SseEvent) -> Option<ConsoleStreamEvent> {
    let data: Value = serde_json::from_str(&frame.data).ok()?;
    match frame.event.as_str() {
        "stdout" | "stderr" => Some(ConsoleStreamEvent::Chunk {
            stream: frame.event.clone(),
            seq: data.get("seq").and_then(Value::as_u64).unwrap_or(0),
            text: data.get("chunk").and_then(Value::as_str).unwrap_or_default().to_string(),
        }),
        "dropped" => Some(ConsoleStreamEvent::Dropped {
            from_seq: data.get("from_seq").and_then(Value::as_u64).unwrap_or(0),
            to_seq: data.get("to_seq").and_then(Value::as_u64).unwrap_or(0),
            dropped: data.get("dropped").and_then(Value::as_u64).unwrap_or(0),
        }),
        "done" => Some(ConsoleStreamEvent::Done {
            exit_code: data.get("exit_code").and_then(Value::as_i64),
            last_seq: data.get("last_seq").and_then(Value::as_u64).unwrap_or(0),
        }),
        "error" => Some(ConsoleStreamEvent::Error {
            message: data.get("error").and_then(Value::as_str).unwrap_or("stream error").to_string(),
        }),
        _ => None,
    }
}

/// Итог прогона потока (для тестов и учёта reconnect).
#[derive(Debug, Clone, PartialEq, Default)]
pub struct ConsoleStreamOutcome {
    /// Операция завершена (done-фрейм получен).
    pub done: bool,
    /// Финальный cursor (последний доставленный sequence).
    pub last_seq: u64,
    /// Число переподключений.
    pub reconnects: u32,
}

/// Настройки переподключения потока (§9.2 «потеря сети / переподключение»):
/// экспоненциальный backoff с джиттером и ограничением частоты.
#[derive(Debug, Clone)]
pub struct ConsoleStreamConfig {
    /// Максимум попыток переподключения до честной ошибки.
    pub max_attempts: u32,
    /// База backoff (500 мс).
    pub base_delay: std::time::Duration,
    /// Потолок backoff (15 с).
    pub max_delay: std::time::Duration,
}

impl Default for ConsoleStreamConfig {
    fn default() -> Self {
        Self {
            max_attempts: 8,
            base_delay: std::time::Duration::from_millis(500),
            max_delay: std::time::Duration::from_secs(15),
        }
    }
}

/// Полный прогон потока консоли (§9): чтение с автоматическим восстановлением
/// после потери связи. Команды НЕ повторяются — переподнимается только
/// соединение, поток продолжается с cursor (§10.1: ничего не переигрывается
/// молча). `wait` — инъекция задержки (в тестах — без ожидания).
pub async fn pump_console_stream<F>(
    api: &EcpApi,
    operation_id: &str,
    project: &str,
    from_seq: u64,
    config: &ConsoleStreamConfig,
    mut wait: impl FnMut(std::time::Duration) -> F,
    mut emit: impl FnMut(ConsoleStreamEvent),
) -> Result<ConsoleStreamOutcome, EcpApiError>
where
    F: std::future::Future<Output = ()>,
{
    let mut outcome = ConsoleStreamOutcome::default();
    let mut cursor = from_seq;
    let mut attempt: u32 = 0;
    loop {
        match api.console_stream(operation_id, project, cursor).await {
            Ok(mut stream) => {
                attempt = 0;
                loop {
                    match stream.next_event().await {
                        Ok(Some(ConsoleStreamEvent::Done { exit_code, last_seq })) => {
                            outcome.done = true;
                            outcome.last_seq = last_seq.max(cursor);
                            emit(ConsoleStreamEvent::Done { exit_code, last_seq });
                            return Ok(outcome);
                        }
                        Ok(Some(event)) => {
                            if let ConsoleStreamEvent::Chunk { seq, .. } = &event {
                                cursor = *seq;
                                outcome.last_seq = outcome.last_seq.max(*seq);
                            }
                            emit(event);
                        }
                        Ok(None) => break, // соединение закрылось — reconnect
                        Err(error) if error.status != 0 => {
                            // Ошибка с HTTP-статусом (например, 404): повтор
                            // бессмыслен — консоли больше нет.
                            let message = error.to_string();
                            emit(ConsoleStreamEvent::Error { message });
                            return Err(error);
                        }
                        Err(_) => break, // транспортная ошибка — reconnect
                    }
                }
            }
            Err(error) if error.status != 0 => {
                let message = error.to_string();
                emit(ConsoleStreamEvent::Error { message });
                return Err(error);
            }
            Err(_) => {} // сервер недоступен — backoff и повтор
        }
        attempt += 1;
        if attempt > config.max_attempts {
            let message = format!("console stream: reconnect attempts exhausted ({})", config.max_attempts);
            emit(ConsoleStreamEvent::Error { message: message.clone() });
            return Err(EcpApiError {
                status: 0,
                code: String::new(),
                message,
                body: Value::Null,
                offline: true,
            });
        }
        outcome.reconnects += 1;
        emit(ConsoleStreamEvent::Reconnecting { attempt });
        wait(console_backoff_delay(config, attempt)).await;
    }
}

/// Backoff с джиттером (§9.2): экспоненциальная база, усечённая потолком,
/// ±50% джиттера против синхронизации переподключений разных подписчиков.
fn console_backoff_delay(config: &ConsoleStreamConfig, attempt: u32) -> std::time::Duration {
    let exponent = attempt.saturating_sub(1).min(16);
    let base = config
        .base_delay
        .saturating_mul(1u32 << exponent)
        .min(config.max_delay);
    // Джиттер из монотонных наносекунд: без внешних rand-зависимостей, но и
    // без синхронизации попыток разных подписчиков.
    let nanos = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map(|d| d.subsec_nanos() as u64 ^ d.as_secs())
        .unwrap_or(0);
    let half = base.as_millis() as u64 / 2;
    let jittered = base.as_millis() as u64 + (nanos % (half.max(1) * 2)) - half.max(1);
    std::time::Duration::from_millis(jittered.max(1))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn with_query_skips_empty_and_encodes() {
        assert_eq!(with_query("/x", &[]), "/x");
        assert_eq!(with_query("/x", &[("run_id", "r 1")]), "/x?run_id=r+1");
        assert_eq!(
            with_query("/x", &[("run_id", "r1"), ("type", "run.started"), ("limit", "")]),
            "/x?run_id=r1&type=run.started"
        );
    }

    #[test]
    fn decode_accepts_bare_and_wrapped() {
        #[derive(serde::Deserialize)]
        struct Row {
            id: String,
        }
        let bare: Row = decode(serde_json::json!({"id": "a"}), &["row"]).unwrap();
        assert_eq!(bare.id, "a");
        let wrapped: Row = decode(serde_json::json!({"row": {"id": "b"}}), &["row"]).unwrap();
        assert_eq!(wrapped.id, "b");
    }

    #[test]
    fn target_pause_result_parses_per_run() {
        let value = serde_json::json!({
            "target_id": "target-1",
            "application": {"status": "partial", "applied": true, "errors": ["run-3: another user"]},
            "results": [
                {"run_id": "run-1", "intervention_id": "intervention-1", "status": "applied", "applied": true},
                {"run_id": "run-3", "status": "failed", "errors": ["another user"]}
            ]
        });
        let result: EcpTargetPauseResult = decode(value, &[]).unwrap();
        assert_eq!(result.target_id, "target-1");
        assert_eq!(result.results.len(), 2);
        assert_eq!(result.results[0].run_id, "run-1");
        assert!(result.results[0].applied);
        assert_eq!(result.results[1].status, "failed");
        assert_eq!(result.application.unwrap().status, "partial");
    }

    #[test]
    fn session_list_decodes_state_and_close_reason() {
        let value = serde_json::json!({"sessions": [{
            "id": "ses-1", "target_id": "target-1", "state": "revoked",
            "closed": true, "close_reason": "target_emergency_stopped",
            "opened_at": "2026-12-17T09:00:00Z", "last_active": "2026-12-17T09:02:00Z"
        }]});
        let sessions: Vec<EcpSession> = decode(value, &["sessions"]).unwrap();
        assert_eq!(sessions.len(), 1);
        assert_eq!(sessions[0].state, "revoked");
        assert_eq!(sessions[0].close_reason, "target_emergency_stopped");
    }

    #[test]
    fn confirmation_carries_affected_preview() {
        let error = EcpApiError {
            status: 409,
            code: "confirmation_required".into(),
            message: "confirmation required: the run has active operations or sessions".into(),
            body: serde_json::json!({
                "error": "confirmation required: the run has active operations or sessions",
                "code": "confirmation_required",
                "affected": {
                    "run_id": "run-1",
                    "operations": [{"request_id": "rq-1", "operation_id": "op-1", "tool_id": "shell.exec", "status": "running", "run_id": "run-1"}],
                    "sessions": 2
                }
            }),
            offline: false,
        };
        assert!(error.is_confirmation_required());
        let confirmation = error.confirmation();
        assert_eq!(confirmation.code, "confirmation_required");
        assert_eq!(confirmation.affected.run_id, "run-1");
        assert_eq!(confirmation.affected.sessions, 2);
        assert_eq!(confirmation.affected.operations.len(), 1);
        assert_eq!(confirmation.affected.operations[0].tool_id, "shell.exec");
    }

    #[test]
    fn alert_confirmation_uses_alert_bindings() {
        // 409 реакций на Alert (§12.6) несёт анонс во вкладке `alert` — без `affected`.
        let error = EcpApiError {
            status: 409,
            code: "confirmation_required".into(),
            message: "confirmation required: reaction pause_run stops running work".into(),
            body: serde_json::json!({
                "error": "confirmation required: reaction pause_run stops running work",
                "code": "confirmation_required",
                "action": "pause_run",
                "alert": {
                    "id": "alert-1",
                    "run_id": "run-1",
                    "target_id": "ws-n1",
                    "operation_id": "op-9",
                    "severity": "critical",
                    "title": "Опасная операция",
                    "basis": "confirmed"
                }
            }),
            offline: false,
        };
        assert!(error.is_confirmation_required());
        let confirmation = error.confirmation();
        assert_eq!(confirmation.affected.run_id, "run-1");
        assert_eq!(confirmation.affected.target_id, "ws-n1");
        assert_eq!(confirmation.affected.operations.len(), 1);
        assert_eq!(confirmation.affected.operations[0].operation_id, "op-9");
    }

    #[test]
    fn transport_error_is_offline() {
        let error = EcpApiError {
            status: 0,
            code: String::new(),
            message: "connection refused".into(),
            body: Value::Null,
            offline: true,
        };
        assert!(error.is_recoverable());
        assert!(!error.is_confirmation_required());
        assert!(error.to_string().contains("недоступен"));
    }
}

#[cfg(test)]
mod stream_tests {
    use super::*;
    use std::sync::{Arc, Mutex};
    use tokio::io::{AsyncReadExt, AsyncWriteExt};

    // scriptedSSEServer — мок потока (§9.2): по одному скрипту ответа на
    // соединение; запросы записываются для проверки cursor resume.
    struct ScriptedServer {
        port: u16,
        requests: Arc<Mutex<Vec<String>>>,
    }

    async fn spawn_scripted(responses: Vec<String>) -> ScriptedServer {
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        let requests = Arc::new(Mutex::new(Vec::new()));
        let seen = Arc::clone(&requests);
        let responses = Arc::new(Mutex::new(responses));
        tokio::spawn(async move {
            loop {
                let Ok((mut socket, _)) = listener.accept().await else {
                    return;
                };
                let response = responses.lock().unwrap().pop();
                let seen = Arc::clone(&seen);
                tokio::spawn(async move {
                    let mut buf = vec![0u8; 8192];
                    let n = socket.read(&mut buf).await.unwrap_or(0);
                    seen.lock().unwrap().push(String::from_utf8_lossy(&buf[..n]).to_string());
                    if let Some(response) = response {
                        let _ = socket.write_all(response.as_bytes()).await;
                    }
                    let _ = socket.shutdown().await;
                });
            }
        });
        ScriptedServer { port, requests }
    }

    fn sse_response(frames: &[&str], complete: bool) -> String {
        let mut out = String::from(
            "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n",
        );
        for frame in frames {
            out.push_str(&format!("{:x}\r\n{}\r\n", frame.len(), frame));
        }
        if complete {
            out.push_str("0\r\n\r\n");
        }
        out
    }

    fn api_for(port: u16) -> EcpApi {
        EcpApi::new(&format!("http://127.0.0.1:{port}"), None).unwrap()
    }

    #[tokio::test]
    async fn pump_resumes_with_cursor_after_connection_drop() {
        // Потеря сети посреди потока (§9.2): переподключение продолжает поток
        // с последнего sequence — без дублей и без потерь.
        let server = spawn_scripted(vec![
            // второе соединение (скрипт в обратном порядке): хвост + done
            sse_response(
                &[
                    "event: stdout\ndata: {\"chunk\":\"two\\n\",\"seq\":2}\n\n",
                    "event: done\ndata: {\"exit_code\":0,\"last_seq\":2}\n\n",
                ],
                true,
            ),
            // первое соединение обрывается после одного чанка
            sse_response(&["event: stdout\ndata: {\"chunk\":\"one\\n\",\"seq\":1}\n\n"], false),
        ])
        .await;
        let api = api_for(server.port);

        let mut events = Vec::new();
        let outcome = pump_console_stream(
            &api,
            "op-1",
            "p1",
            0,
            &ConsoleStreamConfig { max_attempts: 3, base_delay: std::time::Duration::from_millis(1), max_delay: std::time::Duration::from_millis(2) },
            |_| std::future::ready(()),
            |event| events.push(event),
        )
        .await
        .unwrap();

        assert!(outcome.done);
        assert_eq!(outcome.reconnects, 1);
        assert_eq!(outcome.last_seq, 2);
        assert_eq!(events[0], ConsoleStreamEvent::Chunk { stream: "stdout".into(), seq: 1, text: "one\n".into() });
        assert_eq!(events[1], ConsoleStreamEvent::Reconnecting { attempt: 1 });
        assert_eq!(events[2], ConsoleStreamEvent::Chunk { stream: "stdout".into(), seq: 2, text: "two\n".into() });
        assert_eq!(events[3], ConsoleStreamEvent::Done { exit_code: Some(0), last_seq: 2 });

        // Второе соединение продолжает с курсора 1 (без повтора первого чанка).
        let requests = server.requests.lock().unwrap().clone();
        assert_eq!(requests.len(), 2);
        assert!(requests[1].contains("from_seq=1"), "resume обязан идти с курсора: {}", requests[1]);
        assert!(!requests[1].contains("from_seq=0"));
    }

    #[tokio::test]
    async fn pump_handles_completion_during_reconnect() {
        // Завершение операции во время переподключения (§9.2): клиент вернулся
        // после done — получает недостающий хвост и финальный статус.
        let server = spawn_scripted(vec![
            sse_response(
                &[
                    "event: stdout\ndata: {\"chunk\":\"tail\\n\",\"seq\":3}\n\n",
                    "event: done\ndata: {\"exit_code\":7,\"last_seq\":3}\n\n",
                ],
                true,
            ),
            sse_response(&[], false), // первое соединение умерло сразу
        ])
        .await;
        let api = api_for(server.port);

        let mut events = Vec::new();
        let outcome = pump_console_stream(
            &api,
            "op-2",
            "p1",
            2,
            &ConsoleStreamConfig { max_attempts: 3, base_delay: std::time::Duration::from_millis(1), max_delay: std::time::Duration::from_millis(2) },
            |_| std::future::ready(()),
            |event| events.push(event),
        )
        .await
        .unwrap();
        assert!(outcome.done);
        assert_eq!(outcome.last_seq, 3);
        assert_eq!(events[events.len() - 1], ConsoleStreamEvent::Done { exit_code: Some(7), last_seq: 3 });
    }

    #[tokio::test]
    async fn pump_marks_loss_and_continues() {
        // Потеря части вывода (§9.1): dropped-маркер проходит в UI как
        // событие, а поток продолжается со следующего sequence.
        let server = spawn_scripted(vec![sse_response(
            &[
                "event: dropped\ndata: {\"from_seq\":4,\"to_seq\":6,\"dropped\":3}\n\n",
                "event: stdout\ndata: {\"chunk\":\"after\\n\",\"seq\":7}\n\n",
                "event: done\ndata: {\"exit_code\":0,\"last_seq\":7}\n\n",
            ],
            true,
        )])
        .await;
        let api = api_for(server.port);

        let mut events = Vec::new();
        let outcome = pump_console_stream(
            &api,
            "op-3",
            "p1",
            3,
            &ConsoleStreamConfig::default(),
            |_| std::future::ready(()),
            |event| events.push(event),
        )
        .await
        .unwrap();
        assert!(outcome.done);
        assert_eq!(
            events[0],
            ConsoleStreamEvent::Dropped { from_seq: 4, to_seq: 6, dropped: 3 },
            "потеря части вывода показывается явно"
        );
    }

    #[tokio::test]
    async fn pump_gives_up_after_max_attempts() {
        // Ограничение частоты попыток (§9.2): после max_attempts — честная
        // ошибка, а не бесконечные переподключения.
        let server = spawn_scripted(vec![]).await; // соединения закрываются сразу
        let api = api_for(server.port);

        let mut events = Vec::new();
        let result = pump_console_stream(
            &api,
            "op-4",
            "p1",
            0,
            &ConsoleStreamConfig { max_attempts: 2, base_delay: std::time::Duration::from_millis(1), max_delay: std::time::Duration::from_millis(2) },
            |_| std::future::ready(()),
            |event| events.push(event),
        )
        .await;
        assert!(result.is_err());
        assert_eq!(events.iter().filter(|e| matches!(e, ConsoleStreamEvent::Reconnecting { .. })).count(), 2);
        assert!(matches!(events.last(), Some(ConsoleStreamEvent::Error { .. })));
    }

    #[tokio::test]
    async fn pump_stops_on_http_error_without_retry() {
        // 404 — консоли нет (вычищена): повтор бессмыслен, ошибка финальная.
        let server = spawn_scripted(vec![
            "HTTP/1.1 404 Not Found\r\nContent-Type: application/json\r\nContent-Length: 33\r\nConnection: close\r\n\r\n{\"error\":\"no console for op-5\"}".to_string(),
        ])
        .await;
        let api = api_for(server.port);

        let mut events = Vec::new();
        let result = pump_console_stream(
            &api,
            "op-5",
            "p1",
            0,
            &ConsoleStreamConfig { max_attempts: 5, base_delay: std::time::Duration::from_millis(1), max_delay: std::time::Duration::from_millis(2) },
            |_| std::future::ready(()),
            |event| events.push(event),
        )
        .await;
        assert!(result.is_err());
        assert_eq!(events.len(), 1);
        assert!(matches!(events[0], ConsoleStreamEvent::Error { .. }));
    }
}
