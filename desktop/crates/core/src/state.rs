//! State Synchronization (§15.2, §16.3 ТЗ): редьюсер событий в снимок состояния,
//! offline-очередь безопасных изменений и восстановление через [`ReconcileOutcome`].

use std::collections::{HashMap, VecDeque};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex, PoisonError};

use chrono::Utc;
use futures_util::future::BoxFuture;
use serde::{Deserialize, Serialize};

use protocol::api::SyncConflict;
use protocol::events::event_types;
use protocol::{
    AgentId, AgentStatus, AgentTaskId, CalendarEvent, EventEnvelope, ExecutionSession,
    HITLRequestState, HITLRequestWithContext, Mandate, Task, TimeBlock, TimeBlockId,
    UserStateSnapshot,
};

/// Элемент offline-очереди безопасных пользовательских изменений.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct QueuedMutation {
    pub id: String,
    pub entity_type: String,
    pub entity_id: String,
    pub operation: String,
    pub payload: serde_json::Value,
    /// Версия сущности в момент постановки в очередь (оптимистическая блокировка).
    pub base_version: Option<u64>,
    pub queued_at: chrono::DateTime<chrono::Utc>,
}

impl QueuedMutation {
    pub fn new(
        entity_type: impl Into<String>,
        entity_id: impl Into<String>,
        operation: impl Into<String>,
        payload: serde_json::Value,
    ) -> Self {
        Self {
            id: uuid::Uuid::new_v4().to_string(),
            entity_type: entity_type.into(),
            entity_id: entity_id.into(),
            operation: operation.into(),
            payload,
            base_version: None,
            queued_at: Utc::now(),
        }
    }
}

/// Результат прохождения очереди при восстановлении соединения.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize, Default)]
pub struct ReconcileOutcome {
    pub applied: Vec<String>,
    pub conflicts: Vec<SyncConflict>,
    /// Изменения, которые сервер отверг по существу (4xx, неподдерживаемая
    /// операция): они сняты с очереди и НЕ будут повторены — но пользователь
    /// обязан о них узнать, иначе его правка просто исчезнет молча.
    #[serde(default)]
    pub rejected: Vec<SyncConflict>,
    /// Изменения, оставшиеся в очереди из-за недоступности сервера: попытка
    /// повторится, ничего не потеряно.
    #[serde(default)]
    pub deferred: usize,
}

/// Ошибка применения мутации на сервере.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct MutationError {
    pub message: String,
    pub server_version: Option<u64>,
    /// Сервер сейчас недоступен (сеть, 5xx): изменение ОСТАЁТСЯ в очереди и
    /// будет отправлено позже. `false` — сервер отверг изменение по существу,
    /// повтор ничего не изменит.
    pub retryable: bool,
}

/// Исполнитель мутаций offline-очереди: боевой — через HTTP API сервера,
/// в тестах — in-memory реализация.
pub trait MutationExecutor: Send + Sync {
    /// Текущая версия сущности на сервере; `None` — версия неизвестна (сервер проверит сам).
    fn current_version(&self, entity_type: &str, entity_id: &str) -> BoxFuture<'_, Option<u64>>;

    /// Идемпотентное применение изменения (повтор по `QueuedMutation.id` не даёт эффекта).
    fn apply(&self, mutation: &QueuedMutation) -> BoxFuture<'_, Result<(), MutationError>>;
}

/// Offline-очередь безопасных изменений с проверкой конфликтов при восстановлении.
#[derive(Debug, Default)]
pub struct OfflineQueue {
    pending: VecDeque<QueuedMutation>,
    applied_ids: std::collections::HashSet<String>,
}

impl OfflineQueue {
    pub fn new() -> Self {
        Self::default()
    }

    /// Ставит изменение в очередь; `false` — идентификатор уже в очереди.
    pub fn enqueue(&mut self, mutation: QueuedMutation) -> bool {
        if self.pending.iter().any(|m| m.id == mutation.id) {
            return false;
        }
        self.pending.push_back(mutation);
        true
    }

    pub fn len(&self) -> usize {
        self.pending.len()
    }

    pub fn is_empty(&self) -> bool {
        self.pending.is_empty()
    }

    pub fn pending(&self) -> impl Iterator<Item = &QueuedMutation> {
        self.pending.iter()
    }

    pub fn applied_ids(&self) -> impl Iterator<Item = &str> {
        self.applied_ids.iter().map(String::as_str)
    }

    /// Восстанавливает очередь после перезапуска; уже применённые мутации
    /// не повторяются (идемпотентность).
    pub fn restore(&mut self, pending: Vec<QueuedMutation>, applied_ids: Vec<String>) {
        self.applied_ids = applied_ids.into_iter().collect();
        self.pending = pending
            .into_iter()
            .filter(|mutation| !self.applied_ids.contains(&mutation.id))
            .collect();
    }

    /// Снимает с очереди изменения сущности: удаление блока отменяет его
    /// отложенное офлайн-создание — иначе реплей «воскресит» удалённое.
    pub fn cancel_entity(&mut self, entity_type: &str, entity_id: &str) -> usize {
        let before = self.pending.len();
        self.pending
            .retain(|mutation| !(mutation.entity_type == entity_type && mutation.entity_id == entity_id));
        before - self.pending.len()
    }

    /// Прогоняет очередь: изменения с совпадающей базовой версией применяются,
    /// конфликтующие возвращаются в [`ReconcileOutcome::conflicts`] для решения пользователя.
    /// Уже применённые мутации не повторяются (идемпотентность).
    ///
    /// Судьба изменения зависит от причины отказа — раньше любое применение
    /// снималось с очереди и при ошибке просто пропадало в `conflicts`:
    ///
    /// * сервер НЕДОСТУПЕН (`retryable`) — изменение ВОЗВРАЩАЕТСЯ в очередь,
    ///   попытка повторится; ничего не потеряно, и счётчик честно показывает,
    ///   сколько ждёт отправки;
    /// * сервер ОТВЕРГ по существу — повтор бессмысленен, изменение снимается,
    ///   но попадает в [`ReconcileOutcome::rejected`]: это то, о чём
    ///   пользователь обязан узнать.
    pub async fn reconcile(&mut self, executor: &dyn MutationExecutor) -> ReconcileOutcome {
        let mut outcome = ReconcileOutcome::default();
        // Отложенные копятся отдельно и возвращаются в очередь после прохода:
        // порядок пользовательских изменений сохраняется.
        let mut deferred: Vec<QueuedMutation> = Vec::new();
        while let Some(mutation) = self.pending.pop_front() {
            if self.applied_ids.contains(&mutation.id) {
                outcome.applied.push(mutation.id);
                continue;
            }

            let server_version = executor.current_version(&mutation.entity_type, &mutation.entity_id).await;
            if let (Some(base), Some(server)) = (mutation.base_version, server_version) {
                if base != server {
                    outcome.conflicts.push(SyncConflict {
                        entity_type: mutation.entity_type.clone(),
                        entity_id: mutation.entity_id.clone(),
                        base_version: mutation.base_version,
                        server_version,
                        message: format!("version conflict: base={base}, server={server}"),
                    });
                    continue;
                }
            }

            match executor.apply(&mutation).await {
                Ok(()) => {
                    self.applied_ids.insert(mutation.id.clone());
                    outcome.applied.push(mutation.id);
                }
                // Сервер недоступен: изменение остаётся в очереди и уедет,
                // когда связь вернётся.
                Err(error) if error.retryable => {
                    deferred.push(mutation);
                }
                Err(error) => outcome.rejected.push(SyncConflict {
                    entity_type: mutation.entity_type.clone(),
                    entity_id: mutation.entity_id.clone(),
                    base_version: mutation.base_version,
                    server_version: error.server_version.or(server_version),
                    message: error.message,
                }),
            }
        }
        outcome.deferred = deferred.len();
        for mutation in deferred {
            self.pending.push_back(mutation);
        }
        outcome
    }
}

// ---------------------------------------------------------------------------
// Редьюсер событий → UserStateSnapshot
// ---------------------------------------------------------------------------

#[derive(Debug, Clone, Deserialize)]
struct TaskEventData {
    task: Task,
    #[serde(default)]
    version: Option<u64>,
}

#[derive(Debug, Clone, Deserialize)]
struct CalendarEventData {
    event: CalendarEvent,
    #[serde(default)]
    deleted: bool,
}

#[derive(Debug, Clone, Deserialize)]
struct TimeBlockEventData {
    time_block: TimeBlock,
}

/// В событии удаления тела блока нет — только идентификатор.
#[derive(Debug, Clone, Default, Deserialize)]
struct TimeBlockDeletedEventData {
    #[serde(default)]
    time_block_id: Option<TimeBlockId>,
}

#[derive(Debug, Clone, Default, Deserialize)]
struct AgentEventData {
    #[serde(default)]
    agent_id: Option<AgentId>,
    #[serde(default)]
    agent_task_id: Option<AgentTaskId>,
    #[serde(default)]
    stage: Option<String>,
    #[serde(default)]
    blocked_reason: Option<String>,
    #[serde(default)]
    progress: Option<f32>,
}

#[derive(Debug, Clone, Deserialize)]
struct HitlEventData {
    hitl: HITLRequestWithContext,
}

#[derive(Debug, Clone, Deserialize)]
struct HitlDecisionEventData {
    request_id: String,
}

#[derive(Debug, Clone, Deserialize)]
struct SessionEventData {
    session: ExecutionSession,
}

#[derive(Debug, Clone, Deserialize)]
struct MandateEventData {
    mandate: Mandate,
}

/// Редьюсер событий журнала в снимок состояния пользователя.
/// Применение идемпотентно: сущности обновляются по идентификатору upsert-ом.
#[derive(Debug, Default)]
pub struct StateReducer {
    snapshot: UserStateSnapshot,
    versions: HashMap<String, u64>,
}

impl StateReducer {
    pub fn new() -> Self {
        Self {
            snapshot: UserStateSnapshot {
                taken_at: Utc::now(),
                ..UserStateSnapshot::default()
            },
            versions: HashMap::new(),
        }
    }

    pub fn from_snapshot(snapshot: UserStateSnapshot) -> Self {
        Self {
            snapshot,
            versions: HashMap::new(),
        }
    }

    pub fn apply(&mut self, event: &EventEnvelope) {
        match event.event_type.as_str() {
            event_types::TASK_CREATED | event_types::TASK_UPDATED => {
                if let Ok(data) = serde_json::from_value::<TaskEventData>(event.data.clone()) {
                    self.upsert_task(data.task, data.version);
                }
            }
            event_types::CALENDAR_EVENT_CHANGED => {
                if let Ok(data) = serde_json::from_value::<CalendarEventData>(event.data.clone()) {
                    if data.deleted {
                        self.snapshot.calendar_events.retain(|e| e.id != data.event.id);
                    } else {
                        upsert_by_id(&mut self.snapshot.calendar_events, data.event, |e| &e.id);
                    }
                }
            }
            event_types::TIME_BLOCK_CREATED | event_types::TIME_BLOCK_UPDATED => {
                // Блоки, созданные другими клиентами/кернелом, попадают в
                // снимок сразу, а не после перезапуска (replace_snapshot).
                if let Ok(data) = serde_json::from_value::<TimeBlockEventData>(event.data.clone()) {
                    upsert_by_id(&mut self.snapshot.time_blocks, data.time_block, |b| &b.id);
                }
            }
            event_types::TIME_BLOCK_DELETED => {
                if let Ok(data) = serde_json::from_value::<TimeBlockDeletedEventData>(event.data.clone()) {
                    if let Some(id) = data.time_block_id {
                        self.snapshot.time_blocks.retain(|block| block.id != id);
                    }
                }
            }
            event_types::AGENT_STARTED => self.apply_agent_event(event, AgentStatus::Running),
            event_types::AGENT_BLOCKED => self.apply_agent_event(event, AgentStatus::Blocked),
            event_types::AGENT_COMPLETED => self.apply_agent_event(event, AgentStatus::Completed),
            event_types::AGENT_DIALOG_DELETED => {
                // Поток удалён/архивирован (§3.2 редизайна UX): исчезает из
                // списка задач агентов у всех клиентов пользователя.
                if let Ok(data) = serde_json::from_value::<AgentEventData>(event.data.clone()) {
                    if let Some(id) = data.agent_task_id {
                        self.snapshot.agent_tasks.retain(|task| task.id != id);
                    }
                }
            }
            event_types::HUMAN_APPROVAL_REQUESTED => {
                if let Ok(data) = serde_json::from_value::<HitlEventData>(event.data.clone()) {
                    upsert_by_id(&mut self.snapshot.hitl_requests, data.hitl, |r| &r.request.id);
                }
            }
            event_types::HUMAN_APPROVAL_GRANTED | event_types::HUMAN_APPROVAL_REJECTED => {
                if let Ok(data) = serde_json::from_value::<HitlDecisionEventData>(event.data.clone()) {
                    for request in &mut self.snapshot.hitl_requests {
                        if request.request.id.as_str() == data.request_id {
                            request.state = HITLRequestState::Decided;
                        }
                    }
                }
            }
            event_types::EXECUTION_STARTED | event_types::EXECUTION_COMPLETED => {
                if let Ok(data) = serde_json::from_value::<SessionEventData>(event.data.clone()) {
                    upsert_by_id(&mut self.snapshot.execution_sessions, data.session, |s| &s.id);
                }
            }
            event_types::MANDATE_CHANGED => {
                if let Ok(data) = serde_json::from_value::<MandateEventData>(event.data.clone()) {
                    upsert_by_id(&mut self.snapshot.mandates, data.mandate, |m| &m.id);
                }
            }
            _ => {}
        }
    }

    pub fn snapshot(&self) -> &UserStateSnapshot {
        &self.snapshot
    }

    pub fn into_snapshot(self) -> UserStateSnapshot {
        self.snapshot
    }

    /// Версия сущности для оптимистической блокировки (`entity_type:entity_id`).
    pub fn version(&self, entity_type: &str, entity_id: &str) -> Option<u64> {
        self.versions.get(&format!("{entity_type}:{entity_id}")).copied()
    }

    fn upsert_task(&mut self, task: Task, version: Option<u64>) {
        if let Some(version) = version {
            self.versions.insert(format!("task:{}", task.id), version);
        }
        upsert_by_id(&mut self.snapshot.tasks, task, |t| &t.id);
    }

    fn apply_agent_event(&mut self, event: &EventEnvelope, status: AgentStatus) {
        let Ok(data) = serde_json::from_value::<AgentEventData>(event.data.clone()) else {
            return;
        };
        for task in &mut self.snapshot.agent_tasks {
            let matches = data.agent_task_id.as_ref().is_some_and(|id| id == &task.id)
                || (data.agent_task_id.is_none() && data.agent_id.as_ref().is_some_and(|id| id == &task.agent_id));
            if matches {
                task.status = status;
                if data.stage.is_some() {
                    task.stage = data.stage.clone();
                }
                if let Some(reason) = &data.blocked_reason {
                    task.blocked_reason = Some(reason.clone());
                }
                if let Some(progress) = data.progress {
                    task.progress = Some(progress);
                }
                if status == AgentStatus::Completed {
                    task.completed_at = Some(event.occurred_at);
                }
                task.updated_at = event.occurred_at;
            }
        }
        if let Some(agent_id) = &data.agent_id {
            for agent in &mut self.snapshot.agents {
                if &agent.id == agent_id {
                    agent.status = Some(status);
                }
            }
        }
    }
}

fn upsert_by_id<T, I, F>(items: &mut Vec<T>, item: T, id_of: F)
where
    I: PartialEq,
    F: Fn(&T) -> &I,
{
    match items.iter().position(|existing| id_of(existing) == id_of(&item)) {
        Some(index) => items[index] = item,
        None => items.push(item),
    }
}

// ---------------------------------------------------------------------------
// State Sync: снимок + очередь
// ---------------------------------------------------------------------------

/// Синхронизация состояния: редьюсер событий, снимки и offline-очередь.
#[derive(Debug)]
pub struct StateSync {
    reducer: Mutex<StateReducer>,
    queue: Mutex<OfflineQueue>,
    diagnostics: std::sync::Arc<crate::diagnostics::DiagnosticsCollector>,
    event_cursor: Mutex<Option<String>>,
    persistence: Mutex<Option<Arc<crate::persistence::SyncPersistence>>>,
    restored: AtomicBool,
    /// Исход последнего прохода по очереди: что сервер отверг и с какой
    /// причиной. UI показывает это числом и списком — молча потерянная
    /// правка пользователя и была причиной «что-то не синхронится».
    last_outcome: Mutex<ReconcileOutcome>,
}

impl StateSync {
    pub fn new(diagnostics: std::sync::Arc<crate::diagnostics::DiagnosticsCollector>) -> Self {
        Self {
            reducer: Mutex::new(StateReducer::new()),
            queue: Mutex::new(OfflineQueue::new()),
            diagnostics,
            event_cursor: Mutex::new(None),
            persistence: Mutex::new(None),
            restored: AtomicBool::new(false),
            last_outcome: Mutex::new(ReconcileOutcome::default()),
        }
    }

    /// Подключает дисковое хранилище и восстанавливает сохранённое состояние
    /// (offline-очередь и курсор событий, §18.3); возвращает восстановленный снимок.
    pub fn attach_persistence(
        &self,
        store: Arc<crate::persistence::SyncPersistence>,
    ) -> Option<crate::persistence::PersistedSync> {
        let loaded = match store.load() {
            Ok(loaded) => loaded,
            Err(error) => {
                tracing::warn!("sync persistence load failed: {error}");
                None
            }
        };
        *self.persistence.lock().unwrap_or_else(PoisonError::into_inner) = Some(store);
        let persisted = loaded?;
        self.restore_persisted(persisted.clone());
        Some(persisted)
    }

    /// Восстанавливает очередь и курсор из снимка; соединение помечается как
    /// требующее reconcile (проверка конфликтов через [`ReconcileOutcome`]).
    pub fn restore_persisted(&self, persisted: crate::persistence::PersistedSync) {
        self.queue
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .restore(persisted.pending, persisted.applied_ids);
        *self.event_cursor.lock().unwrap_or_else(PoisonError::into_inner) = persisted.event_cursor;
        self.restored.store(true, Ordering::SeqCst);
        self.record_queue_depth();
    }

    /// Снимок синхронизации для сохранения на диск.
    pub fn to_persisted(&self) -> crate::persistence::PersistedSync {
        let queue = self.queue.lock().unwrap_or_else(PoisonError::into_inner);
        crate::persistence::PersistedSync {
            pending: queue.pending().cloned().collect(),
            applied_ids: queue.applied_ids().map(str::to_string).collect(),
            event_cursor: self.event_cursor.lock().unwrap_or_else(PoisonError::into_inner).clone(),
            restored: self.restored.load(Ordering::SeqCst),
        }
    }

    /// Курсор событий для resume после перезапуска.
    pub fn event_cursor(&self) -> Option<String> {
        self.event_cursor.lock().unwrap_or_else(PoisonError::into_inner).clone()
    }

    pub fn set_event_cursor(&self, cursor: Option<String>) {
        *self.event_cursor.lock().unwrap_or_else(PoisonError::into_inner) = cursor;
        self.persist();
    }

    /// `true` — состояние восстановлено с диска и ожидает reconcile при соединении.
    pub fn pending_recovery(&self) -> bool {
        self.restored.load(Ordering::SeqCst)
    }

    /// Восстановление соединения (§18.3): очередь сверяется с сервером,
    /// конфликтующие изменения возвращаются в [`ReconcileOutcome::conflicts`].
    pub async fn connection_restored(&self, executor: &dyn MutationExecutor) -> ReconcileOutcome {
        self.restored.store(false, Ordering::SeqCst);
        let outcome = self.reconcile(executor).await;
        self.persist();
        outcome
    }

    /// Best-effort сохранение состояния на диск.
    pub fn persist(&self) {
        let Some(store) = self.persistence.lock().unwrap_or_else(PoisonError::into_inner).clone() else {
            return;
        };
        if let Err(error) = store.save(&self.to_persisted()) {
            tracing::warn!("sync persistence save failed: {error}");
        }
    }

    pub fn apply_event(&self, event: &EventEnvelope) {
        self.reducer.lock().unwrap_or_else(PoisonError::into_inner).apply(event);
    }

    pub fn apply_batch(&self, events: &[EventEnvelope]) {
        let mut reducer = self.reducer.lock().unwrap_or_else(PoisonError::into_inner);
        for event in events {
            reducer.apply(event);
        }
    }

    /// Полная замена состояния снимком (начальная загрузка / восстановление после gap).
    pub fn replace_snapshot(&self, snapshot: UserStateSnapshot) {
        *self.reducer.lock().unwrap_or_else(PoisonError::into_inner) = StateReducer::from_snapshot(snapshot);
    }

    pub fn snapshot(&self) -> UserStateSnapshot {
        self.reducer.lock().unwrap_or_else(PoisonError::into_inner).snapshot().clone()
    }

    /// Ставит изменение в offline-очередь; `base_version` берётся из локального
    /// состояния, если не задан явно.
    pub fn enqueue_mutation(&self, mut mutation: QueuedMutation) -> bool {
        {
            let reducer = self.reducer.lock().unwrap_or_else(PoisonError::into_inner);
            if mutation.base_version.is_none() {
                mutation.base_version = reducer.version(&mutation.entity_type, &mutation.entity_id);
            }
        }
        let queued = self
            .queue
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .enqueue(mutation);
        self.record_queue_depth();
        self.persist();
        queued
    }

    pub async fn reconcile(&self, executor: &dyn MutationExecutor) -> ReconcileOutcome {
        // Очередь отцепляется на время await, чтобы future оставался Send;
        // изменения, поставленные параллельно, не теряются при возврате.
        let mut detached = std::mem::take(&mut *self.queue.lock().unwrap_or_else(PoisonError::into_inner));
        let outcome = detached.reconcile(executor).await;
        {
            let mut guard = self.queue.lock().unwrap_or_else(PoisonError::into_inner);
            let live = std::mem::take(&mut *guard);
            // В `detached` остались изменения, отложенные из-за недоступности
            // сервера: они обязаны вернуться в очередь ПЕРЕД теми, что успели
            // поставиться параллельно, — иначе порядок правок ломается, а при
            // прежней сборке из `live` отложенные просто терялись.
            let mut pending: Vec<QueuedMutation> = detached.pending().cloned().collect();
            pending.extend(live.pending().cloned());
            let mut applied: Vec<String> = detached.applied_ids().map(str::to_string).collect();
            applied.extend(live.applied_ids().map(str::to_string));
            guard.restore(pending, applied);
        }
        self.record_queue_depth();
        // Запоминаем исход: непринятые сервером изменения должны быть видны
        // пользователю, а не оседать в логе. Отложенные (сервер недоступен)
        // в счётчик непринятых не попадают — они просто ждут.
        {
            let mut last = self.last_outcome.lock().unwrap_or_else(PoisonError::into_inner);
            last.rejected = outcome.rejected.clone();
            last.conflicts = outcome.conflicts.clone();
            last.deferred = outcome.deferred;
            last.applied.extend(outcome.applied.iter().cloned());
        }
        self.persist();
        outcome
    }

    /// Исход последнего прохода по очереди (что сервер отверг).
    pub fn last_reconcile_outcome(&self) -> ReconcileOutcome {
        self.last_outcome
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .clone()
    }

    /// Пользователь увидел непринятые изменения и закрыл уведомление.
    pub fn clear_reconcile_outcome(&self) {
        *self.last_outcome.lock().unwrap_or_else(PoisonError::into_inner) = ReconcileOutcome::default();
    }

    pub fn queued_mutations(&self) -> u32 {
        self.queue.lock().unwrap_or_else(PoisonError::into_inner).len() as u32
    }

    /// Отменяет поставленные в очередь изменения сущности
    /// (см. [`OfflineQueue::cancel_entity`]).
    pub fn cancel_mutations(&self, entity_type: &str, entity_id: &str) -> usize {
        let cancelled = {
            let mut queue = self.queue.lock().unwrap_or_else(PoisonError::into_inner);
            queue.cancel_entity(entity_type, entity_id)
        };
        if cancelled > 0 {
            self.persist();
        }
        cancelled
    }

    fn record_queue_depth(&self) {
        self.diagnostics.record_queued_mutations(self.queued_mutations());
    }
}

#[cfg(test)]
mod tests {
    use protocol::api::SyncConflict;
    use protocol::{AgentTask, EventContext, EventEnvelope, EventSource, TaskStatus};
    use serde_json::json;

    use super::*;

    fn envelope(event_type: &str, data: serde_json::Value) -> EventEnvelope {
        EventEnvelope::new(
            event_type,
            EventSource {
                id: "mock-server".into(),
                kind: None,
                version: None,
            },
            EventContext::default(),
            data,
        )
    }

    fn task_json(id: &str, title: &str) -> serde_json::Value {
        json!({
            "id": id,
            "title": title,
            "status": "planned",
            "priority": "normal",
            "created_at": "2026-01-01T00:00:00Z",
            "updated_at": "2026-01-01T00:00:00Z",
        })
    }

    #[test]
    fn reducer_applies_task_created_and_updated() {
        let mut reducer = StateReducer::new();
        reducer.apply(&envelope(event_types::TASK_CREATED, json!({"task": task_json("t1", "First")})));
        assert_eq!(reducer.snapshot().tasks.len(), 1);
        assert_eq!(reducer.snapshot().tasks[0].title, "First");
        assert_eq!(reducer.snapshot().tasks[0].status, TaskStatus::Planned);

        reducer.apply(&envelope(
            event_types::TASK_UPDATED,
            json!({"task": task_json("t1", "Renamed"), "version": 2}),
        ));
        assert_eq!(reducer.snapshot().tasks.len(), 1);
        assert_eq!(reducer.snapshot().tasks[0].title, "Renamed");
        assert_eq!(reducer.version("task", "t1"), Some(2));
    }

    #[test]
    fn reducer_updates_agent_task_status() {
        let mut reducer = StateReducer::new();
        let task = AgentTask {
            id: "at1".into(),
            agent_id: "a1".into(),
            saga_id: None,
            source_task_id: None,
            workspace_id: None,
            title: "Analyze".into(),
            status: AgentStatus::Idle,
            stage: None,
            expected_result: None,
            blocked_reason: None,
            progress: None,
            budget_used: None,
            artifact_ids: Vec::new(),
            created_at: Utc::now(),
            updated_at: Utc::now(),
            completed_at: None,
        };
        reducer.snapshot.agent_tasks.push(task);

        reducer.apply(&envelope(
            event_types::AGENT_BLOCKED,
            json!({"agent_task_id": "at1", "agent_id": "a1", "blocked_reason": "need input"}),
        ));
        let updated = &reducer.snapshot().agent_tasks[0];
        assert_eq!(updated.status, AgentStatus::Blocked);
        assert_eq!(updated.blocked_reason.as_deref(), Some("need input"));

        reducer.apply(&envelope(
            event_types::AGENT_COMPLETED,
            json!({"agent_task_id": "at1", "progress": 1.0}),
        ));
        let completed = &reducer.snapshot().agent_tasks[0];
        assert_eq!(completed.status, AgentStatus::Completed);
        assert_eq!(completed.progress, Some(1.0));
        assert!(completed.completed_at.is_some());
    }

    #[test]
    fn reducer_removes_deleted_dialog_thread() {
        let mut reducer = StateReducer::new();
        let task = AgentTask {
            id: "at1".into(),
            agent_id: "a1".into(),
            saga_id: None,
            source_task_id: None,
            workspace_id: None,
            title: "Analyze".into(),
            status: AgentStatus::Idle,
            stage: None,
            expected_result: None,
            blocked_reason: None,
            progress: None,
            budget_used: None,
            artifact_ids: Vec::new(),
            created_at: Utc::now(),
            updated_at: Utc::now(),
            completed_at: None,
        };
        reducer.snapshot.agent_tasks.push(task);

        reducer.apply(&envelope(
            event_types::AGENT_DIALOG_DELETED,
            json!({"agent_task_id": "at1", "deleted": true, "archived": false}),
        ));
        assert!(reducer.snapshot().agent_tasks.is_empty());

        // Повтор события идемпотентен, чужие потоки не трогаются.
        reducer.apply(&envelope(
            event_types::AGENT_DIALOG_DELETED,
            json!({"agent_task_id": "at1", "deleted": false, "archived": true}),
        ));
        assert!(reducer.snapshot().agent_tasks.is_empty());
    }

    #[test]
    fn reducer_is_idempotent_for_replayed_events() {
        let mut reducer = StateReducer::new();
        let event = envelope(event_types::TASK_CREATED, json!({"task": task_json("t1", "First")}));
        reducer.apply(&event);
        reducer.apply(&event);
        assert_eq!(reducer.snapshot().tasks.len(), 1);
    }

    fn time_block_json(id: &str, title: &str) -> serde_json::Value {
        json!({
            "id": id,
            "title": title,
            "start": "2026-01-02T10:00:00Z",
            "end": "2026-01-02T11:00:00Z",
        })
    }

    #[test]
    fn reducer_applies_time_block_events() {
        let mut reducer = StateReducer::new();

        // Блок, созданный другим клиентом: create затем update по тому же id.
        reducer.apply(&envelope(
            event_types::TIME_BLOCK_CREATED,
            json!({"time_block": time_block_json("tb1", "Фокус")}),
        ));
        reducer.apply(&envelope(
            event_types::TIME_BLOCK_UPDATED,
            json!({"time_block": time_block_json("tb1", "Фокус после переноса")}),
        ));
        assert_eq!(reducer.snapshot().time_blocks.len(), 1);
        assert_eq!(reducer.snapshot().time_blocks[0].title, "Фокус после переноса");

        // Блок под задачу (task_id доходит до снимка — лоток скрывает задачу).
        reducer.apply(&envelope(
            event_types::TIME_BLOCK_CREATED,
            json!({
                "time_block": {
                    "id": "tb2",
                    "title": "Разбор PR",
                    "start": "2026-01-02T12:00:00Z",
                    "end": "2026-01-02T13:00:00Z",
                    "task_id": "t1",
                }
            }),
        ));
        assert_eq!(reducer.snapshot().time_blocks.len(), 2);
        assert_eq!(reducer.snapshot().time_blocks[1].task_id.as_ref().map(|id| id.as_str()), Some("t1"));

        // Удаление — по одному идентификатору, без тела блока.
        reducer.apply(&envelope(
            event_types::TIME_BLOCK_DELETED,
            json!({"time_block_id": "tb1"}),
        ));
        assert_eq!(reducer.snapshot().time_blocks.len(), 1);
        assert_eq!(reducer.snapshot().time_blocks[0].id.as_str(), "tb2");

        // Событие без payload-полей ничего не ломает.
        reducer.apply(&envelope(event_types::TIME_BLOCK_DELETED, json!({})));
        assert_eq!(reducer.snapshot().time_blocks.len(), 1);
    }

    #[test]
    fn reducer_handles_calendar_and_hitl() {
        let mut reducer = StateReducer::new();
        reducer.apply(&envelope(
            event_types::CALENDAR_EVENT_CHANGED,
            json!({
                "event": {
                    "id": "ce1",
                    "title": "Standup",
                    "start": "2026-01-02T10:00:00Z",
                    "end": "2026-01-02T10:30:00Z",
                    "calendar_id": "work",
                }
            }),
        ));
        assert_eq!(reducer.snapshot().calendar_events.len(), 1);

        reducer.apply(&envelope(
            event_types::HUMAN_APPROVAL_REQUESTED,
            json!({
                "hitl": {
                    "request": {
                        "id": "ap1",
                        "requester": "agent",
                        "reason": "send email",
                        "effect_summary": "sends external email",
                        "risk": "R3",
                        "created_at": "2026-01-02T09:00:00Z",
                    },
                    "state": "pending",
                }
            }),
        ));
        assert_eq!(reducer.snapshot().hitl_requests.len(), 1);
        assert_eq!(reducer.snapshot().hitl_requests[0].state, HITLRequestState::Pending);

        reducer.apply(&envelope(event_types::HUMAN_APPROVAL_GRANTED, json!({"request_id": "ap1"})));
        assert_eq!(reducer.snapshot().hitl_requests[0].state, HITLRequestState::Decided);
    }

    struct FakeExecutor {
        versions: std::collections::HashMap<String, u64>,
        applied: Mutex<Vec<String>>,
        fail: bool,
    }

    impl FakeExecutor {
        fn new() -> Self {
            Self {
                versions: std::collections::HashMap::new(),
                applied: Mutex::new(Vec::new()),
                fail: false,
            }
        }
    }

    impl MutationExecutor for FakeExecutor {
        fn current_version(&self, entity_type: &str, entity_id: &str) -> BoxFuture<'_, Option<u64>> {
            let key = format!("{entity_type}:{entity_id}");
            Box::pin(async move { self.versions.get(&key).copied() })
        }

        fn apply(&self, mutation: &QueuedMutation) -> BoxFuture<'_, Result<(), MutationError>> {
            let id = mutation.id.clone();
            let message = "server rejected".to_string();
            Box::pin(async move {
                if self.fail {
                    return Err(MutationError {
                        message,
                        server_version: None,
                        // Отказ по существу: повтор ничего не изменит.
                        retryable: false,
                    });
                }
                self.applied.lock().unwrap().push(id);
                Ok(())
            })
        }
    }

    fn mutation(id: &str, base_version: Option<u64>) -> QueuedMutation {
        QueuedMutation {
            id: id.into(),
            entity_type: "task".into(),
            entity_id: "t1".into(),
            operation: "tasks.update".into(),
            payload: json!({"task_id": "t1", "title": "offline change"}),
            base_version,
            queued_at: Utc::now(),
        }
    }

    #[tokio::test]
    async fn reconcile_applies_matching_mutations() {
        let mut executor = FakeExecutor::new();
        executor.versions.insert("task:t1".into(), 3);
        let mut queue = OfflineQueue::new();
        queue.enqueue(mutation("m1", Some(3)));

        let outcome = queue.reconcile(&executor).await;
        assert_eq!(outcome.applied, vec!["m1".to_string()]);
        assert!(outcome.conflicts.is_empty());
        assert_eq!(executor.applied.lock().unwrap().as_slice(), ["m1".to_string()]);
    }

    #[tokio::test]
    async fn reconcile_reports_version_conflicts() {
        let mut executor = FakeExecutor::new();
        executor.versions.insert("task:t1".into(), 5);
        let mut queue = OfflineQueue::new();
        queue.enqueue(mutation("m1", Some(3)));
        queue.enqueue(mutation("m2", Some(5)));

        let outcome = queue.reconcile(&executor).await;
        assert_eq!(outcome.applied, vec!["m2".to_string()]);
        assert_eq!(
            outcome.conflicts,
            vec![SyncConflict {
                entity_type: "task".into(),
                entity_id: "t1".into(),
                base_version: Some(3),
                server_version: Some(5),
                message: "version conflict: base=3, server=5".into(),
            }]
        );
        assert_eq!(queue.len(), 0);
    }

    #[tokio::test]
    async fn reconcile_is_idempotent_for_replayed_mutations() {
        let executor = FakeExecutor::new();
        let mut queue = OfflineQueue::new();
        queue.enqueue(mutation("m1", None));

        let first = queue.reconcile(&executor).await;
        assert_eq!(first.applied, vec!["m1".to_string()]);

        queue.enqueue(mutation("m1", None));
        let second = queue.reconcile(&executor).await;
        assert_eq!(second.applied, vec!["m1".to_string()]);
        assert!(executor.applied.lock().unwrap().as_slice() == ["m1".to_string()]);
    }

    // Отказ по существу (4xx, неподдерживаемая операция): повтор бессмыслен,
    // изменение снимается с очереди — но видно пользователю как непринятое,
    // а не теряется в логе.
    #[tokio::test]
    async fn rejected_apply_is_reported_and_leaves_the_queue() {
        let mut executor = FakeExecutor::new();
        executor.fail = true;
        let mut queue = OfflineQueue::new();
        queue.enqueue(mutation("m1", None));

        let outcome = queue.reconcile(&executor).await;
        assert!(outcome.applied.is_empty());
        assert!(outcome.conflicts.is_empty(), "отказ по существу — не конфликт версий");
        assert_eq!(outcome.rejected.len(), 1);
        assert_eq!(outcome.rejected[0].message, "server rejected");
        assert_eq!(queue.len(), 0);
    }

    // Сервер недоступен: изменение остаётся в очереди и уедет позже.
    #[tokio::test]
    async fn unreachable_server_keeps_the_mutation_for_the_next_attempt() {
        struct Unreachable;
        impl MutationExecutor for Unreachable {
            fn current_version(&self, _t: &str, _i: &str) -> BoxFuture<'_, Option<u64>> {
                Box::pin(async { None })
            }
            fn apply(&self, _m: &QueuedMutation) -> BoxFuture<'_, Result<(), MutationError>> {
                Box::pin(async {
                    Err(MutationError {
                        message: "сервер недоступен: connection refused".into(),
                        server_version: None,
                        retryable: true,
                    })
                })
            }
        }
        let mut queue = OfflineQueue::new();
        queue.enqueue(mutation("m1", None));

        let outcome = queue.reconcile(&Unreachable).await;
        assert_eq!(outcome.deferred, 1);
        assert!(outcome.rejected.is_empty());
        assert_eq!(queue.len(), 1, "сетевой сбой не должен стоить пользователю правки");
    }

    #[test]
    fn enqueue_records_base_version_from_state() {
        let diagnostics = std::sync::Arc::new(crate::diagnostics::DiagnosticsCollector::new());
        let sync = StateSync::new(diagnostics);
        sync.apply_event(&envelope(
            event_types::TASK_CREATED,
            json!({"task": task_json("t1", "First"), "version": 4}),
        ));
        sync.enqueue_mutation(mutation("m1", None));
        assert_eq!(sync.queued_mutations(), 1);
        assert_eq!(
            sync.queue.lock().unwrap().pending().next().unwrap().base_version,
            Some(4)
        );
    }

    fn temp_store() -> std::sync::Arc<crate::persistence::SyncPersistence> {
        std::sync::Arc::new(crate::persistence::SyncPersistence::new(
            std::env::temp_dir().join(format!("temporality-state-{}.json", uuid::Uuid::new_v4())),
        ))
    }

    fn state_sync() -> StateSync {
        StateSync::new(std::sync::Arc::new(crate::diagnostics::DiagnosticsCollector::new()))
    }

    #[tokio::test]
    async fn persisted_queue_and_cursor_survive_restart() {
        let store = temp_store();
        let sync = state_sync();
        sync.attach_persistence(std::sync::Arc::clone(&store));
        sync.enqueue_mutation(mutation("m1", Some(3)));
        sync.set_event_cursor(Some("7".into()));

        let restarted = state_sync();
        let restored = restarted
            .attach_persistence(std::sync::Arc::clone(&store))
            .expect("состояние восстановлено с диска");
        assert_eq!(restored.event_cursor, Some("7".into()));
        assert_eq!(restarted.queued_mutations(), 1);
        assert_eq!(restarted.event_cursor(), Some("7".into()));
        assert!(restarted.pending_recovery());

        let mut executor = FakeExecutor::new();
        executor.versions.insert("task:t1".into(), 3);
        let outcome = restarted.connection_restored(&executor).await;
        assert_eq!(outcome.applied, vec!["m1".to_string()]);
        assert!(outcome.conflicts.is_empty());
        assert!(!restarted.pending_recovery());
        let _ = std::fs::remove_file(store.path());
    }

    #[tokio::test]
    async fn applied_mutations_are_not_replayed_after_restart() {
        let store = temp_store();
        let sync = state_sync();
        sync.attach_persistence(std::sync::Arc::clone(&store));
        sync.enqueue_mutation(mutation("m1", None));
        let executor = FakeExecutor::new();
        let first = sync.reconcile(&executor).await;
        assert_eq!(first.applied, vec!["m1".to_string()]);

        let restarted = state_sync();
        restarted.attach_persistence(std::sync::Arc::clone(&store));
        assert_eq!(restarted.queued_mutations(), 0);
        restarted.enqueue_mutation(mutation("m1", None));
        let outcome = restarted.connection_restored(&executor).await;
        assert_eq!(outcome.applied, vec!["m1".to_string()]);
        assert_eq!(executor.applied.lock().unwrap().as_slice(), ["m1".to_string()]);
        let _ = std::fs::remove_file(store.path());
    }

    #[tokio::test]
    async fn restored_mutations_report_version_conflicts() {
        let store = temp_store();
        let sync = state_sync();
        sync.attach_persistence(std::sync::Arc::clone(&store));
        sync.enqueue_mutation(mutation("m1", Some(3)));

        let restarted = state_sync();
        restarted.attach_persistence(std::sync::Arc::clone(&store));
        let mut executor = FakeExecutor::new();
        executor.versions.insert("task:t1".into(), 5);
        let outcome = restarted.connection_restored(&executor).await;
        assert!(outcome.applied.is_empty());
        assert_eq!(outcome.conflicts.len(), 1);
        assert_eq!(outcome.conflicts[0].base_version, Some(3));
        assert_eq!(outcome.conflicts[0].server_version, Some(5));
        let _ = std::fs::remove_file(store.path());
    }

    #[test]
    fn cancel_mutations_drops_pending_entity_and_survives_restart() {
        let store = temp_store();
        let sync = state_sync();
        sync.attach_persistence(std::sync::Arc::clone(&store));

        let mut block_create = mutation("m1", None);
        block_create.entity_type = "time_block".into();
        block_create.entity_id = "tb-1".into();
        block_create.operation = "timeblocks.create".into();
        sync.enqueue_mutation(block_create);
        // Другая сущность — отменить её нельзя.
        sync.enqueue_mutation(mutation("m2", None));

        assert_eq!(sync.cancel_mutations("time_block", "tb-1"), 1);
        assert_eq!(sync.cancel_mutations("time_block", "tb-1"), 0);
        assert_eq!(sync.queued_mutations(), 1);

        // Отмена переживает перезапуск: очередь сохраняется после снятия.
        let restarted = state_sync();
        restarted.attach_persistence(std::sync::Arc::clone(&store));
        assert_eq!(restarted.queued_mutations(), 1);
        let _ = std::fs::remove_file(store.path());
    }
}
