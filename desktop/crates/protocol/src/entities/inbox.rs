//! Inbox — единая точка поступления информации (§3.4 ТЗ).

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};

use crate::ids::{PersonId, ProjectId, TaskId, WorkspaceId};

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct InboxItem {
    pub id: String,
    /// Источник поступления.
    pub source: InboxSource,
    pub title: String,
    /// Исходное содержимое (текст, резюме письма, заметки встречи).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub body: Option<String>,
    pub received_at: DateTime<Utc>,
    pub state: InboxItemState,
    /// Предложения Supervisor по разбору (тип, обязательства, сроки, участники, дубликаты).
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub triage_hints: Vec<TriageHint>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub extracted_task_id: Option<TaskId>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub source_url: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(tag = "kind", rename_all = "snake_case")]
pub enum InboxSource {
    Manual,
    AgentDialog { agent_id: String },
    Email,
    CalendarEvent,
    ExternalTaskSystem,
    Workspace { workspace_id: WorkspaceId },
    Meeting,
    Note,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum InboxItemState {
    New,
    Triaging,
    Processed,
    Dismissed,
}

/// Подсказка разбора Inbox. Создание задачи — только после определения достаточных
/// оснований; ручной разбор без LLM остаётся доступным (§3.4).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct TriageHint {
    /// `type` | `obligation` | `deadline` | `person` | `project` | `duplicate` | `delegate`.
    pub kind: String,
    pub value: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub confidence: Option<f32>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub due_at: Option<DateTime<Utc>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub person_id: Option<PersonId>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub project_id: Option<ProjectId>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub duplicate_of_item_id: Option<String>,
}
