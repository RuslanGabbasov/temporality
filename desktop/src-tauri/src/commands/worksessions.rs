//! Рабочие сессии (§12 этап 1): долговременный рабочий контекст и общее
//! пространство команды.
//!
//! Server-first без локального фолбэка: сессия общая, и её состояние обязано
//! быть одинаковым у всех участников. Персональное рабочее место (выбранный
//! диалог, позиция просмотра) остаётся на машине человека — см. §2.2 ТЗ.
//!
//! Ошибки не прячутся: без сервера список сессий честно недоступен, а не
//! показывает пустоту, похожую на «сессий нет».

use serde_json::Value;
use tauri::State;

use crate::commands::server;
use crate::state::AppState;

/// Рабочая сессия: поля, которые присылает сервер.
type Session = Value;

/// Вызывает метод API; при ошибке помечает состояние соединения и отдаёт текст.
macro_rules! api_call {
    ($state:expr, $api:expr, $call:expr) => {
        match $call.await {
            Ok(value) => Ok(value),
            Err(error) => {
                server::mark_unavailable($state, &error);
                Err(error.to_string())
            }
        }
    };
}

fn sessions_of(value: Value) -> Vec<Session> {
    value
        .get("sessions")
        .and_then(Value::as_array)
        .cloned()
        .unwrap_or_default()
}

fn session_of(value: Value) -> Value {
    value.get("session").cloned().unwrap_or(value)
}

/// Список сессий: недавние, поиск по названию и описанию, архив (§3.1).
#[tauri::command(rename_all = "snake_case")]
pub async fn list_work_sessions(
    state: State<'_, AppState>,
    project_id: Option<String>,
    query: Option<String>,
    archived: Option<bool>,
) -> Result<Vec<Session>, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    let mut params: Vec<String> = Vec::new();
    if let Some(project) = project_id.as_deref().map(str::trim).filter(|value| !value.is_empty()) {
        params.push(format!("project={}", encode(project)));
    }
    if let Some(text) = query.as_deref().map(str::trim).filter(|value| !value.is_empty()) {
        params.push(format!("q={}", encode(text)));
    }
    if archived == Some(true) {
        params.push("archived=true".to_string());
    }
    let query_string = params.join("&");
    let value = api_call!(&state, api, api.list_work_sessions(&query_string))?;
    Ok(sessions_of(value))
}

/// Создать сессию: название и предмет работы своими словами (§2.1).
#[tauri::command(rename_all = "snake_case")]
pub async fn create_work_session(
    state: State<'_, AppState>,
    title: String,
    description: Option<String>,
    project_id: Option<String>,
    saga_id: Option<String>,
) -> Result<Value, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    let body = serde_json::json!({
        "title": title,
        "description": description.unwrap_or_default(),
        "project_id": project_id.unwrap_or_default(),
        "saga_id": saga_id.unwrap_or_default(),
    });
    let value = api_call!(&state, api, api.create_work_session(&body))?;
    Ok(session_of(value))
}

/// Открыть сессию со связями. Открытие — это ещё и активность: сессия
/// поднимается в списке недавних.
#[tauri::command(rename_all = "snake_case")]
pub async fn get_work_session(state: State<'_, AppState>, id: String) -> Result<Value, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    let value = api_call!(&state, api, api.get_work_session(id.trim()))?;
    Ok(session_of(value))
}

/// Правка сессии: название, предмет работы, проект, сага, резюме изменения.
#[tauri::command(rename_all = "snake_case")]
pub async fn update_work_session(
    state: State<'_, AppState>,
    id: String,
    title: Option<String>,
    description: Option<String>,
    project_id: Option<String>,
    saga_id: Option<String>,
    last_change_summary: Option<String>,
) -> Result<Value, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    let body = serde_json::json!({
        "title": title.unwrap_or_default(),
        "description": description.unwrap_or_default(),
        "project_id": project_id.unwrap_or_default(),
        "saga_id": saga_id.unwrap_or_default(),
        "last_change_summary": last_change_summary.unwrap_or_default(),
    });
    let value = api_call!(&state, api, api.update_work_session(id.trim(), &body))?;
    Ok(session_of(value))
}

/// Архивировать сессию (`archived = false` — вернуть из архива). Завершённая
/// работа не удаляется: к ней возвращаются за принятыми решениями.
#[tauri::command(rename_all = "snake_case")]
pub async fn archive_work_session(
    state: State<'_, AppState>,
    id: String,
    archived: bool,
) -> Result<Value, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    let body = serde_json::json!({ "archived": archived });
    let value = api_call!(&state, api, api.update_work_session(id.trim(), &body))?;
    Ok(session_of(value))
}

#[tauri::command(rename_all = "snake_case")]
pub async fn delete_work_session(state: State<'_, AppState>, id: String) -> Result<(), String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(&state, api, api.delete_work_session(id.trim()))?;
    Ok(())
}

/// Связать сессию с диалогом, work item, запуском или репозиторием (§2.1).
#[tauri::command(rename_all = "snake_case")]
pub async fn add_work_session_link(
    state: State<'_, AppState>,
    id: String,
    kind: String,
    ref_id: String,
) -> Result<(), String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    let body = serde_json::json!({ "kind": kind, "ref_id": ref_id });
    api_call!(&state, api, api.add_work_session_link(id.trim(), &body))?;
    Ok(())
}

#[tauri::command(rename_all = "snake_case")]
pub async fn remove_work_session_link(
    state: State<'_, AppState>,
    id: String,
    kind: String,
    ref_id: String,
) -> Result<(), String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(&state, api, api.remove_work_session_link(id.trim(), &kind, &ref_id))?;
    Ok(())
}

/// Git-активность агентов на уровне сессии (§6.4): что агент изменил, в
/// какой рабочей копии, в какой ветке, какие коммиты создал и где упёрся в
/// конфликт. Источник — фактические git.* события журнала наблюдений.
#[tauri::command(rename_all = "snake_case")]
pub async fn session_git_activity(state: State<'_, AppState>, id: String) -> Result<Value, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    let value = api_call!(&state, api, api.session_git_activity(id.trim()))?;
    Ok(value.get("activity").cloned().unwrap_or(value))
}

/// Смысловое обобщение состояния сессии моделью (§8.1). Вывод модели отделён
/// от формальных фактов, предположения — от подтверждённого; при недоступной
/// модели возвращается честная причина, а не выдуманный текст.
#[tauri::command(rename_all = "snake_case")]
pub async fn summarize_work_session(
    state: State<'_, AppState>,
    id: String,
    model: Option<String>,
) -> Result<Value, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    let body = serde_json::json!({ "model": model.unwrap_or_default() });
    let value = api_call!(&state, api, api.summarize_work_session(id.trim(), &body))?;
    Ok(value.get("summary").cloned().unwrap_or(value))
}

// -- Участники сессии (§2.2) ------------------------------------------------

/// Участники рабочей сессии: состав общий для команды (§2.2).
#[tauri::command(rename_all = "snake_case")]
pub async fn list_work_session_members(state: State<'_, AppState>, id: String) -> Result<Vec<Value>, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    let value = api_call!(&state, api, api.list_work_session_members(id.trim()))?;
    Ok(value
        .get("members")
        .and_then(Value::as_array)
        .cloned()
        .unwrap_or_default())
}

/// Добавить участника в сессию (§2.2).
#[tauri::command(rename_all = "snake_case")]
pub async fn add_work_session_member(
    state: State<'_, AppState>,
    id: String,
    user_id: String,
    role: Option<String>,
) -> Result<Value, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    let body = serde_json::json!({
        "user_id": user_id,
        "role": role.unwrap_or_default(),
    });
    let value = api_call!(&state, api, api.add_work_session_member(id.trim(), &body))?;
    Ok(value.get("member").cloned().unwrap_or(value))
}

/// Убрать участника из сессии (§2.2).
#[tauri::command(rename_all = "snake_case")]
pub async fn remove_work_session_member(
    state: State<'_, AppState>,
    id: String,
    user_id: String,
) -> Result<(), String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(&state, api, api.remove_work_session_member(id.trim(), &user_id))?;
    Ok(())
}

/// Что изменили другие участники команды в сессии (§4.1): с момента
/// последнего посещения, по фактическим событиям журнала.
#[tauri::command(rename_all = "snake_case")]
pub async fn session_member_changes(
    state: State<'_, AppState>,
    id: String,
    since: Option<String>,
) -> Result<Vec<Value>, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    let value = api_call!(
        &state,
        api,
        api.session_member_changes(id.trim(), since.as_deref().unwrap_or(""))
    )?;
    Ok(value
        .get("changes")
        .and_then(Value::as_array)
        .cloned()
        .unwrap_or_default())
}

/// Экранирование значения query-параметра: название сессии — произвольный
/// текст, и пробел с амперсандом в поиске не должны ломать запрос.
fn encode(value: &str) -> String {
    let mut out = String::with_capacity(value.len());
    for byte in value.as_bytes() {
        match byte {
            b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'-' | b'_' | b'.' | b'~' => {
                out.push(*byte as char)
            }
            _ => out.push_str(&format!("%{byte:02X}")),
        }
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn encodes_query_values() {
        assert_eq!(encode("разбор очереди"), "%D1%80%D0%B0%D0%B7%D0%B1%D0%BE%D1%80%20%D0%BE%D1%87%D0%B5%D1%80%D0%B5%D0%B4%D0%B8");
        assert_eq!(encode("simple-title_1"), "simple-title_1");
        assert_eq!(encode("a&b"), "a%26b");
    }
}
