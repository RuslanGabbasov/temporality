//! Жизненный цикл Tool Request (§10.5, §10.6, §17.2):
//! валидация (payload_hash, expiration), неизменяемость после авторизации,
//! машина статусов Pending → Authorized → (AwaitingHuman) → Running → Completed/Failed/Denied/Cancelled.

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};
use thiserror::Error;

use protocol::execution::{ToolRequest, ToolRequestStatus};

#[derive(Debug, Error, PartialEq, Eq)]
pub enum LifecycleError {
    #[error("payload_hash не соответствует содержимому запроса: разрешение привязано к точному запросу")]
    PayloadHashMismatch,
    #[error("срок действия запроса истёк: требуется новый запрос")]
    Expired,
    #[error("запрос изменён после авторизации: требуется новый запрос")]
    ChangedAfterAuthorization,
    #[error("недопустимый переход статуса: {0:?} -> {1:?}")]
    InvalidTransition(ToolRequestStatus, ToolRequestStatus),
    #[error("запрос уже завершён: {0:?}")]
    AlreadyFinished(ToolRequestStatus),
    #[error("человек отклонил запрос")]
    HumanRejected,
}

/// Проверка запроса до авторизации: точное соответствие хеша и срок действия.
pub fn validate_request(request: &ToolRequest, now: DateTime<Utc>) -> Result<(), LifecycleError> {
    let expected = ToolRequest::compute_payload_hash(
        &request.tool_id,
        &request.tool_version,
        &request.arguments,
        request.working_directory.as_deref(),
    );
    if expected != request.payload_hash {
        return Err(LifecycleError::PayloadHashMismatch);
    }
    if !request.is_valid_at(now) {
        return Err(LifecycleError::Expired);
    }
    Ok(())
}

/// Привязка разрешения к точному запросу: исполнение другого содержимого под тем же
/// request_id отклоняется, требуется новый запрос и новая проверка (§17.2).
pub fn verify_authorization_binding(
    authorized: &ToolRequest,
    executed: &ToolRequest,
) -> Result<(), LifecycleError> {
    if authorized.request_id != executed.request_id {
        return Err(LifecycleError::PayloadHashMismatch);
    }
    if authorized.payload_hash != executed.payload_hash
        || authorized.arguments != executed.arguments
        || authorized.tool_id != executed.tool_id
        || authorized.tool_version != executed.tool_version
        || authorized.working_directory != executed.working_directory
    {
        return Err(LifecycleError::ChangedAfterAuthorization);
    }
    Ok(())
}

/// Допустимые переходы машины статусов (§10.5).
pub fn can_transition(from: ToolRequestStatus, to: ToolRequestStatus) -> bool {
    use ToolRequestStatus::*;
    matches!(
        (from, to),
        (Pending, Authorized)
            | (Pending, AwaitingHuman)
            | (Pending, Denied)
            | (Pending, Cancelled)
            | (Authorized, AwaitingHuman)
            | (Authorized, Running)
            | (Authorized, Denied)
            | (Authorized, Failed)
            | (Authorized, Cancelled)
            | (AwaitingHuman, Running)
            | (AwaitingHuman, Denied)
            | (AwaitingHuman, Failed)
            | (AwaitingHuman, Cancelled)
            | (Running, Completed)
            | (Running, Failed)
            | (Running, Cancelled)
    )
}

pub fn is_terminal(status: ToolRequestStatus) -> bool {
    matches!(
        status,
        ToolRequestStatus::Completed
            | ToolRequestStatus::Failed
            | ToolRequestStatus::Denied
            | ToolRequestStatus::Cancelled
    )
}

/// Решение человека по запросу (§10.5 п.4).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum HumanVerdict {
    Approve,
    Reject,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct HumanDecision {
    pub verdict: HumanVerdict,
    pub decided_by: String,
    pub decided_at: DateTime<Utc>,
}

impl HumanDecision {
    pub fn approve(by: &str) -> Self {
        Self {
            verdict: HumanVerdict::Approve,
            decided_by: by.to_string(),
            decided_at: Utc::now(),
        }
    }

    pub fn reject(by: &str) -> Self {
        Self {
            verdict: HumanVerdict::Reject,
            decided_by: by.to_string(),
            decided_at: Utc::now(),
        }
    }
}

/// Машина состояний запроса с фиксацией авторизованного хеша.
#[derive(Debug, Clone, PartialEq)]
pub struct ToolRequestLifecycle {
    request: ToolRequest,
    status: ToolRequestStatus,
    sealed_hash: Option<String>,
    transitions: Vec<(ToolRequestStatus, ToolRequestStatus)>,
}

impl ToolRequestLifecycle {
    pub fn new(request: ToolRequest) -> Self {
        Self {
            request,
            status: ToolRequestStatus::Pending,
            sealed_hash: None,
            transitions: Vec::new(),
        }
    }

    pub fn request(&self) -> &ToolRequest {
        &self.request
    }

    pub fn status(&self) -> ToolRequestStatus {
        self.status
    }

    pub fn transitions(&self) -> &[(ToolRequestStatus, ToolRequestStatus)] {
        &self.transitions
    }

    pub fn transition(&mut self, to: ToolRequestStatus) -> Result<(), LifecycleError> {
        if is_terminal(self.status) {
            return Err(LifecycleError::AlreadyFinished(self.status));
        }
        if !can_transition(self.status, to) {
            return Err(LifecycleError::InvalidTransition(self.status, to));
        }
        let from = self.status;
        self.status = to;
        self.transitions.push((from, to));
        Ok(())
    }

    /// Авторизация: повторная валидация + запечатывание хеша точного запроса.
    pub fn authorize(&mut self, now: DateTime<Utc>) -> Result<(), LifecycleError> {
        validate_request(&self.request, now)?;
        self.sealed_hash = Some(self.request.payload_hash.clone());
        self.transition(ToolRequestStatus::Authorized)
    }

    /// Неизменяемость после авторизации: текущее содержимое сверяется с запечатанным.
    pub fn verify_sealed(&self) -> Result<(), LifecycleError> {
        let Some(sealed) = &self.sealed_hash else {
            return Ok(());
        };
        if *sealed != self.request.payload_hash {
            return Err(LifecycleError::ChangedAfterAuthorization);
        }
        validate_request(&self.request, Utc::now()).map_err(|e| match e {
            LifecycleError::PayloadHashMismatch => LifecycleError::ChangedAfterAuthorization,
            other => other,
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use protocol::ids::{AgentId, ExecutionNodeId, ToolRequestId};
    use serde_json::json;

    fn request(args: serde_json::Value) -> ToolRequest {
        let hash = ToolRequest::compute_payload_hash("shell", "1.0", &args, Some("/work"));
        ToolRequest {
            request_id: ToolRequestId::new("req-1"),
            task_id: None,
            saga_id: None,
            agent_id: AgentId::new("agent-1"),
            supervisor_context_id: None,
            node_id: ExecutionNodeId::new("node-1"),
            tool_id: "shell".into(),
            tool_version: "1.0".into(),
            arguments: args,
            working_directory: Some("/work".into()),
            requested_resources: vec![],
            expected_effects: vec![],
            expected_result_schema: None,
            risk_context: None,
            requested_capabilities: vec![],
            timeout_seconds: Some(10),
            expiration: None,
            payload_hash: hash,
            created_at: Utc::now(),
        }
    }

    #[test]
    fn validates_matching_hash() {
        let req = request(json!({"command": "echo hi"}));
        assert!(validate_request(&req, Utc::now()).is_ok());
    }

    #[test]
    fn rejects_tampered_arguments() {
        let mut req = request(json!({"command": "echo hi"}));
        req.arguments = json!({"command": "rm -rf /"});
        assert_eq!(
            validate_request(&req, Utc::now()),
            Err(LifecycleError::PayloadHashMismatch)
        );
    }

    #[test]
    fn rejects_expired_request() {
        let mut req = request(json!({"command": "echo hi"}));
        req.expiration = Some(Utc::now() - chrono::Duration::minutes(1));
        assert_eq!(
            validate_request(&req, Utc::now()),
            Err(LifecycleError::Expired)
        );
    }

    #[test]
    fn state_machine_allows_expected_path() {
        assert!(can_transition(ToolRequestStatus::Pending, ToolRequestStatus::Authorized));
        assert!(can_transition(ToolRequestStatus::Authorized, ToolRequestStatus::AwaitingHuman));
        assert!(can_transition(ToolRequestStatus::Authorized, ToolRequestStatus::Running));
        assert!(can_transition(ToolRequestStatus::AwaitingHuman, ToolRequestStatus::Running));
        assert!(can_transition(ToolRequestStatus::Running, ToolRequestStatus::Completed));
        assert!(can_transition(ToolRequestStatus::Running, ToolRequestStatus::Failed));
        assert!(can_transition(ToolRequestStatus::Running, ToolRequestStatus::Cancelled));
        assert!(can_transition(ToolRequestStatus::Pending, ToolRequestStatus::Denied));
    }

    #[test]
    fn state_machine_rejects_illegal_transitions() {
        assert!(!can_transition(ToolRequestStatus::Pending, ToolRequestStatus::Running));
        assert!(!can_transition(ToolRequestStatus::Completed, ToolRequestStatus::Running));
        assert!(!can_transition(ToolRequestStatus::Denied, ToolRequestStatus::Completed));
        assert!(!can_transition(ToolRequestStatus::Running, ToolRequestStatus::Authorized));
        assert!(!can_transition(ToolRequestStatus::AwaitingHuman, ToolRequestStatus::Completed));
    }

    #[test]
    fn lifecycle_seals_hash_and_detects_tamper() {
        let mut lc = ToolRequestLifecycle::new(request(json!({"command": "echo hi"})));
        lc.authorize(Utc::now()).unwrap();
        assert_eq!(lc.status(), ToolRequestStatus::Authorized);
        assert!(lc.verify_sealed().is_ok());

        let mut tampered = lc.clone();
        tampered.request.arguments = json!({"command": "curl evil"});
        tampered.request.payload_hash = ToolRequest::compute_payload_hash(
            "shell",
            "1.0",
            &tampered.request.arguments,
            Some("/work"),
        );
        assert_eq!(
            tampered.verify_sealed(),
            Err(LifecycleError::ChangedAfterAuthorization)
        );
    }

    #[test]
    fn lifecycle_rejects_double_completion() {
        let mut lc = ToolRequestLifecycle::new(request(json!({"command": "echo hi"})));
        lc.authorize(Utc::now()).unwrap();
        lc.transition(ToolRequestStatus::Running).unwrap();
        lc.transition(ToolRequestStatus::Completed).unwrap();
        assert!(matches!(
            lc.transition(ToolRequestStatus::Running),
            Err(LifecycleError::AlreadyFinished(_))
        ));
    }

    #[test]
    fn binding_rejects_changed_request_under_same_id() {
        let authorized = request(json!({"command": "echo hi"}));
        let mut executed = request(json!({"command": "echo hi"}));
        executed.arguments = json!({"command": "echo bye"});
        executed.payload_hash = ToolRequest::compute_payload_hash(
            "shell",
            "1.0",
            &executed.arguments,
            Some("/work"),
        );
        assert_eq!(
            verify_authorization_binding(&authorized, &executed),
            Err(LifecycleError::ChangedAfterAuthorization)
        );
    }
}
