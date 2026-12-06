//! Песочница исполнения сценариев (§11.4, §17.4): лимиты CPU-времени и памяти,
//! таймауты, отмена, изоляция состояния. Сетевых и файловых API у сценария нет —
//! все возможности идут через SDK с проверкой capabilities.

use std::collections::BTreeMap;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Instant;

use serde::{Deserialize, Serialize};
use serde_json::Value as Json;

use crate::capabilities::{
    CapabilitySet, CAP_EVENTS_READ, CAP_EVENTS_WRITE, CAP_METRICS_COMPUTE, CAP_WIDGET_STORAGE,
};
use crate::error::{ExtensionError, LimitKind};
use crate::manifest::ResourceLimits;

/// Эвристика бюджета: инструкций в миллисекунду работы интерпретатора.
pub const STEPS_PER_MS: u64 = 20_000;

/// Событие, порождённое сценарием через SDK.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct EmittedEvent {
    pub kind: String,
    pub payload: Json,
    /// Момент порождения, мс от старта запуска.
    pub at_ms: u64,
}

/// Фактическое потребление ресурсов запуском.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Default, Serialize, Deserialize)]
pub struct ExecUsage {
    pub steps: u64,
    pub memory_bytes: u64,
    pub elapsed_ms: u64,
}

/// Хранилище виджетов: изолированные namespace по идентификатору расширения.
#[derive(Debug, Default, Clone)]
pub struct StateStore {
    namespaces: BTreeMap<String, BTreeMap<String, Json>>,
}

impl StateStore {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn snapshot(&self, extension_id: &str) -> BTreeMap<String, Json> {
        self.namespaces
            .get(extension_id)
            .cloned()
            .unwrap_or_default()
    }

    pub fn apply(&mut self, extension_id: &str, snapshot: BTreeMap<String, Json>) {
        self.namespaces.insert(extension_id.to_string(), snapshot);
    }

    pub fn get(&self, extension_id: &str, key: &str) -> Option<&Json> {
        self.namespaces.get(extension_id)?.get(key)
    }

    pub fn namespaces(&self) -> impl Iterator<Item = &String> {
        self.namespaces.keys()
    }
}

/// Ручка отмены запуска сценария.
#[derive(Debug, Clone, Default)]
pub struct CancelHandle(Arc<AtomicBool>);

impl CancelHandle {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn cancel(&self) {
        self.0.store(true, Ordering::SeqCst);
    }

    pub fn is_cancelled(&self) -> bool {
        self.0.load(Ordering::SeqCst)
    }
}

struct EnvInner {
    extension_id: String,
    granted: CapabilitySet,
    limits: ResourceLimits,
    max_steps: u64,
    started: Instant,
    steps: u64,
    memory_bytes: u64,
    storage: BTreeMap<String, Json>,
    events_in: BTreeMap<String, Json>,
    events_out: Vec<EmittedEvent>,
    metrics: BTreeMap<String, f64>,
    cancel: CancelHandle,
    error: Option<ExtensionError>,
    wall_clock_deadline: bool,
}

/// Окружение запуска: песочница + ограниченный SDK. Доступно движку и его
/// нативным функциям; каждая операция проверяет capabilities и списывает бюджет.
#[derive(Clone)]
pub struct ExecEnv(Arc<Mutex<EnvInner>>);

impl ExecEnv {
    pub fn new(
        extension_id: &str,
        granted: CapabilitySet,
        limits: ResourceLimits,
        events_in: BTreeMap<String, Json>,
        storage: BTreeMap<String, Json>,
        cancel: CancelHandle,
    ) -> Self {
        let limits = limits.clamped();
        let max_steps = limits.max_cpu_time_ms.saturating_mul(STEPS_PER_MS).max(1);
        Self(Arc::new(Mutex::new(EnvInner {
            extension_id: extension_id.to_string(),
            granted,
            limits,
            max_steps,
            started: Instant::now(),
            steps: 0,
            memory_bytes: 0,
            storage,
            events_in,
            events_out: Vec::new(),
            metrics: BTreeMap::new(),
            cancel,
            error: None,
            wall_clock_deadline: true,
        })))
    }

    /// Явный бюджет шагов (детерминированные лимиты CPU поверх производной оценки).
    pub fn with_step_budget(self, max_steps: u64) -> Self {
        self.lock().max_steps = max_steps.max(1);
        self
    }

    /// Отключение wall-clock дедлайна — только тесты детерминированных лимитов:
    /// проверяемое свойство (память/шаги) не должно зависеть от скорости машины.
    #[cfg(test)]
    pub fn without_wall_clock_deadline(self) -> Self {
        self.lock().wall_clock_deadline = false;
        self
    }

    /// Начало исполнения сценария: бюджет времени считается отсюда, а не с
    /// момента создания окружения (компиляция — забота хоста, не сценария).
    pub fn mark_execution_start(&self) {
        self.lock().started = Instant::now();
    }

    fn lock(&self) -> std::sync::MutexGuard<'_, EnvInner> {
        self.0.lock().unwrap_or_else(|e| e.into_inner())
    }

    /// Шаг исполнения: учёт CPU-бюджета, таймаута и отмены.
    pub fn tick(&self) -> Result<(), ExtensionError> {
        let mut inner = self.lock();
        if let Some(error) = inner.error.take() {
            return Err(error);
        }
        if inner.cancel.is_cancelled() {
            return Err(ExtensionError::Cancelled);
        }
        inner.steps += 1;
        if inner.steps > inner.max_steps {
            return Err(ExtensionError::ResourceLimit {
                kind: LimitKind::CpuTime,
                limit: inner.limits.max_cpu_time_ms,
            });
        }
        if inner.wall_clock_deadline
            && inner.started.elapsed().as_millis() as u64 > inner.limits.max_cpu_time_ms
        {
            return Err(ExtensionError::Timeout {
                ms: inner.limits.max_cpu_time_ms,
            });
        }
        Ok(())
    }

    /// Списание памяти (байты) против лимита.
    pub fn charge(&self, bytes: u64) -> Result<(), ExtensionError> {
        let mut inner = self.lock();
        inner.memory_bytes = inner.memory_bytes.saturating_add(bytes);
        if inner.memory_bytes > inner.limits.max_memory_bytes {
            return Err(ExtensionError::ResourceLimit {
                kind: LimitKind::Memory,
                limit: inner.limits.max_memory_bytes,
            });
        }
        Ok(())
    }

    /// Проверка capability. Отказ фиксируется в окружении.
    pub fn require(&self, capability: &str) -> Result<(), ExtensionError> {
        let mut inner = self.lock();
        match inner.granted.check(capability) {
            Ok(()) => Ok(()),
            Err(error) => {
                inner.error = Some(error.clone());
                Err(error)
            }
        }
    }

    pub fn extension_id(&self) -> String {
        self.lock().extension_id.clone()
    }

    pub fn granted(&self) -> CapabilitySet {
        self.lock().granted.clone()
    }

    pub fn limits(&self) -> ResourceLimits {
        self.lock().limits
    }

    pub fn is_cancelled(&self) -> bool {
        self.lock().cancel.is_cancelled()
    }

    /// Ошибка, зафиксированная SDK-вызовом (для движков без прокидывания Result).
    pub fn take_error(&self) -> Option<ExtensionError> {
        self.lock().error.take()
    }

    /// Зафиксировать ошибку SDK-вызова, чтобы движок прервал исполнение.
    pub fn record_error(&self, error: ExtensionError) {
        let mut inner = self.lock();
        if inner.error.is_none() {
            inner.error = Some(error);
        }
    }

    // --- Ограниченный SDK ---------------------------------------------------

    /// Чтение события из ленты хоста. Требует `events:read`.
    pub fn event_get(&self, key: &str) -> Result<Option<Json>, ExtensionError> {
        self.require(CAP_EVENTS_READ)?;
        self.tick()?;
        Ok(self.lock().events_in.get(key).cloned())
    }

    /// Запись события в ленту хоста. Требует `events:write`.
    pub fn event_put(&self, kind: &str, payload: Json) -> Result<(), ExtensionError> {
        self.require(CAP_EVENTS_WRITE)?;
        self.tick()?;
        let bytes = payload.to_string().len() as u64 + kind.len() as u64;
        self.charge(bytes)?;
        let at_ms = self.lock().started.elapsed().as_millis() as u64;
        self.lock().events_out.push(EmittedEvent {
            kind: kind.to_string(),
            payload,
            at_ms,
        });
        Ok(())
    }

    /// Чтение вычисленного показателя. Требует `metrics:compute`.
    pub fn metric_get(&self, name: &str) -> Result<Option<f64>, ExtensionError> {
        self.require(CAP_METRICS_COMPUTE)?;
        self.tick()?;
        Ok(self.lock().metrics.get(name).copied())
    }

    /// Запись вычисленного показателя. Требует `metrics:compute`.
    pub fn metric_set(&self, name: &str, value: f64) -> Result<(), ExtensionError> {
        self.require(CAP_METRICS_COMPUTE)?;
        self.tick()?;
        self.charge(name.len() as u64 + 8)?;
        self.lock().metrics.insert(name.to_string(), value);
        Ok(())
    }

    /// Чтение из хранилища виджета (изолированного по расширению). Требует `widget:storage`.
    pub fn state_get(&self, key: &str) -> Result<Option<Json>, ExtensionError> {
        self.require(CAP_WIDGET_STORAGE)?;
        self.tick()?;
        Ok(self.lock().storage.get(key).cloned())
    }

    /// Запись в хранилище виджета. Требует `widget:storage`.
    pub fn state_set(&self, key: &str, value: Json) -> Result<(), ExtensionError> {
        self.require(CAP_WIDGET_STORAGE)?;
        self.tick()?;
        let bytes = value.to_string().len() as u64 + key.len() as u64;
        self.charge(bytes)?;
        self.lock().storage.insert(key.to_string(), value);
        Ok(())
    }

    /// Итог запуска: события, показатели, использование и снимок хранилища.
    pub fn finish(self) -> RunEffects {
        let inner = self.lock();
        RunEffects {
            events: inner.events_out.clone(),
            metrics: inner.metrics.clone(),
            storage: inner.storage.clone(),
            usage: ExecUsage {
                steps: inner.steps,
                memory_bytes: inner.memory_bytes,
                elapsed_ms: inner.started.elapsed().as_millis() as u64,
            },
        }
    }
}

/// Побочные эффекты запуска сценария.
#[derive(Debug, Clone, Default, PartialEq)]
pub struct RunEffects {
    pub events: Vec<EmittedEvent>,
    pub metrics: BTreeMap<String, f64>,
    pub storage: BTreeMap<String, Json>,
    pub usage: ExecUsage,
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::manifest::{DEFAULT_CPU_TIME_MS, DEFAULT_MEMORY_BYTES};

    fn limits() -> ResourceLimits {
        ResourceLimits {
            max_memory_bytes: DEFAULT_MEMORY_BYTES,
            max_cpu_time_ms: DEFAULT_CPU_TIME_MS,
        }
    }

    fn make_env(granted: &[&str]) -> ExecEnv {
        ExecEnv::new(
            "ext-1",
            CapabilitySet::from_granted(&granted.iter().map(|c| c.to_string()).collect::<Vec<_>>())
                .unwrap(),
            limits(),
            BTreeMap::new(),
            BTreeMap::new(),
            CancelHandle::new(),
        )
    }

    #[test]
    fn steps_budget_is_enforced() {
        let env = ExecEnv::new(
            "ext-1",
            CapabilitySet::new(),
            limits(),
            BTreeMap::new(),
            BTreeMap::new(),
            CancelHandle::new(),
        )
        .with_step_budget(3);
        env.tick().unwrap();
        env.tick().unwrap();
        env.tick().unwrap();
        assert!(matches!(
            env.tick(),
            Err(ExtensionError::ResourceLimit {
                kind: LimitKind::CpuTime,
                ..
            })
        ));
    }

    #[test]
    fn wall_clock_deadline_times_out() {
        let env = ExecEnv::new(
            "ext-1",
            CapabilitySet::new(),
            ResourceLimits {
                max_memory_bytes: DEFAULT_MEMORY_BYTES,
                max_cpu_time_ms: 1,
            },
            BTreeMap::new(),
            BTreeMap::new(),
            CancelHandle::new(),
        )
        .with_step_budget(u64::MAX);
        // Шаги не ограничены — остановить может только таймаут.
        let error = loop {
            if let Err(error) = env.tick() {
                break error;
            }
        };
        assert!(matches!(error, ExtensionError::Timeout { .. }));
    }

    #[test]
    fn memory_limit_is_enforced() {
        let env = ExecEnv::new(
            "ext-1",
            CapabilitySet::new(),
            ResourceLimits {
                max_memory_bytes: 32,
                max_cpu_time_ms: DEFAULT_CPU_TIME_MS,
            },
            BTreeMap::new(),
            BTreeMap::new(),
            CancelHandle::new(),
        )
        .without_wall_clock_deadline();
        env.charge(16).unwrap();
        assert!(matches!(
            env.charge(32),
            Err(ExtensionError::ResourceLimit {
                kind: LimitKind::Memory,
                ..
            })
        ));
    }

    #[test]
    fn cancelled_run_stops() {
        let cancel = CancelHandle::new();
        let env = ExecEnv::new(
            "ext-1",
            CapabilitySet::new(),
            limits(),
            BTreeMap::new(),
            BTreeMap::new(),
            cancel.clone(),
        );
        cancel.cancel();
        assert!(matches!(env.tick(), Err(ExtensionError::Cancelled)));
    }

    #[test]
    fn sdk_requires_capabilities() {
        let env = make_env(&[]);
        assert!(matches!(
            env.event_put("x", Json::Null),
            Err(ExtensionError::CapabilityDenied { .. })
        ));
        assert!(matches!(
            env.state_set("k", Json::Null),
            Err(ExtensionError::CapabilityDenied { .. })
        ));
        assert!(matches!(
            env.metric_set("m", 1.0),
            Err(ExtensionError::CapabilityDenied { .. })
        ));

        let env = make_env(&[CAP_WIDGET_STORAGE]);
        env.state_set("k", Json::from(42)).unwrap();
        assert_eq!(env.state_get("k").unwrap(), Some(Json::from(42)));
        assert!(matches!(
            env.event_get("e"),
            Err(ExtensionError::CapabilityDenied { .. })
        ));
    }

    #[test]
    fn state_is_isolated_between_extensions() {
        let mut store = StateStore::new();
        let a = ExecEnv::new(
            "ext-a",
            CapabilitySet::from_granted(&[CAP_WIDGET_STORAGE.into()]).unwrap(),
            limits(),
            BTreeMap::new(),
            store.snapshot("ext-a"),
            CancelHandle::new(),
        );
        a.state_set("secret", Json::from("a")).unwrap();
        store.apply("ext-a", a.finish().storage);

        let b = ExecEnv::new(
            "ext-b",
            CapabilitySet::from_granted(&[CAP_WIDGET_STORAGE.into()]).unwrap(),
            limits(),
            BTreeMap::new(),
            store.snapshot("ext-b"),
            CancelHandle::new(),
        );
        assert_eq!(b.state_get("secret").unwrap(), None);
        assert!(store.get("ext-a", "secret").is_some());
    }

    #[test]
    fn sdk_effects_are_collected() {
        let mut events_in = BTreeMap::new();
        events_in.insert("task.updated".to_string(), Json::from("payload"));
        let env = ExecEnv::new(
            "ext-1",
            CapabilitySet::from_granted(
                &[CAP_EVENTS_READ, CAP_EVENTS_WRITE, CAP_METRICS_COMPUTE]
                    .map(String::from),
            )
            .unwrap(),
            limits(),
            events_in,
            BTreeMap::new(),
            CancelHandle::new(),
        );
        assert_eq!(
            env.event_get("task.updated").unwrap(),
            Some(Json::from("payload"))
        );
        env.event_put("digest.ready", Json::from("ok")).unwrap();
        env.metric_set("load", 0.5).unwrap();
        assert_eq!(env.metric_get("load").unwrap(), Some(0.5));

        let effects = env.finish();
        assert_eq!(effects.events.len(), 1);
        assert_eq!(effects.events[0].kind, "digest.ready");
        assert_eq!(effects.metrics.get("load"), Some(&0.5));
    }
}
