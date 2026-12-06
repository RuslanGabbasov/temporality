//! Команды Local Runtime (S5, §10): узлы, сессии, исполнение Tool Request со
//! стримом в UI (`desktop://server-message`, ServerMessage::ExecutionStream).

use std::sync::Arc;

use tauri::{AppHandle, Emitter, State};

use localruntime::HumanDecision;
use protocol::events::{ExecutionStreamChunk, ServerMessage};
use protocol::execution::{ExecutionNode, ExecutionSession, ToolRequest};

use crate::state::AppState;

pub const SERVER_MESSAGE_EVENT: &str = "desktop://server-message";

#[tauri::command]
pub fn list_execution_nodes(state: State<'_, AppState>) -> Result<Vec<ExecutionNode>, String> {
    Ok(vec![state.runtime.node()])
}

#[tauri::command]
pub fn list_execution_sessions(state: State<'_, AppState>) -> Result<Vec<ExecutionSession>, String> {
    Ok(state.runtime.sessions())
}

/// Исполнение Tool Request: локальная политика проверяется повторно до запуска,
/// поток stdout/stderr и статусы пробрасываются в UI чанками `execution_stream`.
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
    let session = runtime
        .begin_execution(request, human, tx)
        .map_err(|e| e.to_string())?;
    tauri::async_runtime::spawn(async move {
        while let Some(chunk) = rx.recv().await {
            let message = ServerMessage::ExecutionStream(chunk);
            let _ = app.emit(SERVER_MESSAGE_EVENT, serde_json::json!({ "message": message }));
        }
    });
    Ok(session)
}

/// Немедленная остановка операции (§17.2).
#[tauri::command]
pub async fn cancel_tool_request(
    state: State<'_, AppState>,
    request_id: String,
) -> Result<(), String> {
    if state.runtime.cancel(&request_id) {
        Ok(())
    } else {
        Err(format!("активная операция не найдена: {request_id}"))
    }
}
