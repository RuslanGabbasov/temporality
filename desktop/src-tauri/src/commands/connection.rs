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
use desktop_core::state::MutationExecutor;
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
    // Непринятые сервером изменения видны пользователю: числом и причиной
    // последнего отказа. Раньше они молча оседали в логе, и единственным
    // следом была растущая цифра «Ожидает синхронизации».
    let outcome = state.core.state_sync.last_reconcile_outcome();
    snapshot.rejected_mutations = (outcome.rejected.len() + outcome.conflicts.len()) as u32;
    snapshot.sync_error = outcome
        .rejected
        .first()
        .or_else(|| outcome.conflicts.first())
        .map(|conflict| conflict.message.clone());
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
    // Очередь не должна ждать переподключения: пока она непуста, пробуем
    // разобрать её на каждом опросе состояния (§16.3).
    if snapshot.queued_mutations > 0 {
        drain_offline_queue(&state.core);
    }
    Ok(snapshot)
}

/// Клиент API как исполнитель offline-очереди: очередь применяет изменения
/// через тот же клиент, что и обычные команды.
fn mutation_executor(api: Option<&Arc<desktop_core::serverapi::ServerApiClient>>) -> Option<&dyn MutationExecutor> {
    api.map(|client| client.as_ref() as &dyn MutationExecutor)
}

/// «Синхронизировать сейчас» (§16.3): ручной разбор очереди и сброс списка
/// непринятых изменений, которые пользователь уже увидел.
#[tauri::command(rename_all = "snake_case")]
pub async fn sync_now(state: State<'_, AppState>) -> Result<DiagnosticsSnapshot, String> {
    let core = Arc::clone(&state.core);
    let api = core.server_api.read().ok().and_then(|guard| guard.clone());
    let outcome = core.sync_runner.drain(mutation_executor(api.as_ref())).await;
    core.state_sync.clear_reconcile_outcome();
    if let Some(outcome) = outcome {
        tracing::info!(
            "manual sync: applied={} rejected={} deferred={}",
            outcome.applied.len(),
            outcome.rejected.len(),
            outcome.deferred
        );
    }
    let mut snapshot = state.core.diagnostics.snapshot();
    snapshot.queued_mutations = state.core.state_sync.queued_mutations();
    snapshot.rejected_mutations = 0;
    snapshot.auth_state = state
        .core
        .auth_state
        .read()
        .map(|auth| auth.clone())
        .unwrap_or_else(|_| "unconfigured".to_string());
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
    // Тик разбора offline-очереди: заводится один раз на приложение.
    ensure_sync_tick(&state.core);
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
                node: node.clone(),
                attestation: "temporality-desktop".to_string(),
            })
            .await;
        // Узел жив, пока о себе напоминает. Ядро читает heartbeat и через две
        // минуты тишины помечает узел недоступным — без этого цикла локальный
        // исполнитель всегда был «unavailable» вскоре после подключения.
        spawn_node_heartbeat(Arc::clone(&core), Arc::clone(&api), node.id.clone());
    });
}

/// Как часто подтверждать узел. Ядро считает узел недоступным после двух
/// минут тишины, поэтому напоминаем чаще — с запасом на потерю запроса.
const NODE_HEARTBEAT_INTERVAL: std::time::Duration = std::time::Duration::from_secs(45);

/// Подтверждает узел, пока приложение подключено к серверу.
///
/// Раньше клиент регистрировал узел один раз при подключении и больше о себе
/// не напоминал. Ядро честно читало «давно не выходил на связь» и показывало
/// локальный исполнитель как недоступный — то есть по умолчанию он таким и
/// был, хотя машина работала и приложение было открыто.
fn spawn_node_heartbeat(
    core: Arc<CoreServices>,
    api: Arc<desktop_core::serverapi::ServerApiClient>,
    node_id: protocol::ids::ExecutionNodeId,
) {
    tauri::async_runtime::spawn(async move {
        loop {
            tokio::time::sleep(NODE_HEARTBEAT_INTERVAL).await;
            if core.connection.status() != desktop_core::connection::ConnectionStatus::Connected {
                break;
            }
            let body = serde_json::json!({
                "connection_state": "connected",
                "last_seen_at": chrono::Utc::now().to_rfc3339(),
            });
            if api.node_heartbeat(node_id.as_str(), &body).await.is_err() {
                // Пропущенное подтверждение не беда: следующее через 45 секунд.
                // Цикл прерывается только когда соединение закрыто.
                tracing::debug!("node heartbeat failed, will retry");
            }
        }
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
                    // Запрос локального инструмента — повод разбудить
                    // автоисполнитель немедленно. Иначе узел узнавал о нём
                    // только очередным опросом (раз в 5 секунд), и каждая
                    // локальная операция агента добавляла эти секунды.
                    if server_message_requests_local_tool(&message) {
                        if let Some(state) = app.try_state::<AppState>() {
                            state.tool_request_wake.notify_one();
                        }
                    }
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
                    // Соединение восстановлено — повод разобрать очередь.
                    // Это лишь ОДИН из поводов: раньше он был единственным, и
                    // без переподключения очередь не пустела никогда.
                    drain_offline_queue(&core);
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

/// Просит ли это сообщение сервера локальный инструмент (§5.2). Ядро эмитит
/// `tool.requested` при создании Tool Request и `tool.authorized` после
/// авторизации — оба означают, что узел может начинать исполнение прямо
/// сейчас, без ожидания очередного опроса.
fn server_message_requests_local_tool(message: &ServerMessage) -> bool {
    let ServerMessage::Events(batch) = message else {
        return false;
    };
    batch.events.iter().any(|event| {
        matches!(
            event.event_type.as_str(),
            "tool.requested" | "tool.authorized" | "tool.request.created"
        )
    })
}

/// Восстановление соединения (§18.3): offline-очередь сверяется с сервером,
/// конфликтующие изменения остаются в [`desktop_core::state::ReconcileOutcome::conflicts`].
///
/// Разбор больше не привязан к моменту перехода в `Connected`: именно из-за
/// этой привязки счётчик «Ожидает синхронизации» только рос. Очередь
/// разбирается на каждом из поводов — соединение, успешный запрос к серверу,
/// постановка изменения, опрос состояния и периодический тик.
pub fn drain_offline_queue(core: &Arc<CoreServices>) {
    let api = core.server_api.read().ok().and_then(|guard| guard.clone());
    let runner = Arc::clone(&core.sync_runner);
    let state_sync = Arc::clone(&core.state_sync);
    let diagnostics = Arc::clone(&core.diagnostics);
    // Хук успешного запроса вызывается изнутри HTTP-вызова: уводить разбор в
    // отдельную задачу обязательно, иначе reconcile мог бы встать поперёк
    // собственного запроса.
    tauri::async_runtime::spawn(async move {
        let Some(outcome) = runner.drain(mutation_executor(api.as_ref())).await else {
            return;
        };
        // Исход уже записан в StateSync (его читает индикатор) — здесь только
        // диагностика в лог и актуальная глубина очереди.
        diagnostics.record_queued_mutations(state_sync.queued_mutations());
        if !outcome.rejected.is_empty() || !outcome.conflicts.is_empty() {
            tracing::warn!(
                "offline queue: rejected={} conflicts={} applied={} deferred={}",
                outcome.rejected.len(),
                outcome.conflicts.len(),
                outcome.applied.len(),
                outcome.deferred
            );
        }
    });
}

/// Фоновый тик: пока очередь непуста, пробуем разобрать её, даже если ни один
/// из явных поводов не случился. Один тик на приложение.
pub fn ensure_sync_tick(core: &Arc<CoreServices>) {
    if core.sync_tick_started.swap(true, Ordering::SeqCst) {
        return;
    }
    let core = Arc::clone(core);
    tauri::async_runtime::spawn(async move {
        loop {
            tokio::time::sleep(core.sync_runner.retry_interval()).await;
            if core.sync_runner.has_work() {
                drain_offline_queue(&core);
            }
        }
    });
}
