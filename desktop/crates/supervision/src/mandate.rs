//! Проверка мандата автономии (§9 ТЗ): активность, соответствие операции,
//! наследование ограничений (дочерний ≤ родителя), сужение мандата и
//! обязательные для человека операции.

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};

use protocol::mandate::{Mandate, MandateLimits, MandateScope, NetworkPolicy};
use protocol::supervision::DecisionReason;

use crate::policy::matches_pattern;

/// Операция, проверяемая против мандата.
#[derive(Debug, Clone, PartialEq, Eq, Default, Serialize, Deserialize)]
pub struct MandateOperation {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub agent_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub task_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub saga_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub workspace_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub node_id: Option<String>,
    pub tool_id: String,
    /// `read` | `write` | `delete` | `exec` | `network`.
    pub operation: String,
    #[serde(default)]
    pub resources: Vec<String>,
    /// Хосты сетевых операций.
    #[serde(default)]
    pub hosts: Vec<String>,
    /// Период, в котором предполагается операция (для мандатов с ограничением по времени).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub period: Option<(DateTime<Utc>, DateTime<Utc>)>,
}

/// Итог проверки мандата.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct MandateCheck {
    pub mandate_id: String,
    /// Мандат действителен: не отозван и не истёк.
    pub active: bool,
    /// Операция попадает в область действия мандата.
    pub scope_ok: bool,
    /// Операция входит в список `human_required`.
    pub human_required: bool,
    /// Нарушения ограничений мандата.
    pub violations: Vec<String>,
    pub reasons: Vec<DecisionReason>,
}

impl MandateCheck {
    /// Операция полностью в пределах мандата.
    pub fn is_within(&self) -> bool {
        self.active && self.scope_ok && !self.human_required && self.violations.is_empty()
    }
}

fn reason(kind: &str, detail: impl Into<String>) -> DecisionReason {
    DecisionReason {
        kind: kind.to_string(),
        detail: detail.into(),
    }
}

/// Проверка операции против мандата (активность, scope, лимиты, `human_required`).
pub fn check_mandate(mandate: &Mandate, op: &MandateOperation, now: DateTime<Utc>) -> MandateCheck {
    let mut violations = Vec::new();
    let mut reasons = Vec::new();

    let active = mandate.is_active(now);
    if !active {
        violations.push("mandate is revoked or expired".into());
        reasons.push(reason(
            "policy",
            format!("mandate '{}' is not active at {}", mandate.id, now),
        ));
    } else {
        reasons.push(reason(
            "policy",
            format!("mandate '{}' is active", mandate.id),
        ));
    }

    let scope_ok = scope_matches(&mandate.scope, op);
    if !scope_ok {
        violations.push(format!(
            "operation is outside mandate scope {:?}",
            mandate.scope
        ));
        reasons.push(reason(
            "policy",
            "operation does not fall into the mandate scope",
        ));
    }

    if let Some((start, end)) = op.period {
        let expiry_ok = mandate.expires_at.is_none_or(|exp| end <= exp);
        if !expiry_ok {
            violations.push("operation period exceeds mandate expiration".into());
            reasons.push(reason("policy", "mandate expires before the operation period ends"));
        }
        if start < mandate.issued_at {
            violations.push("operation period starts before mandate issuance".into());
            reasons.push(reason("policy", "mandate was issued after the operation period starts"));
        }
    }

    check_limits(&mandate.limits, op, &mut violations, &mut reasons);

    let human_required = mandate
        .limits
        .human_required
        .as_ref()
        .is_some_and(|patterns| {
            patterns
                .iter()
                .any(|p| matches_pattern(p, op.operation.as_str()) || matches_pattern(p, op.tool_id.as_str()))
        });
    if human_required {
        reasons.push(reason(
            "human",
            "operation requires a human decision by mandate",
        ));
    }

    MandateCheck {
        mandate_id: mandate.id.to_string(),
        active,
        scope_ok,
        human_required,
        violations,
        reasons,
    }
}

fn scope_matches(scope: &MandateScope, op: &MandateOperation) -> bool {
    match scope {
        MandateScope::Agent { agent_id } => op.agent_id.as_deref() == Some(agent_id.as_str()),
        MandateScope::Task { task_id } => op.task_id.as_deref() == Some(task_id.as_str()),
        MandateScope::Saga { saga_id } => op.saga_id.as_deref() == Some(saga_id.as_str()),
        MandateScope::Workspace { workspace_id } => {
            op.workspace_id.as_deref() == Some(workspace_id.as_str())
        }
        MandateScope::Node { node_id } => op.node_id.as_deref() == Some(node_id.as_str()),
    }
}

fn check_limits(
    limits: &MandateLimits,
    op: &MandateOperation,
    violations: &mut Vec<String>,
    reasons: &mut Vec<DecisionReason>,
) {
    if let Some(allowed) = &limits.allowed_tools {
        if !allowed.iter().any(|p| matches_pattern(p, op.tool_id.as_str())) {
            violations.push(format!("tool '{}' not permitted by mandate", op.tool_id));
            reasons.push(reason("policy", format!("tool '{}' is outside the mandate", op.tool_id)));
        }
    }
    if let Some(allowed) = &limits.allowed_operations {
        if !allowed.iter().any(|p| matches_pattern(p, op.operation.as_str())) {
            violations.push(format!("operation '{}' not permitted by mandate", op.operation));
            reasons.push(reason(
                "policy",
                format!("operation '{}' is outside the mandate", op.operation),
            ));
        }
    }
    if let Some(allowed) = &limits.allowed_resources {
        for resource in &op.resources {
            if !allowed.iter().any(|p| matches_pattern(p, resource)) {
                violations.push(format!("resource '{resource}' not permitted by mandate"));
                reasons.push(reason(
                    "policy",
                    format!("resource '{resource}' is outside the mandate"),
                ));
            }
        }
    }
    if let Some(network) = &limits.network_policy {
        check_network(network, op, violations, reasons);
    }
}

fn check_network(
    network: &NetworkPolicy,
    op: &MandateOperation,
    violations: &mut Vec<String>,
    reasons: &mut Vec<DecisionReason>,
) {
    if op.operation != "network" && op.hosts.is_empty() {
        return;
    }
    for host in &op.hosts {
        let allowed = network
            .allowed_hosts
            .as_ref()
            .is_some_and(|patterns| patterns.iter().any(|p| matches_pattern(p, host)));
        if !allowed {
            violations.push(format!("host '{host}' not permitted by network policy"));
            reasons.push(reason(
                "policy",
                format!("host '{host}' is outside the mandate network policy"),
            ));
        }
    }
    if network.deny_by_default && network.allowed_hosts.is_none() && !op.hosts.is_empty() {
        violations.push("network access denied by default".into());
        reasons.push(reason("policy", "mandate denies all outbound network access"));
    }
}

/// Проверка наследования: дочерний мандат не расширяет полномочия родителя (§9.3).
/// Возвращает список нарушений; пустой список — допустимое наследование.
pub fn verify_inheritance(child: &Mandate, parent: &Mandate) -> Vec<String> {
    child.inheritance_violations(parent)
}

/// Пересечение ограничений: дочерние лимиты не шире родительских.
pub fn intersect_limits(parent: &MandateLimits, requested: &MandateLimits) -> MandateLimits {
    MandateLimits {
        allowed_tools: intersect_lists(&parent.allowed_tools, &requested.allowed_tools),
        allowed_resources: intersect_lists(&parent.allowed_resources, &requested.allowed_resources),
        allowed_data: intersect_lists(&parent.allowed_data, &requested.allowed_data),
        allowed_operations: intersect_lists(
            &parent.allowed_operations,
            &requested.allowed_operations,
        ),
        max_cost: min_f64(parent.max_cost, requested.max_cost),
        max_tokens: min_u64(parent.max_tokens, requested.max_tokens),
        max_duration_seconds: min_u64(parent.max_duration_seconds, requested.max_duration_seconds),
        max_delegations: min_u32(parent.max_delegations, requested.max_delegations),
        allowed_side_effects: intersect_lists(
            &parent.allowed_side_effects,
            &requested.allowed_side_effects,
        ),
        network_policy: intersect_network(&parent.network_policy, &requested.network_policy),
        required_checks: merge_required(&parent.required_checks, &requested.required_checks),
        human_required: merge_required(&parent.human_required, &requested.human_required),
    }
}

/// Сужение мандата: создание дочернего мандата с ограничениями не шире родительского.
/// Запрос, расширяющий полномочия, отклоняется с перечнем нарушений.
pub fn narrow_mandate(
    parent: &Mandate,
    scope: MandateScope,
    requested: MandateLimits,
    issued_by: &str,
    now: DateTime<Utc>,
) -> Result<Mandate, Vec<String>> {
    if !parent.is_active(now) {
        return Err(vec![format!("parent mandate '{}' is not active", parent.id)]);
    }
    let child = Mandate {
        id: protocol::ids::MandateId::new(format!("{}/narrowed/{}", parent.id, now.timestamp())),
        scope,
        limits: intersect_limits(&parent.limits, &requested),
        issued_at: now,
        expires_at: parent.expires_at,
        issued_by: issued_by.to_string(),
        parent_mandate_id: Some(parent.id.clone()),
        revoked: false,
    };
    let violations = verify_inheritance(&child, parent);
    if violations.is_empty() {
        Ok(child)
    } else {
        Err(violations)
    }
}

fn intersect_lists(parent: &Option<Vec<String>>, requested: &Option<Vec<String>>) -> Option<Vec<String>> {
    match (parent, requested) {
        (None, req) => req.clone(),
        (parent, None) => parent.clone(),
        (Some(parent), Some(req)) => Some(
            req.iter()
                .filter(|item| parent.iter().any(|p| matches_pattern(p, item)))
                .cloned()
                .collect(),
        ),
    }
}

fn min_f64(parent: Option<f64>, requested: Option<f64>) -> Option<f64> {
    match (parent, requested) {
        (Some(p), Some(r)) => Some(p.min(r)),
        (p, r) => p.or(r),
    }
}

fn min_u64(parent: Option<u64>, requested: Option<u64>) -> Option<u64> {
    match (parent, requested) {
        (Some(p), Some(r)) => Some(p.min(r)),
        (p, r) => p.or(r),
    }
}

fn min_u32(parent: Option<u32>, requested: Option<u32>) -> Option<u32> {
    match (parent, requested) {
        (Some(p), Some(r)) => Some(p.min(r)),
        (p, r) => p.or(r),
    }
}

fn intersect_network(
    parent: &Option<NetworkPolicy>,
    requested: &Option<NetworkPolicy>,
) -> Option<NetworkPolicy> {
    match (parent, requested) {
        (None, req) => req.clone(),
        (p, None) => p.clone(),
        (Some(p), Some(r)) => Some(NetworkPolicy {
            allowed_hosts: intersect_lists(&p.allowed_hosts, &r.allowed_hosts),
            allowed_ports: match (&p.allowed_ports, &r.allowed_ports) {
                (Some(pp), Some(rp)) => {
                    Some(rp.iter().copied().filter(|port| pp.contains(port)).collect())
                }
                (pp, rp) => pp.clone().or_else(|| rp.clone()),
            },
            deny_by_default: p.deny_by_default || r.deny_by_default,
        }),
    }
}

/// Обязательные проверки и операции «человека» только расширяются: дочерний мандат
/// не может снять требование родителя.
fn merge_required(parent: &Option<Vec<String>>, requested: &Option<Vec<String>>) -> Option<Vec<String>> {
    match (parent, requested) {
        (None, req) => req.clone(),
        (p, None) => p.clone(),
        (Some(p), Some(r)) => {
            let mut merged = p.clone();
            for item in r {
                if !merged.contains(item) {
                    merged.push(item.clone());
                }
            }
            Some(merged)
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use protocol::ids::{AgentId, MandateId, TaskId, WorkspaceId};

    fn parent_mandate() -> Mandate {
        Mandate {
            id: MandateId::new("mandate-parent"),
            scope: MandateScope::Agent {
                agent_id: AgentId::new("agent-1"),
            },
            limits: MandateLimits {
                allowed_tools: Some(vec!["files".into(), "shell".into()]),
                allowed_resources: Some(vec!["/workspace/*".into()]),
                allowed_data: None,
                allowed_operations: Some(vec!["read".into(), "write".into()]),
                max_cost: Some(10.0),
                max_tokens: Some(100_000),
                max_duration_seconds: Some(3600),
                max_delegations: Some(2),
                allowed_side_effects: None,
                network_policy: Some(NetworkPolicy {
                    allowed_hosts: Some(vec!["*.example.com".into()]),
                    allowed_ports: Some(vec![443]),
                    deny_by_default: true,
                }),
                required_checks: None,
                human_required: Some(vec!["delete".into()]),
            },
            issued_at: Utc::now(),
            expires_at: None,
            issued_by: "human:ruslan".into(),
            parent_mandate_id: None,
            revoked: false,
        }
    }

    fn op() -> MandateOperation {
        MandateOperation {
            agent_id: Some("agent-1".into()),
            tool_id: "files".into(),
            operation: "read".into(),
            resources: vec!["/workspace/notes.txt".into()],
            ..MandateOperation::default()
        }
    }

    #[test]
    fn active_mandate_permits_in_scope_operation() {
        let check = check_mandate(&parent_mandate(), &op(), Utc::now());
        assert!(check.is_within(), "violations: {:?}", check.violations);
    }

    #[test]
    fn expired_or_revoked_mandate_is_inactive() {
        let mut mandate = parent_mandate();
        mandate.expires_at = Some(Utc::now() - chrono::Duration::minutes(5));
        let check = check_mandate(&mandate, &op(), Utc::now());
        assert!(!check.active);
        assert!(!check.is_within());

        mandate.expires_at = None;
        mandate.revoked = true;
        assert!(!check_mandate(&mandate, &op(), Utc::now()).is_within());
    }

    #[test]
    fn operation_outside_scope_is_violation() {
        let mut outside = op();
        outside.agent_id = Some("agent-2".into());
        let check = check_mandate(&parent_mandate(), &outside, Utc::now());
        assert!(!check.scope_ok);
        assert!(!check.violations.is_empty());
    }

    #[test]
    fn human_required_operation_is_flagged() {
        let mut delete_op = op();
        delete_op.operation = "delete".into();
        let check = check_mandate(&parent_mandate(), &delete_op, Utc::now());
        assert!(check.human_required);
    }

    #[test]
    fn child_mandate_cannot_widen_parent() {
        let parent = parent_mandate();
        let mut child = parent.clone();
        child.id = MandateId::new("mandate-child");
        child.parent_mandate_id = Some(parent.id.clone());
        child.limits.allowed_tools = Some(vec!["files".into(), "docker".into()]);
        child.limits.max_cost = Some(50.0);
        let violations = verify_inheritance(&child, &parent);
        assert!(!violations.is_empty());
        assert!(violations.iter().any(|v| v.contains("allowed_tools")));
        assert!(violations.iter().any(|v| v.contains("max_cost")));
    }

    #[test]
    fn child_mandate_narrower_than_parent_is_valid() {
        let parent = parent_mandate();
        let mut child = parent.clone();
        child.id = MandateId::new("mandate-child");
        child.parent_mandate_id = Some(parent.id.clone());
        child.limits.allowed_tools = Some(vec!["files".into()]);
        child.limits.max_cost = Some(5.0);
        child.limits.max_duration_seconds = Some(600);
        assert!(verify_inheritance(&child, &parent).is_empty());
    }

    #[test]
    fn narrow_mandate_intersects_limits_and_rejects_expansion() {
        let parent = parent_mandate();
        let requested = MandateLimits {
            allowed_tools: Some(vec!["files".into(), "docker".into()]),
            allowed_operations: Some(vec!["read".into()]),
            max_cost: Some(100.0),
            ..MandateLimits::default()
        };
        let child = narrow_mandate(
            &parent,
            MandateScope::Task {
                task_id: TaskId::new("task-1"),
            },
            requested,
            "agent-1",
            Utc::now(),
        )
        .expect("narrowing must succeed by intersection");
        assert_eq!(child.limits.allowed_tools, Some(vec!["files".to_string()]));
        assert_eq!(child.limits.max_cost, Some(10.0));
        assert!(child.limits.human_required.is_some());
        assert!(verify_inheritance(&child, &parent).is_empty());

        let mut expanding = parent.clone();
        expanding.limits.max_tokens = Some(1_000_000);
        assert!(!verify_inheritance(&expanding, &parent).is_empty());
    }

    #[test]
    fn scope_covers_all_mandate_kinds() {
        let mut mandate = parent_mandate();
        mandate.scope = MandateScope::Workspace {
            workspace_id: WorkspaceId::new("ws-1"),
        };
        let mut workspace_op = op();
        workspace_op.workspace_id = Some("ws-1".into());
        workspace_op.agent_id = None;
        assert!(check_mandate(&mandate, &workspace_op, Utc::now()).scope_ok);
    }
}
