//! Календарь и time blocking (§4 ТЗ).

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};

use crate::ids::{CalendarEventId, PersonId, TaskId, TimeBlockId};
use crate::entities::task::ExternalSourceRef;

/// Событие календаря. Внешние события принадлежат календарному провайдеру (§4.2):
/// Desktop не является их источником истины и не подключается к провайдерам напрямую.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct CalendarEvent {
    pub id: CalendarEventId,
    pub title: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub description: Option<String>,
    pub start: DateTime<Utc>,
    pub end: DateTime<Utc>,
    #[serde(default)]
    pub all_day: bool,
    /// Идентификатор календаря-источника (визуальное различие источников, §4.3).
    pub calendar_id: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub attendees: Vec<PersonId>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub location: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub meeting_url: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub source: Option<ExternalSourceRef>,
    #[serde(default)]
    pub recurring: bool,
}

/// Временной блок — планируемое выделение времени под существующее обязательство.
/// Не является отдельной задачей (§4.4).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct TimeBlock {
    pub id: TimeBlockId,
    pub title: String,
    pub start: DateTime<Utc>,
    pub end: DateTime<Utc>,
    /// Задача, под которую выделено время (может отсутствовать — «фокус»).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub task_id: Option<TaskId>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub calendar_id: Option<String>,
    /// Повторяющийся блок.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub recurrence: Option<crate::entities::task::RecurrenceRule>,
    #[serde(default)]
    pub focus: bool,
}

/// Доступность участника (free/busy) для планирования.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct FreeBusyInterval {
    pub person_id: PersonId,
    pub start: DateTime<Utc>,
    pub end: DateTime<Utc>,
    pub busy: bool,
}

/// Обнаруженный конфликт расписания.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct CalendarConflict {
    pub kind: ConflictKind,
    pub subject: String,
    pub start: DateTime<Utc>,
    pub end: DateTime<Utc>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub overlapping_ids: Vec<String>,
    pub message: String,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ConflictKind {
    /// Пересечение событий.
    EventOverlap,
    /// Перегрузка дня (обязательств больше, чем рабочего времени).
    Overload,
    /// Нехватка времени под обязательство с учётом срока.
    DeadlineRisk,
    /// Конфликт с занятостью участника.
    AttendeeBusy,
}

/// Предложение Supervisor по планированию (§4.5).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct PlanningSuggestion {
    pub id: String,
    pub kind: String,
    pub summary: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub rationale: Option<String>,
    /// Затрагиваемые сущности.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub target_ids: Vec<String>,
    /// Затрагивающие других участников изменения требуют полномочий (§4.5).
    #[serde(default)]
    pub requires_authority: bool,
}
