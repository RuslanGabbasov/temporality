//! Операции протокола Desktop ↔ Server (§16.2 ТЗ): HTTP для команд и запросов,
//! WS для событий. Здесь — типы запросов/ответов и снимок состояния для синхронизации.

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};

use crate::entities::*;
use crate::execution::{ExecutionNode, ExecutionSession, ToolResult};
use crate::hitl::{HITLDecision, HITLRequestWithContext};
use crate::ids::*;
use crate::mandate::Mandate;

/// Снимок состояния пользователя (начальная загрузка / восстановление после gap).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct UserStateSnapshot {
    pub taken_at: DateTime<Utc>,
    pub person: Option<Person>,
    #[serde(default)]
    pub tasks: Vec<Task>,
    #[serde(default)]
    pub projects: Vec<Project>,
    #[serde(default)]
    pub workspaces: Vec<Workspace>,
    #[serde(default)]
    pub goals: Vec<Goal>,
    #[serde(default)]
    pub calendar_events: Vec<CalendarEvent>,
    #[serde(default)]
    pub time_blocks: Vec<TimeBlock>,
    #[serde(default)]
    pub inbox: Vec<InboxItem>,
    #[serde(default)]
    pub agent_tasks: Vec<AgentTask>,
    #[serde(default)]
    pub agents: Vec<Agent>,
    #[serde(default)]
    pub artifacts: Vec<Artifact>,
    #[serde(default)]
    pub hitl_requests: Vec<HITLRequestWithContext>,
    #[serde(default)]
    pub mandates: Vec<Mandate>,
    #[serde(default)]
    pub execution_nodes: Vec<ExecutionNode>,
    #[serde(default)]
    pub execution_sessions: Vec<ExecutionSession>,
    #[serde(default)]
    pub notifications: Vec<Notification>,
    /// Курсор событий, соответствующий снимку.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub event_cursor: Option<String>,
}

// ---------------------------------------------------------------------------
// Операции (команды)
// ---------------------------------------------------------------------------

/// Создание задачи / обязательства быстрым вводом (§3.2).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct CreateTaskCommand {
    /// Обычный текст: сроки, исполнители и связи распознаются системой.
    pub text: String,
    /// Уже разобранный заголовок (если текст распознан на клиенте).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub title: Option<String>,
    /// Полный текст (например, ответ агента, из которого создана задача).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub description: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub project_id: Option<ProjectId>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub due_at: Option<DateTime<Utc>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub scheduled_at: Option<DateTime<Utc>>,
    /// Приоритет, распознанный из текста (`low` | `normal` | `high` | `critical`).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub priority: Option<String>,
    /// Ожидаемая продолжительность, минуты (для time blocking).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub estimate_minutes: Option<u32>,
    /// Задача создана из элемента Inbox — связь для последующего triage.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub source_inbox_item_id: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct UpdateTaskCommand {
    pub task_id: TaskId,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub title: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub description: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub status: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub priority: Option<String>,
    /// Передача задачи человеку (делегирование, §3.2): владелец меняется.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub assignee: Option<PersonId>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub due_at: Option<DateTime<Utc>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub scheduled_at: Option<DateTime<Utc>>,
    /// Оценка времени в минутах.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub estimate_minutes: Option<u32>,
    /// Явная очистка дат: команда без флагов поля не трогает.
    #[serde(default)]
    pub clear_due_at: bool,
    #[serde(default)]
    pub clear_scheduled_at: bool,
    /// Версия для оптимистической блокировки при offline-очереди (§16.3).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub expected_version: Option<u64>,
}

/// Делегирование задачи агенту (§3.2).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct DelegateTaskCommand {
    pub task_id: TaskId,
    pub agent_id: AgentId,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub instructions: Option<String>,
}

/// Планирование временного блока (§4.4).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct CreateTimeBlockCommand {
    pub title: String,
    pub start: DateTime<Utc>,
    pub end: DateTime<Utc>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub task_id: Option<TaskId>,
    /// Фокус-сессия (глубокая работа без переключений).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub focus: Option<bool>,
    /// Повторяющийся блок (§3.5).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub recurrence: Option<RecurrenceRule>,
}

/// Сообщение агенту в диалоге (§6.2).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct SendMessageCommand {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub agent_id: Option<AgentId>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub agent_task_id: Option<AgentTaskId>,
    pub text: String,
    #[serde(default)]
    pub attachment_ids: Vec<ArtifactId>,
    /// Текущий проект пользователя: привязывается к разговору как контекст
    /// для запуска фоновых работ агентом (§5.5).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub project_id: Option<String>,
}

/// Правка отправленного сообщения человеком.
///
/// «Я не могу исправить сообщение в чате, чтобы перезапустить цикл разговора
/// с этого шага, как это сделано сейчас во всех харнесах.»
///
/// `restart` по умолчанию true: человек правит сообщение затем, чтобы получить
/// другой ответ на него, а не просто поменять букву в истории.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct EditMessageCommand {
    /// Поток диалога, в котором правится сообщение (как при отправке).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub agent_task_id: Option<AgentTaskId>,
    /// Исправляемое сообщение.
    pub message_id: String,
    /// Новый текст сообщения.
    pub text: String,
    /// Перезапустить разговор с этого шага.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub restart: Option<bool>,
}

/// Решение по артефакту (§6.4).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ArtifactReviewCommand {
    pub artifact_id: ArtifactId,
    pub version_id: ArtifactVersionId,
    /// `approve` | `reject` | `request_changes`.
    pub action: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub comment: Option<String>,
}

/// Правка артефакта (§6.4): черновик правится на месте, approved открывает
/// новую редакцию (draft v+1); мета-правка без content редакцию не открывает.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct UpdateArtifactCommand {
    pub artifact_id: ArtifactId,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub title: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub description: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub content: Option<String>,
}

/// Критерий цели в команде создания (§5.2): сервер считает по нему прогресс.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct CreateGoalCriterion {
    pub title: String,
    /// checkbox | count | percent.
    pub kind: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub target: Option<f64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub current: Option<f64>,
    #[serde(default)]
    pub done: bool,
}

/// Создание цели (§15.1: Goal ↔ Saga) — сага проекта, как в веб-версии.
/// Team OS-поля (§5.2) необязательны: критерии/владелец/срок у рабочей модели.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct CreateGoalCommand {
    pub title: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub description: Option<String>,
    pub workspace_id: WorkspaceId,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub task_id: Option<TaskId>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub owner_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub priority: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub due_at: Option<DateTime<Utc>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub parent_goal_id: Option<String>,
    /// criteria | tasks | manual (§5.2); по умолчанию сервер выбирает сам.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub progress_kind: Option<String>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub criteria: Vec<CreateGoalCriterion>,
}

/// Установка правила повторяющейся задачи (§3.5): тело запроса — правило.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct SetRecurrenceCommand {
    pub task_id: TaskId,
    #[serde(flatten)]
    pub rule: RecurrenceRule,
}

/// Решение HITL (§8.4).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct HITLDecisionCommand {
    pub decision: HITLDecision,
}

/// Регистрация / обновление Local Execution Node (§10.3).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct RegisterNodeCommand {
    pub node: ExecutionNode,
    /// Доказательство идентичности узла (подпись, сертификат).
    pub attestation: String,
}

/// Передача результата локального инструмента (после Result Inspection).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct SubmitToolResultCommand {
    pub result: ToolResult,
}

/// Операции мандата в рамках разрешённых полномочий (§16.2).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct MandateCommand {
    /// `grant` | `revoke` | `narrow`.
    pub action: String,
    pub mandate: Mandate,
}

// ---------------------------------------------------------------------------
// Ответы
// ---------------------------------------------------------------------------

/// Ошибка протокола уровня операции.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ApiError {
    pub code: String,
    pub message: String,
    #[serde(default)]
    pub conflict: bool,
}

/// Итог операции над Run (§5.2 контракта паритета): статус отражает
/// СЕРВЕРНЫЙ ответ, а не локальную трактовку (§5.4) — «accepted» означает
/// лишь принятие команды, а не наступление результата.
///
/// Возможные статусы: `accepted` (команда принята), `cancel_requested`
/// (отмена запрошена, Run ещё не остановлен), `already_gone` (workflow
/// отсутствует в оркестраторе, состояние залечено сервером), `stale`
/// (Run уже терминален — команда не применима), `not_found` (Run неизвестен
/// серверу).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct RunOpResult {
    pub status: String,
    pub run_id: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub detail: Option<String>,
}

/// Команда запуска Run (§5.2 `start_run`/`continue_run`): либо новый Run
/// по существующей задаче, либо задача создаётся из текста поручения
/// (web-эквивалент launchRun). `task_id` пуст → сервер создаёт задачу.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct StartRunCommand {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub task_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub project_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub agent_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub title: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub prompt: Option<String>,
    /// Текст нового запроса пользователя для подбора подсказок знаний
    /// (hint_query веб-клиента).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub hint_query: Option<String>,
}

/// Подтверждённый сервером запуск Run (`POST /v1/workspace/tasks/{id}/runs`).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct StartedRun {
    pub run_id: String,
    #[serde(default)]
    pub task_id: String,
    #[serde(default)]
    pub project: String,
    #[serde(default)]
    pub status: String,
}

/// Итог отмены текущего хода (§5.2 `cancel_turn`): ход conversation-движка
/// прерван (`cancelled`) либо в полёте уже ничего нет (`not_in_flight`).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct CancelTurnResult {
    pub status: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub detail: Option<String>,
}

/// Итог решения HITL (§4.4 матрицы, H-07..H-09): `applied` — сервер принял
/// решение; `stale`/`missing` — запрос уже завершён или неизвестен (пользователю
/// показывается причина, состояние перечитывается); `unavailable` — сервер
/// недоступен, решение НЕ считается принятым.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct HitlOutcome {
    pub status: String,
    pub request_id: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub state: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub detail: Option<String>,
    /// Машиночитаемая причина отказа сервера (§9.5): already_decided, cancelled,
    /// expired, run_finished.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub reason: Option<String>,
    /// Кто уже разобрал запрос (§9.5 «совместная обработка»): отказ называет
    /// участника, чтобы человек понимал, почему его ответ не принят.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub answered_by: Option<String>,
    /// Когда запрос был разобран другим участником (RFC3339).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub answered_at: Option<String>,
}

/// Результат удаления потока диалога (§3.2 редизайна UX): разговор удалён
/// физически (`deleted`), поток заархивирован из списка (`archived`) — раны и
/// делегирования неизменяемы и только скрываются.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct DeleteDialogResult {
    #[serde(default)]
    pub deleted: bool,
    #[serde(default)]
    pub archived: bool,
}

/// Результат операции offline-очереди при восстановлении: конфликт требует решения.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct SyncConflict {
    pub entity_type: String,
    pub entity_id: String,
    /// Версия клиента в момент постановки в очередь.
    pub base_version: Option<u64>,
    /// Текущая серверная версия.
    pub server_version: Option<u64>,
    pub message: String,
}
