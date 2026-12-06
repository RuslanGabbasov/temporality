//! Модели Supervision (§7 ТЗ): риск, решения, этапы жизненного цикла, отчёты контролёров.

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};
use serde_json::Value;

use crate::ids::{PolicyDecisionId, SupervisorContextId, ToolRequestId};

/// Уровни риска операции (§7.4). Классификация учитывает контекст, а не только тип инструмента.
#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Serialize, Deserialize)]
pub enum RiskLevel {
    /// Низкий риск, строго ограниченная операция — автоматическое исполнение.
    R0,
    /// Ограниченный риск, операция в мандате — автоматическое исполнение с контролем.
    R1,
    /// Неопределённость или заметные последствия — дополнительная проверка.
    R2,
    /// Высокий риск или выход за мандат — обязательный HITL.
    R3,
    /// Запрещённая операция — блокировка.
    R4,
}

impl RiskLevel {
    pub fn as_str(&self) -> &'static str {
        match self {
            RiskLevel::R0 => "R0",
            RiskLevel::R1 => "R1",
            RiskLevel::R2 => "R2",
            RiskLevel::R3 => "R3",
            RiskLevel::R4 => "R4",
        }
    }

    /// Требуется ли решение человека.
    pub fn requires_human(&self) -> bool {
        matches!(self, RiskLevel::R3)
    }

    /// Операция запрещена.
    pub fn is_forbidden(&self) -> bool {
        matches!(self, RiskLevel::R4)
    }
}

/// Этапы надзора на жизненном цикле операции (§7.6).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum SupervisionStage {
    /// Зачем требуется действие.
    Intent,
    /// Есть ли необходимые полномочия.
    Authorization,
    /// Какие последствия возможны.
    Preflight,
    /// Что фактически происходит.
    Execution,
    /// Что реально произошло.
    Postflight,
    /// Какие данные можно передать дальше.
    Handoff,
}

/// Итоговые решения механизма принятия решения (§7.5).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum SupervisionDecision {
    Allow,
    AllowWithConstraints,
    RequireAdditionalReview,
    RequireHumanApproval,
    Deny,
    Abort,
}

impl SupervisionDecision {
    /// Операция может быть исполнена без участия человека.
    pub fn is_auto_executable(&self) -> bool {
        matches!(self, SupervisionDecision::Allow | SupervisionDecision::AllowWithConstraints)
    }
}

/// Ограничения при `AllowWithConstraints`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize, Default)]
pub struct DecisionConstraints {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_duration_seconds: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_output_bytes: Option<u64>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub allowed_paths: Vec<String>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub allowed_hosts: Vec<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub note: Option<String>,
}

/// Итоговый протокол решения Supervision; сохраняется в аудит (§21.4).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct PolicyDecision {
    pub id: PolicyDecisionId,
    pub tool_request_id: ToolRequestId,
    pub stage: SupervisionStage,
    pub risk: RiskLevel,
    pub decision: SupervisionDecision,
    #[serde(default)]
    pub constraints: DecisionConstraints,
    /// Основания решения (детерминированные правила + отчёты контролёров).
    pub reasons: Vec<DecisionReason>,
    /// Отчёты независимых контролёров.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub reviewer_reports: Vec<ReviewerReport>,
    /// Решение человека, если требовалось.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub human_decision: Option<crate::hitl::HITLDecision>,
    pub decided_at: DateTime<Utc>,
    /// Версии моделей и политик (§7.3).
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub policy_versions: Vec<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct DecisionReason {
    /// `policy` | `risk` | `reviewer` | `evidence` | `human` | `timeout`.
    pub kind: String,
    pub detail: String,
}

/// Вердикт контролёра.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ReviewVerdict {
    Approve,
    ApproveWithConcerns,
    Uncertain,
    Reject,
    /// Контролёр не ответил; отсутствие ответа НЕ считается разрешением (§7.5).
    NoResponse,
}

/// Отчёт контролёра (Supervisor A — Intent Reviewer, Supervisor B — Risk Reviewer).
/// Контролёры независимы: решение одного не влияет на первоначальную оценку другого (§7.3).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct ReviewerReport {
    /// `intent` | `risk` | `evidence` | `runtime`.
    pub reviewer: String,
    /// Идентификатор и версия модели/правил контролёра.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub reviewer_model: Option<String>,
    pub verdict: ReviewVerdict,
    pub summary: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub concerns: Vec<String>,
    /// Замеченные риски (потеря данных, секреты, выход за ресурсы, манипуляция контекстом).
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub risk_flags: Vec<String>,
    #[serde(default)]
    pub context_id: Option<SupervisorContextId>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub produced_at: Option<DateTime<Utc>>,
}

/// Контекст проверки: передаётся контролёрам минимизированно (§7.3).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct SupervisionContext {
    pub id: SupervisorContextId,
    pub task_summary: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub expected_result: Option<String>,
    pub tool_request: Value,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub mandate_id: Option<crate::ids::MandateId>,
}
