//! Команды Local Runtime (S5, §10): узлы, сессии, исполнение Tool Request со
//! стримом в UI (`desktop://server-message`, ServerMessage::ExecutionStream).
//!
//! Исполнение локальное (клиент — исполнительный узел, §10.2); результат уходит
//! на сервер (`POST /v1/desktop/tool-requests/{id}/result`), недоступный сервер
//! не блокирует UI — результат ставится в offline-очередь (§16.3).

use std::sync::Arc;

use chrono::Utc;
use tauri::{AppHandle, Emitter, State};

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

#[tauri::command]
pub async fn list_execution_nodes(state: State<'_, AppState>) -> Result<Vec<ExecutionNode>, String> {
    let local = state.runtime.node();
    if let Some(api) = server::api(&state) {
        match api.list_nodes().await {
            Ok(mut nodes) => {
                if !nodes.iter().any(|node| node.id == local.id) {
                    nodes.push(local);
                }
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
    let (tx, mut rx) = tokio::sync::mpsc::channel::<ExecutionStreamChunk>(512);
    let runtime_for_result = Arc::clone(&runtime);
    let session = runtime
        .begin_execution(request.clone(), human, tx)
        .map_err(|e| e.to_string())?;
    let api = server::api(&state);
    let state_sync = Arc::clone(&state.core.state_sync);
    let request_id = request.request_id.as_str().to_string();
    tauri::async_runtime::spawn(async move {
        while let Some(chunk) = rx.recv().await {
            let message = ServerMessage::ExecutionStream(chunk);
            let _ = app.emit(SERVER_MESSAGE_EVENT, serde_json::json!({ "message": message }));
        }
        let finished = runtime_for_result
            .sessions()
            .into_iter()
            .find(|session| session.request_id.as_str() == request_id);
        submit_result(api, state_sync, request_id, finished);
    });
    Ok(session)
}

/// Отправка результата инструмента на сервер; offline — в очередь (§16.3).
fn submit_result(
    api: Option<Arc<ServerApiClient>>,
    state_sync: Arc<StateSync>,
    request_id: String,
    finished: Option<ExecutionSession>,
) {
    let Some(api) = api else {
        return;
    };
    tauri::async_runtime::spawn(async move {
        let finished_at = finished
            .as_ref()
            .and_then(|session| session.finished_at)
            .unwrap_or_else(Utc::now);
        // Сервер принимает только терминальные статусы результата: completed | failed.
        let status = match finished.map(|session| session.status) {
            Some(ToolRequestStatus::Completed) => ToolRequestStatus::Completed,
            Some(ToolRequestStatus::Failed) | Some(ToolRequestStatus::Cancelled) => ToolRequestStatus::Failed,
            _ => ToolRequestStatus::Completed,
        };
        let cmd = SubmitToolResultCommand {
            result: ToolResult {
                request_id: ToolRequestId::new(request_id.clone()),
                status,
                exit_code: None,
                output: None,
                output_truncated: None,
                result_data: None,
                redactions: Vec::new(),
                provenance: None,
                finished_at,
            },
        };
        match api.submit_tool_result(&cmd).await {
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
