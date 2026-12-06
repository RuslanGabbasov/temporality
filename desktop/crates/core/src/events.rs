//! Event Router (§15.3 ТЗ): идемпотентная маршрутизация событий подписчикам.
//!
//! Отвечает за дедупликацию `(source.id, event_id)`, буферизацию пачек [`EventBatch`],
//! отслеживание курсора и обнаружение разрывов истории (gap) с запросом snapshot.

use std::collections::{HashSet, VecDeque};
use std::sync::{Mutex, PoisonError};

use protocol::{AckRequest, EventBatch, EventEnvelope};

/// Идентификатор курсора события для ack/resume.
pub type Cursor = String;

/// Ключ дедупликации событий: `(source.id, event_id)` по модели журнала платформы.
pub fn dedup_key(event: &EventEnvelope) -> String {
    format!("{}:{}", event.source.id, event.event_id)
}

const DEDUP_CAPACITY: usize = 8192;
const BUFFER_CAPACITY: usize = 4096;

/// Результат обработки пачки событий.
#[derive(Debug, Clone, PartialEq)]
pub struct RouterOutcome {
    /// Принятые (не встречавшиеся ранее) события.
    pub accepted: Vec<EventEnvelope>,
    /// Отброшенные дубликаты.
    pub duplicates: u32,
    /// Обнаружен разрыв истории — требуется перезапросить snapshot состояния.
    pub needs_snapshot: bool,
    /// Подтверждение обработки для отправки серверу.
    pub ack: Option<AckRequest>,
}

#[derive(Debug, Default)]
struct DedupIndex {
    keys: HashSet<String>,
    order: VecDeque<String>,
}

impl DedupIndex {
    /// Возвращает `true`, если ключ ранее не встречался.
    fn insert(&mut self, key: String) -> bool {
        if self.keys.insert(key.clone()) {
            self.order.push_back(key);
            while self.order.len() > DEDUP_CAPACITY {
                if let Some(oldest) = self.order.pop_front() {
                    self.keys.remove(&oldest);
                }
            }
            true
        } else {
            false
        }
    }
}

/// Маршрутизатор событий: дедупликация, буферизация, курсор, обнаружение gap.
#[derive(Debug, Default)]
pub struct EventRouter {
    seen: Mutex<DedupIndex>,
    cursor: Mutex<Option<Cursor>>,
    buffer: Mutex<Vec<EventEnvelope>>,
}

impl EventRouter {
    pub fn new() -> Self {
        Self::default()
    }

    /// Обрабатывает пачку событий: дубликаты отбрасываются, курсор продвигается,
    /// разрыв истории (флаг `gap` или скачок числового курсора) помечает запрос snapshot.
    pub fn process_batch(&self, batch: &EventBatch) -> RouterOutcome {
        let mut seen = self.seen.lock().unwrap_or_else(PoisonError::into_inner);
        let mut accepted = Vec::with_capacity(batch.events.len());
        let mut duplicates = 0u32;
        for event in &batch.events {
            if seen.insert(dedup_key(event)) {
                accepted.push(event.clone());
            } else {
                duplicates += 1;
            }
        }

        let previous = self.cursor.lock().unwrap_or_else(PoisonError::into_inner).clone();
        let needs_snapshot = batch.gap || is_discontinuous(previous.as_deref(), &batch.cursor, batch.events.len());

        {
            let mut buffer = self.buffer.lock().unwrap_or_else(PoisonError::into_inner);
            buffer.extend(accepted.iter().cloned());
            let overflow = buffer.len().saturating_sub(BUFFER_CAPACITY);
            if overflow > 0 {
                buffer.drain(..overflow);
            }
        }

        *self.cursor.lock().unwrap_or_else(PoisonError::into_inner) = Some(batch.cursor.clone());

        RouterOutcome {
            accepted,
            duplicates,
            needs_snapshot,
            ack: Some(AckRequest {
                cursor: batch.cursor.clone(),
            }),
        }
    }

    /// Последний подтверждённый курсор (для `hello`/`resume`).
    pub fn cursor(&self) -> Option<Cursor> {
        self.cursor.lock().unwrap_or_else(PoisonError::into_inner).clone()
    }

    /// Устанавливает курсор (после получения snapshot, соответствующего его точке).
    pub fn set_cursor(&self, cursor: Cursor) {
        *self.cursor.lock().unwrap_or_else(PoisonError::into_inner) = Some(cursor);
    }

    /// Забирает накопленные события (например, для применения к состоянию).
    pub fn take_buffered(&self) -> Vec<EventEnvelope> {
        std::mem::take(&mut *self.buffer.lock().unwrap_or_else(PoisonError::into_inner))
    }

    pub fn buffered_len(&self) -> usize {
        self.buffer.lock().unwrap_or_else(PoisonError::into_inner).len()
    }
}

/// Разрыв истории по числовому курсору: `batch.cursor` должен быть ровно
/// `previous + events.len()`. Нечисловые курсоры проверяются только флагом `gap`.
fn is_discontinuous(previous: Option<&str>, cursor: &str, event_count: usize) -> bool {
    let Some((prev, current)) = previous.and_then(|p| p.parse::<u64>().ok()).zip(cursor.parse::<u64>().ok()) else {
        return false;
    };
    current != prev + event_count as u64
}

#[cfg(test)]
mod tests {
    use protocol::{EventBatch, EventContext, EventEnvelope, EventSource};
    use serde_json::json;

    use super::*;

    fn event(id: &str) -> EventEnvelope {
        EventEnvelope {
            event_id: id.into(),
            ..EventEnvelope::new(
                "task.created",
                EventSource {
                    id: "mock-server".into(),
                    kind: None,
                    version: None,
                },
                EventContext::default(),
                json!({}),
            )
        }
    }

    fn batch(cursor: &str, events: Vec<EventEnvelope>, gap: bool) -> EventBatch {
        EventBatch {
            cursor: cursor.into(),
            events,
            gap,
        }
    }

    #[test]
    fn deduplication_drops_repeated_source_event_pairs() {
        let router = EventRouter::new();
        let first = router.process_batch(&batch("1", vec![event("e1"), event("e2")], false));
        assert_eq!(first.accepted.len(), 2);
        assert_eq!(first.duplicates, 0);

        let second = router.process_batch(&batch("2", vec![event("e2"), event("e3")], false));
        assert_eq!(second.accepted.len(), 1);
        assert_eq!(second.accepted[0].event_id.as_str(), "e3");
        assert_eq!(second.duplicates, 1);
    }

    #[test]
    fn same_event_id_from_other_source_is_not_a_duplicate() {
        let router = EventRouter::new();
        let mut other = event("e1");
        other.source.id = "another".into();
        let outcome = router.process_batch(&batch("2", vec![event("e1"), other], false));
        assert_eq!(outcome.accepted.len(), 2);
    }

    #[test]
    fn gap_flag_requests_snapshot() {
        let router = EventRouter::new();
        router.process_batch(&batch("1", vec![event("e1")], false));
        let outcome = router.process_batch(&batch("5", vec![event("e5")], true));
        assert!(outcome.needs_snapshot);
    }

    #[test]
    fn cursor_jump_detected_as_gap_without_flag() {
        let router = EventRouter::new();
        router.process_batch(&batch("1", vec![event("e1")], false));
        let outcome = router.process_batch(&batch("7", vec![event("e7")], false));
        assert!(outcome.needs_snapshot);
    }

    #[test]
    fn continuous_batches_do_not_request_snapshot() {
        let router = EventRouter::new();
        router.process_batch(&batch("1", vec![event("e1")], false));
        let outcome = router.process_batch(&batch("3", vec![event("e2"), event("e3")], false));
        assert!(!outcome.needs_snapshot);
        assert_eq!(outcome.ack.as_ref().map(|a| a.cursor.as_str()), Some("3"));
        assert_eq!(router.cursor().as_deref(), Some("3"));
    }

    #[test]
    fn buffered_events_accumulate_until_taken() {
        let router = EventRouter::new();
        router.process_batch(&batch("1", vec![event("e1")], false));
        router.process_batch(&batch("2", vec![event("e2")], false));
        assert_eq!(router.buffered_len(), 2);
        let buffered = router.take_buffered();
        assert_eq!(buffered.len(), 2);
        assert_eq!(router.buffered_len(), 0);
    }
}
