//! Диагностика соединения и синхронизации (§11.2 ТЗ): счётчики для Settings и Quick Panel.

use std::sync::atomic::{AtomicU32, Ordering};
use std::sync::{Mutex, PoisonError};

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};

/// Сводка состояния для Settings и Quick Panel.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize, Default)]
pub struct DiagnosticsSnapshot {
    pub connection_state: String,
    pub last_event_at: Option<String>,
    pub queued_mutations: u32,
    reconnect_attempts: u32,
    pub protocol_version: String,
    /// Состояние авторизации: `unconfigured` | `authenticated` | `unauthenticated`.
    #[serde(default)]
    pub auth_state: String,
    /// Изменения, которые сервер отверг по существу (§16.3): они сняты с
    /// очереди и повторены не будут. Пользователь обязан о них знать — иначе
    /// его правка исчезает молча, а единственным следом остаётся растущее
    /// число «Ожидает синхронизации».
    #[serde(default)]
    pub rejected_mutations: u32,
    /// Причина последнего отказа — та, что показывается пользователю.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub sync_error: Option<String>,
}

/// Счётчики соединения и синхронизации; обновляются Connection Manager'ом и State Sync.
#[derive(Debug, Default)]
pub struct DiagnosticsCollector {
    connection_state: Mutex<String>,
    last_event_at: Mutex<Option<String>>,
    queued_mutations: AtomicU32,
    reconnect_attempts: AtomicU32,
}

impl DiagnosticsCollector {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn set_connection_state(&self, state: impl Into<String>) {
        *self.connection_state.lock().unwrap_or_else(PoisonError::into_inner) = state.into();
    }

    pub fn record_event_at(&self, at: DateTime<Utc>) {
        *self.last_event_at.lock().unwrap_or_else(PoisonError::into_inner) = Some(at.to_rfc3339());
    }

    pub fn record_queued_mutations(&self, count: u32) {
        self.queued_mutations.store(count, Ordering::Relaxed);
    }

    pub fn record_reconnect_attempt(&self) {
        self.reconnect_attempts.fetch_add(1, Ordering::Relaxed);
    }

    pub fn reset_reconnect_attempts(&self) {
        self.reconnect_attempts.store(0, Ordering::Relaxed);
    }

    pub fn snapshot(&self) -> DiagnosticsSnapshot {
        DiagnosticsSnapshot {
            connection_state: self.connection_state.lock().unwrap_or_else(PoisonError::into_inner).clone(),
            last_event_at: self.last_event_at.lock().unwrap_or_else(PoisonError::into_inner).clone(),
            queued_mutations: self.queued_mutations.load(Ordering::Relaxed),
            reconnect_attempts: self.reconnect_attempts.load(Ordering::Relaxed),
            protocol_version: protocol::PROTOCOL_VERSION.to_string(),
            auth_state: "unknown".to_string(),
            // Заполняется вызывающим (get_connection_status) из State Sync:
            // коллектор про очередь не знает.
            rejected_mutations: 0,
            sync_error: None,
        }
    }
}
