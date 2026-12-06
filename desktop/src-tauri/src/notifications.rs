//! Система уведомлений (§13 ТЗ): управление вниманием, а не информационный шум.
//!
//! Классы и приоритеты, агрегация по `group_key`, режим Focus / Do Not Disturb,
//! отсутствие дублирования каналов, настройки per-agent/per-workspace,
//! глубокие ссылки (`action_route`) и нативные уведомления ОС.
#![allow(dead_code)]

use std::collections::HashMap;
use std::sync::OnceLock;
use std::time::Duration;

use chrono::{DateTime, Utc};
use protocol::ids::{new_id, NotificationId};
use protocol::{Notification, NotificationClass, NotificationPriority, NotificationSettings};
use tauri::{App, AppHandle};
use tauri_plugin_notification::NotificationExt;

/// Окно дедупликации: одинаковые события из разных каналов не дублируются.
const DEDUP_WINDOW: Duration = Duration::from_secs(60);

/// Значимость класса уведомления для порога нативного показа.
pub fn class_severity(class: NotificationClass) -> u8 {
    match class {
        NotificationClass::Informational => 0,
        NotificationClass::Progress => 1,
        NotificationClass::Runtime => 2,
        NotificationClass::Success => 3,
        NotificationClass::Attention => 4,
        NotificationClass::Critical => 5,
    }
}

/// Настройки уведомлений по умолчанию: нативно — только требующие внимания.
pub fn default_settings() -> NotificationSettings {
    NotificationSettings {
        do_not_disturb: false,
        min_native_class: NotificationClass::Attention,
        per_origin: Vec::new(),
    }
}

/// Результат публикации уведомления.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum PushOutcome {
    /// Уведомление добавлено.
    Added(NotificationId),
    /// Событие агрегировано в существующее уведомление группы.
    Aggregated { into: NotificationId, total: u32 },
    /// Дубликат недавнего события — повторно не показывается.
    Duplicate,
    /// Источник отключён в настройках.
    Suppressed,
}

/// Хранилище уведомлений локального профиля.
#[derive(Debug, Clone)]
pub struct NotificationStore {
    items: Vec<Notification>,
    settings: NotificationSettings,
    recent_keys: Vec<(DateTime<Utc>, String)>,
    group_counts: HashMap<String, u32>,
}

impl Default for NotificationStore {
    fn default() -> Self {
        Self {
            items: Vec::new(),
            settings: default_settings(),
            recent_keys: Vec::new(),
            group_counts: HashMap::new(),
        }
    }
}

impl NotificationStore {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn settings(&self) -> &NotificationSettings {
        &self.settings
    }

    pub fn set_settings(&mut self, settings: NotificationSettings) -> NotificationSettings {
        self.settings = settings;
        self.settings.clone()
    }

    /// Список уведомлений: новые первыми.
    pub fn list(&self) -> Vec<Notification> {
        self.items.clone()
    }

    pub fn unread_count(&self) -> usize {
        self.items.iter().filter(|n| !n.read).count()
    }

    /// Уведомления, требующие решения/внимания (Attention + Critical, непрочитанные).
    pub fn attention_required(&self) -> usize {
        self.items
            .iter()
            .filter(|n| {
                !n.read
                    && matches!(
                        n.class,
                        NotificationClass::Attention | NotificationClass::Critical
                    )
            })
            .count()
    }

    pub fn critical_unread(&self) -> usize {
        self.items
            .iter()
            .filter(|n| !n.read && n.class == NotificationClass::Critical)
            .count()
    }

    /// Пометить уведомление прочитанным; `false` — идентификатор не найден.
    pub fn mark_read(&mut self, notification_id: &str) -> bool {
        match self
            .items
            .iter_mut()
            .find(|n| n.id.as_str() == notification_id)
        {
            Some(item) => {
                item.read = true;
                true
            }
            None => false,
        }
    }

    /// Включён ли источник в настройках (точное имя или префикс `agent:*`).
    pub fn origin_enabled(&self, origin: Option<&str>) -> bool {
        let Some(origin) = origin else {
            return true;
        };
        let mut decision = true;
        for (pattern, enabled) in &self.settings.per_origin {
            let matched = if let Some(prefix) = pattern.strip_suffix('*') {
                origin.starts_with(prefix)
            } else {
                pattern == origin
            };
            if matched {
                decision = *enabled;
            }
        }
        decision
    }

    /// Показывать ли уведомление нативно с учётом DND и настроек.
    pub fn native_allowed(&self, notification: &Notification) -> bool {
        if !self.origin_enabled(notification.origin.as_deref()) {
            return false;
        }
        if self.settings.do_not_disturb {
            // Focus: только критичные события прерывают пользователя.
            return notification.class == NotificationClass::Critical
                || notification.priority == NotificationPriority::Urgent;
        }
        class_severity(notification.class) >= class_severity(self.settings.min_native_class)
    }

    /// Публикация уведомления: дедупликация, агрегация по `group_key`, добавление.
    pub fn push(&mut self, mut event: Notification, now: DateTime<Utc>) -> PushOutcome {
        if !self.origin_enabled(event.origin.as_deref()) {
            return PushOutcome::Suppressed;
        }
        let key = dedup_key(&event);
        self.recent_keys
            .retain(|(at, _)| now.signed_duration_since(*at) <= chrono::Duration::from_std(DEDUP_WINDOW).unwrap_or_default());
        if self.recent_keys.iter().any(|(_, k)| k == &key) {
            return PushOutcome::Duplicate;
        }
        self.recent_keys.push((now, key));

        if let Some(group_key) = event.group_key.clone() {
            let existing = self.items.iter_mut().find(|n| {
                !n.read && n.group_key.as_deref() == Some(group_key.as_str())
            });
            if let Some(existing) = existing {
                let count = self.group_counts.entry(group_key).or_insert(1);
                *count += 1;
                let total = *count;
                existing.body = Some(match existing.body.take() {
                    Some(body) => format!("{body} (всего: {total})"),
                    None => format!("Всего событий: {total}"),
                });
                if event.priority > existing.priority {
                    existing.priority = event.priority;
                }
                return PushOutcome::Aggregated {
                    into: existing.id.clone(),
                    total,
                };
            }
            self.group_counts.entry(group_key).or_insert(1);
        }

        event.read = false;
        let id = event.id.clone();
        self.items.insert(0, event);
        PushOutcome::Added(id)
    }
}

fn dedup_key(event: &Notification) -> String {
    format!(
        "{:?}|{}|{}|{}",
        event.class,
        event.title,
        event.body.as_deref().unwrap_or(""),
        event.origin.as_deref().unwrap_or("")
    )
}

/// Создание уведомления с глубокой ссылкой на диалог/операцию (§13.3).
pub fn make_notification(
    class: NotificationClass,
    priority: NotificationPriority,
    title: &str,
    body: Option<&str>,
    action_route: Option<&str>,
    group_key: Option<&str>,
    origin: Option<&str>,
) -> Notification {
    Notification {
        id: new_id::<NotificationId>(),
        class,
        priority,
        title: title.to_string(),
        body: body.map(str::to_string),
        created_at: Utc::now(),
        action_route: action_route.map(str::to_string),
        group_key: group_key.map(str::to_string),
        read: false,
        origin: origin.map(str::to_string),
    }
}

static APP_HANDLE: OnceLock<AppHandle> = OnceLock::new();

/// Инициализация системы уведомлений: сохранение хэндла приложения для
/// нативных уведомлений ОС.
pub fn init(app: &App) -> tauri::Result<()> {
    let _ = APP_HANDLE.set(app.handle().clone());
    Ok(())
}

/// Нативное уведомление ОС через `tauri-plugin-notification`.
pub fn show_native(event: &Notification) {
    let Some(app) = APP_HANDLE.get() else {
        return;
    };
    let mut builder = app.notification().builder().title(event.title.clone());
    if let Some(body) = &event.body {
        builder = builder.body(body.clone());
    }
    let _ = builder.show();
}

/// Публикация уведомления с показом нативного уведомления по настройкам.
pub fn dispatch(
    store: &mut NotificationStore,
    event: Notification,
    now: DateTime<Utc>,
) -> PushOutcome {
    let native = store.native_allowed(&event);
    let outcome = store.push(event.clone(), now);
    if native && matches!(outcome, PushOutcome::Added(_)) {
        show_native(&event);
    }
    outcome
}

#[cfg(test)]
mod tests {
    use super::*;
    use protocol::ids::new_id;

    fn notification(group_key: Option<&str>, origin: Option<&str>) -> Notification {
        make_notification(
            NotificationClass::Attention,
            NotificationPriority::Normal,
            "Требуется решение",
            Some("агент ожидает согласования"),
            Some("hitl://request/1"),
            group_key,
            origin,
        )
    }

    #[test]
    fn aggregates_events_by_group_key() {
        let mut store = NotificationStore::new();
        let now = Utc::now();
        let first = store.push(notification(Some("agent-1:progress"), None), now);
        assert!(matches!(first, PushOutcome::Added(_)));

        let second = store.push(
            make_notification(
                NotificationClass::Attention,
                NotificationPriority::Normal,
                "Требуется решение",
                Some("этап 2: агент ожидает согласования"),
                None,
                Some("agent-1:progress"),
                None,
            ),
            now,
        );
        assert!(matches!(second, PushOutcome::Aggregated { total: 2, .. }));
        assert_eq!(store.list().len(), 1);
        assert!(store.list()[0]
            .body
            .as_deref()
            .unwrap()
            .contains("всего: 2"));
    }

    #[test]
    fn duplicates_from_multiple_channels_are_not_repeated() {
        let mut store = NotificationStore::new();
        let now = Utc::now();
        let mut original = notification(None, Some("workspace:ws-1"));
        original.id = new_id::<NotificationId>();
        let mut duplicate = original.clone();
        duplicate.id = new_id::<NotificationId>();

        assert!(matches!(
            store.push(original, now),
            PushOutcome::Added(_)
        ));
        assert_eq!(store.push(duplicate, now), PushOutcome::Duplicate);
        assert_eq!(store.list().len(), 1);

        // После окна дедупликации событие может повториться.
        let later = now + chrono::Duration::seconds(61);
        let mut later_notification = notification(None, Some("workspace:ws-1"));
        later_notification.id = new_id::<NotificationId>();
        assert!(matches!(
            store.push(later_notification, later),
            PushOutcome::Added(_)
        ));
    }

    #[test]
    fn focus_mode_suppresses_all_but_critical() {
        let mut store = NotificationStore::new();
        store.set_settings(NotificationSettings {
            do_not_disturb: true,
            ..default_settings()
        });

        let attention = notification(None, None);
        assert!(!store.native_allowed(&attention));

        let critical = make_notification(
            NotificationClass::Critical,
            NotificationPriority::Urgent,
            "Сбой локального исполнения",
            None,
            None,
            None,
            Some("runtime"),
        );
        assert!(store.native_allowed(&critical));
    }

    #[test]
    fn per_origin_settings_suppress_sources() {
        let mut store = NotificationStore::new();
        store.set_settings(NotificationSettings {
            do_not_disturb: false,
            min_native_class: NotificationClass::Attention,
            per_origin: vec![("agent:noisy".into(), false), ("workspace:*".into(), true)],
        });

        let noisy = notification(None, Some("agent:noisy"));
        assert_eq!(store.push(noisy, Utc::now()), PushOutcome::Suppressed);
        assert_eq!(store.list().len(), 0);

        let workspace = notification(None, Some("workspace:ws-9"));
        assert!(store.native_allowed(&workspace));
    }

    #[test]
    fn mark_read_and_counts() {
        let mut store = NotificationStore::new();
        let id = match store.push(notification(None, None), Utc::now()) {
            PushOutcome::Added(id) => id,
            other => panic!("unexpected outcome: {other:?}"),
        };
        store.push(
            make_notification(
                NotificationClass::Critical,
                NotificationPriority::Urgent,
                "Сбой",
                None,
                None,
                None,
                Some("runtime"),
            ),
            Utc::now(),
        );
        assert_eq!(store.unread_count(), 2);
        assert_eq!(store.attention_required(), 2);
        assert_eq!(store.critical_unread(), 1);

        assert!(store.mark_read(id.as_str()));
        assert!(!store.mark_read("missing"));
        assert_eq!(store.unread_count(), 1);
    }
}
