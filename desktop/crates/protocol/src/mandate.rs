//! Budget of Autonomy — мандат автономии агента (§9 ТЗ).

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};

use crate::ids::{AgentId, MandateId, SagaId, TaskId, WorkspaceId, ExecutionNodeId};

/// Область действия мандата (§9.3).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(tag = "kind", rename_all = "snake_case")]
pub enum MandateScope {
    Agent { agent_id: AgentId },
    Task { task_id: TaskId },
    Saga { saga_id: SagaId },
    Workspace { workspace_id: WorkspaceId },
    Node { node_id: ExecutionNodeId },
}

/// Ограничения мандата. Мандат описывает не только денежный бюджет (§9.2).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize, Default)]
pub struct MandateLimits {
    /// Доступные инструменты: идентификаторы (`shell`, `docker`, `http`, ...).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub allowed_tools: Option<Vec<String>>,
    /// Разрешённые ресурсы (хосты, каталоги, контейнеры) — конкретные паттерны.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub allowed_resources: Option<Vec<String>>,
    /// Доступные данные / области видимости.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub allowed_data: Option<Vec<String>>,
    /// Допустимые операции (read, write, exec, network, ...).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub allowed_operations: Option<Vec<String>>,
    /// Финансовый бюджет (в валюте мандата).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_cost: Option<f64>,
    /// Лимит токенов.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_tokens: Option<u64>,
    /// Лимит времени, секунды.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_duration_seconds: Option<u64>,
    /// Количество разрешённых делегирований.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_delegations: Option<u32>,
    /// Допустимые побочные эффекты.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub allowed_side_effects: Option<Vec<String>>,
    /// Ограничения сетевого доступа.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub network_policy: Option<NetworkPolicy>,
    /// Обязательные этапы проверки (supervision stages).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub required_checks: Option<Vec<String>>,
    /// Операции, требующие обязательного решения человека.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub human_required: Option<Vec<String>>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize, Default)]
pub struct NetworkPolicy {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub allowed_hosts: Option<Vec<String>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub allowed_ports: Option<Vec<u16>>,
    /// Запрет исходящих соединений кроме разрешённых.
    #[serde(default)]
    pub deny_by_default: bool,
}

/// Мандат автономии. Автономия ограничивается конкретным мандатом, а не общим доверием
/// к агенту (§23).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Mandate {
    pub id: MandateId,
    pub scope: MandateScope,
    pub limits: MandateLimits,
    pub issued_at: DateTime<Utc>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub expires_at: Option<DateTime<Utc>>,
    /// Кто выдал мандат (человек или вышестоящий мандат).
    pub issued_by: String,
    /// Родительский мандат: дочерний агент не может получить больше полномочий (§9.3).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub parent_mandate_id: Option<MandateId>,
    #[serde(default)]
    pub revoked: bool,
}

impl Mandate {
    /// Проверка наследования: дочерний мандат не может расширять полномочия родителя.
    /// Возвращает список нарушений; пустой список — допустимое наследование.
    pub fn inheritance_violations(&self, parent: &Mandate) -> Vec<String> {
        let mut violations = Vec::new();
        check_subset("allowed_tools", &self.limits.allowed_tools, &parent.limits.allowed_tools, &mut violations);
        check_subset("allowed_resources", &self.limits.allowed_resources, &parent.limits.allowed_resources, &mut violations);
        check_subset("allowed_data", &self.limits.allowed_data, &parent.limits.allowed_data, &mut violations);
        check_subset("allowed_operations", &self.limits.allowed_operations, &parent.limits.allowed_operations, &mut violations);
        check_subset("allowed_side_effects", &self.limits.allowed_side_effects, &parent.limits.allowed_side_effects, &mut violations);
        if let (Some(child), Some(parent)) = (self.limits.max_cost, parent.limits.max_cost) {
            if child > parent {
                violations.push(format!("max_cost {child} exceeds parent {parent}"));
            }
        }
        if let (Some(child), Some(parent)) = (self.limits.max_tokens, parent.limits.max_tokens) {
            if child > parent {
                violations.push(format!("max_tokens {child} exceeds parent {parent}"));
            }
        }
        if let (Some(child), Some(parent)) =
            (self.limits.max_duration_seconds, parent.limits.max_duration_seconds)
        {
            if child > parent {
                violations.push(format!("max_duration_seconds {child} exceeds parent {parent}"));
            }
        }
        if let (Some(child), Some(parent)) = (self.limits.max_delegations, parent.limits.max_delegations) {
            if child > parent {
                violations.push(format!("max_delegations {child} exceeds parent {parent}"));
            }
        }
        if parent.limits.network_policy.is_some() {
            if let Some(child_net) = &self.limits.network_policy {
                if let Some(parent_net) = &parent.limits.network_policy {
                    check_subset("network.allowed_hosts", &child_net.allowed_hosts, &parent_net.allowed_hosts, &mut violations);
                }
            }
        }
        violations
    }

    /// Мандат действителен: не отозван и не истёк.
    pub fn is_active(&self, now: DateTime<Utc>) -> bool {
        !self.revoked && self.expires_at.is_none_or(|exp| exp > now)
    }
}

fn check_subset(field: &str, child: &Option<Vec<String>>, parent: &Option<Vec<String>>, out: &mut Vec<String>) {
    if let (Some(child), Some(parent)) = (child, parent) {
        for item in child {
            if !parent.iter().any(|p| p == item || matches_pattern(p, item)) {
                out.push(format!("{field}: '{item}' not permitted by parent mandate"));
            }
        }
    }
}

/// Паттерн родителя (`*` — любые) разрешает дочерние элементы; простой суффикс `*` — префикс.
fn matches_pattern(pattern: &str, value: &str) -> bool {
    if pattern == "*" {
        return true;
    }
    if let Some(prefix) = pattern.strip_suffix('*') {
        return value.starts_with(prefix);
    }
    false
}
