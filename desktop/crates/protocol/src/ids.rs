//! Типизированные идентификаторы сущностей.

use serde::{Deserialize, Serialize};
use std::fmt;

macro_rules! id_type {
    ($(#[$doc:meta])* $name:ident) => {
        $(#[$doc])*
        #[derive(Debug, Clone, PartialEq, Eq, Hash, Serialize, Deserialize)]
        #[serde(transparent)]
        pub struct $name(pub String);

        impl $name {
            pub fn new(value: impl Into<String>) -> Self {
                Self(value.into())
            }

            pub fn as_str(&self) -> &str {
                &self.0
            }
        }

        impl fmt::Display for $name {
            fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
                f.write_str(&self.0)
            }
        }

        impl From<String> for $name {
            fn from(value: String) -> Self {
                Self(value)
            }
        }

        impl From<&str> for $name {
            fn from(value: &str) -> Self {
                Self(value.to_string())
            }
        }
    };
}

id_type!(
    /// Идентификатор события журнала (`temporality.event/1`).
    EventId
);
id_type!(
    /// Пользователь / участник.
    PersonId
);
id_type!(
    /// Задача / обязательство.
    TaskId
);
id_type!(
    /// Личный или командный проект.
    ProjectId
);
id_type!(
    /// Командный workspace.
    WorkspaceId
);
id_type!(
    /// Цель workspace.
    GoalId
);
id_type!(
    /// Событие календаря внешнего или внутреннего источника.
    CalendarEventId
);
id_type!(
    /// Временной блок (планируемое выделение времени, не задача).
    TimeBlockId
);
id_type!(
    /// Агент.
    AgentId
);
id_type!(
    /// Задача агента.
    AgentTaskId
);
id_type!(
    /// Saga / управляемый запуск.
    SagaId
);
id_type!(
    /// Артефакт результата работы.
    ArtifactId
);
id_type!(
    /// Версия артефакта.
    ArtifactVersionId
);
id_type!(
    /// Замечание к фрагменту артефакта.
    ArtifactAnnotationId
);
id_type!(
    /// Пакет свидетельств.
    EvidenceId
);
id_type!(
    /// Согласование артефакта или операции.
    ApprovalId
);
id_type!(
    /// Мандат автономии.
    MandateId
);
id_type!(
    /// Запрос на локальный инструмент.
    ToolRequestId
);
id_type!(
    /// Исполнительный узел (Local Execution Node).
    ExecutionNodeId
);
id_type!(
    /// Сессия исполнения на узле.
    ExecutionSessionId
);
id_type!(
    /// Решение Policy/Supervision.
    PolicyDecisionId
);
id_type!(
    /// Контекст проверки Supervisor.
    SupervisorContextId
);
id_type!(
    /// Уведомление.
    NotificationId
);
id_type!(
    /// Виджет рабочего пространства.
    WidgetId
);
id_type!(
    /// Сообщение диалога с агентом.
    MessageId
);
id_type!(
    /// Correlation ID сквозной цепочки событий.
    CorrelationId
);

/// Генерация нового идентификатора (UUID v4) для клиентских сущностей.
pub fn new_id<T: From<String>>() -> T {
    T::from(uuid::Uuid::new_v4().to_string())
}
