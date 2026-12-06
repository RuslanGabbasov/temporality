//! Уведомления (§13 ТЗ): управление вниманием, а не информационный шум.

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};

use crate::ids::NotificationId;

/// Классы уведомлений (§13.2).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum NotificationClass {
    Informational,
    Progress,
    Success,
    Attention,
    Critical,
    Runtime,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Default, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum NotificationPriority {
    #[default]
    Normal,
    High,
    Urgent,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Notification {
    pub id: NotificationId,
    pub class: NotificationClass,
    pub priority: NotificationPriority,
    pub title: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub body: Option<String>,
    pub created_at: DateTime<Utc>,
    /// Глубокая ссылка: диалог, операция, запрос HITL (§13.3).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub action_route: Option<String>,
    /// Агрегация однотипных событий: ключ группы.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub group_key: Option<String>,
    #[serde(default)]
    pub read: bool,
    /// Источник: агент, workspace, runtime, supervisor.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub origin: Option<String>,
}

/// Настройки уведомлений (§13.3).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct NotificationSettings {
    /// Режим Focus / Do Not Disturb.
    pub do_not_disturb: bool,
    /// Минимальный класс, показываемый нативно.
    pub min_native_class: NotificationClass,
    /// Переопределения по агентам и workspace: `origin` → включено.
    pub per_origin: Vec<(String, bool)>,
}
