//! Команды Connection Manager (S1): статус, профиль, подключение, обмен сообщениями протокола.
//!
//! События Core пробрасываются в UI через `desktop://server-message` с payload `{ message }`.
//! При подключении сервер конфигурируется как API-клиент (server-first команды),
//! запрашивается начальный снимок состояния и восстанавливается offline-очередь (§16.3).

use std::sync::atomic::Ordering;
use std::sync::Arc;

use chrono::Utc;
use desktop_core::auth::ServerProfile;
use desktop_core::connection::{ConnectionConfig, ConnectionStatus, CoreEvent};
use desktop_core::diagnostics::DiagnosticsSnapshot;
use protocol::api::RegisterNodeCommand;
use protocol::{ClientMessage, ExecutionNode, ServerMessage};
use serde::Serialize;
use tauri::{AppHandle, Emitter, Manager, State};
use tokio::sync::broadcast;

use crate::commands::server;
use crate::state::{AppState, CoreServices};

/// Payload события `desktop://server-message` (контракт `ui/src/api/client.ts`).
#[derive(Clone, Serialize)]
pub struct Payload {
    pub message: ServerMessage,
}

/// Событие «снимок состояния применён» (§16.3): списки из State Sync
/// (проекты, агенты) обязаны перечитаться после загрузки bootstrap-снимка.
/// Фаза подключения не годится как сигнал: она наступает при рукопожатии WS,
/// раньше, чем доезжает HTTP-снимок — и списки, прочитанные в этом окне,
/// оставались пустыми до перезапуска («пустые списки агентов и проектов»).
pub const STATE_SNAPSHOT_EVENT: &str = "desktop://state-snapshot";

/// Уведомляет UI о применении снимка состояния.
pub fn emit_state_snapshot(app: &AppHandle) {
    #[derive(Clone, Serialize)]
    struct Applied {
        applied: bool,
    }
    let _ = app.emit(STATE_SNAPSHOT_EVENT, Applied { applied: true });
}

#[tauri::command(rename_all = "snake_case")]
pub fn get_connection_status(
    state: State<'_, AppState>,
) -> Result<DiagnosticsSnapshot, String> {
    let mut snapshot = state.core.diagnostics.snapshot();
    snapshot.queued_mutations = state.core.state_sync.queued_mutations();
    snapshot.auth_state = state
        .core
        .auth_state
        .read()
        .map(|auth| auth.clone())
        .unwrap_or_else(|_| "unconfigured".to_string());
    // Индикатор не должен «залипать» (§16.3): пока состояние не подтверждено
    // «connected», запускаем фоновую проверку живости — успех вернёт
    // зелёный, разрыв честно подтвердится «offline».
    if snapshot.connection_state != "connected" && snapshot.connection_state != "unauthenticated" {
        server::probe_health(&state);
    }
    Ok(snapshot)
}

#[tauri::command(rename_all = "snake_case")]
pub fn get_server_profile(state: State<'_, AppState>) -> Result<Option<ServerProfile>, String> {
    Ok(state.core.profile.read().map_err(|e| e.to_string())?.clone())
}

/// Подключает канал событий и забирает начальный снимок после успешной
/// авторизации (login / ввод токена / смена адреса) — без этого индикатор
/// соединения остаётся Offline, хотя API уже доступен.
pub async fn post_auth_connect(
    app: &AppHandle,
    state: &AppState,
    base_url: &str,
    token: Option<String>,
) -> Result<(), String> {
    ensure_forwarder(app, &state.core);
    let mut config = ConnectionConfig::new(base_url.to_string(), state.client_id.clone());
    config.access_token = token.clone();
    // Server-first команды используют тот же адрес и токен, что и WS-сессия.
    let api = server::configure(state, base_url, token.clone())?;
    if let Err(error) = state.core.connection.connect(config).await {
        // Канал событий не критичен для входа: команды работают и без него,
        // а переподключение догонит (прокси может не поддерживать upgrade).
        tracing::warn!("events channel not connected: {error}; retrying in background");
        spawn_connection_retry(app.clone(), base_url.to_string(), token);
    }
    bootstrap_after_connect(app.clone(), &state.core, api, state.runtime.node());
    Ok(())
}

/// Фоновые повторы подключения канала событий с нарастающей паузой.
fn spawn_connection_retry(app: AppHandle, base_url: String, token: Option<String>) {
    tauri::async_runtime::spawn(async move {
        for attempt in 0u32..30 {
            tokio::time::sleep(std::time::Duration::from_secs(5 + u64::from(attempt) * 5)).await;
            let state = app.state::<AppState>();
            let mut config = ConnectionConfig::new(base_url.clone(), state.client_id.clone());
            config.access_token = token.clone();
            if state.core.connection.connect(config).await.is_ok() {
                return;
            }
        }
    });
}

#[tauri::command(rename_all = "snake_case")]
pub async fn connect_server(
    app: AppHandle,
    state: State<'_, AppState>,
    profile: ServerProfile,
) -> Result<(), String> {
    let token = state
        .core
        .vault
        .load(&profile.id)
        .ok()
        .flatten()
        .filter(|credentials| credentials.is_valid(Utc::now()))
        .map(|credentials| credentials.access_token);

    post_auth_connect(&app, &state, &profile.base_url, token).await?;
    *state.core.profile.write().map_err(|error| error.to_string())? = Some(profile);
    Ok(())
}

/// Начальный снимок состояния и регистрация узла после подключения (best-effort).
fn bootstrap_after_connect(
    app: AppHandle,
    core: &Arc<CoreServices>,
    api: Arc<desktop_core::serverapi::ServerApiClient>,
    node: ExecutionNode,
) {
    let core = Arc::clone(core);
    tauri::async_runtime::spawn(async move {
        match api.fetch_state().await {
            Ok(snapshot) => {
                if let Some(cursor) = &snapshot.event_cursor {
                    core.connection.router().set_cursor(cursor.clone());
                    core.state_sync.set_event_cursor(Some(cursor.clone()));
                }
                core.state_sync.replace_snapshot(snapshot);
                // Снимок применился — UI перечитывает списки из State Sync
                // (проекты, агенты), иначе они остаются пустыми (§16.3).
                emit_state_snapshot(&app);
            }
            Err(error) => tracing::warn!("initial state sync failed: {error}"),
        }
        let _ = api
            .register_node(&RegisterNodeCommand {
                node,
                attestation: "temporality-desktop".to_string(),
            })
            .await;
    });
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
                    // Применённый снимок — сигнал UI перечитать списки из
                    // State Sync (§16.3): фаза подключения приходит раньше
                    // снимка и не годится как триггер обновления.
                    emit_state_snapshot(&app);
                }
                Ok(CoreEvent::Gap { to_cursor, .. }) => {
                    core.state_sync.set_event_cursor(Some(to_cursor));
                }
                Ok(CoreEvent::Status(ConnectionStatus::Connected)) => {
                    recover_offline_queue(&core);
                    // Снимок состояния при каждом соединении: экраны (календарь,
                    // задачи) читают его и без снимка остаются пустыми.
                    let resync_core = Arc::clone(&core);
                    tauri::async_runtime::spawn(async move {
                        if let Err(error) = resync_core.connection.resync().await {
                            tracing::warn!("state resync on connect failed: {error}");
                        }
                    });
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
    if !core.state_sync.pending_recovery() && core.state_sync.queued_mutations() == 0 {
        return;
    }
    let Some(api) = core.server_api.read().ok().and_then(|guard| guard.clone()) else {
        return;
    };
    let state_sync = Arc::clone(&core.state_sync);
    tauri::async_runtime::spawn(async move {
        let outcome = state_sync.connection_restored(api.as_ref()).await;
        if !outcome.conflicts.is_empty() {
            tracing::warn!("offline queue conflicts after reconnect: {}", outcome.conflicts.len());
        }
    });
}
