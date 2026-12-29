//! Семантика HITL (§8.4–§8.5 ТЗ): принятие решений, привязка разрешения к
//! действию или ограниченному мандату, отложенные решения.
//!
//! ИНВАРИАНТ: истечение срока ожидания НЕ разрешает операцию автоматически.

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};

use protocol::hitl::{HITLDecision, HITLDecisionKind, HITLRequest, HITLRequestState};

/// Контекст отложенного решения (§8.5).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize, Default)]
pub struct DeferContext {
    /// Срок ожидания решения.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub deadline: Option<DateTime<Utc>>,
    /// Критичность: просрочка эскалируется, но не разрешается автоматически.
    #[serde(default)]
    pub critical: bool,
    /// Можно ли продолжать работу без этого решения.
    #[serde(default)]
    pub can_continue_without_decision: bool,
    /// Безопасный альтернативный путь на время ожидания.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub safe_alternative: Option<String>,
}

/// Действие системы при истечении срока ожидания. Автоматического разрешения
/// нет ни в одном из вариантов.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub enum ExpiryAction {
    /// Критичный запрос: эскалация человеку.
    Escalate,
    /// Продолжение по безопасному альтернативному пути.
    UseSafeAlternative(String),
    /// Продолжение остальной работы без этого решения.
    ContinueWithoutDecision,
    /// Продолжение ожидания решения человека.
    AwaitHuman,
}

/// Ошибки применения решения.
#[derive(Debug, Clone, PartialEq, Eq, thiserror::Error)]
pub enum HitlError {
    #[error("decision request_id does not match the request")]
    RequestMismatch,
    #[error("decision maker is not specified")]
    MissingDecider,
    #[error("request_changes decision must include requested changes")]
    MissingRequestedChanges,
    #[error("grant of permission must be bound to an action or a limited mandate")]
    UnboundPermission,
    #[error("request '{0}' is already decided")]
    AlreadyDecided(String),
}

/// Текущее состояние запроса. Просроченный без решения запрос — `Expired`,
/// никогда не `Decided` (инвариант §8.5).
pub fn request_state(
    request: &HITLRequest,
    decision: Option<&HITLDecision>,
    now: DateTime<Utc>,
) -> HITLRequestState {
    if let Some(decision) = decision {
        if decision.decision == HITLDecisionKind::Defer {
            return HITLRequestState::Deferred;
        }
        return HITLRequestState::Decided;
    }
    if request.deadline.is_some_and(|deadline| now >= deadline) {
        return HITLRequestState::Expired;
    }
    HITLRequestState::Pending
}

/// Истёк ли срок ожидания без решения.
pub fn is_expired(request: &HITLRequest, now: DateTime<Utc>) -> bool {
    request.deadline.is_some_and(|deadline| now >= deadline)
}

/// Решение разрешает операцию. `Expired` и `Deferred` никогда не разрешают.
pub fn is_approved(request: &HITLRequest, decision: Option<&HITLDecision>, now: DateTime<Utc>) -> bool {
    let Some(decision) = decision else {
        return false;
    };
    if is_expired_with_decision(request, decision, now) {
        return false;
    }
    matches!(
        decision.decision,
        HITLDecisionKind::Approve | HITLDecisionKind::GrantScopedPermission
    ) && request_state(request, Some(decision), now) == HITLRequestState::Decided
}

/// Решение принято после истечения срока и потому не действует автоматически;
/// требуется явное повторное подтверждение.
fn is_expired_with_decision(request: &HITLRequest, decision: &HITLDecision, now: DateTime<Utc>) -> bool {
    request
        .deadline
        .is_some_and(|deadline| decision.decided_at >= deadline && now >= deadline)
}

/// Реакция системы на истечение срока ожидания.
pub fn on_expiry(request: &HITLRequest, ctx: &DeferContext) -> ExpiryAction {
    if request.critical || ctx.critical {
        return ExpiryAction::Escalate;
    }
    if let Some(alternative) = &ctx.safe_alternative {
        return ExpiryAction::UseSafeAlternative(alternative.clone());
    }
    if ctx.can_continue_without_decision {
        return ExpiryAction::ContinueWithoutDecision;
    }
    ExpiryAction::AwaitHuman
}

/// Отложение решения. Состояние — `Deferred`; истечение срока не разрешает
/// запрос, а переводит его в `Expired` с эскалацией по критичности.
pub fn defer(request: &HITLRequest, ctx: &DeferContext, decided_by: &str) -> HITLDecision {
    let _ = request;
    HITLDecision {
        request_id: request.id.clone(),
        decision: HITLDecisionKind::Defer,
        decided_by: decided_by.to_string(),
        decided_at: Utc::now(),
        comment: ctx
            .safe_alternative
            .as_ref()
            .map(|alt| format!("safe alternative while waiting: {alt}")),
        granted_mandate_id: None,
        requested_changes: None,
        response: None,
    }
}

/// Применение решения пользователя к запросу с проверкой привязки разрешения.
pub fn apply_decision(
    request: &HITLRequest,
    decision: HITLDecision,
    previous: Option<&HITLDecision>,
    now: DateTime<Utc>,
) -> Result<HITLRequestState, HitlError> {
    if decision.request_id != request.id {
        return Err(HitlError::RequestMismatch);
    }
    if decision.decided_by.trim().is_empty() {
        return Err(HitlError::MissingDecider);
    }
    if let Some(previous) = previous {
        if request_state(request, Some(previous), now) == HITLRequestState::Decided {
            return Err(HitlError::AlreadyDecided(request.id.to_string()));
        }
    }
    match decision.decision {
        HITLDecisionKind::RequestChanges if decision.requested_changes.is_none() => {
            Err(HitlError::MissingRequestedChanges)
        }
        // Разрешение привязано к конкретному действию (tool_request_id) или к
        // явно ограниченному мандату (granted_mandate_id + grants_permission).
        HITLDecisionKind::GrantScopedPermission => {
            let bound_to_action = request.tool_request_id.is_some();
            let bound_to_mandate = decision.granted_mandate_id.is_some()
                && request.grants_permission.is_some();
            if bound_to_action || bound_to_mandate {
                Ok(HITLRequestState::Decided)
            } else {
                Err(HitlError::UnboundPermission)
            }
        }
        _ => Ok(request_state(request, Some(&decision), now)),
    }
}

/// Итог отложенного запроса по истечении срока: состояние и действие системы.
/// Ни одно сочетание не даёт автоматического разрешения.
pub fn resolve_deferred(
    request: &HITLRequest,
    ctx: &DeferContext,
    now: DateTime<Utc>,
) -> (HITLRequestState, ExpiryAction) {
    let state = request_state(request, None, now);
    let action = if state == HITLRequestState::Expired {
        on_expiry(request, ctx)
    } else {
        ExpiryAction::AwaitHuman
    };
    (state, action)
}

#[cfg(test)]
mod tests {
    use super::*;
    use protocol::hitl::{HITLRequest, HITLRequestState};
    use protocol::ids::{ApprovalId, MandateId, ToolRequestId};
    use protocol::supervision::RiskLevel;

    fn request(deadline: Option<DateTime<Utc>>, critical: bool) -> HITLRequest {
        HITLRequest {
            id: ApprovalId::new("approval-1"),
            requester: "agent:agent-1".into(),
            reason: "need access to production logs".into(),
            effect_summary: "read /var/log/prod-api.log".into(),
            affected_resources: vec!["/var/log/prod-api.log".into()],
            risks: vec!["production data".into()],
            reviewer_summaries: vec![],
            on_reject: Some("task waits for manual logs".into()),
            grants_permission: None,
            risk: RiskLevel::R3,
            tool_request_id: Some(ToolRequestId::new("req-1")),
            policy_decision_id: None,
            created_at: Utc::now(),
            deadline,
            critical,
        }
    }

    fn decision(kind: HITLDecisionKind) -> HITLDecision {
        HITLDecision {
            request_id: ApprovalId::new("approval-1"),
            decision: kind,
            decided_by: "human:ruslan".into(),
            decided_at: Utc::now(),
            comment: None,
            granted_mandate_id: None,
            requested_changes: None,
            response: None,
        }
    }

    #[test]
    fn expired_request_is_not_approved() {
        let past = Utc::now() - chrono::Duration::minutes(10);
        let req = request(Some(past), false);
        assert_eq!(request_state(&req, None, Utc::now()), HITLRequestState::Expired);
        assert!(!is_approved(&req, None, Utc::now()));

        // Даже запоздалое «Approve» после срока не действует автоматически.
        let mut late = decision(HITLDecisionKind::Approve);
        late.decided_at = Utc::now();
        assert!(!is_approved(&req, Some(&late), Utc::now()));
    }

    #[test]
    fn pending_request_requires_decision() {
        let future = Utc::now() + chrono::Duration::minutes(10);
        let req = request(Some(future), true);
        assert_eq!(request_state(&req, None, Utc::now()), HITLRequestState::Pending);
        assert!(!is_approved(&req, None, Utc::now()));

        let approve = decision(HITLDecisionKind::Approve);
        assert_eq!(
            request_state(&req, Some(&approve), Utc::now()),
            HITLRequestState::Decided
        );
        assert!(is_approved(&req, Some(&approve), Utc::now()));
    }

    #[test]
    fn defer_never_approves() {
        let future = Utc::now() + chrono::Duration::minutes(10);
        let req = request(Some(future), false);
        let ctx = DeferContext {
            deadline: Some(future),
            critical: false,
            can_continue_without_decision: false,
            safe_alternative: Some("read cached test logs".into()),
        };
        let deferred = defer(&req, &ctx, "human:ruslan");
        assert_eq!(
            request_state(&req, Some(&deferred), Utc::now()),
            HITLRequestState::Deferred
        );
        assert!(!is_approved(&req, Some(&deferred), Utc::now()));

        // Истечение срока отложенного запроса не разрешает его.
        let (state, action) = resolve_deferred(&req, &ctx, future + chrono::Duration::minutes(1));
        assert_eq!(state, HITLRequestState::Expired);
        assert_eq!(
            action,
            ExpiryAction::UseSafeAlternative("read cached test logs".into())
        );
    }

    #[test]
    fn expiry_actions_follow_criticality_and_alternatives() {
        let past = Utc::now() - chrono::Duration::minutes(1);
        let critical = request(Some(past), true);
        assert_eq!(
            on_expiry(&critical, &DeferContext::default()),
            ExpiryAction::Escalate
        );

        let normal = request(Some(past), false);
        assert_eq!(
            on_expiry(&normal, &DeferContext::default()),
            ExpiryAction::AwaitHuman
        );

        let continuing = DeferContext {
            can_continue_without_decision: true,
            ..DeferContext::default()
        };
        assert_eq!(
            on_expiry(&normal, &continuing),
            ExpiryAction::ContinueWithoutDecision
        );
    }

    #[test]
    fn grant_permission_must_be_bound() {
        let future = Utc::now() + chrono::Duration::minutes(10);
        let mut req = request(Some(future), false);
        req.grants_permission = Some("read production logs for task-1".into());

        let mut grant = decision(HITLDecisionKind::GrantScopedPermission);
        grant.granted_mandate_id = Some(MandateId::new("mandate-limited"));
        assert_eq!(
            apply_decision(&req, grant.clone(), None, Utc::now()).unwrap(),
            HITLRequestState::Decided
        );

        // Без привязки к действию и без ограниченного мандата — отказ.
        let mut unbound_req = req.clone();
        unbound_req.tool_request_id = None;
        unbound_req.grants_permission = None;
        let mut unbound = grant;
        unbound.granted_mandate_id = None;
        assert_eq!(
            apply_decision(&unbound_req, unbound, None, Utc::now()),
            Err(HitlError::UnboundPermission)
        );
    }

    #[test]
    fn decision_validation_and_double_decide() {
        let future = Utc::now() + chrono::Duration::minutes(10);
        let req = request(Some(future), false);

        let mut wrong_id = decision(HITLDecisionKind::Approve);
        wrong_id.request_id = ApprovalId::new("other");
        assert_eq!(
            apply_decision(&req, wrong_id, None, Utc::now()),
            Err(HitlError::RequestMismatch)
        );

        let mut missing_changes = decision(HITLDecisionKind::RequestChanges);
        missing_changes.requested_changes = None;
        assert_eq!(
            apply_decision(&req, missing_changes, None, Utc::now()),
            Err(HitlError::MissingRequestedChanges)
        );

        let approve = decision(HITLDecisionKind::Approve);
        assert_eq!(
            apply_decision(&req, approve.clone(), None, Utc::now()).unwrap(),
            HITLRequestState::Decided
        );
        assert_eq!(
            apply_decision(&req, decision(HITLDecisionKind::Reject), Some(&approve), Utc::now()),
            Err(HitlError::AlreadyDecided("approval-1".into()))
        );
    }

    #[test]
    fn revoke_permission_denies() {
        let future = Utc::now() + chrono::Duration::minutes(10);
        let req = request(Some(future), false);
        let revoked = decision(HITLDecisionKind::RevokePermission);
        assert_eq!(
            request_state(&req, Some(&revoked), Utc::now()),
            HITLRequestState::Decided
        );
        assert!(!is_approved(&req, Some(&revoked), Utc::now()));
    }
}
