//! Команды уведомлений (S6, §13).

use protocol::{Notification, NotificationSettings};
use tauri::State;

use crate::state::AppState;

#[tauri::command(rename_all = "snake_case")]
pub fn list_notifications(state: State<'_, AppState>) -> Result<Vec<Notification>, String> {
    let store = state.notifications.read().map_err(|e| e.to_string())?;
    Ok(store.list())
}

#[tauri::command(rename_all = "snake_case")]
pub fn get_notification_settings(state: State<'_, AppState>) -> Result<NotificationSettings, String> {
    let store = state.notifications.read().map_err(|e| e.to_string())?;
    Ok(store.settings().clone())
}

#[tauri::command(rename_all = "snake_case")]
pub async fn mark_notification_read(
    state: State<'_, AppState>,
    notification_id: String,
) -> Result<(), String> {
    let mut store = state.notifications.write().map_err(|e| e.to_string())?;
    if store.mark_read(notification_id.as_str()) {
        Ok(())
    } else {
        Err(format!("notification not found: {notification_id}"))
    }
}

#[tauri::command(rename_all = "snake_case")]
pub async fn update_notification_settings(
    state: State<'_, AppState>,
    settings: NotificationSettings,
) -> Result<NotificationSettings, String> {
    let mut store = state.notifications.write().map_err(|e| e.to_string())?;
    Ok(store.set_settings(settings))
}
