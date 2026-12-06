//! Команды Connection Manager (S1): статус, профиль, подключение, обмен сообщениями протокола.
//!
//! События Core пробрасываются в UI через `desktop://server-message` с payload `{ message }`.

use std::sync::atomic::Ordering;
use std::sync::Arc;

use chrono::Utc;
use desktop_core::auth::ServerProfile;
use desktop_core::connection::{ConnectionConfig, ConnectionStatus, CoreEvent};
use desktop_core::diagnostics::DiagnosticsSnapshot;
use desktop_core::http::{HttpClient, HttpMutationExecutor};
use protocol::{ClientMessage, ServerMessage};
use serde::Serialize;
use tauri::{AppHandle, Emitter, State};
use tokio::sync::broadcast;

use crate::state::{AppState, CoreServices};

/// Payload события `desktop://server-message` (контракт `ui/src/api/client.ts`).
#[derive(Clone, Serialize)]
pub struct Payload {
    pub message: ServerMessage,
}

#[tauri::command(rename_all = "snake_case")]
pub fn get_connection_status(state: State<'_, AppState>) -> Result<DiagnosticsSnapshot, String> {
    let mut snapshot = state.core.diagnostics.snapshot();
    snapshot.queued_mutations = state.core.state_sync.queued_mutations();
    Ok(snapshot)
}

#[tauri::command(rename_all = "snake_case")]
pub fn get_server_profile(state: State<'_, AppState>) -> Result<Option<ServerProfile>, String> {
    Ok(state.core.profile.read().map_err(|e| e.to_string())?.clone())
}

#[tauri::command(rename_all = "snake_case")]
pub async fn connect_server(
    app: AppHandle,
    state: State<'_, AppState>,
    profile: ServerProfile,
) -> Result<(), String> {
    ensure_forwarder(&app, &state.core);

    let mut config = ConnectionConfig::new(profile.base_url.clone(), state.client_id.clone());
    if let Ok(Some(credentials)) = state.core.vault.load(&profile.id) {
        if credentials.is_valid(Utc::now()) {
            config.access_token = Some(credentials.access_token);
        }
    }

    *state.core.profile.write().map_err(|e| e.to_string())? = Some(profile);
    state.core.connection.connect(config).await.map_err(|e| e.to_string())
}

#[tauri::command(rename_all = "snake_case")]
pub async fn disconnect_server(state: State<'_, AppState>) -> Result<(), String> {
    state.core.connection.disconnect().await;
    Ok(())
}

#[tauri::command(rename_all = "snake_case")]
pub fn send_protocol_message(state: State<'_, AppState>, msg: ClientMessage) -> Result<(), String> {
    state.core.connection.send(msg).map_err(|e| e.to_string())
}

/// Проброс сообщений сервера (и событий транспорта) в UI; запускается один раз.
fn ensure_forwarder(app: &AppHandle, core: &Arc<CoreServices>) {
    if core.forwarder_started.swap(true, Ordering::SeqCst) {
        return;
    }
    let mut events: broadcast::Receiver<CoreEvent> = core.connection.subscribe();
    let app = app.clone();
    let core = Arc::clone(core);
    tauri::async_runtime::spawn(async move {
        loop {
            match events.recv().await {
                Ok(CoreEvent::Message(message)) => {
                    let _ = app.emit("desktop://server-message", Payload { message });
                    mirror_event_cursor(&core);
                }
                Ok(CoreEvent::Snapshot(snapshot)) => {
                    if let Some(cursor) = snapshot.event_cursor {
                        core.state_sync.set_event_cursor(Some(cursor));
                    }
                }
                Ok(CoreEvent::Gap { to_cursor, .. }) => {
                    core.state_sync.set_event_cursor(Some(to_cursor));
                }
                Ok(CoreEvent::Status(ConnectionStatus::Connected)) => {
                    recover_offline_queue(&core);
                }
                Ok(_) => {}
                Err(broadcast::error::RecvError::Lagged(_)) => continue,
                Err(broadcast::error::RecvError::Closed) => break,
            }
        }
    });
}

fn mirror_event_cursor(core: &Arc<CoreServices>) {
    if let Some(cursor) = core.connection.router().cursor() {
        core.state_sync.set_event_cursor(Some(cursor));
    }
}

/// Восстановление соединения (§18.3): offline-очередь сверяется с сервером,
/// конфликтующие изменения остаются в [`desktop_core::state::ReconcileOutcome::conflicts`].
fn recover_offline_queue(core: &Arc<CoreServices>) {
    if !core.state_sync.pending_recovery() {
        return;
    }
    let (base_url, token) = {
        let Ok(profile) = core.profile.read() else {
            return;
        };
        let Some(profile) = profile.as_ref() else {
            return;
        };
        let token = core
            .vault
            .load(&profile.id)
            .ok()
            .flatten()
            .filter(|credentials| credentials.is_valid(Utc::now()))
            .map(|credentials| credentials.access_token);
        (profile.base_url.clone(), token)
    };
    let Ok(http) = HttpClient::new(&base_url) else {
        return;
    };
    let executor = HttpMutationExecutor::new(Arc::new(http.with_token(token)));
    let state_sync = Arc::clone(&core.state_sync);
    tauri::async_runtime::spawn(async move {
        let outcome = state_sync.connection_restored(&executor).await;
        if !outcome.conflicts.is_empty() {
            tracing::warn!("offline queue conflicts after reconnect: {}", outcome.conflicts.len());
        }
    });
}
