//! Agent Workspace: агенты, задачи агентов, диалоги, активность (§6 ТЗ).

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};
use serde_json::Value;

use crate::ids::{
    AgentId, AgentTaskId, ArtifactId, CorrelationId, MessageId, SagaId, TaskId, WorkspaceId,
};

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Agent {
    pub id: AgentId,
    pub name: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub description: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub model: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub status: Option<AgentStatus>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum AgentStatus {
    Idle,
    Running,
    Waiting,
    Blocked,
    Failed,
    Completed,
}

/// Задача агента. Диалог не является хранилищем состояния долгосрочной работы (§6.2):
/// состояние живёт в задаче/саге, диалог — представление.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AgentTask {
    pub id: AgentTaskId,
    pub agent_id: AgentId,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub saga_id: Option<SagaId>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub source_task_id: Option<TaskId>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub workspace_id: Option<WorkspaceId>,
    pub title: String,
    pub status: AgentStatus,
    /// Текущий этап исполнения (человекочитаемый).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub stage: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub expected_result: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub blocked_reason: Option<String>,
    /// Прогресс 0.0..=1.0.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub progress: Option<f32>,
    /// Использование бюджета мандата.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub budget_used: Option<Value>,
    #[serde(default)]
    pub artifact_ids: Vec<ArtifactId>,
    pub created_at: DateTime<Utc>,
    pub updated_at: DateTime<Utc>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub completed_at: Option<DateTime<Utc>>,
}

/// Сообщение диалога с агентом.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct DialogMessage {
    pub id: MessageId,
    /// `user` | `agent` | `system` | `supervisor`.
    pub role: String,
    pub content: String,
    pub created_at: DateTime<Utc>,
    /// Потоковая генерация завершена.
    #[serde(default)]
    pub done: bool,
    #[serde(default)]
    pub attachment_ids: Vec<ArtifactId>,
    #[serde(default)]
    pub linked_task_ids: Vec<TaskId>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub correlation_id: Option<CorrelationId>,
    /// Служебные сообщения: `turn` — прогресс хода (лента активности в UI),
    /// `turn_failed` — сбой хода (видимое сообщение в таймлайне).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub kind: Option<String>,
}

/// Сводка активности агента для Agent Activity (§6.3): только значимые события.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AgentActivity {
    pub agent_id: AgentId,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub agent_task_id: Option<AgentTaskId>,
    pub occurred_at: DateTime<Utc>,
    /// `started` | `stage` | `blocked` | `help_requested` | `artifact` | `completed` | `failed`.
    pub kind: String,
    pub summary: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub detail: Option<String>,
}
