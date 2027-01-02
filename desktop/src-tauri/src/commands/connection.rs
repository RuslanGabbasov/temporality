//! Команды Connection Manager (S1): статус, профиль, подключение, обмен сообщениями протокола.
//!
//! События Core пробрасываются в UI через `desktop://server-message` с payload `{ message }`.
//! При подключении сервер конфигурируется как API-клиент (server-first команды),
//! запрашивается начальный снимок состояния и восстанавливается offline-очередь (§16.3).

use std::sync::atomic::Ordering;
use std::sync::Arc;
use std::time::Duration;

use chrono::Utc;
use desktop_core::auth::ServerProfile;
use desktop_core::connection::{ConnectionConfig, ConnectionStatus, CoreEvent};
use desktop_core::diagnostics::DiagnosticsSnapshot;
use desktop_core::serverapi::{ServerApiClient, ServerApiError};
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
    let ws_connected = match state.core.connection.connect(config).await {
        Ok(()) => true,
        Err(error) => {
            // Канал событий не критичен для входа: команды работают и без него,
            // а переподключение догонит (прокси может не поддерживать upgrade).
            tracing::warn!("events channel not connected: {error}; retrying in background");
            spawn_connection_retry(app.clone(), base_url.to_string(), token);
            false
        }
    };
    // Один цикл heartbeat на приложение: пробуждаем сразу после настройки
    // API/подключения (если узел ещё не зарегистрирован, цикл сам вызовет
    // идемпотентный register_node по 404).
    ensure_node_heartbeat(app.clone(), &state.core);
    state.core.node_heartbeat_wake.notify_one();
    bootstrap_after_connect(app.clone(), &state.core, api, state.runtime.node(), ws_connected);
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
    api: Arc<ServerApiClient>,
    node: ExecutionNode,
    ws_connected: bool,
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
        let registered = register_node_silent(&api, &node).await;
        // Если WS не поднялся (HTTP-only прокси), пробуждаем цикл heartbeat
        // сразу после явной регистрации узла, чтобы не ждать следующий тик.
        if !ws_connected
            && registered
            && core.connection.status() != ConnectionStatus::Disconnected
        {
            core.node_heartbeat_wake.notify_one();
        }
    });
}

/// Как часто подтверждать узел. Ядро считает узел недоступным после двух
/// минут тишины, поэтому напоминаем чаще — с запасом на потерю запроса.
const NODE_HEARTBEAT_INTERVAL: Duration = Duration::from_secs(45);

/// Пауза повторов при временной ошибке HTTP, пока канал событий переподключается:
/// если сеть моргнула только на WebSocket, узел не протухнет; если сеть легла
/// целиком, попытка тихо уходит в debug и повторяется через 5 секунд.
const NODE_HEARTBEAT_RECONNECT_INTERVAL: Duration = Duration::from_secs(5);

/// Пауза ожидания, пока идёт начальное рукопожатие (`Connecting`).
const NODE_HEARTBEAT_CONNECTING_POLL: Duration = Duration::from_secs(1);

#[derive(Debug, Clone, PartialEq, Eq)]
enum NodeHeartbeatOutcome {
    Sent,
    Skipped,
    RegisteredAndSent,
    NotFound,
    Revoked,
    Unauthorized,
    TransientError(String),
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum HeartbeatTickAction {
    /// Статус `Disconnected`: не отправляем запросы, ждём пробуждения.
    Park,
    /// Идёт первичное подключение: ждём смены статуса или сигнала.
    WaitForConnect,
    /// Отправить heartbeat сейчас.
    SendNow,
    /// Выдержать паузу (или проснуться раньше по `node_heartbeat_wake`).
    Sleep(Duration),
}

fn classify_heartbeat_error(error: &ServerApiError) -> NodeHeartbeatOutcome {
    match error {
        ServerApiError::NotFound(_) => NodeHeartbeatOutcome::NotFound,
        // На `/heartbeat` ядро возвращает 409 только для отозванного узла
        // (`node_revoked`, desktop_nodes.go).
        ServerApiError::Conflict { .. } => NodeHeartbeatOutcome::Revoked,
        ServerApiError::Unauthorized(_) | ServerApiError::Forbidden(_) => {
            NodeHeartbeatOutcome::Unauthorized
        }
        other => NodeHeartbeatOutcome::TransientError(other.to_string()),
    }
}

/// Решение после явного пробуждения (`post_auth_connect`, `Connected`,
/// `execution.node_reinstated`, `disconnect_server`): пауза по 409/401
/// уже снята вызывающим (`last_outcome = None`).
fn on_heartbeat_wake(status: ConnectionStatus) -> HeartbeatTickAction {
    match status {
        ConnectionStatus::Disconnected => HeartbeatTickAction::Park,
        ConnectionStatus::Connecting => HeartbeatTickAction::WaitForConnect,
        ConnectionStatus::Connected
        | ConnectionStatus::Failed
        | ConnectionStatus::Reconnecting => HeartbeatTickAction::SendNow,
    }
}

/// Решение по истечении таймера сна.
fn on_heartbeat_tick(
    status: ConnectionStatus,
    last_outcome: Option<&NodeHeartbeatOutcome>,
    interval: Duration,
) -> HeartbeatTickAction {
    match status {
        ConnectionStatus::Disconnected => HeartbeatTickAction::Park,
        ConnectionStatus::Connecting => HeartbeatTickAction::WaitForConnect,
        ConnectionStatus::Connected | ConnectionStatus::Failed => {
            if matches!(
                last_outcome,
                Some(NodeHeartbeatOutcome::Revoked | NodeHeartbeatOutcome::Unauthorized)
            ) {
                HeartbeatTickAction::Sleep(interval)
            } else {
                HeartbeatTickAction::SendNow
            }
        }
        ConnectionStatus::Reconnecting => {
            if matches!(
                last_outcome,
                Some(NodeHeartbeatOutcome::Revoked | NodeHeartbeatOutcome::Unauthorized)
            ) {
                HeartbeatTickAction::Sleep(interval)
            } else if matches!(last_outcome, Some(NodeHeartbeatOutcome::TransientError(_))) {
                HeartbeatTickAction::Sleep(NODE_HEARTBEAT_RECONNECT_INTERVAL)
            } else {
                HeartbeatTickAction::SendNow
            }
        }
    }
}

/// Пауза после выполненной попытки heartbeat.
fn after_heartbeat_outcome(
    status: ConnectionStatus,
    outcome: &NodeHeartbeatOutcome,
    interval: Duration,
) -> HeartbeatTickAction {
    if matches!(status, ConnectionStatus::Disconnected) {
        return HeartbeatTickAction::Park;
    }
    match outcome {
        NodeHeartbeatOutcome::Skipped => HeartbeatTickAction::WaitForConnect,
        NodeHeartbeatOutcome::TransientError(_)
            if matches!(status, ConnectionStatus::Reconnecting) =>
        {
            HeartbeatTickAction::Sleep(NODE_HEARTBEAT_RECONNECT_INTERVAL)
        }
        NodeHeartbeatOutcome::Sent
        | NodeHeartbeatOutcome::RegisteredAndSent
        | NodeHeartbeatOutcome::NotFound
        | NodeHeartbeatOutcome::Revoked
        | NodeHeartbeatOutcome::Unauthorized
        | NodeHeartbeatOutcome::TransientError(_) => HeartbeatTickAction::Sleep(interval),
    }
}

/// Единый цикл подтверждения узла на всё приложение (§8.1 universal-workstation-model).
///
/// Раньше клиент регистрировал узел один раз при подключении и не напоминал о себе,
/// либо спавнил отдельный цикл на каждое подключение с захваченным старым API-клиентом
/// и выходил при первом мигании статуса. Ядро через две минуты тишины переводило узел
/// в `unavailable (heartbeat_stale)`, и все `local_shell` фоновых задач падали с
/// `executor_unavailable` при открытом приложении (ран bgtask-36c0c87d, 2027-01-02).
///
/// Один цикл читает актуальный `core.server_api` на каждом шаге, сам регистрирует узел
/// при 404, не спамит при 409/401, продолжает подтверждать узел в `Failed`/`Reconnecting`
/// и паркуется без трафика в `Disconnected` до следующего входа.
fn ensure_node_heartbeat(app: AppHandle, core: &Arc<CoreServices>) {
    if core.node_heartbeat_started.swap(true, Ordering::SeqCst) {
        return;
    }
    let core = Arc::clone(core);
    tauri::async_runtime::spawn(async move {
        let mut last_outcome: Option<NodeHeartbeatOutcome> = None;
        let mut pending: Option<HeartbeatTickAction> = None;
        loop {
            let action = match pending.take() {
                Some(next) => next,
                None => on_heartbeat_wake(core.connection.status()),
            };
            match action {
                HeartbeatTickAction::Park => {
                    if core.connection.status() == ConnectionStatus::Disconnected {
                        core.node_heartbeat_wake.notified().await;
                    }
                    last_outcome = None;
                }
                HeartbeatTickAction::WaitForConnect => {
                    tokio::select! {
                        _ = tokio::time::sleep(NODE_HEARTBEAT_CONNECTING_POLL) => {}
                        _ = core.node_heartbeat_wake.notified() => {
                            last_outcome = None;
                        }
                    }
                }
                HeartbeatTickAction::Sleep(delay) => {
                    tokio::select! {
                        _ = tokio::time::sleep(delay) => {
                            pending = Some(on_heartbeat_tick(
                                core.connection.status(),
                                last_outcome.as_ref(),
                                NODE_HEARTBEAT_INTERVAL,
                            ));
                        }
                        _ = core.node_heartbeat_wake.notified() => {
                            last_outcome = None;
                        }
                    }
                }
                HeartbeatTickAction::SendNow => {
                    let outcome = heartbeat_node_once(&app, &core).await;
                    log_heartbeat_outcome(last_outcome.as_ref(), &outcome);
                    last_outcome = Some(outcome);
                    let post_status = core.connection.status();
                    pending = Some(after_heartbeat_outcome(
                        post_status,
                        last_outcome.as_ref().unwrap(),
                        NODE_HEARTBEAT_INTERVAL,
                    ));
                }
            }
        }
    });
}

async fn register_node_silent(api: &ServerApiClient, node: &ExecutionNode) -> bool {
    api.register_node(&RegisterNodeCommand {
        node: node.clone(),
        attestation: "temporality-desktop".to_string(),
    })
    .await
    .is_ok()
}

/// Одна попытка подтверждения узла по актуальному `core.server_api`.
/// При 404 (гонка старта или чистая БД) идемпотентно регистрирует узел и
/// сразу повторяет heartbeat.
async fn heartbeat_node_once(app: &AppHandle, core: &Arc<CoreServices>) -> NodeHeartbeatOutcome {
    if core.connection.status() == ConnectionStatus::Disconnected {
        return NodeHeartbeatOutcome::Skipped;
    }
    let Some(api) = core.server_api.read().ok().and_then(|guard| guard.clone()) else {
        return NodeHeartbeatOutcome::Skipped;
    };
    let Some(state) = app.try_state::<AppState>() else {
        return NodeHeartbeatOutcome::Skipped;
    };
    let node = state.runtime.node();
    let body = serde_json::json!({
        "connection_state": "connected",
        "last_seen_at": chrono::Utc::now().to_rfc3339(),
    });
    match api.node_heartbeat(node.id.as_str(), &body).await {
        Ok(()) => NodeHeartbeatOutcome::Sent,
        Err(ServerApiError::NotFound(_)) => {
            if !register_node_silent(&api, &node).await {
                return NodeHeartbeatOutcome::NotFound;
            }
            let retry_body = serde_json::json!({
                "connection_state": "connected",
                "last_seen_at": chrono::Utc::now().to_rfc3339(),
            });
            match api.node_heartbeat(node.id.as_str(), &retry_body).await {
                Ok(()) => NodeHeartbeatOutcome::RegisteredAndSent,
                Err(error) => classify_heartbeat_error(&error),
            }
        }
        Err(error) => classify_heartbeat_error(&error),
    }
}

fn log_heartbeat_outcome(previous: Option<&NodeHeartbeatOutcome>, outcome: &NodeHeartbeatOutcome) {
    match outcome {
        NodeHeartbeatOutcome::Sent => {
            if matches!(
                previous,
                Some(
                    NodeHeartbeatOutcome::RegisteredAndSent
                        | NodeHeartbeatOutcome::NotFound
                        | NodeHeartbeatOutcome::Revoked
                        | NodeHeartbeatOutcome::Unauthorized
                        | NodeHeartbeatOutcome::TransientError(_)
                )
            ) {
                tracing::info!("desktop node heartbeat recovered");
            }
        }
        NodeHeartbeatOutcome::Skipped => {}
        NodeHeartbeatOutcome::RegisteredAndSent => {
            tracing::info!("desktop node registered and confirmed via heartbeat");
        }
        NodeHeartbeatOutcome::Revoked => {
            if !matches!(previous, Some(NodeHeartbeatOutcome::Revoked)) {
                tracing::warn!(
                    "desktop node is revoked on server; pausing heartbeats until reinstated or reconnected"
                );
            }
        }
        NodeHeartbeatOutcome::Unauthorized => {
            if !matches!(previous, Some(NodeHeartbeatOutcome::Unauthorized)) {
                tracing::warn!(
                    "desktop node heartbeat rejected by auth; pausing heartbeats until re-authenticated"
                );
            }
        }
        NodeHeartbeatOutcome::NotFound => {
            if !matches!(previous, Some(NodeHeartbeatOutcome::NotFound)) {
                tracing::warn!("desktop node still not found after registration attempt; will retry");
            }
        }
        NodeHeartbeatOutcome::TransientError(message) => {
            tracing::debug!("node heartbeat failed, will retry: {message}");
        }
    }
}

#[tauri::command(rename_all = "snake_case")]
pub async fn disconnect_server(state: State<'_, AppState>) -> Result<(), String> {
    state.core.connection.disconnect().await;
    state.core.node_heartbeat_wake.notify_one();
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
                    // Возврат отозванного узла в строй мгновенно снимает паузу heartbeat.
                    if let Some(state) = app.try_state::<AppState>() {
                        if server_message_reinstates_local_node(&message, state.runtime.node().id.as_str()) {
                            core.node_heartbeat_wake.notify_one();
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
                    // Узел снова на связи — разбудить цикл heartbeat, не дожидаясь тика.
                    core.node_heartbeat_wake.notify_one();
                    // Снимок состояния при каждом соединении: экраны (календарь,
                    // задачи) читают его и без снимка остаются пустыми.
                    let resync_core = Arc::clone(&core);
                    tauri::async_runtime::spawn(async move {
                        if let Err(error) = resync_core.connection.resync().await {
                            tracing::warn!("state resync on connect failed: {error}");
                        }
                    });
                }
                Ok(CoreEvent::Status(ConnectionStatus::Disconnected)) => {
                    core.node_heartbeat_wake.notify_one();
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

/// Сообщает ли сервер, что этот локальный узел вернули в строй (`execution.node_reinstated`):
/// цикл heartbeat должен сразу выйти из паузы 409 и подтвердить узел.
fn server_message_reinstates_local_node(message: &ServerMessage, local_node_id: &str) -> bool {
    let ServerMessage::Events(batch) = message else {
        return false;
    };
    batch.events.iter().any(|event| {
        event.event_type == "execution.node_reinstated"
            && event.data.get("node_id").and_then(serde_json::Value::as_str) == Some(local_node_id)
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

#[cfg(test)]
mod tests {
    use super::*;
    use protocol::events::{EventBatch, EventContext, EventEnvelope, EventSource};

    #[test]
    fn classify_heartbeat_error_maps_http_statuses() {
        assert_eq!(
            classify_heartbeat_error(&ServerApiError::NotFound("unknown node".into())),
            NodeHeartbeatOutcome::NotFound
        );
        assert_eq!(
            classify_heartbeat_error(&ServerApiError::Conflict {
                message: "node has been revoked".into(),
                server_version: None,
                body: Some(serde_json::json!({"code": "node_revoked"})),
            }),
            NodeHeartbeatOutcome::Revoked
        );
        assert_eq!(
            classify_heartbeat_error(&ServerApiError::Unauthorized("expired".into())),
            NodeHeartbeatOutcome::Unauthorized
        );
        assert_eq!(
            classify_heartbeat_error(&ServerApiError::Forbidden("denied".into())),
            NodeHeartbeatOutcome::Unauthorized
        );
        assert!(matches!(
            classify_heartbeat_error(&ServerApiError::Server {
                status: 503,
                message: "overloaded".into(),
            }),
            NodeHeartbeatOutcome::TransientError(_)
        ));
        assert!(matches!(
            classify_heartbeat_error(&ServerApiError::Unavailable("connection refused".into())),
            NodeHeartbeatOutcome::TransientError(_)
        ));
    }

    #[test]
    fn disconnected_always_parks_heartbeat_loop() {
        let interval = NODE_HEARTBEAT_INTERVAL;
        assert_eq!(on_heartbeat_wake(ConnectionStatus::Disconnected), HeartbeatTickAction::Park);
        assert_eq!(
            on_heartbeat_tick(ConnectionStatus::Disconnected, None, interval),
            HeartbeatTickAction::Park
        );
        assert_eq!(
            on_heartbeat_tick(
                ConnectionStatus::Disconnected,
                Some(&NodeHeartbeatOutcome::Revoked),
                interval
            ),
            HeartbeatTickAction::Park
        );
        assert_eq!(
            after_heartbeat_outcome(ConnectionStatus::Disconnected, &NodeHeartbeatOutcome::Sent, interval),
            HeartbeatTickAction::Park
        );
    }

    #[test]
    fn connected_and_failed_send_heartbeats_and_reconnecting_survives_blips() {
        let interval = NODE_HEARTBEAT_INTERVAL;

        assert_eq!(
            on_heartbeat_tick(ConnectionStatus::Connected, Some(&NodeHeartbeatOutcome::Sent), interval),
            HeartbeatTickAction::SendNow
        );
        // HTTP-only прокси: WS в Failed, но heartbeat продолжает подтверждать узел.
        assert_eq!(
            on_heartbeat_wake(ConnectionStatus::Failed),
            HeartbeatTickAction::SendNow
        );
        assert_eq!(
            on_heartbeat_tick(ConnectionStatus::Failed, Some(&NodeHeartbeatOutcome::Sent), interval),
            HeartbeatTickAction::SendNow
        );

        // В Reconnecting после успешного heartbeat пробуем HTTP, чтобы не протухнуть.
        assert_eq!(
            on_heartbeat_tick(ConnectionStatus::Reconnecting, Some(&NodeHeartbeatOutcome::Sent), interval),
            HeartbeatTickAction::SendNow
        );
        // После временной ошибки в Reconnecting ждём короткую паузу 5с.
        let transient = NodeHeartbeatOutcome::TransientError("timeout".into());
        assert_eq!(
            after_heartbeat_outcome(ConnectionStatus::Reconnecting, &transient, interval),
            HeartbeatTickAction::Sleep(NODE_HEARTBEAT_RECONNECT_INTERVAL)
        );
        assert_eq!(
            on_heartbeat_tick(ConnectionStatus::Reconnecting, Some(&transient), interval),
            HeartbeatTickAction::Sleep(NODE_HEARTBEAT_RECONNECT_INTERVAL)
        );
        // После успеха в Reconnecting возвращаемся к полному интервалу 45с.
        assert_eq!(
            after_heartbeat_outcome(ConnectionStatus::Reconnecting, &NodeHeartbeatOutcome::Sent, interval),
            HeartbeatTickAction::Sleep(interval)
        );
        // После возврата в Connected — обычный ритм.
        assert_eq!(on_heartbeat_wake(ConnectionStatus::Connected), HeartbeatTickAction::SendNow);
    }

    #[test]
    fn revoked_and_unauthorized_pause_until_woken() {
        let interval = NODE_HEARTBEAT_INTERVAL;

        assert_eq!(
            after_heartbeat_outcome(ConnectionStatus::Connected, &NodeHeartbeatOutcome::Revoked, interval),
            HeartbeatTickAction::Sleep(interval)
        );
        assert_eq!(
            on_heartbeat_tick(ConnectionStatus::Connected, Some(&NodeHeartbeatOutcome::Revoked), interval),
            HeartbeatTickAction::Sleep(interval),
            "revoked node must not spam 409 on every tick"
        );
        assert_eq!(
            on_heartbeat_tick(ConnectionStatus::Reconnecting, Some(&NodeHeartbeatOutcome::Revoked), interval),
            HeartbeatTickAction::Sleep(interval)
        );
        assert_eq!(
            on_heartbeat_tick(ConnectionStatus::Connected, Some(&NodeHeartbeatOutcome::Unauthorized), interval),
            HeartbeatTickAction::Sleep(interval),
            "unauthorized node must not spam 401 on every tick"
        );
        // Явное пробуждение (reinstate / повторный вход / reconnect) снимает паузу.
        assert_eq!(on_heartbeat_wake(ConnectionStatus::Connected), HeartbeatTickAction::SendNow);
    }

    #[test]
    fn connecting_waits_without_sending() {
        let interval = NODE_HEARTBEAT_INTERVAL;
        assert_eq!(
            on_heartbeat_wake(ConnectionStatus::Connecting),
            HeartbeatTickAction::WaitForConnect
        );
        assert_eq!(
            on_heartbeat_tick(ConnectionStatus::Connecting, None, interval),
            HeartbeatTickAction::WaitForConnect
        );
    }

    #[test]
    fn reinstated_message_matches_only_local_node() {
        let make_msg = |event_type: &str, node_id: &str| {
            let envelope = EventEnvelope::new(
                event_type,
                EventSource {
                    id: "agent-kernel".into(),
                    kind: None,
                    version: None,
                },
                EventContext::default(),
                serde_json::json!({ "node_id": node_id }),
            );
            ServerMessage::Events(EventBatch {
                cursor: "c-1".into(),
                events: vec![envelope],
                gap: false,
            })
        };

        assert!(server_message_reinstates_local_node(
            &make_msg("execution.node_reinstated", "node-local"),
            "node-local"
        ));
        assert!(!server_message_reinstates_local_node(
            &make_msg("execution.node_reinstated", "node-other"),
            "node-local"
        ));
        assert!(!server_message_reinstates_local_node(
            &make_msg("execution.node_restored", "node-local"),
            "node-local"
        ));
        assert!(!server_message_reinstates_local_node(
            &ServerMessage::Pong,
            "node-local"
        ));
    }
}
