//! Execution Control Plane: клиент HTTP-поверхности ECP (§15.3 ТЗ).
//!
//! Маршруты agent-kernel (см. cmd/agent-kernel/execution_control.go,
//! executionevents.go, execution_analytics.go, consoleapi.go):
//! `GET /v1/desktop/control-room`, `POST /v1/desktop/runs/{id}/pause|resume|stop`,
//! `POST /v1/desktop/operations/{id}/stop`, `POST /v1/desktop/targets/{id}/emergency-stop`,
//! `POST /v1/desktop/interventions`, `GET /v1/desktop/interventions[/{id}]`,
//! `POST /v1/desktop/interventions/{id}/acknowledge|cancel`,
//! `GET /v1/desktop/execution-events`,
//! `GET /v1/desktop/execution/analytics/runs/{id}/operations`,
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
use crate::http::HttpClient;
use protocol::{
    EcpActionResult, EcpAffected, EcpConfirmation, EcpConsoleTail, EcpControlBody, EcpControlRoom,
    EcpEventsPage, EcpIntervention, EcpInterventionDraft, EcpOperationReport, EcpAcknowledgeBody,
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
    pub fn confirmation(&self) -> EcpConfirmation {
        let raw = self.body.get("affected").cloned().unwrap_or(Value::Null);
        let mut affected: EcpAffected = serde_json::from_value(raw.clone()).unwrap_or_default();
        // Частичный/неожиданный формат не теряем: идентификаторы берём из сырого тела.
        for (field, slot) in [
            ("run_id", &mut affected.run_id),
            ("target_id", &mut affected.target_id),
            ("mandate_id", &mut affected.mandate_id),
        ] {
            if slot.is_empty() {
                *slot = raw
                    .get(field)
                    .and_then(Value::as_str)
                    .unwrap_or_default()
                    .to_string();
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
