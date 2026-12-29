//! Команды Agent Workspace (S4, §6).
//!
//! Server-first: `GET /v1/desktop/agent-tasks|agents/activity|agents/{id}/dialog`,
//! `POST /v1/desktop/messages`, `POST /v1/desktop/artifacts/{id}/review`.
//! При недоступном сервере работает локальное хранилище сессии с демо-данными,
//! а изменения уходят в offline-очередь (§16.3). Источник истины — сервер (§2.2 ТЗ).
//! Сигнатуры команд зафиксированы в `lib.rs` и не изменяются.

use std::collections::HashMap;
use std::sync::{Mutex, OnceLock};

use chrono::Utc;
#[cfg(test)]
use chrono::Duration;
#[cfg(test)]
use serde_json::json;

use protocol::api::{
    ArtifactReviewCommand, CancelTurnResult, DeleteDialogResult, EditMessageCommand, RunOpResult,
    SendMessageCommand, StartRunCommand, StartedRun, UpdateArtifactCommand,
};
use protocol::entities::agent::{AgentActivity, AgentRun, AgentRunActivity, AgentRunDetail, DialogMessage};
#[cfg(test)]
use protocol::entities::agent::AgentStatus;
use protocol::entities::artifact::{ArtifactAnnotation, ArtifactKind, ArtifactReviewState, ArtifactVersion};
use protocol::ids::{AgentId, ArtifactId, ArtifactVersionId, MessageId};
#[cfg(test)]
use protocol::ids::AgentTaskId;
use protocol::{AgentTask, Artifact};
use tauri::{Manager, State};

use crate::commands::server;
use crate::state::AppState;

struct AgentStore {
    agent_tasks: Vec<AgentTask>,
    dialog: HashMap<String, Vec<DialogMessage>>,
    activity: Vec<AgentActivity>,
    artifacts: HashMap<ArtifactId, Artifact>,
    seq: u64,
}

impl AgentStore {
    fn next_id(&mut self, prefix: &str) -> String {
        self.seq += 1;
        format!("{prefix}-{}", self.seq)
    }
}

#[cfg(test)]
fn store() -> &'static Mutex<AgentStore> {
    static STORE: OnceLock<Mutex<AgentStore>> = OnceLock::new();
    STORE.get_or_init(|| Mutex::new(seed()))
}

/// Прод-хранилище пустое: fallback без подключённого сервера не должен
/// подмешивать демо-данные в интерфейс (§2.2 — источник истины сервер).
#[cfg(not(test))]
fn store() -> &'static Mutex<AgentStore> {
    static STORE: OnceLock<Mutex<AgentStore>> = OnceLock::new();
    STORE.get_or_init(|| {
        Mutex::new(AgentStore {
            agent_tasks: Vec::new(),
            dialog: HashMap::new(),
            activity: Vec::new(),
            artifacts: HashMap::new(),
            seq: 0,
        })
    })
}

#[cfg(test)]
fn seed() -> AgentStore {
    let now = Utc::now();
    let agent_task = AgentTask {
        id: AgentTaskId::new("at-1"),
        agent_id: AgentId::new("agent-1"),
        saga_id: None,
        source_task_id: Some("task-2".into()),
        workspace_id: Some("ws-1".into()),
        title: "Summarize meeting notes".to_string(),
        status: AgentStatus::Running,
        stage: Some("extracting action items".to_string()),
        expected_result: Some("Сводка встречи с пунктами действий".to_string()),
        blocked_reason: None,
        progress: Some(0.4),
        budget_used: Some(json!({ "tokens": 12400, "cost_usd": 0.85, "limit_tokens": 50000 })),
        artifact_ids: vec![ArtifactId::new("art-1")],
        created_at: now - Duration::hours(2),
        updated_at: now,
        completed_at: None,
    };

    let mut dialog = HashMap::new();
    dialog.insert(
        "at-1".to_string(),
        vec![DialogMessage {
            id: MessageId::new("msg-1"),
            role: "user".to_string(),
            content: "Summarize yesterday's meeting notes".to_string(),
            created_at: now - Duration::hours(2),
            done: true,
            attachment_ids: vec![],
            linked_task_ids: vec!["task-2".into()],
            correlation_id: None,
            kind: None,
            event: None,
            data: None,
        }],
    );

    let activity = vec![
        AgentActivity {
            agent_id: AgentId::new("agent-1"),
            agent_task_id: Some(AgentTaskId::new("at-1")),
            occurred_at: now - Duration::hours(2),
            kind: "started".to_string(),
            summary: "Начата работа над сводкой встречи".to_string(),
            detail: None,
        },
        AgentActivity {
            agent_id: AgentId::new("agent-1"),
            agent_task_id: Some(AgentTaskId::new("at-1")),
            occurred_at: now - Duration::minutes(30),
            kind: "artifact".to_string(),
            summary: "Подготовлен черновик сводки (v1)".to_string(),
            detail: Some("art-1".to_string()),
        },
    ];

    let mut artifacts = HashMap::new();
    artifacts.insert(
        ArtifactId::new("art-1"),
        Artifact {
            id: ArtifactId::new("art-1"),
            kind: ArtifactKind::Report,
            title: "Meeting notes summary".to_string(),
            description: None,
            mime_type: Some("text/markdown".to_string()),
            content: Some(
                "# Сводка\nПункты действия:\n- подготовить бюджет\n- назначить ревью".to_string(),
            ),
            size_bytes: Some(2048),
            created_at: now - Duration::minutes(30),
            created_by: Some("agent-1".to_string()),
            current_version: ArtifactVersionId::new("art-1-v2"),
            versions: vec![
                ArtifactVersion {
                    id: ArtifactVersionId::new("art-1-v1"),
                    version: 1,
                    content_hash: None,
                    uri: None,
                    summary: Some("# Сводка\nЧерновик без пунктов действий.".to_string()),
                    content: Some("# Сводка\nЧерновик без пунктов действий.".to_string()),
                    status: Some("approved".to_string()),
                    created_at: now - Duration::hours(1),
                },
                ArtifactVersion {
                    id: ArtifactVersionId::new("art-1-v2"),
                    version: 2,
                    content_hash: None,
                    uri: None,
                    summary: Some(
                        "# Сводка\nПункты действия:\n- подготовить бюджет\n- назначить ревью"
                            .to_string(),
                    ),
                    content: Some(
                        "# Сводка\nПункты действия:\n- подготовить бюджет\n- назначить ревью"
                            .to_string(),
                    ),
                    status: Some("draft".to_string()),
                    created_at: now - Duration::minutes(30),
                },
            ],
            agent_task_id: Some(AgentTaskId::new("at-1")),
            task_id: Some("task-2".into()),
            workspace_id: Some("ws-1".into()),
            review_state: ArtifactReviewState::Pending,
        },
    );

    AgentStore {
        agent_tasks: vec![agent_task],
        dialog,
        activity,
        artifacts,
        seq: 1,
    }
}

#[tauri::command]
pub async fn list_agent_tasks(state: State<'_, AppState>) -> Result<Vec<AgentTask>, String> {
    list_agent_tasks_via(&state).await
}

#[tauri::command]
pub async fn list_dialog(state: State<'_, AppState>, agent_task_id: String) -> Result<Vec<DialogMessage>, String> {
    list_dialog_via(&state, agent_task_id).await
}

#[tauri::command]
pub async fn list_agent_activity(state: State<'_, AppState>) -> Result<Vec<AgentActivity>, String> {
    list_agent_activity_via(&state).await
}

/// Задачи агентов: `GET /v1/desktop/agent-tasks` (fallback — локальный список).
pub async fn list_agent_tasks_via(app: &AppState) -> Result<Vec<AgentTask>, String> {
    if let Some(api) = server::api(app) {
        match api.list_agent_tasks().await {
            Ok(tasks) => return Ok(tasks),
            Err(error) if error.is_recoverable() => server::mark_unavailable(app, &error),
            Err(error) => return Err(error.to_string()),
        }
    }
    let store = store().lock().map_err(|e| e.to_string())?;
    Ok(store.agent_tasks.clone())
}

/// Диалог: `GET /v1/desktop/agents/{id}/dialog`. Идентификатор передаётся как
/// есть: сервер ищет разговор по ключам потока (task:<id>, agent:<id>), чтобы
/// история сообщений и ответы ассистента совпали с отправкой.
pub async fn list_dialog_via(app: &AppState, agent_task_id: String) -> Result<Vec<DialogMessage>, String> {
    if let Some(api) = server::api(app) {
        match api.agent_dialog(&agent_task_id).await {
            Ok(dialog) => return Ok(dialog),
            Err(error) if error.is_recoverable() => server::mark_unavailable(app, &error),
            Err(error) => return Err(error.to_string()),
        }
    }
    let store = store().lock().map_err(|e| e.to_string())?;
    Ok(store.dialog.get(&agent_task_id).cloned().unwrap_or_default())
}

/// Активность агентов: `GET /v1/desktop/agents/activity` (fallback — локальная лента).
pub async fn list_agent_activity_via(app: &AppState) -> Result<Vec<AgentActivity>, String> {
    if let Some(api) = server::api(app) {
        match api.agent_activity().await {
            Ok(activity) => return Ok(activity),
            Err(error) if error.is_recoverable() => server::mark_unavailable(app, &error),
            Err(error) => return Err(error.to_string()),
        }
    }
    let store = store().lock().map_err(|e| e.to_string())?;
    Ok(store.activity.clone())
}

/// Фоновые раны пользователя: `GET /v1/desktop/agent-runs`. Локального
/// fallback нет — без сервера честная ошибка: журнал живёт на сервере.
#[tauri::command]
pub async fn list_agent_runs(state: State<'_, AppState>) -> Result<Vec<AgentRun>, String> {
    list_agent_runs_via(&state).await
}

pub async fn list_agent_runs_via(app: &AppState) -> Result<Vec<AgentRun>, String> {
    let api = server::api(app).ok_or_else(|| "сервер не подключён — фоновые раны недоступны".to_string())?;
    match api.list_agent_runs().await {
        Ok(runs) => Ok(runs),
        Err(error) => {
            if error.is_recoverable() {
                server::mark_unavailable(app, &error);
            }
            Err(error.to_string())
        }
    }
}

/// Карточка фонового рана: `GET /v1/desktop/agent-runs/{id}`.
#[tauri::command]
pub async fn get_agent_run(state: State<'_, AppState>, run_id: String) -> Result<AgentRunDetail, String> {
    get_agent_run_via(&state, &run_id).await
}

pub async fn get_agent_run_via(app: &AppState, run_id: &str) -> Result<AgentRunDetail, String> {
    let api = server::api(app).ok_or_else(|| "сервер не подключён — карточка рана недоступна".to_string())?;
    match api.agent_run_detail(run_id).await {
        Ok(detail) => Ok(detail),
        Err(error) => {
            if error.is_recoverable() {
                server::mark_unavailable(app, &error);
            }
            Err(error.to_string())
        }
    }
}

/// Activity UI карточки фонового рана: `GET /v1/desktop/agent-runs/{id}/activity`
/// (docs/agent-observability.md §4.3): снапшот и события Unified Activity Protocol.
#[tauri::command]
pub async fn get_agent_run_activity(state: State<'_, AppState>, run_id: String) -> Result<AgentRunActivity, String> {
    get_agent_run_activity_via(&state, &run_id).await
}

pub async fn get_agent_run_activity_via(app: &AppState, run_id: &str) -> Result<AgentRunActivity, String> {
    let api = server::api(app).ok_or_else(|| "сервер не подключён — активность рана недоступна".to_string())?;
    match api.agent_run_activity(run_id).await {
        Ok(activity) => Ok(activity),
        Err(error) => {
            if error.is_recoverable() {
                server::mark_unavailable(app, &error);
            }
            Err(error.to_string())
        }
    }
}

#[tauri::command]
pub async fn send_message(state: State<'_, AppState>, cmd: SendMessageCommand) -> Result<DialogMessage, String> {
    send_message_via(&state, cmd).await
}

pub async fn send_message_via(app: &AppState, cmd: SendMessageCommand) -> Result<DialogMessage, String> {
    if let Some(api) = server::api(app) {
        match api.send_message(&cmd).await {
            Ok(message) => return Ok(message),
            Err(error) if error.is_recoverable() => {
                server::mark_unavailable(app, &error);
                if error.is_offline() {
                    server::enqueue(app, "messages.send", "message", "", server::payload(&cmd));
                }
            }
            Err(error) => return Err(error.to_string()),
        }
    }
    send_message_local(cmd).await
}

/// Правка отправленного сообщения человеком и перезапуск разговора с этого
/// шага.
///
/// «Я не могу исправить сообщение в чате, чтобы перезапустить цикл разговора
/// с этого шага, как это сделано сейчас во всех харнесах.»
///
/// Правится только своё сообщение человека. Сервер переписывает его текст,
/// выводит из активной ветки всё, что было после (вместе с прежним ответом
/// агента — иначе новый ход упёрся бы в «ответ уже есть»), и запускает ход
/// заново ровно с этого шага.
#[tauri::command]
pub async fn edit_message(state: State<'_, AppState>, cmd: EditMessageCommand) -> Result<DialogMessage, String> {
    edit_message_via(&state, cmd).await
}

pub async fn edit_message_via(app: &AppState, cmd: EditMessageCommand) -> Result<DialogMessage, String> {
    if cmd.text.trim().is_empty() {
        return Err("текст сообщения пуст".to_string());
    }
    let message_id = cmd.message_id.trim().to_string();
    if message_id.is_empty() {
        return Err("не указано сообщение для правки".to_string());
    }
    if let Some(api) = server::api(app) {
        match api.edit_message(&cmd).await {
            Ok(message) => return Ok(message),
            Err(error) if error.is_recoverable() => {
                server::mark_unavailable(app, &error);
                return Err(error.to_string());
            }
            Err(error) => return Err(error.to_string()),
        }
    }
    // Локального fallback нет: без сервера править нечего — история разговора
    // живёт на сервере, и притворяться, что правка применилась, нельзя.
    Err("для правки сообщения нужно подключение к серверу".to_string())
}

/// Остановка текущей генерации или операции потока (§4.6 плана UX): ход
/// conversation-движка или ран. false — в полёте ничего нет (§9.3).
#[tauri::command]
pub async fn cancel_agent_task(state: State<'_, AppState>, task_id: String, message_id: String) -> Result<bool, String> {
    cancel_agent_task_via(&state, task_id, message_id).await
}

pub async fn cancel_agent_task_via(app: &AppState, task_id: String, message_id: String) -> Result<bool, String> {
    if let Some(api) = server::api(app) {
        match api.cancel_agent_task(&task_id, &message_id).await {
            Ok(cancelled) => Ok(cancelled),
            Err(error) => {
                // Состояние неизвестно: честная ошибка, а не имитация успеха (§9.3).
                if error.is_recoverable() {
                    server::mark_unavailable(app, &error);
                }
                Err(error.to_string())
            }
        }
    } else {
        // Локальный режим: визуальная генерация останавливается локально.
        Ok(true)
    }
}

// -------------------------------------------------------------------------
// Операции жизненного цикла Run (контракт паритета §5.2, C-04/R-04..R-06)
// -------------------------------------------------------------------------

/// Инструкция АКТИВНОМУ Run (§5.2 `add_run_instruction`, C-04/R-05):
/// `POST /v1/agent/runs/{id}/note` — сигнал kernel.user_note. Отдельная от
/// сообщения операция: адресат (Run) явный, терминальный Run не принимает
/// инструкции — статус `stale`, а не «успех» (§5.4).
#[tauri::command]
pub async fn add_run_instruction(
    state: State<'_, AppState>,
    run_id: String,
    project: String,
    text: String,
    message_id: String,
) -> Result<RunOpResult, String> {
    add_run_instruction_via(&state, run_id, project, text, message_id).await
}

pub async fn add_run_instruction_via(
    app: &AppState,
    run_id: String,
    project: String,
    text: String,
    message_id: String,
) -> Result<RunOpResult, String> {
    let api = server::api(app).ok_or("server connection is required for run instructions")?;
    api.run_note(&run_id, &project, &text, &message_id).await.map_err(|error| {
        if error.is_recoverable() {
            server::mark_unavailable(app, &error);
        }
        error.to_string()
    })
}

/// Перезапуск зависшего хода живого Run (§5.2 `continue_run`, R-04):
/// `POST /v1/agent/runs/{id}/nudge` — kernel.nudge отменяет вызов модели
/// в полёте и повторяет ход. Для прерванного (терминального) Run сервер
/// честно отвечает `stale`/`already_gone` — тогда UI предлагает новый заход
/// той же задачи (`start_run`), как в web-сценарии «Продолжить».
#[tauri::command]
pub async fn continue_run(
    state: State<'_, AppState>,
    run_id: String,
    project: String,
    turn: u32,
) -> Result<RunOpResult, String> {
    continue_run_via(&state, run_id, project, turn).await
}

pub async fn continue_run_via(
    app: &AppState,
    run_id: String,
    project: String,
    turn: u32,
) -> Result<RunOpResult, String> {
    let api = server::api(app).ok_or("server connection is required for run continuation")?;
    api.run_nudge(&run_id, &project, turn).await.map_err(|error| {
        if error.is_recoverable() {
            server::mark_unavailable(app, &error);
        }
        error.to_string()
    })
}

/// Новый Run (§5.2 `start_run`, C-04): `POST /v1/workspace/tasks` +
/// `POST /v1/workspace/tasks/{id}/runs` — тот же сценарий, что web launchRun.
/// Существующая задача (`task_id`) получает новый заход с хвостом прерванного
/// рана (PriorTail добавляет сервер) — «Продолжить» после сбоя.
#[tauri::command]
pub async fn start_run(state: State<'_, AppState>, cmd: StartRunCommand) -> Result<StartedRun, String> {
    start_run_via(&state, cmd).await
}

pub async fn start_run_via(app: &AppState, cmd: StartRunCommand) -> Result<StartedRun, String> {
    let api = server::api(app).ok_or("server connection is required for run start")?;
    let task_id = match cmd.task_id.as_deref().filter(|id| !id.is_empty()) {
        Some(id) => id.to_string(),
        None => {
            let project = cmd
                .project_id
                .as_deref()
                .filter(|id| !id.is_empty())
                .ok_or("project is required to create a run task")?;
            let title = cmd
                .title
                .as_deref()
                .filter(|title| !title.is_empty())
                .ok_or("title is required to create a run task")?;
            let prompt = cmd.prompt.as_deref().unwrap_or(title);
            api.create_workspace_task(project, cmd.agent_id.as_deref(), title, prompt)
                .await
                .map_err(|error| {
                    if error.is_recoverable() {
                        server::mark_unavailable(app, &error);
                    }
                    error.to_string()
                })?
                .task_id
        }
    };
    api.start_task_run(&task_id, &cmd).await.map_err(|error| {
        if error.is_recoverable() {
            server::mark_unavailable(app, &error);
        }
        error.to_string()
    })
}

/// Остановка ВСЕГО Run (§5.2 `stop_run`, R-06) — не путать с прерыванием
/// хода: сервер возвращает `cancel_requested`, терминальный статус придёт
/// событием журнала (§5.4: не считаем Run остановленным до подтверждения).
#[tauri::command]
pub async fn stop_run(state: State<'_, AppState>, run_id: String, project: String) -> Result<RunOpResult, String> {
    stop_run_via(&state, run_id, project).await
}

pub async fn stop_run_via(app: &AppState, run_id: String, project: String) -> Result<RunOpResult, String> {
    let api = server::api(app).ok_or("server connection is required for run stop")?;
    api.run_cancel(&run_id, &project).await.map_err(|error| {
        if error.is_recoverable() {
            server::mark_unavailable(app, &error);
        }
        error.to_string()
    })
}

/// Прерывание текущего хода ответа (§5.2 `cancel_turn`, R-06): только ход
/// conversation-движка, Run не останавливается. Сервер честно отвечает
/// `not_in_flight`, если ход уже завершился.
#[tauri::command]
pub async fn cancel_turn(
    state: State<'_, AppState>,
    agent_task_id: String,
    message_id: String,
) -> Result<CancelTurnResult, String> {
    cancel_turn_via(&state, agent_task_id, message_id).await
}

pub async fn cancel_turn_via(
    app: &AppState,
    agent_task_id: String,
    message_id: String,
) -> Result<CancelTurnResult, String> {
    if let Some(api) = server::api(app) {
        let cancelled = api.cancel_agent_task(&agent_task_id, &message_id).await.map_err(|error| {
            if error.is_recoverable() {
                server::mark_unavailable(app, &error);
            }
            error.to_string()
        })?;
        return Ok(CancelTurnResult {
            status: if cancelled { "cancelled" } else { "not_in_flight" }.to_string(),
            detail: None,
        });
    }
    Ok(CancelTurnResult {
        status: "cancelled".to_string(),
        detail: Some("local mode: turn stopped locally".to_string()),
    })
}

/// Замечания к фрагментам артефакта (§6.4 плана UX): список версии, создание
/// и удаление. Источник истины — сервер (web API annotations, §2.2): без
/// сервера команда честно отказывает, а не рисует пустой список.
#[tauri::command]
pub async fn list_artifact_annotations(
    state: State<'_, AppState>,
    artifact_id: String,
    version: i32,
) -> Result<Vec<ArtifactAnnotation>, String> {
    let api = server::api(&state).ok_or("server connection is required for annotations")?;
    api.artifact_annotations(&artifact_id, version).await.map_err(|error| {
        if error.is_recoverable() {
            server::mark_unavailable(&state, &error);
        }
        error.to_string()
    })
}

#[tauri::command]
pub async fn add_artifact_annotation(
    state: State<'_, AppState>,
    artifact_id: String,
    version: i32,
    start_offset: i32,
    end_offset: i32,
    kind: String,
    quote: String,
    replacement: String,
    comment: String,
) -> Result<ArtifactAnnotation, String> {
    let api = server::api(&state).ok_or("server connection is required for annotations")?;
    let body = serde_json::json!({
        "version": version,
        "start_offset": start_offset,
        "end_offset": end_offset,
        "kind": kind,
        "quote": quote,
        "replacement": replacement,
        "comment": comment,
    });
    api.add_artifact_annotation(&artifact_id, &body).await.map_err(|error| {
        if error.is_recoverable() {
            server::mark_unavailable(&state, &error);
        }
        error.to_string()
    })
}

#[tauri::command]
pub async fn delete_artifact_annotation(
    state: State<'_, AppState>,
    artifact_id: String,
    annotation_id: String,
) -> Result<(), String> {
    let api = server::api(&state).ok_or("server connection is required for annotations")?;
    api.delete_artifact_annotation(&artifact_id, &annotation_id).await.map_err(|error| {
        if error.is_recoverable() {
            server::mark_unavailable(&state, &error);
        }
        error.to_string()
    })
}

#[tauri::command]
pub async fn delete_dialog(
    state: State<'_, AppState>,
    thread_id: String,
) -> Result<DeleteDialogResult, String> {
    // §3.2 редизайна UX: разговор удаляется, ран/делегирование архивируются —
    // список диалогов уменьшает сервер (DELETE /v1/desktop/agent-dialogs/{id}).
    let api = server::api(&state).ok_or("server connection is required for dialogs")?;
    api.delete_dialog(&thread_id).await.map_err(|error| {
        if error.is_recoverable() {
            server::mark_unavailable(&state, &error);
        }
        error.to_string()
    })
}

async fn send_message_local(cmd: SendMessageCommand) -> Result<DialogMessage, String> {
    let mut store = store().lock().map_err(|e| e.to_string())?;
    let thread = cmd
        .agent_task_id
        .as_ref()
        .map(|id| id.as_str().to_string())
        .or_else(|| cmd.agent_id.as_ref().map(|id| format!("agent:{}", id.as_str())))
        .unwrap_or_else(|| "adhoc".to_string());

    let now = Utc::now();
    let user_msg_id = store.next_id("msg");
    store
        .dialog
        .entry(thread.clone())
        .or_default()
        .push(DialogMessage {
            id: MessageId::new(user_msg_id.clone()),
            role: "user".to_string(),
            content: cmd.text.clone(),
            created_at: now,
            done: true,
            attachment_ids: cmd.attachment_ids.clone(),
            linked_task_ids: vec![],
            correlation_id: None,
            kind: None,
            event: None,
            data: None,
        });

    // Локальная заглушка до подключения к серверу: настоящий ответ агента придёт
    // потоком событий. Здесь фиксируется приём сообщения, чтобы диалог оставался рабочим.
    let reply_id = store.next_id("msg");
    let reply = DialogMessage {
        id: MessageId::new(reply_id),
        role: "agent".to_string(),
        content: format!(
            "Сообщение принято (локальная заглушка до подключения к серверу): «{}»",
            cmd.text
        ),
        created_at: now,
        done: true,
        attachment_ids: vec![],
        linked_task_ids: vec![],
        correlation_id: Some(user_msg_id.into()),
        kind: None,
        event: None,
        data: None,
    };
    store.dialog.entry(thread).or_default().push(reply.clone());
    Ok(reply)
}

#[tauri::command]
pub async fn review_artifact(state: State<'_, AppState>, cmd: ArtifactReviewCommand) -> Result<Artifact, String> {
    review_artifact_via(&state, cmd).await
}

pub async fn review_artifact_via(app: &AppState, cmd: ArtifactReviewCommand) -> Result<Artifact, String> {
    if let Some(api) = server::api(app) {
        match api.review_artifact(&cmd).await {
            Ok(artifact) => return Ok(artifact),
            Err(error) if error.is_recoverable() => {
                server::mark_unavailable(app, &error);
                if error.is_offline() {
                    let entity_id = cmd.artifact_id.as_str().to_string();
                    server::enqueue(app, "artifacts.review", "artifact", entity_id, server::payload(&cmd));
                }
            }
            Err(error) => return Err(error.to_string()),
        }
    }
    review_artifact_local(cmd).await
}

async fn review_artifact_local(cmd: ArtifactReviewCommand) -> Result<Artifact, String> {
    let mut store = store().lock().map_err(|e| e.to_string())?;
    let state = match cmd.action.as_str() {
        "approve" => ArtifactReviewState::Approved,
        "reject" => ArtifactReviewState::Rejected,
        "request_changes" => ArtifactReviewState::ChangesRequested,
        other => return Err(format!("unknown review action: {other}")),
    };

    let artifact = store
        .artifacts
        .get_mut(&cmd.artifact_id)
        .ok_or_else(|| format!("artifact not found: {}", cmd.artifact_id))?;
    artifact.review_state = state;
    let updated = artifact.clone();

    store.activity.push(AgentActivity {
        agent_id: AgentId::new(updated.created_by.clone().unwrap_or_else(|| "user".into())),
        agent_task_id: updated.agent_task_id.clone(),
        occurred_at: Utc::now(),
        kind: "artifact_review".to_string(),
        summary: format!(
            "Артефакт «{}»: {}",
            updated.title,
            match state {
                ArtifactReviewState::Approved => "согласован",
                ArtifactReviewState::Rejected => "отклонён",
                ArtifactReviewState::ChangesRequested => "возвращён на доработку",
                ArtifactReviewState::Pending => "ожидает решения",
            }
        ),
        detail: cmd.comment.clone(),
    });
    Ok(updated)
}

#[tauri::command]
pub async fn update_artifact(state: State<'_, AppState>, cmd: UpdateArtifactCommand) -> Result<Artifact, String> {
    update_artifact_via(&state, cmd).await
}

pub async fn update_artifact_via(app: &AppState, cmd: UpdateArtifactCommand) -> Result<Artifact, String> {
    if let Some(api) = server::api(app) {
        match api.update_artifact(&cmd).await {
            Ok(artifact) => return Ok(artifact),
            Err(error) if error.is_recoverable() => {
                server::mark_unavailable(app, &error);
                if error.is_offline() {
                    let entity_id = cmd.artifact_id.as_str().to_string();
                    server::enqueue(app, "artifacts.update", "artifact", entity_id, server::payload(&cmd));
                }
            }
            Err(error) => return Err(error.to_string()),
        }
    }
    update_artifact_local(cmd).await
}

async fn update_artifact_local(cmd: UpdateArtifactCommand) -> Result<Artifact, String> {
    let mut store = store().lock().map_err(|e| e.to_string())?;
    let artifact = store
        .artifacts
        .get_mut(&cmd.artifact_id)
        .ok_or_else(|| format!("artifact not found: {}", cmd.artifact_id))?;
    if let Some(title) = cmd.title {
        artifact.title = title;
    }
    if let Some(content) = cmd.content {
        artifact.content = Some(content);
    }
    Ok(artifact.clone())
}

#[tauri::command]
pub async fn get_artifact(state: State<'_, AppState>, artifact_id: String) -> Result<Artifact, String> {
    get_artifact_via(&state, &artifact_id).await
}

/// Полный артефакт с телом документа (предпросмотр): сервер по GET id,
/// офлайн — локальное хранилище и снимок состояния.
pub async fn get_artifact_via(app: &AppState, artifact_id: &str) -> Result<Artifact, String> {
    if let Some(api) = server::api(app) {
        match api.get_artifact(artifact_id).await {
            Ok(artifact) => return Ok(artifact),
            Err(error) if error.is_recoverable() => server::mark_unavailable(app, &error),
            Err(error) => return Err(error.to_string()),
        }
    }
    get_artifact_local(app, artifact_id)
}

fn get_artifact_local(app: &AppState, artifact_id: &str) -> Result<Artifact, String> {
    if let Ok(store) = store().lock()
        && let Some(artifact) = store.artifacts.get(&ArtifactId::new(artifact_id))
    {
        return Ok(artifact.clone());
    }
    app.core
        .state_sync
        .snapshot()
        .artifacts
        .iter()
        .find(|artifact| artifact.id.as_str() == artifact_id)
        .cloned()
        .ok_or_else(|| format!("artifact not found: {artifact_id}"))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn app_state() -> AppState {
        AppState::for_tests()
    }

    /// Блокирующий запуск async-команды в тестах без tokio-рантайма.
    fn block_on<F: std::future::Future>(fut: F) -> F::Output {
        let mut fut = std::pin::pin!(fut);
        let waker = std::task::Waker::noop();
        let mut cx = std::task::Context::from_waker(waker);
        loop {
            if let std::task::Poll::Ready(v) = fut.as_mut().poll(&mut cx) {
                return v;
            }
            std::thread::yield_now();
        }
    }

    #[test]
    fn send_message_appends_dialog_and_returns_reply() {
        let cmd = SendMessageCommand {
            agent_id: None,
            agent_task_id: Some(AgentTaskId::new("at-test-send")),
            text: "проверка".to_string(),
            attachment_ids: vec![],
            project_id: None,
        };
        let reply = block_on(send_message_via(&app_state(), cmd)).unwrap();
        assert_eq!(reply.role, "agent");
        assert!(reply.content.contains("проверка"));

        let dialog = block_on(list_dialog_via(&app_state(), "at-test-send".to_string())).unwrap();
        assert_eq!(dialog.len(), 2);
        assert_eq!(dialog[0].role, "user");
        assert_eq!(
            dialog[1].correlation_id.as_ref().map(|c| c.as_str()),
            Some(dialog[0].id.as_str())
        );
    }

    #[test]
    fn review_artifact_updates_state() {
        let cmd = ArtifactReviewCommand {
            artifact_id: ArtifactId::new("art-1"),
            version_id: ArtifactVersionId::new("art-1-v2"),
            action: "approve".to_string(),
            comment: Some("ok".to_string()),
        };
        let artifact = block_on(review_artifact_via(&app_state(), cmd)).unwrap();
        assert_eq!(artifact.review_state, ArtifactReviewState::Approved);
    }

    #[test]
    fn review_artifact_rejects_unknown_action() {
        let cmd = ArtifactReviewCommand {
            artifact_id: ArtifactId::new("art-1"),
            version_id: ArtifactVersionId::new("art-1-v2"),
            action: "flying".to_string(),
            comment: None,
        };
        assert!(block_on(review_artifact_via(&app_state(), cmd)).is_err());
    }

    #[test]
    fn get_artifact_returns_seeded_content() {
        let artifact = block_on(get_artifact_via(&app_state(), "art-1")).unwrap();
        assert_eq!(artifact.id.as_str(), "art-1");
        let content = artifact.content.expect("seeded content");
        assert!(content.contains("Пункты действия"));
    }

    #[test]
    fn get_artifact_rejects_unknown_id() {
        assert!(block_on(get_artifact_via(&app_state(), "art-missing")).is_err());
    }

    #[test]
    fn update_artifact_applies_content() {
        // Отдельный артефакт: тесты делят один статик-стор, seed не трогаем.
        {
            let mut store = store().lock().unwrap();
            store.artifacts.insert(
                ArtifactId::new("art-edit"),
                Artifact {
                    id: ArtifactId::new("art-edit"),
                    kind: ArtifactKind::Document,
                    title: "Правимый".to_string(),
                    description: None,
                    mime_type: Some("text/markdown".to_string()),
                    content: Some("# Старое".to_string()),
                    size_bytes: Some(8),
                    created_at: Utc::now(),
                    created_by: None,
                    current_version: ArtifactVersionId::new("v1"),
                    versions: vec![],
                    agent_task_id: None,
                    task_id: None,
                    workspace_id: None,
                    review_state: ArtifactReviewState::Pending,
                },
            );
        }
        let cmd = UpdateArtifactCommand {
            artifact_id: ArtifactId::new("art-edit"),
            title: None,
            description: None,
            content: Some("# Правка".to_string()),
        };
        let updated = block_on(update_artifact_via(&app_state(), cmd)).unwrap();
        assert_eq!(updated.content.as_deref(), Some("# Правка"));
    }

    #[test]
    fn seeded_task_lists_are_non_empty() {
        assert!(!block_on(list_agent_tasks_via(&app_state())).unwrap().is_empty());
        assert!(!block_on(list_agent_activity_via(&app_state())).unwrap().is_empty());
    }
}

/// Загрузка файла для вложения к сообщению агента: создаёт артефакт на сервере
/// (текст — как есть, бинарный — base64) и возвращает его для чипа вложения.
#[tauri::command(rename_all = "snake_case")]
pub async fn upload_chat_attachment(
    state: State<'_, AppState>,
    name: String,
    data_base64: String,
) -> Result<Artifact, String> {
    use base64::Engine as _;
    let bytes = base64::engine::general_purpose::STANDARD
        .decode(data_base64.as_bytes())
        .map_err(|error| format!("file could not be read: {error}"))?;
    if bytes.len() > 4 << 20 {
        return Err("file is too large (4 MB max)".into());
    }
    let (content, mime_type) = match String::from_utf8(bytes.clone()) {
        Ok(text) => (text, guess_mime(&name).to_string()),
        Err(_) => (
            base64::engine::general_purpose::STANDARD.encode(&bytes),
            "application/octet-stream-base64".to_string(),
        ),
    };
    let title = name.clone();
    if let Some(api) = server::api(&state) {
        match api.create_artifact(&title, "", &content, &mime_type).await {
            Ok(artifact) => return Ok(artifact),
            Err(error) if error.is_recoverable() => server::mark_unavailable(&state, &error),
            Err(error) => return Err(error.to_string()),
        }
    }
    // Без сервера — артефакт сессии: вложение уходит в сообщение, артефакт
    // будет создан при первой синхронизации.
    let now = Utc::now();
    Ok(Artifact {
        id: ArtifactId::new(format!("art-local-{}", now.timestamp_millis())),
        kind: ArtifactKind::Document,
        title,
        description: None,
        mime_type: Some(mime_type),
        content: Some(content),
        size_bytes: Some(bytes.len() as u64),
        created_at: now,
        created_by: None,
        current_version: ArtifactVersionId::new("v1"),
        versions: vec![ArtifactVersion {
            id: ArtifactVersionId::new("v1"),
            version: 1,
            content_hash: None,
            uri: None,
            summary: None,
            content: None,
            status: None,
            created_at: now,
        }],
        agent_task_id: None,
        task_id: None,
        workspace_id: None,
        review_state: ArtifactReviewState::Pending,
    })
}

fn guess_mime(name: &str) -> &'static str {
    let lower = name.to_ascii_lowercase();
    match lower.rsplit('.').next().unwrap_or("") {
        "md" => "text/markdown",
        "txt" | "log" | "rs" | "go" | "ts" | "tsx" | "js" | "py" | "sh" | "yaml" | "yml" => "text/plain",
        "json" => "application/json",
        "csv" => "text/csv",
        "png" => "image/png",
        "jpg" | "jpeg" => "image/jpeg",
        "pdf" => "application/pdf",
        _ => "application/octet-stream",
    }
}

/// Сохранение файла артефакта в «Загрузки» (P1 просмотрщик: «скачать»).
/// Данные приходят base64: текст — utf-8, бинарные вложения — как есть.
/// Возвращает путь сохранённого файла.
#[tauri::command(rename_all = "snake_case")]
pub async fn save_artifact_file(
    app: tauri::AppHandle,
    name: String,
    data_base64: String,
) -> Result<String, String> {
    use base64::Engine as _;
    let bytes = base64::engine::general_purpose::STANDARD
        .decode(data_base64.as_bytes())
        .map_err(|error| format!("file could not be decoded: {error}"))?;
    let safe_name = name.rsplit(['/', '\\']).next().unwrap_or("").trim();
    if safe_name.is_empty() || safe_name == "." || safe_name == ".." {
        return Err("invalid file name".into());
    }
    let dir = app.path().download_dir().map_err(|error| error.to_string())?;
    std::fs::create_dir_all(&dir).map_err(|error| error.to_string())?;
    // Имя занято — следующий свободный суффикс: файл-1.md, файл-2.md, …
    let (stem, ext) = match safe_name.rsplit_once('.') {
        Some((stem, ext)) if stem != "" => (stem, Some(ext)),
        _ => (safe_name, None),
    };
    let mut path = dir.join(safe_name);
    let mut counter = 1;
    while path.exists() {
        path = match ext {
            Some(ext) => dir.join(format!("{stem}-{counter}.{ext}")),
            None => dir.join(format!("{stem}-{counter}")),
        };
        counter += 1;
    }
    std::fs::write(&path, &bytes).map_err(|error| error.to_string())?;
    Ok(path.to_string_lossy().into_owned())
}
