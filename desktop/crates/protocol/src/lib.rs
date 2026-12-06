//! Temporality Desktop protocol.
//!
//! Единый источник доменных типов для Desktop-клиента. Модель соответствует §15 ТЗ и
//! переиспользует серверные сущности (`temporality.event/1`, `/v1/workspace/*`, `/v1/agent/*`)
//! вместо создания параллельных моделей данных.

pub mod api;
pub mod entities;
pub mod events;
pub mod execution;
pub mod hitl;
pub mod ids;
pub mod mandate;
pub mod supervision;

pub use api::*;
pub use entities::*;
pub use events::*;
pub use execution::*;
pub use hitl::*;
pub use ids::*;
pub use mandate::*;
pub use supervision::*;

/// Версия протокола Desktop ↔ Server (рукопожатие WebSocket, HTTP-заголовок).
pub const PROTOCOL_VERSION: &str = "temporality.desktop/1";

/// Версия конверта событий, совместимая с серверным журналом.
pub const EVENT_ENVELOPE_VERSION: &str = "temporality.event/1";
