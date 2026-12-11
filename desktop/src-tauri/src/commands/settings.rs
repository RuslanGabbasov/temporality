//! Команды настроек (S1): чтение и сохранение настроек приложения (источник истины — Desktop, §15.2).

use std::fs;
use std::path::PathBuf;
use std::sync::atomic::Ordering;

use tauri::{AppHandle, Manager, State};

use crate::commands::server;
use crate::settings::AppSettings;
use crate::state::AppState;

pub fn settings_path(app: &AppHandle) -> Result<PathBuf, String> {
    app.path()
        .app_config_dir()
        .map(|dir| dir.join("settings.json"))
        .map_err(|e| e.to_string())
}

/// Локаль оболочки (меню трея): применяется сразу при смене языка в UI.
#[tauri::command(rename_all = "snake_case")]
pub fn set_ui_locale(app: AppHandle, locale: String) -> Result<(), String> {
    let resolved = match locale.as_str() {
        "ru" => "ru",
        "en" => "en",
        _ => return Err(format!("unsupported locale: {locale}")),
    };
    crate::tray::apply_locale(&app, resolved);
    Ok(())
}

#[tauri::command(rename_all = "snake_case")]
pub fn get_settings(app: AppHandle, state: State<'_, AppState>) -> Result<AppSettings, String> {
    if !state.settings_loaded.swap(true, Ordering::SeqCst) {
        if let Ok(bytes) = fs::read(settings_path(&app)?) {
            if let Ok(saved) = serde_json::from_slice::<AppSettings>(&bytes) {
                *state.settings.write().map_err(|e| e.to_string())? = saved;
            }
        }
    }
    Ok(state.settings.read().map_err(|e| e.to_string())?.clone())
}

#[tauri::command(rename_all = "snake_case")]
pub fn update_settings(
    app: AppHandle,
    state: State<'_, AppState>,
    settings: AppSettings,
) -> Result<AppSettings, String> {
    let path = settings_path(&app)?;
    // Валидация и нормализация адреса до сохранения: только http/https,
    // без завершающего '/' (https:// включает TLS и wss:// для событий).
    let mut settings = settings;
    settings.server_url =
        desktop_core::serverapi::normalize_base_url(&settings.server_url).map_err(|error| error.to_string())?;
    if let Some(parent) = path.parent() {
        fs::create_dir_all(parent).map_err(|e| e.to_string())?;
    }
    let bytes = serde_json::to_vec_pretty(&settings).map_err(|e| e.to_string())?;
    fs::write(&path, bytes).map_err(|e| e.to_string())?;
    state.settings_loaded.store(true, Ordering::SeqCst);
    *state.settings.write().map_err(|e| e.to_string())? = settings.clone();
    // Адрес сервера применяется сразу: server-first команды используют новый API-клиент,
    // а канал событий переподключается к новому адресу (лучший эффорт).
    let token = server::stored_token(&state);
    server::configure(&state, &settings.server_url, token.clone())?;
    let app2 = app.clone();
    let base_url = settings.server_url.clone();
    tauri::async_runtime::spawn(async move {
        let state = app2.state::<AppState>();
        let _ = crate::commands::connection::post_auth_connect(&app2, &state, &base_url, token).await;
    });
    Ok(settings)
}
