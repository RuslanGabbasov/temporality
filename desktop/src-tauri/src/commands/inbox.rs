//! Команды Inbox (S2, §3.4).
//!
//! Элементы живут в in-memory хранилище сессии (по образцу `tasks::TASKS`):
//! создание вручную и разбор — создание задачи со связью `source_inbox_item_id`
//! (см. `create_task`), пометка обработанным/отклонённым/открытым заново.

use std::sync::Mutex;

use chrono::Utc;
use protocol::{InboxItem, InboxItemState, InboxSource, TaskId};

static INBOX: Mutex<Vec<InboxItem>> = Mutex::new(Vec::new());

fn lock_inbox() -> std::sync::MutexGuard<'static, Vec<InboxItem>> {
    INBOX.lock().unwrap_or_else(|poisoned| poisoned.into_inner())
}

#[tauri::command(rename_all = "snake_case")]
pub fn list_inbox() -> Result<Vec<InboxItem>, String> {
    Ok(lock_inbox().clone())
}

#[tauri::command(rename_all = "snake_case")]
pub async fn create_inbox_item(text: String) -> Result<InboxItem, String> {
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

    #[tokio::test]
    async fn create_inbox_item_lists_manual_item() {
        let item = create_inbox_item("  Заметка со встречи  ".into()).await.unwrap();
        assert_eq!(item.title, "Заметка со встречи");
        assert_eq!(item.state, InboxItemState::New);
        assert_eq!(item.source, InboxSource::Manual);
        assert!(lock_inbox().iter().any(|existing| existing.id == item.id));

        assert!(create_inbox_item("   ".into()).await.is_err());
    }

    #[tokio::test]
    async fn triage_inbox_item_applies_action_and_links_task() {
        let item = create_inbox_item("Разобрать письмо".into()).await.unwrap();

        triage_inbox_item(item.id.clone(), "process".into(), Some("task-inbox-1".into()))
            .await
            .unwrap();
        let stored = lock_inbox().iter().find(|i| i.id == item.id).unwrap().clone();
        assert_eq!(stored.state, InboxItemState::Processed);
        assert_eq!(stored.extracted_task_id.as_ref().map(|id| id.as_str()), Some("task-inbox-1"));

        triage_inbox_item(item.id.clone(), "dismiss".into(), None).await.unwrap();
        let stored = lock_inbox().iter().find(|i| i.id == item.id).unwrap().clone();
        assert_eq!(stored.state, InboxItemState::Dismissed);
        assert_eq!(stored.extracted_task_id.as_ref().map(|id| id.as_str()), Some("task-inbox-1"));

        triage_inbox_item(item.id.clone(), "reopen".into(), None).await.unwrap();
        let stored = lock_inbox().iter().find(|i| i.id == item.id).unwrap().clone();
        assert_eq!(stored.state, InboxItemState::New);
    }

    #[tokio::test]
    async fn triage_inbox_item_rejects_unknown_action_or_item() {
        let item = create_inbox_item("Неизвестное действие".into()).await.unwrap();
        assert!(triage_inbox_item(item.id.clone(), "archive".into(), None).await.is_err());
        assert!(triage_inbox_item("inbox-missing".into(), "process".into(), None).await.is_err());
    }
}
