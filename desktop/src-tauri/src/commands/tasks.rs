//! Команды задач / обязательств (S2, §3.2).
//!
//! Server-first: создание/изменение/делегирование идут в agent-kernel
//! (`POST /v1/desktop/tasks` и др.); при недоступном сервере безопасные
//! изменения уходят в offline-очередь (§16.3) и применяются к локальному
//! хранилищу сессии — UI не падает. Проекты, агенты и артефакты читаются
//! из снимка состояния сервера.

use std::sync::Mutex;

use chrono::{DateTime, Utc};
use protocol::api::{
    CreateGoalCommand, CreateTaskCommand, DelegateTaskCommand, SetRecurrenceCommand,
    UpdateTaskCommand, UserStateSnapshot,
};
use protocol::{
    Agent, AgentStatus, AgentTask, AgentTaskId, Artifact, ExternalSourceRef, Goal, GoalId,
    GoalStatus, Person, Priority, Project, Task, TaskId, TaskStatus, Workspace,
};
use supervision::personal::{
    self, CommitmentSnapshot, IntrusivenessPolicy, SupervisorReport, DEFAULT_WORKDAY_MINUTES,
};
use tauri::State;

use crate::commands::server;
use crate::state::AppState;

struct TaskRecord {
    task: Task,
    version: u64,
}

static TASKS: Mutex<Vec<TaskRecord>> = Mutex::new(Vec::new());
static AGENT_TASKS: Mutex<Vec<AgentTask>> = Mutex::new(Vec::new());

fn lock_tasks() -> std::sync::MutexGuard<'static, Vec<TaskRecord>> {
    TASKS.lock().unwrap_or_else(|poisoned| poisoned.into_inner())
}

fn lock_agent_tasks() -> std::sync::MutexGuard<'static, Vec<AgentTask>> {
    AGENT_TASKS.lock().unwrap_or_else(|poisoned| poisoned.into_inner())
}

fn parse_priority(value: &str) -> Option<Priority> {
    match value.to_ascii_lowercase().as_str() {
        "low" => Some(Priority::Low),
        "normal" => Some(Priority::Normal),
        "high" => Some(Priority::High),
        "critical" => Some(Priority::Critical),
        _ => None,
    }
}

fn parse_status(value: &str) -> Option<TaskStatus> {
    match value.to_ascii_lowercase().as_str() {
        "inbox" => Some(TaskStatus::Inbox),
        "planned" => Some(TaskStatus::Planned),
        "in_progress" => Some(TaskStatus::InProgress),
        "blocked" => Some(TaskStatus::Blocked),
        "delegated" => Some(TaskStatus::Delegated),
        "completed" => Some(TaskStatus::Completed),
        "cancelled" => Some(TaskStatus::Cancelled),
        _ => None,
    }
}

fn inbox_source(item_id: String) -> ExternalSourceRef {
    ExternalSourceRef {
        system: "inbox".into(),
        external_id: item_id,
        url: None,
        last_synced_at: None,
        sync_state: None,
    }
}

/// Задачи: снимок состояния сервера, перезаписанный задачами сессии (offline-фолбэк).
#[tauri::command(rename_all = "snake_case")]
pub fn list_tasks(state: State<'_, AppState>) -> Result<Vec<Task>, String> {
    Ok(list_tasks_in(&state))
}

fn list_tasks_in(app: &AppState) -> Vec<Task> {
    let mut tasks = app.core.state_sync.snapshot().tasks;
    for record in lock_tasks().iter() {
        match tasks.iter_mut().find(|task| task.id == record.task.id) {
            Some(slot) => *slot = record.task.clone(),
            None => tasks.push(record.task.clone()),
        }
    }
    tasks
}

#[tauri::command(rename_all = "snake_case")]
pub async fn create_task(state: State<'_, AppState>, cmd: CreateTaskCommand) -> Result<Task, String> {
    create_task_via(&state, cmd).await
}

pub async fn create_task_via(app: &AppState, cmd: CreateTaskCommand) -> Result<Task, String> {
    if let Some(api) = server::api(app) {
        match api.create_task(&cmd).await {
            Ok(task) => return Ok(task),
            Err(error) if error.is_recoverable() => {
                server::mark_unavailable(app, &error);
                if error.is_offline() {
                    server::enqueue(app, "tasks.create", "task", "", server::payload(&cmd));
                }
            }
            Err(error) => return Err(error.to_string()),
        }
    }
    create_task_local(cmd).await
}

async fn create_task_local(cmd: CreateTaskCommand) -> Result<Task, String> {
    let description = cmd
        .description
        .map(|value| value.trim().to_string())
        .filter(|value| !value.is_empty());
    let title = cmd.title.unwrap_or(cmd.text).trim().to_string();
    if title.is_empty() {
        return Err("задача: заголовок не может быть пустым".into());
    }
    let now = Utc::now();
    let mut tasks = lock_tasks();
    let task = Task {
        id: TaskId::new(format!("task-{}", tasks.len() + 1)),
        title,
        // Описание переживает оффлайн-создание наравне с серверным: в нём
        // едет рабочая папка агента `@folder:` (промпт делегирования).
        description,
        status: TaskStatus::Inbox,
        priority: cmd.priority.as_deref().and_then(parse_priority).unwrap_or_default(),
        due_at: cmd.due_at,
        scheduled_at: cmd.scheduled_at,
        estimate_minutes: cmd.estimate_minutes,
        assignee: None,
        project_id: cmd.project_id,
        workspace_ids: Vec::new(),
        delegated_agent_id: None,
        delegated_agent_task_id: None,
        recurrence: None,
        source: cmd.source_inbox_item_id.map(inbox_source),
        created_at: now,
        updated_at: now,
        completed_at: None,
    };
    tasks.push(TaskRecord { task: task.clone(), version: 1 });
    Ok(task)
}

#[tauri::command(rename_all = "snake_case")]
pub async fn update_task(state: State<'_, AppState>, cmd: UpdateTaskCommand) -> Result<Task, String> {
    update_task_via(&state, cmd).await
}

/// Удаление задачи (§3.2): server-first; при недоступном сервере —
/// offline-очередь и локальное удаление из сессии. Повтор идемпотентен:
/// уже удалённая задача — успешный исход.
#[tauri::command(rename_all = "snake_case")]
pub async fn delete_task(state: State<'_, AppState>, task_id: String) -> Result<(), String> {
    delete_task_via(&state, task_id).await
}

pub async fn delete_task_via(app: &AppState, task_id: String) -> Result<(), String> {
    if let Some(api) = server::api(app) {
        match api.delete_task(&task_id).await {
            Ok(())
            | Err(desktop_core::serverapi::ServerApiError::NotFound(_)) => {
                // Сервер подтвердил удаление (или задачи уже нет) — цель достигнута.
            }
            Err(error) if error.is_recoverable() => {
                server::mark_unavailable(app, &error);
                if error.is_offline() {
                    server::enqueue(
                        app,
                        "tasks.delete",
                        "task",
                        task_id.as_str(),
                        server::payload(&serde_json::json!({ "task_id": task_id })),
                    );
                }
            }
            Err(error) => return Err(error.to_string()),
        }
        // Локальное состояние сессии следует за сервером.
        lock_tasks().retain(|record| record.task.id != TaskId(task_id.clone()));
        return Ok(());
    }
    delete_task_local(task_id)
}

fn delete_task_local(task_id: String) -> Result<(), String> {
    let target = TaskId(task_id);
    let mut tasks = lock_tasks();
    let before = tasks.len();
    tasks.retain(|record| record.task.id != target);
    if tasks.len() == before {
        return Err(format!("задача не найдена: {}", target.0));
    }
    Ok(())
}

pub async fn update_task_via(app: &AppState, cmd: UpdateTaskCommand) -> Result<Task, String> {
    if let Some(api) = server::api(app) {
        match api.update_task(&cmd).await {
            Ok(task) => return Ok(task),
            Err(error) if error.is_recoverable() => {
                server::mark_unavailable(app, &error);
                if error.is_offline() {
                    server::enqueue(app, "tasks.update", "task", cmd.task_id.as_str(), server::payload(&cmd));
                }
            }
            Err(error) => return Err(error.to_string()),
        }
    }
    update_task_local(cmd).await
}

async fn update_task_local(cmd: UpdateTaskCommand) -> Result<Task, String> {
    let mut tasks = lock_tasks();
    let record = tasks
        .iter_mut()
        .find(|record| record.task.id == cmd.task_id)
        .ok_or_else(|| format!("задача не найдена: {}", cmd.task_id))?;
    if let Some(expected) = cmd.expected_version {
        if expected != record.version {
            return Err(format!("version conflict: expected={expected}, server={}", record.version));
        }
    }
    if let Some(title) = cmd.title {
        record.task.title = title;
    }
    if let Some(status) = cmd.status.as_deref().and_then(parse_status) {
        record.task.status = status;
        record.task.completed_at = (status == TaskStatus::Completed).then(Utc::now);
    }
    if let Some(priority) = cmd.priority.as_deref().and_then(parse_priority) {
        record.task.priority = priority;
    }
    if cmd.due_at.is_some() {
        record.task.due_at = cmd.due_at;
    }
    if cmd.scheduled_at.is_some() {
        record.task.scheduled_at = cmd.scheduled_at;
    }
    if cmd.assignee.is_some() {
        record.task.assignee = cmd.assignee;
    }
    if cmd.estimate_minutes.is_some() {
        record.task.estimate_minutes = cmd.estimate_minutes;
    }
    if cmd.clear_due_at {
        record.task.due_at = None;
    }
    if cmd.clear_scheduled_at {
        record.task.scheduled_at = None;
    }
    record.task.updated_at = Utc::now();
    record.version += 1;
    Ok(record.task.clone())
}

#[tauri::command(rename_all = "snake_case")]
pub async fn delegate_task(state: State<'_, AppState>, cmd: DelegateTaskCommand) -> Result<AgentTask, String> {
    delegate_task_via(&state, cmd).await
}

pub async fn delegate_task_via(app: &AppState, cmd: DelegateTaskCommand) -> Result<AgentTask, String> {
    if let Some(api) = server::api(app) {
        match api.delegate_task(&cmd).await {
            Ok(agent_task) => return Ok(agent_task),
            Err(error) if error.is_recoverable() => {
                server::mark_unavailable(app, &error);
                if error.is_offline() {
                    server::enqueue(app, "tasks.delegate", "task", cmd.task_id.as_str(), server::payload(&cmd));
                }
            }
            Err(error) => return Err(error.to_string()),
        }
    }
    delegate_task_local(cmd).await
}

async fn delegate_task_local(cmd: DelegateTaskCommand) -> Result<AgentTask, String> {
    let now = Utc::now();
    let mut tasks = lock_tasks();
    let record = tasks
        .iter_mut()
        .find(|record| record.task.id == cmd.task_id)
        .ok_or_else(|| format!("задача не найдена: {}", cmd.task_id))?;
    // Повторное делегирование той же пары задача/агент переиспользует задачу агента.
    let mut agent_tasks = lock_agent_tasks();
    let existing = agent_tasks
        .iter()
        .find(|task| task.agent_id == cmd.agent_id && task.source_task_id.as_ref() == Some(&cmd.task_id))
        .cloned();
    let agent_task = match existing {
        Some(task) => task,
        None => {
            let task = AgentTask {
                id: AgentTaskId::new(format!("agent-task-{}", agent_tasks.len() + 1)),
                agent_id: cmd.agent_id.clone(),
                saga_id: None,
                source_task_id: Some(cmd.task_id.clone()),
                workspace_id: record.task.workspace_ids.first().cloned(),
                title: record.task.title.clone(),
                status: AgentStatus::Running,
                stage: None,
                expected_result: cmd.instructions.clone(),
                blocked_reason: None,
                progress: None,
                budget_used: None,
                artifact_ids: Vec::new(),
                created_at: now,
                updated_at: now,
                completed_at: None,
            };
            agent_tasks.push(task.clone());
            task
        }
    };
    record.task.status = TaskStatus::Delegated;
    record.task.delegated_agent_id = Some(cmd.agent_id);
    record.task.delegated_agent_task_id = Some(agent_task.id.clone());
    record.task.updated_at = now;
    record.version += 1;
    Ok(agent_task)
}

/// Анализ обязательств Personal Supervisor (§14): снимок состояния сервера,
/// дополненный задачами сессии, — вход детерминированных правил.
fn analyze_state(
    snapshot: &UserStateSnapshot,
    session_tasks: &[Task],
    now: DateTime<Utc>,
) -> SupervisorReport {
    let mut tasks = snapshot.tasks.clone();
    for task in session_tasks {
        match tasks.iter_mut().find(|existing| existing.id == task.id) {
            Some(slot) => *slot = task.clone(),
            None => tasks.push(task.clone()),
        }
    }
    let commitments = CommitmentSnapshot {
        taken_at: now,
        person: snapshot.person.clone(),
        tasks,
        calendar_events: snapshot.calendar_events.clone(),
        time_blocks: snapshot.time_blocks.clone(),
        projects: snapshot.projects.clone(),
        workspaces: snapshot.workspaces.clone(),
        goals: snapshot.goals.clone(),
        agent_tasks: snapshot.agent_tasks.clone(),
        pending_approvals: snapshot.hitl_requests.clone(),
        agreements: Vec::new(),
        workday_minutes: DEFAULT_WORKDAY_MINUTES,
    };
    personal::analyze(&commitments, &[], &IntrusivenessPolicy::default())
}

/// Сквозной вызов Personal Supervisor из UI: проблемы и рекомендации (§14.2–14.3).
#[tauri::command(rename_all = "snake_case")]
pub fn analyze_commitments(state: State<'_, AppState>) -> Result<SupervisorReport, String> {
    let snapshot = state.core.state_sync.snapshot();
    let session_tasks: Vec<Task> = lock_tasks().iter().map(|record| record.task.clone()).collect();
    Ok(analyze_state(&snapshot, &session_tasks, Utc::now()))
}

/// Проекты из снимка состояния (сервер — источник истины, §15.2).
#[tauri::command(rename_all = "snake_case")]
pub fn list_projects(state: State<'_, AppState>) -> Result<Vec<Project>, String> {
    Ok(state.core.state_sync.snapshot().projects)
}

/// Агенты из снимка состояния (сервер — источник истины, §15.2).
#[tauri::command(rename_all = "snake_case")]
pub fn list_agents(state: State<'_, AppState>) -> Result<Vec<Agent>, String> {
    Ok(state.core.state_sync.snapshot().agents)
}

/// Workspace из снимка состояния (сервер — источник истины, §15.2).
#[tauri::command(rename_all = "snake_case")]
pub fn list_workspaces(state: State<'_, AppState>) -> Result<Vec<Workspace>, String> {
    Ok(state.core.state_sync.snapshot().workspaces)
}

/// Цели из снимка состояния (сервер — источник истины, §15.2).
#[tauri::command(rename_all = "snake_case")]
pub fn list_goals(state: State<'_, AppState>) -> Result<Vec<Goal>, String> {
    Ok(state.core.state_sync.snapshot().goals)
}

/// Создание цели (§15.1: Goal ↔ Saga) — сага проекта на сервере.
#[tauri::command(rename_all = "snake_case")]
pub async fn create_goal(state: State<'_, AppState>, cmd: CreateGoalCommand) -> Result<Goal, String> {
    create_goal_via(&state, cmd).await
}

pub async fn create_goal_via(app: &AppState, cmd: CreateGoalCommand) -> Result<Goal, String> {
    if let Some(api) = server::api(app) {
        match api.create_goal(&cmd).await {
            Ok(goal) => return Ok(goal),
            Err(error) if error.is_recoverable() => {
                server::mark_unavailable(app, &error);
                if error.is_offline() {
                    server::enqueue(app, "goals.create", "goal", "", server::payload(&cmd));
                }
            }
            Err(error) => return Err(error.to_string()),
        }
    }
    // Без сервера — цель сессии: создаётся на сервере при первой синхронизации.
    Ok(Goal {
        id: GoalId::new(format!("goal-local-{}", Utc::now().timestamp_millis())),
        workspace_id: cmd.workspace_id,
        title: cmd.title,
        description: cmd.description,
        status: GoalStatus::Draft,
        owner_id: None,
        priority: None,
        parent_goal_id: None,
        saga_id: None,
        progress_kind: None,
        due_at: None,
        progress: None,
        criteria: Vec::new(),
        created_at: Some(Utc::now()),
        task_ids: Vec::new(),
        updated_at: Utc::now(),
    })
}

/// `PUT /v1/desktop/tasks/{id}/recurrence` — правило повторяющейся задачи (§3.5).
#[tauri::command(rename_all = "snake_case")]
pub async fn set_task_recurrence(state: State<'_, AppState>, cmd: SetRecurrenceCommand) -> Result<(), String> {
    set_task_recurrence_via(&state, cmd).await
}

pub async fn set_task_recurrence_via(app: &AppState, cmd: SetRecurrenceCommand) -> Result<(), String> {
    if let Some(api) = server::api(app) {
        match api.set_recurrence(&cmd).await {
            Ok(()) => return Ok(()),
            Err(error) if error.is_recoverable() => {
                server::mark_unavailable(app, &error);
                if error.is_offline() {
                    let entity_id = cmd.task_id.as_str().to_string();
                    server::enqueue(app, "tasks.recurrence", "task", entity_id, server::payload(&cmd));
                }
            }
            Err(error) => return Err(error.to_string()),
        }
    }
    let mut tasks = lock_tasks();
    let record = tasks
        .iter_mut()
        .find(|record| record.task.id == cmd.task_id)
        .ok_or_else(|| format!("задача не найдена: {}", cmd.task_id))?;
    record.task.recurrence = Some(cmd.rule);
    record.task.updated_at = Utc::now();
    Ok(())
}

/// `DELETE /v1/desktop/tasks/{id}/recurrence` — остановить серию (§3.5).
#[tauri::command(rename_all = "snake_case")]
pub async fn clear_task_recurrence(state: State<'_, AppState>, task_id: TaskId) -> Result<(), String> {
    clear_task_recurrence_via(&state, task_id).await
}

pub async fn clear_task_recurrence_via(app: &AppState, task_id: TaskId) -> Result<(), String> {
    if let Some(api) = server::api(app) {
        match api.clear_recurrence(task_id.as_str()).await {
            Ok(()) => return Ok(()),
            Err(error) if error.is_recoverable() => {
                server::mark_unavailable(app, &error);
                if error.is_offline() {
                    let entity_id = task_id.as_str().to_string();
                    let payload = serde_json::json!({ "task_id": entity_id });
                    server::enqueue(app, "tasks.recurrence.clear", "task", entity_id, payload);
                }
            }
            Err(error) => return Err(error.to_string()),
        }
    }
    let mut tasks = lock_tasks();
    let record = tasks
        .iter_mut()
        .find(|record| record.task.id == task_id)
        .ok_or_else(|| format!("задача не найдена: {}", task_id))?;
    record.task.recurrence = None;
    record.task.updated_at = Utc::now();
    Ok(())
}

/// `DELETE /v1/desktop/tasks/{id}/delegation` — отмена делегирования (§3.2):
/// задача возвращается владельцу, статус — в планы.
#[tauri::command(rename_all = "snake_case")]
pub async fn undelegate_task(state: State<'_, AppState>, task_id: TaskId) -> Result<Task, String> {
    undelegate_task_via(&state, task_id).await
}

pub async fn undelegate_task_via(app: &AppState, task_id: TaskId) -> Result<Task, String> {
    if let Some(api) = server::api(app) {
        match api.undelegate_task(task_id.as_str()).await {
            Ok(task) => return Ok(task),
            Err(error) if error.is_recoverable() => {
                server::mark_unavailable(app, &error);
                if error.is_offline() {
                    let entity_id = task_id.as_str().to_string();
                    let payload = serde_json::json!({ "task_id": entity_id });
                    server::enqueue(app, "tasks.undelegate", "task", entity_id, payload);
                }
            }
            Err(error) => return Err(error.to_string()),
        }
    }
    let mut tasks = lock_tasks();
    let record = tasks
        .iter_mut()
        .find(|record| record.task.id == task_id)
        .ok_or_else(|| format!("задача не найдена: {}", task_id))?;
    record.task.delegated_agent_id = None;
    record.task.delegated_agent_task_id = None;
    record.task.status = TaskStatus::Planned;
    record.task.updated_at = Utc::now();
    Ok(record.task.clone())
}

/// Каталог людей (§3.2): выбор исполнителя при делегировании человеку.
#[tauri::command(rename_all = "snake_case")]
pub async fn list_users(state: State<'_, AppState>) -> Result<Vec<Person>, String> {
    list_users_via(&state).await
}

pub async fn list_users_via(app: &AppState) -> Result<Vec<Person>, String> {
    if let Some(api) = server::api(app) {
        match api.list_users().await {
            Ok(users) => return Ok(users),
            Err(error) if error.is_recoverable() => server::mark_unavailable(app, &error),
            Err(error) => return Err(error.to_string()),
        }
    }
    Ok(vec![])
}

/// Артефакты из снимка состояния (сервер — источник истины, §15.2).
#[tauri::command(rename_all = "snake_case")]
pub fn list_artifacts(state: State<'_, AppState>) -> Result<Vec<Artifact>, String> {
    Ok(state.core.state_sync.snapshot().artifacts)
}

#[cfg(test)]
mod tests {
    use super::*;
    use protocol::ids::{AgentId, PersonId, WorkspaceId};

    fn app_state() -> AppState {
        AppState::for_tests()
    }

    fn cmd(text: &str) -> CreateTaskCommand {
        CreateTaskCommand {
            text: text.into(),
            title: None,
            description: None,
            project_id: None,
            due_at: None,
            scheduled_at: None,
            priority: None,
            estimate_minutes: None,
            source_inbox_item_id: None,
        }
    }

    #[tokio::test]
    async fn create_task_uses_text_when_title_missing() {
        let task = create_task_via(&app_state(), cmd("Прочитать ТЗ")).await.unwrap();
        assert_eq!(task.title, "Прочитать ТЗ");
        assert_eq!(task.status, TaskStatus::Inbox);
        assert_eq!(task.priority, Priority::Normal);
    }

    // Описание переживает и оффлайн-создание: в нём едет рабочая папка
    // агента `@folder:`, которую делегирование кладёт в промпт рана.
    #[tokio::test]
    async fn create_task_keeps_the_description() {
        let mut command = cmd("Собрать отчёт");
        command.description = Some("@folder:src/backend".into());
        let task = create_task_via(&app_state(), command).await.unwrap();
        assert_eq!(task.description.as_deref(), Some("@folder:src/backend"));
    }

    #[tokio::test]
    async fn create_goal_returns_draft_goal() {
        let goal = create_goal_via(
            &app_state(),
            CreateGoalCommand {
                title: "Успеть к запуску".into(),
                description: Some("все зелёное".into()),
                workspace_id: WorkspaceId::new("ws-1"),
                task_id: None,
                owner_id: None,
                priority: None,
                due_at: None,
                parent_goal_id: None,
                progress_kind: None,
                criteria: Vec::new(),
            },
        )
        .await
        .unwrap();
        assert_eq!(goal.title, "Успеть к запуску");
        // Сервер создаёт рабочую модель цели в draft (§5.3); локальный фолбэк — тоже.
        assert_eq!(goal.status, GoalStatus::Draft);
        assert!(goal.id.as_str().starts_with("goal-local-"));
    }

    #[tokio::test]
    async fn create_task_applies_parsed_fields_and_inbox_source() {
        let mut command = cmd("Исходный текст");
        command.title = Some("Разобранный заголовок".into());
        command.priority = Some("high".into());
        command.estimate_minutes = Some(45);
        command.source_inbox_item_id = Some("inbox-7".into());

        let task = create_task_via(&app_state(), command).await.unwrap();
        assert_eq!(task.title, "Разобранный заголовок");
        assert_eq!(task.priority, Priority::High);
        assert_eq!(task.estimate_minutes, Some(45));
        let source = task.source.expect("inbox source link");
        assert_eq!(source.system, "inbox");
        assert_eq!(source.external_id, "inbox-7");
    }

    #[tokio::test]
    async fn create_task_rejects_empty_title() {
        let mut command = cmd("   ");
        command.title = Some("".into());
        assert!(create_task_via(&app_state(), command).await.is_err());
    }

    #[tokio::test]
    async fn update_task_applies_fields_and_enforces_expected_version() {
        let task = create_task_via(&app_state(), cmd("Обновить меня")).await.unwrap();
        let mut command = UpdateTaskCommand {
            task_id: task.id.clone(),
            title: Some("Новое имя".into()),
            description: None,
            status: Some("completed".into()),
            priority: Some("critical".into()),
            assignee: None,
            due_at: None,
            scheduled_at: None,
            estimate_minutes: None,
            clear_due_at: false,
            clear_scheduled_at: false,
            expected_version: Some(1),
        };
        let updated = update_task_via(&app_state(), command.clone()).await.unwrap();
        assert_eq!(updated.title, "Новое имя");
        assert_eq!(updated.status, TaskStatus::Completed);
        assert_eq!(updated.priority, Priority::Critical);
        assert!(updated.completed_at.is_some());

        command.expected_version = Some(1);
        assert!(update_task_via(&app_state(), command).await.unwrap_err().contains("version conflict"));
    }

    #[tokio::test]
    async fn update_task_applies_assignee() {
        let task = create_task_via(&app_state(), cmd("Передать коллеге")).await.unwrap();
        let command = UpdateTaskCommand {
            task_id: task.id.clone(),
            title: None,
            description: None,
            status: None,
            priority: None,
            assignee: Some(PersonId::new("alice")),
            due_at: None,
            scheduled_at: None,
            estimate_minutes: None,
            clear_due_at: false,
            clear_scheduled_at: false,
            expected_version: None,
        };
        let updated = update_task_via(&app_state(), command).await.unwrap();
        assert_eq!(updated.assignee.map(|id| id.as_str().to_string()), Some("alice".to_string()));
    }

    #[tokio::test]
    async fn undelegate_task_clears_delegation() {
        let task = create_task_via(&app_state(), cmd("Поручить и вернуть")).await.unwrap();
        let agent_task = delegate_task_via(
            &app_state(),
            DelegateTaskCommand {
                task_id: task.id.clone(),
                agent_id: AgentId::new("agent-1"),
                instructions: Some("сделать".into()),
            },
        )
        .await
        .unwrap();
        assert_eq!(agent_task.agent_id.as_str(), "agent-1");

        let restored = undelegate_task_via(&app_state(), task.id.clone()).await.unwrap();
        assert!(restored.delegated_agent_id.is_none());
        assert_eq!(restored.status, TaskStatus::Planned);
    }

    #[tokio::test]
    async fn delegate_task_links_task_and_agent_task() {
        let task = create_task_via(&app_state(), cmd("Делегировать агенту")).await.unwrap();
        let agent_task = delegate_task_via(
            &app_state(),
            DelegateTaskCommand {
                task_id: task.id.clone(),
                agent_id: AgentId::new("agent-delegate"),
                instructions: Some("подготовить сводку".into()),
            },
        )
        .await
        .unwrap();
        assert_eq!(agent_task.agent_id.as_str(), "agent-delegate");
        assert_eq!(agent_task.source_task_id, Some(task.id.clone()));
        assert_eq!(agent_task.status, AgentStatus::Running);
        assert_eq!(agent_task.expected_result.as_deref(), Some("подготовить сводку"));

        let tasks = lock_tasks();
        let record = tasks.iter().find(|record| record.task.id == task.id).unwrap();
        assert_eq!(record.task.status, TaskStatus::Delegated);
        assert_eq!(record.task.delegated_agent_id.as_ref().map(|id| id.as_str()), Some("agent-delegate"));
        assert_eq!(record.task.delegated_agent_task_id, Some(agent_task.id.clone()));
    }

    #[tokio::test]
    async fn delegate_task_reuses_agent_task_and_rejects_missing_task() {
        let task = create_task_via(&app_state(), cmd("Делегировать дважды")).await.unwrap();
        let command = DelegateTaskCommand {
            task_id: task.id.clone(),
            agent_id: AgentId::new("agent-reuse"),
            instructions: None,
        };
        let first = delegate_task_via(&app_state(), command.clone()).await.unwrap();
        let second = delegate_task_via(&app_state(), command).await.unwrap();
        assert_eq!(first.id, second.id);

        let missing = DelegateTaskCommand {
            task_id: TaskId::new("task-nope"),
            agent_id: AgentId::new("agent-reuse"),
            instructions: None,
        };
        assert!(delegate_task_via(&app_state(), missing).await.unwrap_err().contains("не найдена"));
    }

    #[tokio::test]
    async fn list_tasks_merges_server_snapshot_with_session_tasks() {
        let app = app_state();
        let mut snapshot = UserStateSnapshot::default();
        snapshot.tasks = vec![snapshot_task("task-srv", TaskStatus::Planned, None)];
        app.core.state_sync.replace_snapshot(snapshot);

        let local = create_task_via(&app, cmd("Сессионная")).await.unwrap();
        let titles: Vec<String> = list_tasks_in(&app).into_iter().map(|task| task.title).collect();
        assert!(titles.contains(&"Задача task-srv".to_string()));
        assert!(titles.contains(&local.title));
    }

    fn snapshot_task(id: &str, status: TaskStatus, due_at: Option<DateTime<Utc>>) -> Task {
        let now = Utc::now();
        Task {
            id: TaskId::new(id),
            title: format!("Задача {id}"),
            description: None,
            status,
            priority: Priority::Normal,
            due_at,
            scheduled_at: None,
            estimate_minutes: None,
            assignee: None,
            project_id: None,
            workspace_ids: Vec::new(),
            delegated_agent_id: None,
            delegated_agent_task_id: None,
            recurrence: None,
            source: None,
            created_at: now,
            updated_at: now,
            completed_at: None,
        }
    }

    #[tokio::test]
    async fn analyze_state_reports_deadlines_and_prefers_session_tasks() {
        let now = DateTime::parse_from_rfc3339("2026-01-05T09:00:00Z")
            .unwrap()
            .with_timezone(&Utc);
        let overdue = DateTime::parse_from_rfc3339("2026-01-04T18:00:00Z")
            .unwrap()
            .with_timezone(&Utc);
        let mut snapshot = UserStateSnapshot::default();
        snapshot.tasks = vec![
            snapshot_task("task-an-open", TaskStatus::Planned, Some(overdue)),
            snapshot_task("task-an-done", TaskStatus::Planned, Some(overdue)),
        ];
        // Сессия закрыла вторую задачу — снимок перезаписан её версией.
        let mut closed = snapshot_task("task-an-done", TaskStatus::Completed, Some(overdue));
        closed.completed_at = Some(now);

        let report = analyze_state(&snapshot, &[closed], now);
        assert_eq!(report.problems.len(), report.recommendations.len());
        assert_eq!(report.problems.len(), report.suggestions.len());

        let deadlines: Vec<&str> = report
            .problems
            .iter()
            .filter(|problem| problem.kind == supervision::personal::ProblemKind::ApproachingDeadline)
            .flat_map(|problem| problem.target_ids.iter().map(String::as_str))
            .collect();
        assert!(deadlines.contains(&"task-an-open"));
        assert!(!deadlines.contains(&"task-an-done"));

        let recommendation = report
            .recommendations
            .iter()
            .find(|rec| rec.target_ids.iter().any(|id| id == "task-an-open"))
            .unwrap();
        assert!(!recommendation.rationale.is_empty());
    }
}
