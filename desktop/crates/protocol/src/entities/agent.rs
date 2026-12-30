//! Agent Workspace: агенты, задачи агентов, диалоги, активность (§6 ТЗ).

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};
use serde_json::Value;

use crate::ids::{
    AgentId, AgentTaskId, ArtifactId, CorrelationId, MessageId, SagaId, TaskId, WorkspaceId,
};

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Agent {
    pub id: AgentId,
    pub name: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub description: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub model: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub status: Option<AgentStatus>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum AgentStatus {
    Idle,
    Running,
    Waiting,
    Blocked,
    Failed,
    Completed,
}

/// Задача агента. Диалог не является хранилищем состояния долгосрочной работы (§6.2):
/// состояние живёт в задаче/саге, диалог — представление.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AgentTask {
    pub id: AgentTaskId,
    pub agent_id: AgentId,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub saga_id: Option<SagaId>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub source_task_id: Option<TaskId>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub workspace_id: Option<WorkspaceId>,
    pub title: String,
    pub status: AgentStatus,
    /// Текущий этап исполнения (человекочитаемый).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub stage: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub expected_result: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub blocked_reason: Option<String>,
    /// Прогресс 0.0..=1.0.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub progress: Option<f32>,
    /// Использование бюджета мандата.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub budget_used: Option<Value>,
    #[serde(default)]
    pub artifact_ids: Vec<ArtifactId>,
    pub created_at: DateTime<Utc>,
    pub updated_at: DateTime<Utc>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub completed_at: Option<DateTime<Utc>>,
}

/// Сообщение диалога с агентом.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct DialogMessage {
    pub id: MessageId,
    /// `user` | `agent` | `system` | `supervisor`.
    pub role: String,
    pub content: String,
    pub created_at: DateTime<Utc>,
    /// Потоковая генерация завершена.
    #[serde(default)]
    pub done: bool,
    #[serde(default)]
    pub attachment_ids: Vec<ArtifactId>,
    #[serde(default)]
    pub linked_task_ids: Vec<TaskId>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub correlation_id: Option<CorrelationId>,
    /// Служебные сообщения: `turn` — прогресс хода (лента активности в UI),
    /// `turn_failed` — сбой хода (видимое сообщение в таймлайне).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub kind: Option<String>,
    /// Тип события журнала (`tool.started`, `human.requested`, …) — приходит
    /// из desktop_agents.go без потерь.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub event: Option<String>,
    /// Сырые данные события (tool/arguments/output/exit_code/question/…).
    /// Обязательный passthrough: без него serde молча терял контент блоков на
    /// хопе Rust → фронт (тулы без имени, вопросы без текста).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub data: Option<Value>,
}

#[cfg(test)]
mod tests {
    use super::*;

    // Сквозная проверка самой дорогой ошибки этого слоя: типизированная
    // сущность не должна обрезать события журнала при десериализации.
    #[test]
    fn dialog_message_keeps_event_and_data_across_serde() {
        let raw = r#"{"id":"m1","role":"system","content":"","created_at":"2026-12-09T10:00:00Z","done":true,"attachment_ids":[],"linked_task_ids":[],"kind":"tool","event":"tool.started","data":{"tool":"run_command","arguments":"{\"command\":[\"ls\"]}"}}"#;
        let msg: DialogMessage = serde_json::from_str(raw).expect("deserialize");
        assert_eq!(msg.event.as_deref(), Some("tool.started"));
        let data = msg.data.as_ref().expect("data must survive deserialization");
        assert_eq!(data["tool"], "run_command");

        // …и обратно: фронт получает те же поля.
        let out = serde_json::to_value(&msg).expect("serialize");
        assert_eq!(out["event"], "tool.started");
        assert_eq!(out["data"]["tool"], "run_command");
    }

    // Вопрос HITL обязан донести текст вопроса (data.question) — без него
    // карточка в UI показывала только заголовок без содержимого.
    #[test]
    fn dialog_message_keeps_hitl_question_payload() {
        let raw = r#"{"id":"m2","role":"system","content":"","created_at":"2026-12-09T10:01:00Z","done":true,"attachment_ids":[],"linked_task_ids":[],"kind":"hitl","event":"human.requested","data":{"question":"Слить ветку?","context":"PR #2173"}}"#;
        let msg: DialogMessage = serde_json::from_str(raw).expect("deserialize");
        let data = msg.data.as_ref().expect("data must survive");
        assert_eq!(data["question"], "Слить ветку?");
        assert_eq!(data["context"], "PR #2173");
    }
}

/// Сводка активности агента для Agent Activity (§6.3): только значимые события.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AgentActivity {
    pub agent_id: AgentId,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub agent_task_id: Option<AgentTaskId>,
    pub occurred_at: DateTime<Utc>,
    /// `started` | `stage` | `blocked` | `help_requested` | `artifact` | `completed` | `failed`.
    pub kind: String,
    pub summary: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub detail: Option<String>,
}

/// Фоновый ран пользователя (GET /v1/desktop/agent-runs): строка списка из
/// журнала наблюдений — в том числе conversation-запуски, которых не видно в
/// workspace_run, когда токен десктопа — статический.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AgentRun {
    pub run_id: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub task_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub project: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub agent_id: Option<String>,
    pub title: String,
    /// `running` | `completed` | `failed` | `cancelled`.
    pub status: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub actor: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub started_at: Option<DateTime<Utc>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub completed_at: Option<DateTime<Utc>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub error: Option<String>,
}

/// Событие трейса в карточке фонового рана: заголовок строки (text) и
/// разворачиваемое тело (detail — output тулза или markdown текст модели).
/// Tool-операции слиты ядром в одну запись по operation_id с длительностью.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AgentRunTraceEntry {
    pub occurred_at: DateTime<Utc>,
    /// Тип события (`run.started`, `tool.completed`, `model.completed`, …).
    pub event: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub text: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub detail: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub duration_ms: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub turn: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub tokens: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub exit_code: Option<i64>,
    /// Тело (detail) — markdown, рендерить рендерером ответов, а не pre.
    #[serde(default)]
    pub markdown: bool,
    /// Операция ещё выполняется (tool.started без терминального события).
    #[serde(default)]
    pub running: bool,
    /// Идентификатор операции консоли run_command: по нему клиент запрашивает
    /// живой вывод (`GET /v1/agent/console/{operationID}`).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub operation_id: Option<String>,
    /// Источник превью строки: картинки и аргументы вызова, чтобы клиент
    /// показал «что агент увидел» (общий tracePreviewOf в ui-core).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub preview: Option<AgentRunTracePreview>,
}

/// Источник превью в строке трейса — поля события tool.* как есть: что
/// показать картинкой, а что фрагментом файла, решает общий маппинг
/// (packages/ui-core/src/trace/preview.ts), здесь только пересылка.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AgentRunTracePreview {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub run: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub tool: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub arguments: Option<String>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub images: Vec<AgentRunTraceImageRef>,
}

/// Сохранённая картинка трассы (trace-images/<project>/<run>/<name>).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AgentRunTraceImageRef {
    pub name: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub mime_type: Option<String>,
}

/// Карточка фонового рана: статус, итог (agent.summary) и компактный трейс.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AgentRunDetail {
    pub run_id: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub task_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub project: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub agent_id: Option<String>,
    pub title: String,
    /// `running` | `completed` | `failed` | `cancelled`.
    pub status: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub started_at: Option<DateTime<Utc>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub completed_at: Option<DateTime<Utc>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub answer: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub error: Option<String>,
    #[serde(default)]
    pub trace: Vec<AgentRunTraceEntry>,
}

// ── Unified Activity Event Protocol (docs/agent-observability.md §3–§4) ──
// Зеркало observation/activity: контракт Activity UI — тот же JSON у
// /v1/desktop/agent-runs/{id}/activity и /v1/observations/runs/activity.

/// Семантическое описание деятельности (§3.3).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AgentActivityInfo {
    pub id: String,
    pub category: String,
    pub label: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub description: Option<String>,
    pub status: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub confidence: Option<f64>,
}

/// Целевой объект события (§3.4): типы и операции расширяемы.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AgentActivityTarget {
    #[serde(rename = "type")]
    pub target_type: String,
    pub id: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub operation: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub status: Option<String>,
}

/// Событие Unified Activity Protocol (§3.1). Словарь типов открытый:
/// неизвестные типы проходят как есть (data — passthrough сырого события).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AgentActivityEvent {
    pub event_id: String,
    pub run_id: String,
    pub sequence: i64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub parent_event_id: Option<String>,
    pub timestamp: DateTime<Utc>,
    #[serde(rename = "type")]
    pub event_type: String,
    pub source: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub agent_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub task_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub data: Option<Value>,
    /// `user` | `internal` | `debug` (§3.1).
    pub visibility: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub metadata: Option<Value>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub activity: Option<AgentActivityInfo>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub targets: Option<Vec<AgentActivityTarget>>,
}

/// Выполнение плана (§4.3): процент существует только при известных этапах.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AgentActivityProgress {
    pub completed_steps: i64,
    pub total_steps: i64,
    pub percentage: Option<f64>,
}

/// Здоровье исполнения (§4.3, §8).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AgentActivityHealth {
    pub status: String,
    pub issues: i64,
    pub warnings: i64,
}

/// Activity Snapshot (§4.3): агрегат журнала, состояние вне журнала не
/// хранится — восстанавливается свёрткой событий запуска.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AgentActivitySnapshot {
    pub run_id: String,
    pub version: i64,
    pub status: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub started_at: Option<DateTime<Utc>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub updated_at: Option<DateTime<Utc>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub current_activity: Option<AgentActivityInfo>,
    pub progress: AgentActivityProgress,
    pub health: AgentActivityHealth,
    pub active_agents: Vec<String>,
    pub active_targets: Vec<AgentActivityTarget>,
    pub artifacts: Vec<String>,
    pub pending_human_actions: Vec<String>,
}

/// Activity UI карточки рана (GET /v1/desktop/agent-runs/{id}/activity):
/// снапшот §4.3, события протокола и агрегаты Focus Map (§7) /
/// Execution Health (§8) в порядке журнала.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AgentRunActivity {
    pub snapshot: AgentActivitySnapshot,
    pub events: Vec<AgentActivityEvent>,
    pub focus: AgentFocusMap,
    pub health: AgentExecutionHealth,
    pub graph: AgentExecutionGraph,
    pub supervisor: AgentSupervisorReport,
}

/// Узел графа исполнения (§6.1): этап, подзадача, агент, артефакт, проверка.
/// Статусы — §6.2, типы расширяемы.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AgentGraphNode {
    pub id: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub parent_id: Option<String>,
    #[serde(rename = "type")]
    pub node_type: String,
    pub title: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub description: Option<String>,
    pub status: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub started_at: Option<DateTime<Utc>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub finished_at: Option<DateTime<Utc>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub executor: Option<String>,
    #[serde(default)]
    pub edges: Vec<String>,
    #[serde(default)]
    pub artifacts: Vec<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub result: Option<String>,
    /// Последнее событие узла — переход к Activity Feed (§6.3).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub event_id: Option<String>,
}

/// Зависимость между узлами (§6.1 «Edge»).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AgentGraphEdge {
    pub id: String,
    pub from: String,
    pub to: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub kind: Option<String>,
}

/// Execution Graph запуска (§6): дерево этапов и зависимости.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AgentExecutionGraph {
    pub run_id: String,
    pub nodes: Vec<AgentGraphNode>,
    pub edges: Vec<AgentGraphEdge>,
}

/// Наблюдение Supervisor с доказательствами (§8.4) и рекомендацией
/// по вмешательству (§13.1); действия исполняет Execution Control Plane.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AgentSupervisorFinding {
    pub kind: String,
    pub severity: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub label: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub detail: Option<String>,
    pub evidence: Vec<String>,
    pub at: DateTime<Utc>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub recommendation: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub reason: Option<String>,
}

/// Разбор поведения запуска (§17 «Анализ поведения»).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AgentSupervisorReport {
    pub run_id: String,
    pub findings: Vec<AgentSupervisorFinding>,
}

/// Обращение к ресурсу (§7.2): переход к событию — по event_id.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AgentFocusOperation {
    pub event_id: String,
    #[serde(rename = "type")]
    pub event_type: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub operation: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub status: Option<String>,
    pub at: DateTime<Utc>,
}

/// Ресурс фокуса (§7): объект внимания с историей последних обращений.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AgentFocusTarget {
    pub target: AgentActivityTarget,
    pub first_at: DateTime<Utc>,
    pub last_at: DateTime<Utc>,
    /// Изменённый объект выделяется (§7.2).
    pub modified: bool,
    pub operations: Vec<AgentFocusOperation>,
}

/// Focus Map запуска (§7): MVP — список активных ресурсов.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AgentFocusMap {
    pub run_id: String,
    pub targets: Vec<AgentFocusTarget>,
}

/// Проблема исполнения с доказательством (§8.4).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AgentHealthIssue {
    pub event_id: String,
    #[serde(rename = "type")]
    pub event_type: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub detail: Option<String>,
    pub resolved: bool,
}

/// Аномалия исполнения (§8.3): повторы вызовов, отсутствие прогресса.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AgentHealthAnomaly {
    pub kind: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub label: Option<String>,
    pub evidence: Vec<String>,
    pub at: DateTime<Utc>,
}

/// Минимальный набор метрик (§8.2).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AgentHealthMetrics {
    pub elapsed_ms: i64,
    pub since_progress_ms: i64,
    pub errors: i64,
    pub retries: i64,
    pub validations_passed: i64,
    pub unresolved_issues: i64,
    pub active_agents: i64,
    pub pending_subtasks: i64,
    pub tokens: i64,
    pub cost_usd: f64,
    pub budget_used_pct: f64,
    pub human_requests: i64,
}

/// Execution Health запуска (§8): статусы §8.1, метрики, аномалии.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AgentExecutionHealth {
    pub run_id: String,
    pub status: String,
    pub metrics: AgentHealthMetrics,
    pub issues: Vec<AgentHealthIssue>,
    pub anomalies: Vec<AgentHealthAnomaly>,
}
