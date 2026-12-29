//! Human-in-the-Loop (§8 ТЗ): запросы и решения пользователя.

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};

use crate::ids::{ApprovalId, MandateId, PolicyDecisionId, ToolRequestId};
use crate::supervision::{PolicyDecision, RiskLevel};

/// Решения пользователя (§8.4).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum HITLDecisionKind {
    Approve,
    Reject,
    RequestChanges,
    AskAgent,
    /// Разрешение привязано к конкретному действию или ограниченному мандату.
    GrantScopedPermission,
    RevokePermission,
    /// Отложить решение; истечение срока не означает автоматического разрешения (§8.5).
    Defer,
}

/// Запрос к человеку. Встроен в диалоги и рабочие пространства, а не в отдельное
/// приложение для согласований (§8.3).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct HITLRequest {
    pub id: ApprovalId,
    /// Кто запрашивает действие: агент, Supervisor, инструмент.
    pub requester: String,
    /// Зачем требуется действие.
    pub reason: String,
    /// Что именно произойдёт.
    pub effect_summary: String,
    /// Затрагиваемые ресурсы.
    #[serde(default)]
    pub affected_resources: Vec<String>,
    /// Обнаруженные риски.
    #[serde(default)]
    pub risks: Vec<String>,
    /// Что проверили контролёры (сводка).
    #[serde(default)]
    pub reviewer_summaries: Vec<String>,
    /// Что произойдёт при отказе.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub on_reject: Option<String>,
    /// Какие полномочия предоставляются при согласовании.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub grants_permission: Option<String>,
    pub risk: RiskLevel,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub tool_request_id: Option<ToolRequestId>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub policy_decision_id: Option<PolicyDecisionId>,
    pub created_at: DateTime<Utc>,
    /// Рабочая сессия, в контексте которой возник запрос
    /// (docs/worksession-improvments.md §5.2): человеку важно, к КАКОЙ работе
    /// относится вопрос, и откуда его открывать в полном контексте (§5.4).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub session_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub session_title: Option<String>,
    /// Срок ожидания решения (§8.5).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub deadline: Option<DateTime<Utc>>,
    /// Критичность: просрочка критичного запроса эскалируется, но не разрешается автоматически.
    #[serde(default)]
    pub critical: bool,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct HITLDecision {
    pub request_id: ApprovalId,
    pub decision: HITLDecisionKind,
    pub decided_by: String,
    pub decided_at: DateTime<Utc>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub comment: Option<String>,
    /// Ответ на вопрос агента: выбранный вариант или свободный текст (H-05).
    /// Сервер кладёт его в Response workflow и считает основным смыслом
    /// решения («ответ на вопрос — основной смысл решения»). Без этого поля
    /// выбор варианта в карточке запроса терялся по дороге в ядро.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub response: Option<String>,
    /// Мандат, выданный при GrantScopedPermission.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub granted_mandate_id: Option<MandateId>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub requested_changes: Option<String>,
}

/// Состояние запроса в списке Waiting for Me (§6.5).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Default, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum HITLRequestState {
    #[default]
    Pending,
    /// Отложено пользователем.
    Deferred,
    Decided,
    /// Срок ожидания истёк; автоматического разрешения НЕ произошло.
    Expired,
    /// Запрос отменён инициатором.
    Cancelled,
}

/// Связка запроса с решением Policy Engine (для карточки запроса).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct HITLRequestWithContext {
    pub request: HITLRequest,
    pub state: HITLRequestState,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub policy_decision: Option<PolicyDecision>,
}
