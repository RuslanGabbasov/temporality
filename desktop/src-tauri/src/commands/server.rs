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
use tauri::{Manager, State};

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

/// Сохраняет настройки в settings.json (источник истины — Desktop, §15.2).
pub fn persist_settings(app: &tauri::AppHandle, state: &AppState) -> Result<(), String> {
    let path = crate::commands::settings::settings_path(app)?;
    if let Some(parent) = path.parent() {
        std::fs::create_dir_all(parent).map_err(|error| error.to_string())?;
    }
    let bytes = serde_json::to_vec_pretty(&*state.settings.read().map_err(|error| error.to_string())?)
        .map_err(|error| error.to_string())?;
    std::fs::write(path, bytes).map_err(|error| error.to_string())
}

fn password_entry_id(app: &AppState) -> String {
    format!("{}::password", profile_id(app))
}

/// Запоминает логин и пароль для авто-входа: логин — в настройках, пароль —
/// только в Secure Storage (Keychain / файл 0600, §17).
fn remember_credentials(app: &tauri::AppHandle, state: &AppState, login: &str, password: &str) {
    let _ = state.core.vault.save(
        &password_entry_id(state),
        &Credentials {
            access_token: password.to_string(),
            refresh_token: None,
            expires_at: None,
        },
    );
    if let Ok(mut settings) = state.settings.write() {
        if settings.last_login.as_deref() != Some(login) {
            settings.last_login = Some(login.to_string());
        }
    }
    let _ = persist_settings(app, state);
}

/// Сохранённая пара логин/пароль (для авто-входа при перезапуске).
fn stored_password(app: &AppState) -> Option<(String, String)> {
    let login = app.settings.read().ok()?.last_login.clone()?;
    if login.is_empty() {
        return None;
    }
    let credentials = app.core.vault.load(&password_entry_id(app)).ok()??;
    if credentials.access_token.is_empty() {
        return None;
    }
    Some((login, credentials.access_token))
}

/// Авто-вход при старте приложения: восстанавливает настройки и токен из
/// Secure Storage (или логин/пароль) и подключает канал событий. Без этого
/// приходилось логиниться вручную после каждого перезапуска.
pub async fn bootstrap_autologin(app: tauri::AppHandle) {
    use std::sync::atomic::Ordering;
    let state = app.state::<AppState>();
    if !state.settings_loaded.swap(true, Ordering::SeqCst) {
        if let Ok(path) = crate::commands::settings::settings_path(&app) {
            if let Ok(bytes) = std::fs::read(path) {
                if let Ok(saved) = serde_json::from_slice::<crate::settings::AppSettings>(&bytes) {
                    if let Ok(mut settings) = state.settings.write() {
                        *settings = saved;
                    }
                }
            }
        }
    }
    let base_url = server_url(&state);
    if let Some(token) = stored_token(&state) {
        if crate::commands::connection::post_auth_connect(&app, &state, &base_url, Some(token))
            .await
            .is_ok()
        {
            return;
        }
    }
    if let Some((login, password)) = stored_password(&state) {
        let _ = login_server(app.clone(), state.clone(), login, password).await;
        return;
    }
    // Нет ни токена, ни сохранённой пары: нечего подключать — честный статус
    // «требуется вход» вместо вечного «connecting».
    state.core.diagnostics.set_connection_state("unauthenticated");
    if let Ok(mut auth) = state.core.auth_state.write() {
        *auth = "unauthenticated".to_string();
    }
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
        .with_token(token)
        .with_on_success(success_hook(app));
    let client = std::sync::Arc::new(client);
    *app.core.server_api.write().map_err(|error| error.to_string())? = Some(std::sync::Arc::clone(&client));
    if let Ok(mut auth) = app.core.auth_state.write() {
        *auth = if token_is_present { "authenticated".to_string() } else { "unauthenticated".to_string() };
    }
    Ok(client)
}

/// Кандидаты API-адреса: исходный и с хвостом /kernel-api (debugger-прокси).
/// Пользователь не должен знать внутренние пути сервера — рабочий кандидат
/// подбирается автоматически и фиксируется в настройках.
pub fn kernel_api_candidates(base: &str) -> Vec<String> {
    let trimmed = base.trim_end_matches('/');
    if trimmed.ends_with("/kernel-api") {
        return vec![trimmed.to_string()];
    }
    vec![trimmed.to_string(), format!("{trimmed}/kernel-api")]
}

/// Это наш API: успех или JSON-ответ с ошибкой авторизации (веб-интерфейс и
/// статика nginx отвечают HTML или 404/405 — это не наш адрес).
async fn probe_api(app: &AppState, base: &str) -> bool {
    let Ok(client) = ServerApiClient::new(base) else {
        return false;
    };
    match client.with_token(stored_token(app)).ping().await {
        Ok(_) => true,
        Err(ServerApiError::Unauthorized(_)) | Err(ServerApiError::Forbidden(_)) => true,
        Err(ServerApiError::Server { status, .. }) => {
            (400..500).contains(&status) && status != 404 && status != 405
        }
        _ => false,
    }
}

/// Подбирает рабочий API-адрес (см. [`kernel_api_candidates`]): если по
/// исходному адресу отвечает веб-интерфейс, пробуется хвост /kernel-api;
/// удачный кандидат сохраняется в настройки.
pub async fn resolve_base_url(app: &tauri::AppHandle, state: &AppState) -> String {
    let base = server_url(state);
    let candidates = kernel_api_candidates(&base);
    for (index, candidate) in candidates.iter().enumerate() {
        if probe_api(state, candidate).await {
            if index > 0 {
                // Исправленный адрес фиксируем: дальше все команды ходят по нему.
                if let Ok(mut settings) = state.settings.write() {
                    settings.server_url = candidate.clone();
                }
                let _ = persist_settings(app, state);
                let _ = configure(state, candidate, stored_token(state));
            }
            return candidate.clone();
        }
    }
    base
}

/// Сервер недоступен / отверг учётные данные: offline-индикатор UI (§16.3).
/// Одиночный сбой — ещё не офлайн: состояние переводится в «reconnecting»,
/// а подтверждение («offline» или возврат в «connected») приходит от проверки
/// живости и от последующих успешных запросов — индикатор не «залипает».
pub fn mark_unavailable(app: &AppState, error: &ServerApiError) {
    let state = if error.is_unauthenticated() {
        "unauthenticated"
    } else {
        "reconnecting"
    };
    app.core.diagnostics.set_connection_state(state);
    if error.is_unauthenticated() {
        if let Ok(mut auth) = app.core.auth_state.write() {
            *auth = "unauthenticated".to_string();
        }
    }
}

/// Хук успешного запроса: соединение подтверждено — индикатор в «connected».
fn success_hook(app: &AppState) -> std::sync::Arc<dyn Fn() + Send + Sync> {
    let diagnostics = std::sync::Arc::clone(&app.core.diagnostics);
    let core = std::sync::Arc::clone(&app.core);
    std::sync::Arc::new(move || {
        diagnostics.set_connection_state("connected");
        // Успешный запрос — прямое доказательство, что сервер доступен
        // прямо сейчас. Это лучший повод разобрать offline-очередь: она
        // пустеет, как только связь есть, а не ждёт переподключения (§16.3).
        if core.sync_runner.has_work() {
            crate::commands::connection::drain_offline_queue(&core);
        }
    })
}

static PROBING: std::sync::atomic::AtomicBool = std::sync::atomic::AtomicBool::new(false);

/// Фоновая проверка живости сервера (§16.3): подтверждает соединение или
/// честно переводит индикатор в «offline». Один запуск за раз; вызывается
/// из опроса состояния, пока индикатор не «connected».
pub fn probe_health(state: &AppState) {
    use std::sync::atomic::Ordering;
    if PROBING.swap(true, Ordering::SeqCst) {
        return;
    }
    let Some(api) = state
        .core
        .server_api
        .read()
        .ok()
        .and_then(|guard| guard.clone())
    else {
        PROBING.store(false, Ordering::SeqCst);
        return;
    };
    let diagnostics = std::sync::Arc::clone(&state.core.diagnostics);
    tauri::async_runtime::spawn(async move {
        if let Err(error) = api.ping().await {
            diagnostics.set_connection_state(if error.is_unauthenticated() {
                "unauthenticated"
            } else {
                "offline"
            });
        }
        // Успех уже вернул «connected» через хук клиента.
        PROBING.store(false, Ordering::SeqCst);
    });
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
    // Изменение могло попасть в очередь из-за секундного сбоя связи, который
    // уже прошёл: пробуем отправить сразу, не дожидаясь переподключения
    // (§16.3). Если связи действительно нет — разбор ничего не сделает.
    crate::commands::connection::drain_offline_queue(&app.core);
}

/// `GET /v1/desktop/ping` — версия протокола и серверное время для Settings.
#[tauri::command(rename_all = "snake_case")]
pub async fn ping_server(
    app: tauri::AppHandle,
    state: State<'_, AppState>,
) -> Result<PingResponse, String> {
    let base_url = resolve_base_url(&app, &state).await;
    ServerApiClient::new(&base_url)
        .map_err(|error| error.to_string())?
        .with_token(stored_token(&state))
        .ping()
        .await
        .map_err(|error| error.to_string())
}

/// `POST /v1/auth/login`: логин + пароль → bearer-токен в Secure Storage (§17.1).
#[tauri::command(rename_all = "snake_case")]
pub async fn login_server(
    app: tauri::AppHandle,
    state: State<'_, AppState>,
    login: String,
    password: String,
) -> Result<LoginResponse, String> {
    let base_url = resolve_base_url(&app, &state).await;
    let login_name = login.trim().to_string();
    let client = ServerApiClient::new(&base_url)
        .map_err(|error| error.to_string())?
        .with_token(None);
    let login = client.login(&login_name, &password).await.map_err(|error| {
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
    // Запоминаем логин и пароль (Secure Storage) — авто-вход при перезапуске.
    remember_credentials(&app, &state, &login_name, &password);
    // Подключаем канал событий и забираем снимок — иначе индикатор Offline.
    crate::commands::connection::post_auth_connect(&app, &state, &base_url, Some(login.token.clone())).await?;
    if let Ok(mut user) = state.core.auth_user.write() {
        *user = Some(if login.subject.is_empty() { login.user_id.clone() } else { login.subject.clone() });
    }
    Ok(login)
}

/// Ручной ввод bearer-токена (OIDC или выданный вручную) в Secure Storage.
#[tauri::command(rename_all = "snake_case")]
pub async fn set_server_token(
    app: tauri::AppHandle,
    state: State<'_, AppState>,
    token: String,
) -> Result<ServerAuthStatus, String> {
    let token = token.trim().to_string();
    if token.is_empty() {
        return Err("токен не может быть пустым".into());
    }
    let base_url = resolve_base_url(&app, &state).await;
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
    // Подключаем канал событий и забираем снимок — иначе индикатор Offline.
    crate::commands::connection::post_auth_connect(&app, &state, &base_url, Some(token)).await?;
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
pub async fn sync_state(
    app: tauri::AppHandle,
    state: State<'_, AppState>,
) -> Result<UserStateSnapshot, String> {
    let base_url = resolve_base_url(&app, &state).await;
    let api = ServerApiClient::new(&base_url)
        .map_err(|error| error.to_string())?
        .with_token(stored_token(&state));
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
    // Снимок применён — списки из State Sync перечитываются (§16.3).
    crate::commands::connection::emit_state_snapshot(&app);
    Ok(snapshot)
}

#[cfg(test)]
mod tests {
    use super::kernel_api_candidates;

    #[test]
    fn kernel_api_candidate_appends_suffix() {
        assert_eq!(
            kernel_api_candidates("http://172.16.44.103:3000"),
            vec![
                "http://172.16.44.103:3000".to_string(),
                "http://172.16.44.103:3000/kernel-api".to_string()
            ]
        );
    }

    #[test]
    fn kernel_api_candidate_respects_existing_suffix() {
        assert_eq!(
            kernel_api_candidates("http://host:3000/kernel-api/"),
            vec!["http://host:3000/kernel-api".to_string()]
        );
        assert_eq!(
            kernel_api_candidates("http://host:8090"),
            vec![
                "http://host:8090".to_string(),
                "http://host:8090/kernel-api".to_string()
            ]
        );
    }
}
