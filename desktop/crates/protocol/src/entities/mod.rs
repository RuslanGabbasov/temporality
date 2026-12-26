//! Доменные сущности Desktop (§15.1 ТЗ). Источник истины — сервер; локально — проекции.

pub mod agent;
pub mod artifact;
pub mod ecp;
pub mod calendar;
pub mod inbox;
pub mod notification;
pub mod person;
pub mod project;
pub mod repository;
pub mod task;
pub mod widget;
pub mod workspace;

pub use agent::*;
pub use artifact::*;
pub use ecp::*;
pub use calendar::*;
pub use inbox::*;
pub use notification::*;
pub use person::*;
pub use project::*;
pub use repository::*;
pub use task::*;
pub use widget::*;
pub use workspace::*;
