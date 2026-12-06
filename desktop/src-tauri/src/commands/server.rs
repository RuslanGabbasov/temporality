//! Server API wiring: клиент agent-kernel, авторизация (Secure Storage),
//! offline-фолбэк команд и команды подключения для Settings (S1, §16).

use desktop_core::auth::Credentials;
use desktop_core::serverapi::{
    LoginResponse, PingResponse, ServerApiClient, ServerApiError, ServerAuthStatus, DEFAULT_SERVER_URL,
};
use desktop_core::state::QueuedMutation;
use protocol::UserStateSnapshot;
use serde::Serialize;
use serde_json::Value;
use tauri::State;

use crate::state::AppState;

/// Клиент API сервера, если подключение сконфигурировано (Settings / connect_server).
pub fn api(app: &AppState) -> Option<std::sync::Arc<ServerApiClient>> {
    app.core.server_api.read().ok().and_then(|guard| guard.clone())
}

/// Адрес сервера из настроек; пустое значение — адрес agent-kernel по умолчанию.
pub fn server_url(app: &AppState) -> String {
    let configured = app
        .settings
        .read()
        .map(|settings| settings.server_url.trim().to_string())
        .unwrap_or_default();
    if configured.is_empty() {
        DEFAULT_SERVER_URL.to_string()
    } else {
        configured
    }
}

/// Профиль Secure Storage для токенов сервера.
pub fn profile_id(app: &AppState) -> String {
    app.settings
        .read()
        .ok()
        .and_then(|settings| settings.server_profile_id.clone())
        .filter(|id| !id.is_empty())
        .unwrap_or_else(|| "default".to_string())
}

/// Bearer-токен из Secure Storage (если сохранён).
pub fn stored_token(app: &AppState) -> Option<String> {
    app.core
        .vault
        .load(&profile_id(app))
        .ok()
        .flatten()
        .filter(|credentials| credentials.is_valid(chrono::Utc::now()))
        .map(|credentials| credentials.access_token)
}

/// Конфигурирует клиент API: адрес + bearer-токен.
pub fn configure(
    app: &AppState,
    base_url: &str,
    token: Option<String>,
) -> Result<std::sync::Arc<ServerApiClient>, String> {
    let token_is_present = token.is_some();
    let client = ServerApiClient::new(base_url)
        .map_err(|error| error.to_string())?
        .with_token(token);
    let client = std::sync::Arc::new(client);
    *app.core.server_api.write().map_err(|error| error.to_string())? = Some(std::sync::Arc::clone(&client));
    if let Ok(mut auth) = app.core.auth_state.write() {
        *auth = if token_is_present { "authenticated".to_string() } else { "unauthenticated".to_string() };
    }
    Ok(client)
}

/// Клиент для одиночных запросов (ping, sync): сконфигурированный или из настроек.
pub fn api_or_settings(app: &AppState) -> Result<std::sync::Arc<ServerApiClient>, String> {
    if let Some(client) = api(app) {
        return Ok(client);
    }
    let client = ServerApiClient::new(&server_url(app))
        .map_err(|error| error.to_string())?
        .with_token(stored_token(app));
    Ok(std::sync::Arc::new(client))
}

/// Сервер недоступен / отверг учётные данные: offline-индикатор UI (§16.3).
pub fn mark_unavailable(app: &AppState, error: &ServerApiError) {
    let state = if error.is_unauthenticated() {
        "unauthenticated"
    } else {
        "offline"
    };
    app.core.diagnostics.set_connection_state(state);
    if error.is_unauthenticated() {
        if let Ok(mut auth) = app.core.auth_state.write() {
            *auth = "unauthenticated".to_string();
        }
    }
}

/// Тело команды для offline-очереди и API.
pub fn payload<T: Serialize>(command: &T) -> Value {
    serde_json::to_value(command).unwrap_or(Value::Null)
}

/// Ставит безопасное изменение в offline-очередь: replay при восстановлении (§16.3).
pub fn enqueue(
    app: &AppState,
    operation: &str,
    entity_type: &str,
    entity_id: impl Into<String>,
    body: Value,
) {
    let _ = app
        .core
        .state_sync
        .enqueue_mutation(QueuedMutation::new(entity_type, entity_id, operation, body));
}

/// `GET /v1/desktop/ping` — версия протокола и серверное время для Settings.
#[tauri::command(rename_all = "snake_case")]
pub async fn ping_server(state: State<'_, AppState>) -> Result<PingResponse, String> {
    api_or_settings(&state)?.ping().await.map_err(|error| error.to_string())
}

/// `POST /v1/auth/login`: логин + пароль → bearer-токен в Secure Storage (§17.1).
#[tauri::command(rename_all = "snake_case")]
pub async fn login_server(
    state: State<'_, AppState>,
    login: String,
    password: String,
) -> Result<LoginResponse, String> {
    let base_url = server_url(&state);
    let client = ServerApiClient::new(&base_url)
        .map_err(|error| error.to_string())?
        .with_token(None);
    let login = client.login(&login, &password).await.map_err(|error| {
        mark_unavailable(&state, &error);
        error.to_string()
    })?;
    state
        .core
        .vault
        .save(
            &profile_id(&state),
            &Credentials {
                access_token: login.token.clone(),
                refresh_token: None,
                expires_at: None,
            },
        )
        .map_err(|error| error.to_string())?;
    configure(&state, &base_url, Some(login.token.clone()))?;
    if let Ok(mut user) = state.core.auth_user.write() {
        *user = Some(if login.subject.is_empty() { login.user_id.clone() } else { login.subject.clone() });
    }
    Ok(login)
}

/// Ручной ввод bearer-токена (OIDC или выданный вручную) в Secure Storage.
#[tauri::command(rename_all = "snake_case")]
pub fn set_server_token(state: State<'_, AppState>, token: String) -> Result<ServerAuthStatus, String> {
    let token = token.trim().to_string();
    if token.is_empty() {
        return Err("токен не может быть пустым".into());
    }
    state
        .core
        .vault
        .save(
            &profile_id(&state),
            &Credentials {
                access_token: token.clone(),
                refresh_token: None,
                expires_at: None,
            },
        )
        .map_err(|error| error.to_string())?;
    let base_url = server_url(&state);
    configure(&state, &base_url, Some(token))?;
    Ok(auth_status(&state, &base_url))
}

/// Состояние авторизации для offline-индикатора и Settings.
#[tauri::command(rename_all = "snake_case")]
pub fn get_server_auth(state: State<'_, AppState>) -> Result<ServerAuthStatus, String> {
    let base_url = server_url(&state);
    Ok(auth_status(&state, &base_url))
}

fn auth_status(app: &AppState, base_url: &str) -> ServerAuthStatus {
    let configured = api(app).is_some() || stored_token(app).is_some();
    let auth_state = if !configured {
        "unconfigured".to_string()
    } else {
        app.core
            .auth_state
            .read()
            .map(|state| state.clone())
            .unwrap_or_else(|_| "authenticated".to_string())
    };
    ServerAuthStatus {
        base_url: base_url.to_string(),
        auth_state,
        user_id: app.core.auth_user.read().ok().and_then(|user| user.clone()),
    }
}

/// `GET /v1/desktop/state`: полный снимок в State Sync (начальная загрузка / gap, §16.3).
#[tauri::command(rename_all = "snake_case")]
pub async fn sync_state(state: State<'_, AppState>) -> Result<UserStateSnapshot, String> {
    let api = api_or_settings(&state)?;
    let snapshot = api.fetch_state().await.map_err(|error| {
        mark_unavailable(&state, &error);
        error.to_string()
    })?;
    if let Some(cursor) = &snapshot.event_cursor {
        state.core.connection.router().set_cursor(cursor.clone());
        state.core.state_sync.set_event_cursor(Some(cursor.clone()));
    }
    state.core.state_sync.replace_snapshot(snapshot.clone());
    if let Ok(mut auth) = state.core.auth_state.write() {
        *auth = "authenticated".to_string();
    }
    state.core.diagnostics.set_connection_state("connected");
    Ok(snapshot)
}
