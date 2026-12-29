//! Команды Local Runtime (S5, §10): узлы, сессии, исполнение Tool Request со
//! стримом в UI (`desktop://server-message`, ServerMessage::ExecutionStream).
//!
//! Исполнение локальное (клиент — исполнительный узел, §10.2); результат уходит
//! на сервер (`POST /v1/desktop/tool-requests/{id}/result`), недоступный сервер
//! не блокирует UI — результат ставится в offline-очередь (§16.3).

use std::sync::Arc;

use chrono::Utc;
use tauri::{AppHandle, Emitter, Manager, State};

use desktop_core::serverapi::ServerApiClient;
use desktop_core::state::{QueuedMutation, StateSync};
use localruntime::HumanDecision;
use protocol::api::SubmitToolResultCommand;
use protocol::events::{ExecutionStreamChunk, ServerMessage};
use protocol::execution::{ExecutionNode, ExecutionSession, ToolRequest, ToolRequestStatus, ToolResult};
use protocol::ids::ToolRequestId;

use crate::commands::server;
use crate::state::AppState;

pub const SERVER_MESSAGE_EVENT: &str = "desktop://server-message";

/// Обрезка длинных строк для карточки/уведомления (стиль local_tool_detail).
fn clip_text(text: &str, max: usize) -> String {
    if text.chars().count() <= max {
        return text.to_string();
    }
    format!("{}…", text.chars().take(max).collect::<String>())
}

/// Основания классификации риска для карточки HITL: «kind: detail» с капами —
/// контекст карточки не должен превращаться в простыню.
fn risk_reasons(assessment: &supervision::risk::RiskAssessment) -> Vec<String> {
    assessment
        .reasons
        .iter()
        .take(6)
        .map(|reason| clip_text(&format!("{}: {}", reason.kind, reason.detail), 140))
        .collect()
}

#[tauri::command]
pub async fn list_execution_nodes(state: State<'_, AppState>) -> Result<Vec<ExecutionNode>, String> {
    let local = state.runtime.node();
    if let Some(api) = server::api(&state) {
        match api.list_nodes().await {
            Ok(mut nodes) => {
                // Локальная машина — первая. Раньше она дописывалась в конец, и
                // интерфейс, который берёт первый узел списка, показывал чужую
                // запись из реестра — обычно протухшую, потому что heartbeat
                // никто не слал. Здесь своя машина, и именно её состояние
                // человек и хочет видеть в карточке «Локальный исполнитель».
                nodes.retain(|node| node.id != local.id);
                nodes.insert(0, local);
                return Ok(nodes);
            }
            Err(error) if error.is_recoverable() => server::mark_unavailable(&state, &error),
            Err(error) => return Err(error.to_string()),
        }
    }
    Ok(vec![local])
}

#[tauri::command]
pub async fn list_execution_sessions(state: State<'_, AppState>) -> Result<Vec<ExecutionSession>, String> {
    let mut sessions = state.core.state_sync.snapshot().execution_sessions;
    for session in state.runtime.sessions() {
        match sessions.iter_mut().find(|existing| existing.id == session.id) {
            Some(slot) => *slot = session,
            None => sessions.push(session),
        }
    }
    Ok(sessions)
}

/// Исполнение Tool Request: локальная политика проверяется повторно до запуска,
/// поток stdout/stderr и статусы пробрасываются в UI чанками `execution_stream`;
/// завершённый результат уходит на сервер (best-effort / offline-очередь).
#[tauri::command]
pub async fn execute_tool_request(
    app: AppHandle,
    state: State<'_, AppState>,
    request: ToolRequest,
    human_decision: Option<String>,
) -> Result<ExecutionSession, String> {
    let runtime = Arc::clone(&state.runtime);
    let human = match human_decision.as_deref() {
        Some("approve") => Some(HumanDecision::approve("desktop-user")),
        Some("reject") => Some(HumanDecision::reject("desktop-user")),
        _ => None,
    };
    let (tx, rx) = tokio::sync::mpsc::channel::<ExecutionStreamChunk>(512);
    let session = runtime
        .begin_execution(request.clone(), human, tx)
        .map_err(|e| e.to_string())?;
    watch_execution(&app, &state, request.clone(), rx);
    Ok(session)
}

/// Наблюдение за исполнением: поток в UI, терминальный результат — на сервер;
/// запрос, требующий решения человека (§5.2 шаг 5), уходит в awaiting_human —
/// сервер поднимает карточку разрешения в диалоге, а центр уведомлений и
/// нативное уведомление доносят до пользователя, что решение ожидается.
fn watch_execution(
    app: &AppHandle,
    state: &State<'_, AppState>,
    request: ToolRequest,
    mut rx: tokio::sync::mpsc::Receiver<ExecutionStreamChunk>,
) {
    let runtime = Arc::clone(&state.runtime);
    let api = server::api(state);
    let state_sync = Arc::clone(&state.core.state_sync);
    let app = app.clone();
    tauri::async_runtime::spawn(async move {
        while let Some(chunk) = rx.recv().await {
            let message = ServerMessage::ExecutionStream(chunk);
            let _ = app.emit(SERVER_MESSAGE_EVENT, serde_json::json!({ "message": message }));
        }
        let request_id = request.request_id.as_str().to_string();
        let finished = runtime
            .sessions()
            .into_iter()
            .find(|session| session.request_id.as_str() == request_id);
        if matches!(finished.as_ref().map(|s| s.status), Some(ToolRequestStatus::AwaitingHuman)) {
            // Опасная операция остановлена до решения пользователя: класс
            // Attention — нативно по умолчанию (§13; DND, per-origin и
            // дедупликация решает dispatch). Оценка риска супервайзера едет
            // вместе с запросом — в уведомление и в карточку HITL (§5.2 шаг 5).
            let assessment = supervision::risk::classify(&request);
            let state = app.state::<AppState>();
            if let Ok(mut store) = state.notifications.write() {
                crate::notifications::dispatch(
                    &mut store,
                    crate::notifications::awaiting_human_event(&request, &assessment),
                    Utc::now(),
                );
            }
            if let Some(api) = api {
                let body = serde_json::json!({
                    "stream": "status",
                    "chunk": "awaiting_human",
                    "risk": {
                        "level": assessment.level.as_str(),
                        "flags": assessment.flags,
                        "reasons": risk_reasons(&assessment),
                    },
                });
                if let Err(error) = api.stream_tool_request(&request_id, &body).await {
                    tracing::warn!("awaiting_human status report failed: {error}");
                }
            }
            return;
        }
        // Полный результат рантайма: вывод после Result Inspection, exit_code,
        // редакции (§5.2 шаги 7–8) — раньше они отбрасывались, и агент
        // получал пустой ответ при «успехе» и безмолвный «failed» при ошибке.
        let result = runtime.record(&request_id).and_then(|record| record.result);
        submit_result(api, state_sync, request_id, finished.map(|session| session.status), result);
    });
}

/// Автоисполнение запросов локального узла (§5.2 плана UX): узел сам
/// подхватывает запросы в статусе authorized — агенту не нужен ручной
/// переход в Execution Panel. Запрос после approve пользователя
/// возвращается в authorized и выполняется повторно с решением.
pub fn spawn_auto_executor(app: AppHandle) {
    tauri::async_runtime::spawn(async move {
        let mut attempted: std::collections::HashSet<String> = std::collections::HashSet::new();
        loop {
            // Ждём либо сигнала о новом tool request (событие ядра), либо
            // очередного опроса как страховки. Раньше здесь был слепой сон в
            // 5 секунд: каждая локальная операция агента ждала в среднем 2,5
            // секунды, прежде чем узел вообще о ней узнавал, и ход из двадцати
            // вызовов терял на этом около минуты.
            let wake = app
                .try_state::<AppState>()
                .map(|state| Arc::clone(&state.tool_request_wake));
            match wake {
                Some(notify) => {
                    tokio::select! {
                        _ = notify.notified() => {}
                        _ = tokio::time::sleep(std::time::Duration::from_secs(5)) => {}
                    }
                }
                None => tokio::time::sleep(std::time::Duration::from_secs(5)).await,
            }
            let state = app.state::<AppState>();
            let Some(api) = server::api(&state) else { continue };
            let node_id = state.runtime.node().id.as_str().to_string();
            let views = match api.list_tool_request_views().await {
                Ok(views) => views,
                Err(error) => {
                    if error.is_recoverable() {
                        server::mark_unavailable(&state, &error);
                    }
                    continue;
                }
            };
            for view in views {
                if view.request.node_id.as_str() != node_id {
                    continue;
                }
                let request_id = view.request.request_id.as_str().to_string();
                match view.status.as_str() {
                    "authorized" => {
                        // Повторный запуск после approve несёт решение человека.
                        let fresh = attempted.insert(request_id.clone());
                        let approved = !fresh;
                        if fresh {
                            // Первый sighting в authorized — автоисполнение начнётся
                            // прямо сейчас: опасная операция на машине пользователя
                            // попадает в центр уведомлений и нативно (§13; DND,
                            // per-origin и дедупликация решает dispatch).
                            if crate::notifications::is_local_execution_tool(view.request.tool_id.as_str()) {
                                if let Ok(mut store) = state.notifications.write() {
                                    crate::notifications::dispatch(
                                        &mut store,
                                        crate::notifications::local_tool_event(&view.request),
                                        Utc::now(),
                                    );
                                }
                            }
                        }
                        let human = approved.then(|| HumanDecision::approve("desktop-user"));
                        let runtime = Arc::clone(&state.runtime);
                        let (tx, rx) = tokio::sync::mpsc::channel::<ExecutionStreamChunk>(512);
                        if runtime.begin_execution(view.request.clone(), human, tx).is_ok() {
                            watch_execution(&app, &state, view.request.clone(), rx);
                        }
                    }
                    "awaiting_human" | "running" | "pending" => {}
                    _ => {
                        attempted.remove(&request_id);
                    }
                }
            }
        }
    });
}

/// Отправка результата инструмента на сервер; offline — в очередь (§16.3).
fn submit_result(
    api: Option<Arc<ServerApiClient>>,
    state_sync: Arc<StateSync>,
    request_id: String,
    session_status: Option<ToolRequestStatus>,
    result: Option<ToolResult>,
) {
    let Some(api) = api else {
        return;
    };
    tauri::async_runtime::spawn(async move {
        // Запасной путь без записи рантайма (рестарт посреди исполнения):
        // статус сессии — единственное достоверно известное.
        let fallback_status = match session_status {
            Some(ToolRequestStatus::Completed) => ToolRequestStatus::Completed,
            Some(ToolRequestStatus::Failed | ToolRequestStatus::Cancelled | ToolRequestStatus::Denied) => {
                ToolRequestStatus::Failed
            }
            _ => ToolRequestStatus::Completed,
        };
        let mut result = result.unwrap_or_else(|| ToolResult {
            request_id: ToolRequestId::new(request_id.clone()),
            status: fallback_status,
            exit_code: None,
            output: None,
            output_truncated: None,
            result_data: None,
            redactions: Vec::new(),
            provenance: None,
            finished_at: Utc::now(),
        });
        // Статус результата сохраняется как есть: denied/cancelled несут
        // агенту причину («denied by policy», §5.2 шаг 8). Старый сервер
        // принимает только completed | failed — на его отказ деградируем
        // в failed (причина остаётся в выводе).
        result.request_id = ToolRequestId::new(request_id.clone());
        let mut cmd = SubmitToolResultCommand { result };
        let mut outcome = api.submit_tool_result(&cmd).await;
        if let Err(error) = &outcome {
            if !error.is_offline()
                && !matches!(
                    cmd.result.status,
                    ToolRequestStatus::Completed | ToolRequestStatus::Failed
                )
            {
                cmd.result.status = ToolRequestStatus::Failed;
                outcome = api.submit_tool_result(&cmd).await;
            }
        }
        match outcome {
            Ok(()) => {}
            Err(error) if error.is_offline() => {
                let _ = state_sync.enqueue_mutation(QueuedMutation::new(
                    "tool_result",
                    request_id,
                    "results.submit",
                    serde_json::to_value(&cmd.result).unwrap_or_default(),
                ));
            }
            Err(error) => tracing::warn!("tool result submit failed: {error}"),
        }
    });
}

/// Немедленная остановка операции (§17.2); сервер ставится в известность best-effort.
#[tauri::command]
pub async fn cancel_tool_request(
    state: State<'_, AppState>,
    request_id: String,
) -> Result<(), String> {
    if let Some(api) = server::api(&state) {
        match api.cancel_tool_request(&request_id).await {
            Ok(()) | Err(desktop_core::serverapi::ServerApiError::NotFound(_)) => {}
            Err(error) if error.is_recoverable() => {
                server::mark_unavailable(&state, &error);
                if error.is_offline() {
                    server::enqueue(
                        &state,
                        "tool_requests.cancel",
                        "tool_request",
                        request_id.clone(),
                        serde_json::json!({ "request_id": request_id }),
                    );
                }
            }
            Err(error) => tracing::warn!("tool request cancel failed: {error}"),
        }
    }
    if state.runtime.cancel(&request_id) {
        Ok(())
    } else {
        Err(format!("активная операция не найдена: {request_id}"))
    }
}
