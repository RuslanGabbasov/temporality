//! Execution Control Plane (docs/execution-control-plane.md §3, §5–§13):
//! сущности Control Room (§8), Live Execution View (§10), вмешательств (§6.4),
//! Alerts (§12), Watch (§13), аналитики исполнения (§5.2) и Execution Event
//! Stream (§4.2).
//!
//! Контракты зеркалят HTTP-поверхность agent-kernel:
//! `GET /v1/desktop/control-room`, `POST /v1/desktop/runs/{id}/pause|resume|stop`,
//! `POST /v1/desktop/operations/{id}/stop`, `POST /v1/desktop/targets/{id}/emergency-stop`,
//! `POST /v1/desktop/interventions`, `GET /v1/desktop/execution-events`,
//! `GET /v1/desktop/execution/analytics/runs/{id}/operations`,
//! `GET /v1/agent/console/{operationID}` (см. cmd/agent-kernel/execution_control.go,
//! executionevents.go, execution_analytics.go, consoleapi.go).
//!
//! Временные метки передаются строками RFC3339(Nano) без локального парсинга:
//! сервер — источник истины, UI рисует метки как есть (§2.5). Свободные
//! payload'ы событий — `serde_json::Value`: словари расширяемы (§4.4).

use serde::{Deserialize, Serialize};
use serde_json::Value;

// ---------------------------------------------------------------------------
// Control Room (§8)
// ---------------------------------------------------------------------------

/// Текущая операция Run (§8.2 «текущая Operation»).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpCurrentOperation {
    #[serde(default)]
    pub operation_id: String,
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub tool_id: String,
    #[serde(default)]
    pub mandate_id: String,
    #[serde(default)]
    pub target_id: String,
    #[serde(default)]
    pub started_at: String,
}

/// Корреляция Run (§4.3): привязки к среде, области, мандату и сессии.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpCorrelation {
    #[serde(default)]
    pub target_id: String,
    #[serde(default)]
    pub workspace_id: String,
    #[serde(default)]
    pub mandate_id: String,
    #[serde(default)]
    pub session_id: String,
    #[serde(default)]
    pub operation_id: String,
}

/// Последнее событие Run (§8.2 «последняя активность»).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpLastEvent {
    #[serde(rename = "type", default)]
    pub event_type: String,
    #[serde(default)]
    pub at: String,
    #[serde(default)]
    pub summary: String,
}

/// Строка Control Room (§8.2): контракт `GET /v1/desktop/control-room`.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpRunRow {
    pub run_id: String,
    #[serde(default)]
    pub task_id: String,
    #[serde(default)]
    pub title: String,
    #[serde(default)]
    pub project: String,
    #[serde(default)]
    pub agent_id: String,
    /// running | completed | failed | cancelled (§14.1 — производный статус).
    #[serde(default)]
    pub status: String,
    /// running | paused | stopped | "" (пусто — без вмешательств).
    #[serde(default)]
    pub control_state: String,
    #[serde(default)]
    pub started_at: String,
    #[serde(default)]
    pub completed_at: String,
    #[serde(default)]
    pub last_activity_at: String,
    #[serde(default)]
    pub error: String,
    #[serde(default)]
    pub current_operation: Option<EcpCurrentOperation>,
    #[serde(default)]
    pub correlation: Option<EcpCorrelation>,
    #[serde(default)]
    pub last_event: Option<EcpLastEvent>,
    /// normal | attention | critical | unknown (§8.6, §14.4).
    #[serde(default)]
    pub attention: String,
    /// rule_id или observability_lost (§8.6).
    #[serde(default)]
    pub attention_reasons: Vec<String>,
    #[serde(default)]
    pub open_alerts: u32,
    #[serde(default)]
    pub open_interventions: u32,
    #[serde(default)]
    pub needs_human: bool,
}

/// Счётчики уровней внимания (§8.6).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpAttentionCounts {
    #[serde(default)]
    pub normal: u32,
    #[serde(default)]
    pub attention: u32,
    #[serde(default)]
    pub critical: u32,
    #[serde(default)]
    pub unknown: u32,
}

/// `GET /v1/desktop/control-room` (§8).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpControlRoom {
    #[serde(default)]
    pub runs: Vec<EcpRunRow>,
    #[serde(default)]
    pub attention_counts: EcpAttentionCounts,
    #[serde(default)]
    pub generated_at: String,
}

// ---------------------------------------------------------------------------
// Intervention (§6.4)
// ---------------------------------------------------------------------------

/// Уровень адресации вмешательства (§6.2).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpInterventionScope {
    #[serde(rename = "type", default)]
    pub scope_type: String,
    #[serde(default)]
    pub run_id: String,
    #[serde(default)]
    pub operation_id: String,
    #[serde(default)]
    pub session_id: String,
    #[serde(default)]
    pub mandate_id: String,
    #[serde(default)]
    pub target_id: String,
}

/// Intervention в API (`desktopInterventionCard` execution_control.go, §6.4).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpIntervention {
    pub id: String,
    #[serde(rename = "type", default)]
    pub intervention_type: String,
    #[serde(default)]
    pub scope: EcpInterventionScope,
    #[serde(default)]
    pub run_id: String,
    #[serde(default)]
    pub target_id: String,
    #[serde(default)]
    pub operation_id: String,
    #[serde(default)]
    pub session_id: String,
    #[serde(default)]
    pub mandate_id: String,
    #[serde(default)]
    pub created_by: String,
    #[serde(default)]
    pub reason: String,
    #[serde(default)]
    pub content: String,
    #[serde(default)]
    pub constraints: Value,
    #[serde(default)]
    pub client_request_id: String,
    #[serde(default)]
    pub created_at: String,
    /// created | validating | accepted | executing | delivered | acknowledged |
    /// applied | failed | expired | cancelled (§6.5).
    #[serde(default)]
    pub status: String,
    #[serde(default)]
    pub delivered_at: String,
    #[serde(default)]
    pub acknowledged_at: String,
    #[serde(default)]
    pub applied_at: String,
    #[serde(default)]
    pub failed_reason: String,
    /// Обоснование запроса/ответ агента (§7.3, §11.4).
    #[serde(default)]
    pub understanding: String,
    #[serde(default)]
    pub plan_changes: String,
    #[serde(default)]
    pub applied_evidence: String,
    #[serde(default)]
    pub result: Value,
}

/// Статус применения вмешательства (§22.2): отдельный от Intervention.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpApplication {
    /// applied | partial | failed (executionApplication* execution_control.go).
    #[serde(default)]
    pub status: String,
    #[serde(default)]
    pub applied: bool,
    #[serde(default)]
    pub details: Value,
    #[serde(default)]
    pub errors: Vec<String>,
    #[serde(default)]
    pub idempotent: bool,
}

/// Затрагиваемые объекты подтверждения (§9.5, §16.3).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpAffected {
    #[serde(default)]
    pub run_id: String,
    #[serde(default)]
    pub target_id: String,
    #[serde(default)]
    pub mandate_id: String,
    #[serde(default)]
    pub operations: Vec<EcpAffectedOperation>,
    #[serde(default)]
    pub sessions: u32,
}

/// Операция в анонсе подтверждения (§16.5: аргументы и вывод не ретранслируются).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpAffectedOperation {
    #[serde(default)]
    pub request_id: String,
    #[serde(default)]
    pub operation_id: String,
    #[serde(default)]
    pub tool_id: String,
    #[serde(default)]
    pub status: String,
    #[serde(default)]
    pub run_id: String,
}

/// Требование подтверждения (409 `{"code":"confirmation_required"}`, §16.3).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpConfirmation {
    #[serde(default)]
    pub code: String,
    #[serde(default)]
    pub message: String,
    #[serde(default)]
    pub affected: EcpAffected,
}

/// Ответ управляющего действия: вмешательство + статус применения (§22.2).
/// `confirmation` заполняется клиентом из 409 — сервер его не отдаёт.
/// Реакция на Alert (§12.6) приносит `alert` + `result` вместо `intervention`.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpActionResult {
    #[serde(default)]
    pub intervention: Option<EcpIntervention>,
    #[serde(default)]
    pub application: Option<EcpApplication>,
    #[serde(default)]
    pub idempotent: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub confirmation: Option<EcpConfirmation>,
    /// Карточка Alert после реакции (§12.6, `POST /v1/desktop/alerts/{id}/react`).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub alert: Option<EcpAlert>,
    /// Статус применения реакции (§12.6): applied | partial | failed | already_applied.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub result: Option<EcpAlertReactionResult>,
}

/// Тело управляющего действия (`{reason?, confirm?}`, §16.3). Для
/// `restrict_mandate` дополнительно передаются сужаемые `limits` (§7.6);
/// `client_request_id` — идемпотентность команд (§15.5).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpControlBody {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub reason: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub confirm: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub limits: Option<Value>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub client_request_id: Option<String>,
}

// ---------------------------------------------------------------------------
// Составное управление средой (§7.9)
// ---------------------------------------------------------------------------

/// Результат паузы одного Run в составной команде (§7.9 «результаты каждого
/// действия», §22.5 «по каждому Run»).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpTargetPauseRun {
    #[serde(default)]
    pub run_id: String,
    #[serde(default)]
    pub intervention_id: String,
    /// applied | already_applied | failed | skipped (§22.2).
    #[serde(default)]
    pub status: String,
    #[serde(default)]
    pub applied: bool,
    #[serde(default)]
    pub detail: String,
    #[serde(default)]
    pub errors: Vec<String>,
}

/// Ответ `POST /v1/desktop/targets/{id}/pause` (§7.9): общий статус применения
/// и per-run результаты.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpTargetPauseResult {
    #[serde(default)]
    pub target_id: String,
    #[serde(default)]
    pub application: Option<EcpApplication>,
    #[serde(default)]
    pub results: Vec<EcpTargetPauseRun>,
}

// ---------------------------------------------------------------------------
// Сессии адаптеров (§3.5, §14.3, §15.3)
// ---------------------------------------------------------------------------

/// Сессия адаптера (`GET /v1/desktop/sessions`, §3.5): связь со средой,
/// мандатом и Run, состояние §14.3 и причина закрытия.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpSession {
    #[serde(default)]
    pub id: String,
    #[serde(default)]
    pub target_id: String,
    #[serde(default)]
    pub workspace_id: String,
    #[serde(default)]
    pub mandate_id: String,
    #[serde(default)]
    pub run_id: String,
    #[serde(default)]
    pub adapter: String,
    /// created | connecting | connected | degraded | disconnecting |
    /// disconnected | failed | revoked (§14.3 — производное состояние).
    #[serde(default)]
    pub state: String,
    #[serde(default)]
    pub opened_at: String,
    #[serde(default)]
    pub last_active: String,
    #[serde(default)]
    pub closed: bool,
    #[serde(default)]
    pub close_reason: String,
    #[serde(default)]
    pub closed_at: Option<String>,
}

/// Черновик вмешательства (§6.4/§11.2): инструкции и смешанные.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpInterventionDraft {
    #[serde(rename = "type")]
    pub intervention_type: String,
    #[serde(default)]
    pub scope: EcpInterventionScope,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub run_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub target_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub operation_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub session_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub mandate_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub content: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub reason: Option<String>,
    /// Структурированные ограничения (§6.8/§11.3: operation/scope/effect).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub constraints: Option<Value>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub client_request_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub confirm: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub limits: Option<Value>,
}

/// Тело подтверждения агентом (§6.7).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpAcknowledgeBody {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub understanding: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub plan_changes: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub applied: Option<bool>,
}

// ---------------------------------------------------------------------------
// Alerts (§12)
// ---------------------------------------------------------------------------

/// Карточка Alert (§12.2–§12.5): уровень важности, достоверность (`basis`,
/// §12.4), корреляция (Run/Target/Mandate/Operation) и дедупликация
/// (`occurrences` — повторы того же `dedup_key`).
///
/// §12.4: `model_assessment`/`analyzer_finding`/`unknown` НЕ показываются как
/// подтверждённое нарушение — только `confirmed` и `policy_violation` дают
/// `confirmed: true`.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpAlert {
    pub id: String,
    #[serde(default)]
    pub rule_id: String,
    #[serde(default)]
    pub source: String,
    /// critical | attention | informational (§12.2).
    #[serde(default)]
    pub severity: String,
    #[serde(default)]
    pub title: String,
    #[serde(default)]
    pub detail: String,
    #[serde(default)]
    pub run_id: String,
    #[serde(default)]
    pub target_id: String,
    #[serde(default)]
    pub workspace_id: String,
    #[serde(default)]
    pub mandate_id: String,
    #[serde(default)]
    pub operation_id: String,
    #[serde(default)]
    pub session_id: String,
    /// Подтверждающие события (event_id, §12.4).
    #[serde(default)]
    pub evidence_refs: Vec<String>,
    /// confirmed | policy_violation | analyzer_finding | model_assessment | unknown (§12.4).
    #[serde(default)]
    pub basis: String,
    #[serde(default)]
    pub confirmed: bool,
    #[serde(default)]
    pub confidence: f64,
    #[serde(default)]
    pub assessment: String,
    #[serde(default)]
    pub impact: String,
    #[serde(default)]
    pub recommended_action: String,
    /// open | acknowledged | resolved | expired.
    #[serde(default)]
    pub status: String,
    #[serde(default)]
    pub dedup_key: String,
    /// Повторы события-триггера (дедупликация §12.5).
    #[serde(default)]
    pub occurrences: u32,
    #[serde(default)]
    pub first_seen_at: String,
    #[serde(default)]
    pub last_seen_at: String,
    #[serde(default)]
    pub created_at: String,
    #[serde(default)]
    pub updated_at: String,
    /// Пусто — алерт не разрешён (resolved_at omitempty).
    #[serde(default)]
    pub resolved_at: String,
}

/// Тело реакции на Alert (`POST /v1/desktop/alerts/{id}/react`, §12.6).
/// Деструктивные реакции (`block_operation`, `suspend_mandate`,
/// `require_confirmation`) без `confirm` отвечают 409 (§16.3).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpAlertReactBody {
    /// notify | request_explanation | pause_run | block_operation |
    /// require_confirmation | suspend_mandate (§12.6).
    pub action: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub reason: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub confirm: Option<bool>,
}

/// Результат реакции на Alert (§12.6): статус применения отдельно от факта
/// запроса (§22.2).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpAlertReactionResult {
    #[serde(default)]
    pub action: String,
    /// applied | partial | failed | already_applied.
    #[serde(default)]
    pub status: String,
    #[serde(default)]
    pub applied: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub details: Option<Value>,
    #[serde(default)]
    pub errors: Vec<String>,
}

// ---------------------------------------------------------------------------
// Watch и уведомления (§13)
// ---------------------------------------------------------------------------

/// Подписка Watch (§13.1–§13.2): область действия, типы событий (пусто —
/// все), минимальная важность, каналы доставки (§13.4) и режим агрегации.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpWatch {
    pub id: String,
    #[serde(default)]
    pub owner_id: String,
    #[serde(default)]
    pub name: String,
    /// run | target | workspace | mandate | event_type | risk (§13.1).
    #[serde(default)]
    pub scope_type: String,
    /// Идентификатор объекта или паттерн (суффиксный `*`).
    #[serde(default)]
    pub scope_ref: String,
    #[serde(default)]
    pub event_types: Vec<String>,
    /// informational | attention | critical (§12.2).
    #[serde(default)]
    pub min_severity: String,
    /// in_app | matrix | desktop (§13.4).
    #[serde(default)]
    pub channels: Vec<String>,
    /// RFC3339; пусто — бессрочная подписка.
    #[serde(default)]
    pub expires_at: String,
    /// immediate | digest (§13.2 «режим агрегации»).
    #[serde(default)]
    pub aggregation: String,
    #[serde(default)]
    pub enabled: bool,
    #[serde(default)]
    pub created_at: String,
    #[serde(default)]
    pub updated_at: String,
}

/// Тело создания/обновления подписки (§13.2). `None` — поле не меняется
/// (PATCH); `clear_expires_at` снимает срок действия.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpWatchDraft {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub name: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub scope_type: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub scope_ref: Option<String>,
    /// Заменяются целиком; пустой список — без сужения (все типы событий).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub event_types: Option<Vec<String>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub min_severity: Option<String>,
    /// Заменяются целиком; пустой список сервер отвергает (§13.4).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub channels: Option<Vec<String>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub expires_at: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub clear_expires_at: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub aggregation: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub enabled: Option<bool>,
}

/// `DELETE /v1/desktop/watches/{id}` (§13.2).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpWatchDeletion {
    #[serde(default)]
    pub deleted: bool,
    #[serde(default)]
    pub id: String,
}

// ---------------------------------------------------------------------------
// Аналитика исполнения: Intent Map (§5.2)
// ---------------------------------------------------------------------------

/// Находка план-факт или риск (§5.2, §12.4): основание, достоверность,
/// подтверждающие события, описание и рекомендуемое действие.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpFinding {
    /// plan_not_recorded | declared_not_started | declared_not_done |
    /// unexpected_action | denied_operation | mandate_restriction |
    /// network_operation | tunnel_operation | sensitive_path | behavior_flag |
    /// unconfirmed_effect.
    #[serde(default)]
    pub kind: String,
    /// analyzer_finding | model_assessment | unknown (§12.4).
    #[serde(default)]
    pub basis: String,
    /// confirmed | reported | inferred.
    #[serde(default)]
    pub confidence: String,
    #[serde(default)]
    pub evidence_refs: Vec<String>,
    #[serde(default)]
    pub description: String,
    #[serde(default)]
    pub suggested_action: String,
}

/// Цель Run (§5.2): только зафиксированные данные (known=false — неизвестна).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpRunGoal {
    #[serde(default)]
    pub text: String,
    /// run.started.request | run.started.title | plan.started.goal | unknown.
    #[serde(default)]
    pub source: String,
    #[serde(default)]
    pub event_id: String,
    #[serde(default)]
    pub title: String,
    #[serde(default)]
    pub known: bool,
}

/// Последняя зафиксированная активность рана (§5.1).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpLastActivity {
    #[serde(default)]
    pub at: String,
    #[serde(default)]
    pub event_type: String,
    #[serde(default)]
    pub event_id: String,
    #[serde(default)]
    pub detail: String,
}

/// Текущий этап Run (§5.2): выводится по последней активности.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpCurrentStage {
    /// executing_operation | awaiting_approval | plan_execution | model_turn |
    /// idle | completed | failed | cancelled | unknown.
    #[serde(default)]
    pub kind: String,
    #[serde(default)]
    pub label: String,
    #[serde(default)]
    pub since: String,
    #[serde(default)]
    pub event_id: String,
    #[serde(default)]
    pub event_type: String,
    /// running | completed | failed | cancelled | unknown (§14.1).
    #[serde(default)]
    pub run_status: String,
    #[serde(default)]
    pub open_operations: Vec<String>,
    #[serde(default)]
    pub active_tasks: Vec<String>,
    #[serde(default)]
    pub last_activity: EcpLastActivity,
}

/// Зафиксирован ли структурированный план в событиях (§5.2/§2.5).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpPlanInfo {
    /// false — план не зафиксирован: declared_actions пуст честно (§2.5).
    #[serde(default)]
    pub recorded: bool,
    #[serde(default)]
    pub event_id: String,
    #[serde(default)]
    pub goal: String,
    #[serde(default)]
    pub mode: String,
    #[serde(default)]
    pub max_rework: i64,
    #[serde(default)]
    pub on_failure: String,
    /// running | completed | aborted | stopped | unknown.
    #[serde(default)]
    pub status: String,
    #[serde(default)]
    pub calls: i64,
}

/// Заявленное действие плана (§5.2) со связями и статусом.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpDeclaredAction {
    #[serde(default)]
    pub plan_operation_id: String,
    #[serde(default)]
    pub task_id: String,
    #[serde(default)]
    pub agent_id: String,
    #[serde(default)]
    pub depends_on: Vec<String>,
    #[serde(default)]
    pub review_of: Vec<String>,
    /// declared | running | completed | failed | skipped | rework | incomplete |
    /// unknown.
    #[serde(default)]
    pub status: String,
    #[serde(default)]
    pub child_run_id: String,
    #[serde(default)]
    pub detail: String,
    #[serde(default)]
    pub last_event_type: String,
    #[serde(default)]
    pub event_ids: Vec<String>,
}

/// Честные ограничения наблюдаемости дериватива (§2.5).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpObservability {
    #[serde(default)]
    pub events_total: i64,
    #[serde(default)]
    pub truncated: bool,
    #[serde(default)]
    pub notes: Vec<String>,
}

/// `GET /v1/desktop/execution/analytics/runs/{id}/intent-map` (§5.2).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpIntentMap {
    pub run_id: String,
    #[serde(default)]
    pub generated_at: String,
    #[serde(default)]
    pub events_truncated: bool,
    #[serde(default)]
    pub goal: EcpRunGoal,
    #[serde(default)]
    pub current_stage: EcpCurrentStage,
    #[serde(default)]
    pub plan: EcpPlanInfo,
    #[serde(default)]
    pub declared_actions: Vec<EcpDeclaredAction>,
    #[serde(default)]
    pub actual_actions: Vec<EcpOperationSummary>,
    #[serde(default)]
    pub deviations: Vec<EcpFinding>,
    #[serde(default)]
    pub unfinished_operations: Vec<EcpOperationSummary>,
    #[serde(default)]
    pub risks: Vec<EcpFinding>,
    #[serde(default)]
    pub observability: EcpObservability,
}

/// `GET /v1/desktop/execution/analytics/runs/{id}/deviations` (§5.2/§12.4).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpDeviationReport {
    pub run_id: String,
    #[serde(default)]
    pub generated_at: String,
    #[serde(default)]
    pub events_truncated: bool,
    #[serde(default)]
    pub plan_recorded: bool,
    #[serde(default)]
    pub findings: Vec<EcpFinding>,
}

// ---------------------------------------------------------------------------
// Execution Event Stream (§4.2)
// ---------------------------------------------------------------------------

/// Источник события (§4.2).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpEventSource {
    #[serde(default)]
    pub component: String,
    #[serde(default)]
    pub adapter: String,
}

/// Инициатор события (§4.2): agent | user | system.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpActor {
    #[serde(rename = "type", default)]
    pub actor_type: String,
    #[serde(default)]
    pub id: String,
}

/// Слой наблюдения события (§2.5): как узнали и насколько верить.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpObservation {
    #[serde(default)]
    pub method: String,
    #[serde(default)]
    pub confidence: String,
}

/// Ссылка на Evidence (§4.3).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpEvidenceRef {
    #[serde(rename = "ref", default)]
    pub evidence_ref: String,
    #[serde(rename = "type", default)]
    pub ref_type: String,
}

/// Событие потока (§4.2). `payload` — расширяемый словарь (§4.4).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpExecutionEvent {
    pub event_id: String,
    #[serde(default)]
    pub event_type: String,
    #[serde(default)]
    pub timestamp: String,
    #[serde(default)]
    pub received_at: String,
    #[serde(default)]
    pub source: EcpEventSource,
    #[serde(default)]
    pub correlation: EcpCorrelation,
    #[serde(default)]
    pub actor: EcpActor,
    #[serde(default)]
    pub payload: Value,
    #[serde(default)]
    pub severity: String,
    #[serde(default)]
    pub evidence_refs: Vec<EcpEvidenceRef>,
    #[serde(default)]
    pub observation: EcpObservation,
}

/// Страница `GET /v1/desktop/execution-events` (§15.3).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpEventsPage {
    #[serde(default)]
    pub events: Vec<EcpExecutionEvent>,
    #[serde(default)]
    pub next_cursor: String,
}

// ---------------------------------------------------------------------------
// Operation Details (§5.3, execution_analytics.go)
// ---------------------------------------------------------------------------

/// Запись временной шкалы операции (§5.3).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpTimelineEntry {
    #[serde(default)]
    pub at: String,
    #[serde(default)]
    pub event_id: String,
    #[serde(default)]
    pub event_type: String,
    /// request | decision | execution | result | consequence (§4.5).
    #[serde(default)]
    pub stage: String,
    #[serde(default)]
    pub detail: String,
}

/// Операция рана (§5.3: только данные, без домысливания).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpOperationSummary {
    /// operation | tool | mixed.
    #[serde(default)]
    pub kind: String,
    #[serde(default)]
    pub operation_id: String,
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub title: String,
    #[serde(default)]
    pub command: String,
    /// requested | running | completed | failed | cancelled | timed_out | unknown.
    #[serde(default)]
    pub status: String,
    /// Решение Policy Engine (§4.5): authorized | denied.
    #[serde(default)]
    pub decision: String,
    /// none | occurred | uncertain (docs/failure-reconciliation.md).
    #[serde(default)]
    pub effect: String,
    #[serde(default)]
    pub actor: EcpActor,
    #[serde(default)]
    pub target_id: String,
    #[serde(default)]
    pub workspace_id: String,
    #[serde(default)]
    pub mandate_id: String,
    #[serde(default)]
    pub session_id: String,
    #[serde(default)]
    pub requested_at: String,
    #[serde(default)]
    pub started_at: String,
    #[serde(default)]
    pub finished_at: String,
    #[serde(default)]
    pub duration_ms: i64,
    #[serde(default)]
    pub output: String,
    #[serde(default)]
    pub error: String,
    #[serde(default)]
    pub reason: String,
    #[serde(default)]
    pub exit_code: Option<i64>,
    /// Старт зафиксирован, терминального события нет (§5.2).
    #[serde(default)]
    pub unfinished: bool,
    /// Терминальное событие отсутствует — состояние подтвердить нельзя (§14.2).
    #[serde(default)]
    pub unconfirmed: bool,
    #[serde(default)]
    pub timeline: Vec<EcpTimelineEntry>,
    #[serde(default)]
    pub event_ids: Vec<String>,
}

/// Сводка операций рана (§14.2).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpOperationStats {
    #[serde(default)]
    pub total: u32,
    #[serde(default)]
    pub by_status: Value,
    #[serde(default)]
    pub unfinished: u32,
    #[serde(default)]
    pub denied: u32,
}

/// `GET /v1/desktop/execution/analytics/runs/{id}/operations` (§5.3).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpOperationReport {
    #[serde(default)]
    pub run_id: String,
    #[serde(default)]
    pub generated_at: String,
    #[serde(default)]
    pub events_truncated: bool,
    #[serde(default)]
    pub summary: EcpOperationStats,
    #[serde(default)]
    pub operations: Vec<EcpOperationSummary>,
}

// ---------------------------------------------------------------------------
// Консоль операции (§5.5, consoleapi.go)
// ---------------------------------------------------------------------------

/// Снапшот `GET /v1/agent/console/{operationID}` (tail stdout/stderr).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpConsoleTail {
    #[serde(default)]
    pub operation_id: String,
    #[serde(default)]
    pub console_uri: String,
    #[serde(default)]
    pub stdout_tail: String,
    #[serde(default)]
    pub stderr_tail: String,
    #[serde(default)]
    pub bytes: u64,
    #[serde(default)]
    pub lines: u64,
    #[serde(default)]
    pub truncated: bool,
    #[serde(default)]
    pub done: bool,
    #[serde(default)]
    pub exit_code: Option<i64>,
    /// Cursor потока (§9.1): последний sequence — подписка продолжается с него.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub last_seq: Option<u64>,
    /// Первый sequence в replay-буфере (нет — replay пуст).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub oldest_seq: Option<u64>,
    /// Чанки, вытесненные из replay (маркер потери для поздних подписчиков).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub dropped_chunks: Option<u64>,
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn control_room_row_parses_tolerant() {
        let value = json!({
            "run_id": "run-1",
            "task_id": "task-7",
            "title": "Выкатить релиз",
            "status": "running",
            "control_state": "",
            "current_operation": {"operation_id": "op-9", "name": "shell.exec"},
            "correlation": {"target_id": "ws-n1", "workspace_id": "exws-1"},
            "last_event": {"type": "operation.started", "at": "2026-12-16T10:00:00Z", "summary": "shell.exec"},
            "attention": "unknown",
            "attention_reasons": ["observability_lost"],
            "needs_human": true
        });
        let row: EcpRunRow = serde_json::from_value(value).unwrap();
        assert_eq!(row.run_id, "run-1");
        assert_eq!(row.control_state, "");
        assert_eq!(row.current_operation.unwrap().name, "shell.exec");
        assert_eq!(row.correlation.unwrap().target_id, "ws-n1");
        assert_eq!(row.last_event.unwrap().event_type, "operation.started");
        assert_eq!(row.attention, "unknown");
        assert!(row.needs_human);
        assert_eq!(row.open_alerts, 0);
    }

    #[test]
    fn intervention_card_parses_lifecycle_fields() {
        let value = json!({
            "id": "iv-1",
            "type": "instruction",
            "scope": {"type": "run", "run_id": "run-1"},
            "run_id": "run-1",
            "created_by": "u1",
            "content": "Не запускай миграции",
            "constraints": {"operation": "shell.exec", "effect": "deny"},
            "created_at": "2026-12-16T10:00:00Z",
            "status": "applied",
            "understanding": "понял",
            "plan_changes": "план изменён",
            "applied_evidence": "inferred"
        });
        let card: EcpIntervention = serde_json::from_value(value).unwrap();
        assert_eq!(card.intervention_type, "instruction");
        assert_eq!(card.scope.scope_type, "run");
        assert_eq!(card.status, "applied");
        assert_eq!(card.applied_evidence, "inferred");
    }

    #[test]
    fn execution_event_roundtrips_payload() {
        let event = EcpExecutionEvent {
            event_id: "ev-1".into(),
            event_type: "file.modified".into(),
            timestamp: "2026-12-16T10:00:00Z".into(),
            payload: json!({"path": "/deployment/app.yaml"}),
            severity: "info".into(),
            observation: EcpObservation {
                method: "adapter".into(),
                confidence: "confirmed".into(),
            },
            ..Default::default()
        };
        let value = serde_json::to_value(&event).unwrap();
        let back: EcpExecutionEvent = serde_json::from_value(value).unwrap();
        assert_eq!(back, event);
        assert_eq!(back.payload["path"], "/deployment/app.yaml");
    }

    #[test]
    fn action_result_carries_confirmation() {
        let result = EcpActionResult {
            confirmation: Some(EcpConfirmation {
                code: "confirmation_required".into(),
                message: "confirmation required".into(),
                affected: EcpAffected {
                    sessions: 2,
                    ..Default::default()
                },
            }),
            ..Default::default()
        };
        let value = serde_json::to_value(&result).unwrap();
        assert_eq!(value["confirmation"]["affected"]["sessions"], 2);
    }

    #[test]
    fn alert_card_parses_basis_and_dedup() {
        let value = json!({
            "id": "alert-1",
            "rule_id": "rule-net-1",
            "source": "analyzer",
            "severity": "attention",
            "title": "Новое сетевое направление",
            "run_id": "run-1",
            "target_id": "ws-n1",
            "evidence_refs": ["ev-1", "ev-2"],
            "basis": "model_assessment",
            "confirmed": false,
            "confidence": 0.6,
            "status": "open",
            "dedup_key": "run-1:net",
            "occurrences": 3,
            "first_seen_at": "2026-12-16T10:00:00Z",
            "last_seen_at": "2026-12-16T10:05:00Z",
            "created_at": "2026-12-16T10:00:00Z",
            "updated_at": "2026-12-16T10:05:00Z"
        });
        let card: EcpAlert = serde_json::from_value(value).unwrap();
        assert_eq!(card.basis, "model_assessment");
        // §12.4: model_assessment не подтверждённое нарушение.
        assert!(!card.confirmed);
        assert_eq!(card.occurrences, 3);
        assert_eq!(card.evidence_refs.len(), 2);
        assert_eq!(card.resolved_at, "");
    }

    #[test]
    fn intent_map_parses_plan_and_deviations() {
        let value = json!({
            "run_id": "run-1",
            "generated_at": "2026-12-16T10:10:00Z",
            "goal": {"text": "Выкатить релиз", "source": "run.started.request", "known": true},
            "current_stage": {
                "kind": "executing_operation",
                "label": "Выполняется операция",
                "run_status": "running",
                "open_operations": ["op-9"],
                "last_activity": {"at": "2026-12-16T10:09:00Z", "event_type": "operation.started"}
            },
            "plan": {"recorded": false},
            "declared_actions": [],
            "actual_actions": [{"kind": "operation", "operation_id": "op-9", "status": "running", "timeline": [], "event_ids": ["ev-3"]}],
            "deviations": [{"kind": "plan_not_recorded", "basis": "unknown", "confidence": "inferred", "evidence_refs": [], "description": "план не зафиксирован"}],
            "unfinished_operations": [],
            "risks": [],
            "observability": {"events_total": 4}
        });
        let map: EcpIntentMap = serde_json::from_value(value).unwrap();
        assert!(map.goal.known);
        assert!(!map.plan.recorded);
        assert_eq!(map.current_stage.open_operations, ["op-9"]);
        assert_eq!(map.deviations[0].kind, "plan_not_recorded");
        assert_eq!(map.actual_actions[0].operation_id, "op-9");
        assert_eq!(map.observability.events_total, 4);
    }

    #[test]
    fn watch_draft_skips_unset_fields() {
        let draft = EcpWatchDraft {
            name: Some("Staging".into()),
            clear_expires_at: Some(true),
            ..Default::default()
        };
        let value = serde_json::to_value(&draft).unwrap();
        assert_eq!(value["name"], "Staging");
        assert_eq!(value["clear_expires_at"], true);
        // nil — поле не меняется (PATCH §13.2): отсутствует вовсе.
        assert!(value.get("event_types").is_none());
        assert!(value.get("enabled").is_none());
    }
}
