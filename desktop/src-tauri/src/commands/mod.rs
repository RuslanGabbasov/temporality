//! Tauri-команды: единственный API доступа UI к системным возможностям (§11.3).
//!
//! Перечень команд зафиксирован в `lib.rs`; сигнатуры и реализация принадлежат
//! потокам разработки (см. docs/temporality-desktop-plan.md, §5).

pub mod agents;
pub mod calendar;
pub mod cockpit;
pub mod connection;
pub mod ecp;
pub mod environments;
pub mod execution;
pub mod gitinspect;
pub mod hitl;
pub mod inbox;
pub mod notifications;
pub mod repos;
pub mod secrets;
pub mod server;
pub mod settings;
pub mod targets;
pub mod tasks;
pub mod teamos;
pub mod worksessions;
pub mod terminal;
