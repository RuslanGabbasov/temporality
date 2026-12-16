//! Execution Control Plane (docs/execution-control-plane.md §3, §6–§11):
//! сущности Control Room (§8), Live Execution View (§10), вмешательств (§6.4)
//! и Execution Event Stream (§4.2).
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
}

/// Тело управляющего действия (`{reason?, confirm?}`, §16.3). Для
/// `restrict_mandate` дополнительно передаются сужаемые `limits` (§7.6).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct EcpControlBody {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub reason: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub confirm: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub limits: Option<Value>,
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
}
