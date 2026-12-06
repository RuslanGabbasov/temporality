//! Виджеты Personal Cockpit (§12 ТЗ).

use serde::{Deserialize, Serialize};
use serde_json::Value;

use crate::ids::{PersonId, WidgetId};

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum WidgetCategory {
    Personal,
    Team,
    Agents,
    Runtime,
    Extension,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct WidgetPosition {
    pub x: u32,
    pub y: u32,
    pub w: u32,
    pub h: u32,
}

/// Виджет рабочего пространства. Виджеты не могут самостоятельно предоставлять себе
/// дополнительные полномочия (§11.4).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct WidgetSpec {
    pub id: WidgetId,
    pub kind: String,
    pub category: WidgetCategory,
    pub title: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub position: Option<WidgetPosition>,
    /// Интервал автообновления, сек (0 — только по событиям).
    #[serde(default)]
    pub refresh_seconds: u32,
    /// Параметры конфигурации виджета.
    #[serde(default)]
    pub config: Value,
    /// Разрешения, выданные виджету-расширению (capabilities).
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub granted_capabilities: Vec<String>,
    /// Владелец (для синхронизируемого профиля).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub owner: Option<PersonId>,
}

/// Предложение Supervisor установить виджет (§12.4). Установка требует согласия пользователя.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct WidgetSuggestion {
    pub id: String,
    pub widget_kind: String,
    pub rationale: String,
    pub title: String,
}
