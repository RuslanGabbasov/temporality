//! Команды Inbox (S2, §3.4).
//!
//! Server-first: `POST /v1/desktop/inbox` и `POST /v1/desktop/inbox/{id}/triage`;
//! при недоступном сервере элемент живёт в локальном хранилище сессии, а разбор
//! уходит в offline-очередь (§16.3). Создание задачи из элемента — связь
//! `source_inbox_item_id` (см. `tasks::create_task`).

use std::sync::Mutex;

use chrono::Utc;
use protocol::{InboxItem, InboxItemState, InboxSource, TaskId};
use serde_json::json;
use tauri::State;

use crate::commands::server;
use crate::state::AppState;

static INBOX: Mutex<Vec<InboxItem>> = Mutex::new(Vec::new());

fn lock_inbox() -> std::sync::MutexGuard<'static, Vec<InboxItem>> {
    INBOX.lock().unwrap_or_else(|poisoned| poisoned.into_inner())
}

/// Элементы Inbox: снимок состояния сервера + созданные в этой сессии.
#[tauri::command(rename_all = "snake_case")]
pub fn list_inbox(state: State<'_, AppState>) -> Result<Vec<InboxItem>, String> {
    let mut items = state.core.state_sync.snapshot().inbox;
    for item in lock_inbox().iter() {
        if !items.iter().any(|existing| existing.id == item.id) {
            items.push(item.clone());
        }
    }
    Ok(items)
}

#[tauri::command(rename_all = "snake_case")]
pub async fn create_inbox_item(state: State<'_, AppState>, text: String) -> Result<InboxItem, String> {
    create_inbox_item_via(&state, text).await
}

pub async fn create_inbox_item_via(app: &AppState, text: String) -> Result<InboxItem, String> {
    if let Some(api) = server::api(app) {
        match api.create_inbox_item(&text).await {
            Ok(item) => return Ok(item),
            Err(error) if error.is_recoverable() => {
                server::mark_unavailable(app, &error);
                if error.is_offline() {
                    server::enqueue(app, "inbox.create", "inbox", "", json!({ "text": text }));
                }
            }
            Err(error) => return Err(error.to_string()),
        }
    }
    create_inbox_item_local(text).await
}

async fn create_inbox_item_local(text: String) -> Result<InboxItem, String> {
    let title = text.trim().to_string();
    if title.is_empty() {
        return Err("inbox: заголовок не может быть пустым".into());
    }
    let mut items = lock_inbox();
    let item = InboxItem {
        id: format!("inbox-{}", items.len() + 1),
        source: InboxSource::Manual,
        title,
        body: None,
        received_at: Utc::now(),
        state: InboxItemState::New,
        triage_hints: Vec::new(),
        extracted_task_id: None,
        source_url: None,
    };
    items.push(item.clone());
    Ok(item)
}

/// Разбор элемента: `process` (с опциональной созданной задачей),
/// `dismiss`, `reopen`.
#[tauri::command(rename_all = "snake_case")]
pub async fn triage_inbox_item(
    state: State<'_, AppState>,
    item_id: String,
    action: String,
    task_id: Option<String>,
) -> Result<(), String> {
    triage_inbox_item_via(&state, item_id, action, task_id).await
}

pub async fn triage_inbox_item_via(
    app: &AppState,
    item_id: String,
    action: String,
    task_id: Option<String>,
) -> Result<(), String> {
    if let Some(api) = server::api(app) {
        let body = json!({ "action": action, "task_id": task_id });
        match api.triage_inbox_item(&item_id, &body).await {
            Ok(()) => return Ok(()),
            Err(error) if error.is_recoverable() => {
                server::mark_unavailable(app, &error);
                if error.is_offline() {
                    server::enqueue(
                        app,
                        "inbox.triage",
                        "inbox",
                        item_id.clone(),
                        json!({ "item_id": item_id, "action": action, "task_id": task_id }),
                    );
                }
            }
            Err(error) => return Err(error.to_string()),
        }
    }
    triage_inbox_item_local(item_id, action, task_id).await
}

async fn triage_inbox_item_local(
    item_id: String,
    action: String,
    task_id: Option<String>,
) -> Result<(), String> {
    let mut items = lock_inbox();
    let item = items
        .iter_mut()
        .find(|item| item.id == item_id)
        .ok_or_else(|| format!("inbox: элемент не найден: {item_id}"))?;
    item.state = match action.as_str() {
        "dismiss" => InboxItemState::Dismissed,
        "process" | "processed" => InboxItemState::Processed,
        "reopen" => InboxItemState::New,
        other => return Err(format!("недопустимое действие разбора: {other}")),
    };
    if let Some(task_id) = task_id {
        item.extracted_task_id = Some(TaskId::new(task_id));
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn app_state() -> AppState {
        AppState::for_tests()
    }

    #[tokio::test]
    async fn create_inbox_item_lists_manual_item() {
        let item = create_inbox_item_via(&app_state(), "  Заметка со встречи  ".into())
            .await
            .unwrap();
        assert_eq!(item.title, "Заметка со встречи");
        assert_eq!(item.state, InboxItemState::New);
        assert_eq!(item.source, InboxSource::Manual);
        assert!(lock_inbox().iter().any(|existing| existing.id == item.id));

        assert!(create_inbox_item_via(&app_state(), "   ".into()).await.is_err());
    }

    #[tokio::test]
    async fn triage_inbox_item_applies_action_and_links_task() {
        let item = create_inbox_item_via(&app_state(), "Разобрать письмо".into())
            .await
            .unwrap();

        triage_inbox_item_via(&app_state(), item.id.clone(), "process".into(), Some("task-inbox-1".into()))
            .await
            .unwrap();
        let stored = lock_inbox().iter().find(|i| i.id == item.id).unwrap().clone();
        assert_eq!(stored.state, InboxItemState::Processed);
        assert_eq!(stored.extracted_task_id.as_ref().map(|id| id.as_str()), Some("task-inbox-1"));

        triage_inbox_item_via(&app_state(), item.id.clone(), "dismiss".into(), None).await.unwrap();
        let stored = lock_inbox().iter().find(|i| i.id == item.id).unwrap().clone();
        assert_eq!(stored.state, InboxItemState::Dismissed);
        assert_eq!(stored.extracted_task_id.as_ref().map(|id| id.as_str()), Some("task-inbox-1"));

        triage_inbox_item_via(&app_state(), item.id.clone(), "reopen".into(), None).await.unwrap();
        let stored = lock_inbox().iter().find(|i| i.id == item.id).unwrap().clone();
        assert_eq!(stored.state, InboxItemState::New);
    }

    #[tokio::test]
    async fn triage_inbox_item_rejects_unknown_action_or_item() {
        let item = create_inbox_item_via(&app_state(), "Неизвестное действие".into())
            .await
            .unwrap();
        assert!(triage_inbox_item_via(&app_state(), item.id.clone(), "archive".into(), None).await.is_err());
        assert!(triage_inbox_item_via(&app_state(), "inbox-missing".into(), "process".into(), None).await.is_err());
    }
}
