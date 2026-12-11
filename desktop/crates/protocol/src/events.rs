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
    #[serde(default)]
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
    /// Временные блоки календаря (time blocking, §4.4): `data` несёт тело `time_block`.
    pub const TIME_BLOCK_CREATED: &str = "calendar.time_block_created";
    pub const TIME_BLOCK_UPDATED: &str = "calendar.time_block_updated";
    /// В `data` — только `time_block_id`, тела блока нет.
    pub const TIME_BLOCK_DELETED: &str = "calendar.time_block_deleted";
    pub const AGENT_STARTED: &str = "agent.started";
    pub const AGENT_BLOCKED: &str = "agent.blocked";
    pub const AGENT_COMPLETED: &str = "agent.completed";
    pub const AGENT_MESSAGE: &str = "agent.message";
    /// Поток диалога удалён или архивирован (§3.2 редизайна UX):
    /// `agent_task_id` + флаги `deleted`/`archived`; поток исчезает из списков.
    pub const AGENT_DIALOG_DELETED: &str = "agent.dialog_deleted";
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
    /// Живой поток текста модели (эфемерный: без курсора и ack, дельты
    /// могут теряться — durable-журнал и ответ хода остаются истиной).
    TokenStream(TokenStream),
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

/// Живой поток текста модели (сообщение `token_stream`): события шины
/// токенов рана, накопленные по ходу. Смена хода сбрасывает сегмент —
/// получатель заменяет текст при получении каждого сообщения.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct TokenStream {
    /// Ключ подписки шины токенов: `run_id` события или ключ
    /// conversation-хода (`conversationTokenStreamKey`).
    pub run_id: String,
    /// Задача события, по которому встало подписка (может быть пустой).
    #[serde(default)]
    pub task_id: String,
    /// Номер хода текущего сегмента.
    #[serde(default)]
    pub turn: u64,
    /// `snapshot` | `delta` | `done`.
    #[serde(default)]
    pub kind: String,
    /// Накопленный текст хода (не фрагмент): сообщение самодостаточно,
    /// потеря дельт безвредна.
    #[serde(default)]
    pub text: String,
    #[serde(default)]
    pub reasoning: String,
    /// Имя инструмента текущего вызова (накопленные аргументы — `args`).
    #[serde(default)]
    pub tool: String,
    #[serde(default)]
    pub args: String,
}

#[cfg(test)]
mod tests {
    use serde_json::json;

    use super::*;

    #[test]
    fn token_stream_deserializes_by_type_tag() {
        let message: ServerMessage = serde_json::from_value(json!({
            "type": "token_stream",
            "payload": {
                "run_id": "conversation:conv-1:dm-1",
                "task_id": "",
                "turn": 1,
                "kind": "delta",
                "text": "Привет",
                "reasoning": "тихо",
                "tool": "",
                "args": ""
            }
        }))
        .unwrap();
        match message {
            ServerMessage::TokenStream(stream) => {
                assert_eq!(stream.run_id, "conversation:conv-1:dm-1");
                assert_eq!(stream.task_id, "");
                assert_eq!(stream.turn, 1);
                assert_eq!(stream.kind, "delta");
                assert_eq!(stream.text, "Привет");
                assert_eq!(stream.reasoning, "тихо");
            }
            other => panic!("ожидался token_stream, получено: {other:?}"),
        }
    }

    #[test]
    fn token_stream_ignores_unknown_fields_and_missing_payload_fields() {
        let message: ServerMessage = serde_json::from_value(json!({
            "type": "token_stream",
            "payload": {"run_id": "run-1", "kind": "snapshot", "future_field": true},
            "future_top_level": 42
        }))
        .unwrap();
        match message {
            ServerMessage::TokenStream(stream) => {
                assert_eq!(stream.run_id, "run-1");
                assert_eq!(stream.kind, "snapshot");
                assert_eq!(stream.turn, 0);
                assert_eq!(stream.text, "");
            }
            other => panic!("ожидался token_stream, получено: {other:?}"),
        }
    }

    #[test]
    fn token_stream_serializes_with_type_tag() {
        let message = ServerMessage::TokenStream(TokenStream {
            run_id: "run-1".into(),
            task_id: "task-1".into(),
            turn: 2,
            kind: "done".into(),
            text: "Итог".into(),
            reasoning: String::new(),
            tool: String::new(),
            args: String::new(),
        });
        let value = serde_json::to_value(&message).unwrap();
        assert_eq!(value["type"], "token_stream");
        assert_eq!(value["payload"]["run_id"], "run-1");
        assert_eq!(value["payload"]["task_id"], "task-1");
        assert_eq!(value["payload"]["kind"], "done");
    }
}
