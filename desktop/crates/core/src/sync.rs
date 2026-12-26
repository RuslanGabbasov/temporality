//! Разбор offline-очереди (§16.3): очередь должна пустеть, а не только расти.
//!
//! Прежняя реализация запускала reconcile ЕДИНСТВЕННЫЙ раз — в момент перехода
//! соединения в `Connected`. Если клиент подключился при старте и больше не
//! переподключался, а изменения начали складываться в очередь из-за временных
//! сетевых сбоев, разбор не запускался никогда: счётчик «Ожидает синхронизации»
//! рос монотонно и не уменьшался.
//!
//! Здесь разбор отделён от события соединения. Он запускается, когда есть смысл
//! его запускать:
//!
//! * соединение установлено (событие транспорта);
//! * запрос к серверу прошёл успешно — это прямое доказательство, что сервер
//!   доступен прямо сейчас (хук `on_success` клиента API);
//! * пользователь поставил изменение в очередь;
//! * периодический тик, пока очередь непуста — на случай, если ни одного из
//!   поводов выше не случилось.
//!
//! Одновременно идёт не больше одного прохода: поводов много, и без этого
//! несколько тиков устроили бы шторм одинаковых запросов.

use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::time::Duration;

use crate::state::{MutationExecutor, ReconcileOutcome, StateSync};

/// Как часто пробовать разобрать непустую очередь без внешнего повода.
const RETRY_INTERVAL: Duration = Duration::from_secs(30);

/// Разбор очереди: поводы, защита от наложения проходов и исход последнего.
pub struct SyncRunner {
    state_sync: Arc<StateSync>,
    /// Проход уже идёт — второй не нужен.
    running: AtomicBool,
}

impl SyncRunner {
    pub fn new(state_sync: Arc<StateSync>) -> Self {
        Self {
            state_sync,
            running: AtomicBool::new(false),
        }
    }

    /// Есть ли что разбирать. Пустую очередь не тревожим: поводов много.
    pub fn has_work(&self) -> bool {
        self.state_sync.queued_mutations() > 0
    }

    /// Один проход по очереди, если есть что отправлять и есть исполнитель.
    /// Возвращает `None`, когда проход не запускался (пусто или уже идёт).
    pub async fn drain(&self, executor: Option<&dyn MutationExecutor>) -> Option<ReconcileOutcome> {
        let executor = executor?;
        if !self.has_work() {
            return None;
        }
        // Проход уже идёт: поводов много (успешный запрос, тик, событие
        // соединения), и каждый не должен порождать свой.
        if self.running.swap(true, Ordering::SeqCst) {
            return None;
        }
        let outcome = self.state_sync.reconcile(executor).await;
        self.running.store(false, Ordering::SeqCst);
        Some(outcome)
    }

    /// Интервал повторной попытки, пока очередь непуста.
    pub fn retry_interval(&self) -> Duration {
        RETRY_INTERVAL
    }

    pub fn state_sync(&self) -> &Arc<StateSync> {
        &self.state_sync
    }
}

#[cfg(test)]
mod tests {
    use std::sync::Mutex;

    use chrono::Utc;
    use futures_util::future::BoxFuture;
    use serde_json::json;

    use super::*;
    use crate::diagnostics::DiagnosticsCollector;
    use crate::state::{MutationError, QueuedMutation};

    /// Исполнитель: недоступен, отвергает или принимает — по сценарию теста.
    struct ScriptedExecutor {
        result: Mutex<Result<(), MutationError>>,
        calls: Mutex<usize>,
    }

    impl ScriptedExecutor {
        fn failing(error: MutationError) -> Self {
            Self { result: Mutex::new(Err(error)), calls: Mutex::new(0) }
        }

        fn ok() -> Self {
            Self { result: Mutex::new(Ok(())), calls: Mutex::new(0) }
        }

        fn calls(&self) -> usize {
            *self.calls.lock().unwrap()
        }
    }

    impl MutationExecutor for ScriptedExecutor {
        fn current_version(&self, _entity_type: &str, _entity_id: &str) -> BoxFuture<'_, Option<u64>> {
            Box::pin(async { None })
        }

        fn apply(&self, _mutation: &QueuedMutation) -> BoxFuture<'_, Result<(), MutationError>> {
            let result = self.result.lock().unwrap().clone();
            *self.calls.lock().unwrap() += 1;
            Box::pin(async move { result })
        }
    }

    fn mutation(id: &str) -> QueuedMutation {
        QueuedMutation {
            id: id.into(),
            entity_type: "task".into(),
            entity_id: "t1".into(),
            operation: "tasks.create".into(),
            payload: json!({"text": "x"}),
            base_version: None,
            queued_at: Utc::now(),
        }
    }

    fn runner() -> (SyncRunner, Arc<StateSync>) {
        let diagnostics = Arc::new(DiagnosticsCollector::new());
        let state_sync = Arc::new(StateSync::new(diagnostics));
        (SyncRunner::new(Arc::clone(&state_sync)), state_sync)
    }

    #[tokio::test]
    async fn drains_the_queue_when_the_server_answers() {
        let (runner, state_sync) = runner();
        state_sync.enqueue_mutation(mutation("m1"));
        state_sync.enqueue_mutation(mutation("m2"));
        assert_eq!(state_sync.queued_mutations(), 2);

        let executor = ScriptedExecutor::ok();
        let outcome = runner.drain(Some(&executor)).await.expect("проход должен состояться");
        assert_eq!(outcome.applied.len(), 2);
        assert_eq!(state_sync.queued_mutations(), 0, "очередь обязана пустеть");
        assert_eq!(executor.calls(), 2);
    }

    #[tokio::test]
    async fn unreachable_server_keeps_the_mutation_queued() {
        let (runner, state_sync) = runner();
        state_sync.enqueue_mutation(mutation("m1"));
        let executor = ScriptedExecutor::failing(MutationError {
            message: "нет связи".into(),
            server_version: None,
            retryable: true,
        });

        let outcome = runner.drain(Some(&executor)).await.expect("проход должен состояться");
        assert_eq!(outcome.deferred, 1);
        assert!(outcome.rejected.is_empty(), "сетевой сбой — не отказ по существу");
        assert_eq!(state_sync.queued_mutations(), 1, "изменение ждёт отправки, а не теряется");
    }

    #[tokio::test]
    async fn rejected_mutation_leaves_the_queue_and_is_reported() {
        let (runner, state_sync) = runner();
        state_sync.enqueue_mutation(mutation("m1"));
        let executor = ScriptedExecutor::failing(MutationError {
            message: "некорректный запрос: project is required".into(),
            server_version: None,
            retryable: false,
        });

        let outcome = runner.drain(Some(&executor)).await.expect("проход должен состояться");
        assert_eq!(outcome.rejected.len(), 1);
        assert!(outcome.deferred == 0);
        assert_eq!(state_sync.queued_mutations(), 0, "повтор отказа по существу бессмысленен");
        // Исход сохранён: UI обязан показать, что изменение не принято.
        let last = state_sync.last_reconcile_outcome();
        assert_eq!(last.rejected.len(), 1);
        assert!(last.rejected[0].message.contains("project is required"));
    }

    #[tokio::test]
    async fn nothing_to_send_means_no_request() {
        let (runner, _state_sync) = runner();
        let executor = ScriptedExecutor::ok();
        assert!(runner.drain(Some(&executor)).await.is_none(), "пустую очередь не тревожим");
        assert_eq!(executor.calls(), 0);
    }

    #[tokio::test]
    async fn no_executor_means_no_panic() {
        let (runner, state_sync) = runner();
        state_sync.enqueue_mutation(mutation("m1"));
        assert!(runner.drain(None).await.is_none());
        assert_eq!(state_sync.queued_mutations(), 1, "без клиента очередь остаётся ждать");
    }
}
