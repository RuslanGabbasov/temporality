//! Конверт событий и потоковый протокол WebSocket (§15.3, §16.1 ТЗ).

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};
use serde_json::Value;

use crate::ids::{CorrelationId, EventId, ExecutionSessionId, TaskId, ToolRequestId};

/// Конверт события журнала, совместимый с `temporality.event/1`.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct EventEnvelope {
    /// Версия конверта; `temporality.event/1`.
    pub version: String,
    pub event_id: EventId,
    /// Тип события (семейство: `task.*`, `agent.*`, `tool.*`, `execution.*`, ...).
    pub event_type: String,
    pub occurred_at: DateTime<Utc>,
    /// Серверное время получения (для диагностики расхождений часов).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub received_at: Option<DateTime<Utc>>,
    pub source: EventSource,
    pub context: EventContext,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub correlation_id: Option<CorrelationId>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub causation_id: Option<EventId>,
    /// Полезная нагрузка конкретного типа события.
    pub data: Value,
    /// Ссылки на свидетельства (evidence refs).
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub evidence: Vec<EvidenceRef>,
}

impl EventEnvelope {
    pub fn new(event_type: impl Into<String>, source: EventSource, context: EventContext, data: Value) -> Self {
        Self {
            version: crate::EVENT_ENVELOPE_VERSION.to_string(),
            event_id: crate::ids::new_id(),
            event_type: event_type.into(),
            occurred_at: Utc::now(),
            received_at: None,
            source,
            context,
            correlation_id: None,
            causation_id: None,
            data,
            evidence: Vec::new(),
        }
    }
}

/// Источник события.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct EventSource {
    /// `temporality`, `agent-kernel`, `desktop`, `local-runtime`, внешняя система.
    pub id: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub kind: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub version: Option<String>,
}

/// Контекст события: проект / запуск / задача / актор.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct EventContext {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub project: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub run: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub task: Option<TaskId>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub actor: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub parent_event_id: Option<EventId>,
}

/// Ссылка на свидетельство.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct EvidenceRef {
    pub evidence_id: crate::ids::EvidenceId,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub kind: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub hash: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub uri: Option<String>,
}

/// Известные семейства событий Desktop (расширяются сервером; `data` — открытая схема).
pub mod event_types {
    pub const TASK_CREATED: &str = "task.created";
    pub const TASK_UPDATED: &str = "task.updated";
    pub const CALENDAR_EVENT_CHANGED: &str = "calendar.event_changed";
    pub const AGENT_STARTED: &str = "agent.started";
    pub const AGENT_BLOCKED: &str = "agent.blocked";
    pub const AGENT_COMPLETED: &str = "agent.completed";
    pub const AGENT_MESSAGE: &str = "agent.message";
    pub const TOOL_REQUESTED: &str = "tool.requested";
    pub const TOOL_AUTHORIZED: &str = "tool.authorized";
    pub const TOOL_DENIED: &str = "tool.denied";
    pub const EXECUTION_STARTED: &str = "execution.started";
    pub const EXECUTION_COMPLETED: &str = "execution.completed";
    pub const RESULT_INSPECTED: &str = "result.inspected";
    pub const HUMAN_APPROVAL_REQUESTED: &str = "human.approval_requested";
    pub const HUMAN_APPROVAL_GRANTED: &str = "human.approval_granted";
    pub const HUMAN_APPROVAL_REJECTED: &str = "human.approval_rejected";
    pub const MANDATE_CHANGED: &str = "mandate.changed";
    pub const SUPERVISOR_INTERVENTION: &str = "supervisor.intervention";
}

// ---------------------------------------------------------------------------
// Потоковый протокол WebSocket
// ---------------------------------------------------------------------------

/// Сообщения клиент → сервер в канале событий.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(tag = "type", content = "payload", rename_all = "snake_case")]
pub enum ClientMessage {
    /// Рукопожатие: версия протокола, идентичность клиента, последний известный курсор.
    Hello(HelloRequest),
    /// Подписка на наборы событий.
    Subscribe(Subscription),
    /// Подтверждение обработки событий до указанного курсора включительно.
    Ack(AckRequest),
    /// Восстановление пропущенных событий с курсора.
    Resume(ResumeRequest),
    Ping,
}

/// Сообщения сервер → клиент.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(tag = "type", content = "payload", rename_all = "snake_case")]
pub enum ServerMessage {
    HelloAck(HelloAck),
    Subscribed(Subscription),
    /// Пакет событий; обрабатывается идемпотентно по `event_id`.
    Events(EventBatch),
    /// Потоковый вывод локального исполнения (отдельный канал, см. execution).
    ExecutionStream(ExecutionStreamChunk),
    Pong,
    Error(ProtocolError),
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct HelloRequest {
    pub protocol_version: String,
    /// Стабильный идентификатор клиента (installation id).
    pub client_id: String,
    pub client_version: String,
    /// Курсор последнего обработанного события для восстановления после переподключения.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub last_event_cursor: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct HelloAck {
    pub protocol_version: String,
    /// Идентификатор серверной сессии подписки.
    pub session_id: String,
    /// Сервер поддерживает восстановление с курсора.
    pub resume_supported: bool,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct Subscription {
    /// Имена наборов: `personal`, `calendar`, `workspaces`, `agents`, `hitl`, `execution`.
    pub topics: Vec<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct AckRequest {
    /// Курсор последнего обработанного события.
    pub cursor: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ResumeRequest {
    pub from_cursor: String,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct EventBatch {
    pub cursor: String,
    pub events: Vec<EventEnvelope>,
    /// `true` — после этого пакета наступает разрыв истории; клиент обязан перезапросить snapshot.
    #[serde(default)]
    pub gap: bool,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ProtocolError {
    pub code: String,
    pub message: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub retryable: Option<bool>,
}

/// Потоковый вывод исполнения (канал execution stream, привязан к запросу).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct ExecutionStreamChunk {
    pub tool_request_id: ToolRequestId,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub session_id: Option<ExecutionSessionId>,
    /// `stdout` | `stderr` | `status` | `progress`.
    pub stream: String,
    pub chunk: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub seq: Option<u64>,
}
