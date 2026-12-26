//! Rust Core (§11.2 ТЗ): инфраструктурный слой Desktop, независимый от UI.
//!
//! Модули:
//! - [`connection`] — Connection Manager: HTTP + WebSocket, переподключение, ack/resume;
//! - [`transport`] — транспорт потокового протокола: trait, WS-реализация, in-memory duplex;
//! - [`http`] — HTTP API: команды, снимки состояния, исполнение offline-очереди;
//! - [`auth`] — аутентификация, хранение credentials (Secure Storage);
//! - [`events`] — Event Router: идемпотентная маршрутизация событий подписчикам;
//! - [`state`] — State Synchronization: снимки, дельты, offline-очередь, конфликты;
//! - [`persistence`] — сохранение offline-очереди и курсора событий на диск;
//! - [`diagnostics`] — диагностика соединения и синхронизации;
//! - [`ecpapi`] — Execution Control Plane: Control Room, вмешательства, события исполнения;
//! - [`tls`] — TLS-конфигурация клиента (native-tls: системные корни, dev-расширения).

pub mod auth;
pub mod connection;
pub mod diagnostics;
pub mod ecpapi;
pub mod events;
pub mod http;
pub mod persistence;
pub mod serverapi;
pub mod state;
pub mod sync;
#[cfg(test)]
mod testutil;
pub mod tls;
pub mod transport;
pub mod wire_compat;
