//! Движок Rune (§11.4): исполнение пользовательских сценариев в песочнице.
//!
//! Контекст компиляции содержит ТОЛЬКО ограниченный SDK (`Sdk`): никаких
//! системных, сетевых и файловых API у сценария нет по построению. Память
//! ограничена аллокатором rune (`alloc::limit`), CPU-время — бюджетом шагов
//! (`ExecEnv::tick`), таймаут и отмена проверяются между шагами.

use std::sync::Arc;

use rune::alloc::limit;
use rune::runtime::Object;
use rune::{to_value, Any, Context, Module, Source, Sources, Value, Vm};
use serde_json::{Map as JsonMap, Value as Json};

use crate::engine::{ExecOutcome, ExtensionEngine, ScriptRequest};
use crate::error::{ExtensionError, LimitKind};
use crate::sandbox::ExecEnv;

/// Ограниченный SDK, доступный сценарию Rune как первый аргумент `main(sdk, input)`.
///
/// Методы возвращают безопасные значения (без Result): ошибки фиксируются в
/// окружении и прерывают исполнение на следующем шаге.
#[derive(Any)]
struct Sdk {
    env: ExecEnv,
}

impl Sdk {
    /// Прочитать событие из ленты хоста (`events:read`). Возвращает JSON или `()`.
    #[rune::function]
    fn event_get(&self, key: &str) -> Value {
        match self.env.event_get(key) {
            Ok(Some(value)) => json_to_value(&value).unwrap_or(Value::from(())),
            Ok(None) => Value::from(()),
            Err(error) => {
                self.env.record_error(error);
                Value::from(())
            }
        }
    }

    /// Записать событие в ленту хоста (`events:write`). Payload — JSON-строка.
    #[rune::function]
    fn event_put(&self, kind: &str, payload: &str) -> bool {
        self.with_json_payload(payload, |payload| self.env.event_put(kind, payload))
    }

    /// Прочитать вычисленный показатель (`metrics:compute`).
    #[rune::function]
    fn metric_get(&self, name: &str) -> Value {
        match self.env.metric_get(name) {
            Ok(Some(value)) => Value::from(value),
            Ok(None) => Value::from(()),
            Err(error) => {
                self.env.record_error(error);
                Value::from(())
            }
        }
    }

    /// Записать вычисленный показатель (`metrics:compute`).
    #[rune::function]
    fn metric_set(&self, name: &str, value: f64) -> bool {
        match self.env.metric_set(name, value) {
            Ok(()) => true,
            Err(error) => {
                self.env.record_error(error);
                false
            }
        }
    }

    /// Прочитать из хранилища виджета (`widget:storage`). Возвращает JSON или `()`.
    #[rune::function]
    fn state_get(&self, key: &str) -> Value {
        match self.env.state_get(key) {
            Ok(Some(value)) => json_to_value(&value).unwrap_or(Value::from(())),
            Ok(None) => Value::from(()),
            Err(error) => {
                self.env.record_error(error);
                Value::from(())
            }
        }
    }

    /// Записать в хранилище виджета (`widget:storage`). Value — JSON-строка.
    #[rune::function]
    fn state_set(&self, key: &str, value: &str) -> bool {
        self.with_json_payload(value, |value| self.env.state_set(key, value))
    }
}

impl Sdk {
    fn with_json_payload(
        &self,
        payload: &str,
        apply: impl FnOnce(Json) -> Result<(), ExtensionError>,
    ) -> bool {
        // Полезная нагрузка — JSON; не-JSON трактуется как обычная строка.
        let parsed = serde_json::from_str::<Json>(payload)
            .unwrap_or_else(|_| Json::String(payload.to_string()));
        match apply(parsed) {
            Ok(()) => true,
            Err(error) => {
                self.env.record_error(error);
                false
            }
        }
    }
}

fn sdk_module() -> Result<Module, rune::ContextError> {
    let mut module = Module::new();
    module.ty::<Sdk>()?;
    module.function_meta(Sdk::event_get)?;
    module.function_meta(Sdk::event_put)?;
    module.function_meta(Sdk::metric_get)?;
    module.function_meta(Sdk::metric_set)?;
    module.function_meta(Sdk::state_get)?;
    module.function_meta(Sdk::state_set)?;
    Ok(module)
}

fn map_vm_error(error: impl std::fmt::Display, memory_limit: u64) -> ExtensionError {
    let text = error.to_string();
    if text.contains("memory allocation") {
        ExtensionError::ResourceLimit {
            kind: LimitKind::Memory,
            limit: memory_limit,
        }
    } else {
        ExtensionError::Script(format!("rune: {text}"))
    }
}

fn alloc_error<T>(result: Result<T, rune::alloc::Error>) -> Result<T, ExtensionError> {
    result.map_err(|_| ExtensionError::ResourceLimit {
        kind: LimitKind::Memory,
        limit: 0,
    })
}

fn json_to_value(value: &Json) -> Result<Value, ExtensionError> {
    Ok(match value {
        Json::Null => Value::from(()),
        Json::Bool(flag) => Value::from(*flag),
        Json::Number(number) => match number.as_i64() {
            Some(integer) => Value::from(integer),
            None => Value::from(number.as_f64().unwrap_or(0.0)),
        },
        Json::String(text) => alloc_error(Value::try_from(text.as_str()))?,
        Json::Array(items) => {
            let mut values = rune::alloc::Vec::new();
            for item in items {
                alloc_error(values.try_push(json_to_value(item)?))?;
            }
            alloc_error(Value::vec(values))?
        }
        Json::Object(map) => {
            let mut object = Object::new();
            for (key, item) in map {
                let key = alloc_error(rune::alloc::String::try_from(key.as_str()))?;
                alloc_error(object.insert(key, json_to_value(item)?))?;
            }
            alloc_error(Value::new(object))?
        }
    })
}

fn value_to_json(value: &Value) -> Result<Json, ExtensionError> {
    if value.into_unit().is_ok() {
        return Ok(Json::Null);
    }
    if let Ok(text) = value.borrow_string_ref() {
        return Ok(Json::String(text.to_string()));
    }
    if let Ok(integer) = value.as_integer::<i64>() {
        return Ok(Json::from(integer));
    }
    if let Ok(flag) = rune::from_value::<bool>(value.clone()) {
        return Ok(Json::Bool(flag));
    }
    if let Ok(float) = rune::from_value::<f64>(value.clone()) {
        return Ok(Json::from(float));
    }
    if let Ok(option) = rune::from_value::<Option<Value>>(value.clone()) {
        return match option {
            Some(inner) => value_to_json(&inner),
            None => Ok(Json::Null),
        };
    }
    if let Ok(items) = rune::from_value::<Vec<Value>>(value.clone()) {
        let mut out = Vec::with_capacity(items.len());
        for item in &items {
            out.push(value_to_json(item)?);
        }
        return Ok(Json::Array(out));
    }
    if let Ok(object) = rune::from_value::<Object>(value.clone()) {
        let mut out = JsonMap::new();
        for (key, item) in object.iter() {
            out.insert(key.to_string(), value_to_json(item)?);
        }
        return Ok(Json::Object(out));
    }
    Err(ExtensionError::Script(
        "unsupported value returned from script".into(),
    ))
}

/// Движок Rune: `pub fn main(sdk, input) -> state`.
#[derive(Debug, Default, Clone, Copy)]
pub struct RuneEngine;

impl RuneEngine {
    fn compile(source: &str) -> Result<Vm, ExtensionError> {
        let mut context = Context::new();
        // Только чистые вычислительные модули: без io/future/stream/test.
        // Сетевых и файловых API в модулях rune нет, ОС сценарию недоступна.
        for module in [
            rune::modules::iter::module(),
            rune::modules::core::module(),
            rune::modules::cmp::module(),
            rune::modules::any::module(),
            rune::modules::clone::module(),
            rune::modules::num::module(),
            rune::modules::hash::module(),
            rune::modules::string::module(),
            rune::modules::bytes::module(),
            rune::modules::collections::module(),
            rune::modules::char::module(),
            rune::modules::f64::module(),
            rune::modules::tuple::module(),
            rune::modules::fmt::module(),
            rune::modules::i64::module(),
            rune::modules::u64::module(),
            rune::modules::macros::module(),
            rune::modules::mem::module(),
            rune::modules::object::module(),
            rune::modules::ops::module(),
            rune::modules::option::module(),
            rune::modules::result::module(),
            rune::modules::vec::module(),
            rune::modules::slice::module(),
        ] {
            let module = module.map_err(|e| ExtensionError::Script(e.to_string()))?;
            context
                .install(module)
                .map_err(|e| ExtensionError::Script(e.to_string()))?;
        }
        let module = sdk_module().map_err(|e| ExtensionError::Script(e.to_string()))?;
        context
            .install(module)
            .map_err(|e| ExtensionError::Script(e.to_string()))?;
        let runtime = Arc::new(
            context
                .runtime()
                .map_err(|e| ExtensionError::Script(e.to_string()))?,
        );
        let mut sources = Sources::new();
        let source = Source::memory(source).map_err(|e| ExtensionError::Script(e.to_string()))?;
        alloc_error(sources.insert(source))?;
        let mut diagnostics = rune::Diagnostics::new();
        let unit = rune::prepare(&mut sources)
            .with_context(&context)
            .with_diagnostics(&mut diagnostics)
            .build()
            .map_err(|e| ExtensionError::Script(format!("compile error: {e}")))?;
        Ok(Vm::new(runtime, Arc::new(unit)))
    }
}

impl ExtensionEngine for RuneEngine {
    fn name(&self) -> &'static str {
        "rune"
    }

    fn run(&self, request: &ScriptRequest, env: &ExecEnv) -> Result<ExecOutcome, ExtensionError> {
        let mut vm = Self::compile(&request.source)?;
        let sdk = Sdk { env: env.clone() };
        let sdk_value = to_value(sdk).map_err(|e| ExtensionError::Script(e.to_string()))?;
        let input = json_to_value(&request.input)?;
        let limits = env.limits();
        env.mark_execution_start();

        let result = limit::with(limits.max_memory_bytes as usize, move || {
            let mut execution = vm
                .execute(["main"], (sdk_value, input))
                .map_err(|e| map_vm_error(e, limits.max_memory_bytes))?;
            loop {
                if let Some(error) = env.take_error() {
                    return Err(error);
                }
                env.tick()?;
                if let Some(value) = execution
                    .step()
                    .into_result()
                    .map_err(|e| map_vm_error(e, limits.max_memory_bytes))?
                {
                    if let Some(error) = env.take_error() {
                        return Err(error);
                    }
                    return Ok(value);
                }
            }
        })
        .call();

        let value = result?;
        let state = value_to_json(&value)?;
        let effects = env.clone().finish();
        Ok(ExecOutcome {
            state,
            events: effects.events,
            metrics: effects.metrics,
            usage: effects.usage,
        })
    }

    fn validate(&self, source: &str) -> Result<(), ExtensionError> {
        Self::compile(source).map(|_| ())
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::collections::BTreeMap;
    use crate::capabilities::CapabilitySet;
    use crate::engine::{EngineKind, ScriptKind};
    use crate::manifest::ResourceLimits;
    use crate::sandbox::CancelHandle;

    fn run(
        source: &str,
        input: Json,
        granted: &[&str],
        limits: ResourceLimits,
    ) -> (Result<ExecOutcome, ExtensionError>, ExecEnv) {
        let env = ExecEnv::new(
            "ext-rune",
            CapabilitySet::from_granted(&granted.iter().map(|c| c.to_string()).collect::<Vec<_>>())
                .unwrap(),
            limits,
            BTreeMap::new(),
            BTreeMap::new(),
            CancelHandle::new(),
        )
        .without_wall_clock_deadline();
        let request = ScriptRequest::new(ScriptKind::Widget, EngineKind::Rune, source, input);
        let outcome = RuneEngine.run(&request, &env);
        (outcome, env)
    }

    #[test]
    fn computes_widget_state_from_input() {
        let source = r#"
            pub fn main(sdk, input) {
                let tasks = input["tasks"];
                let total = tasks.len();
                #{"total": total, "label": if total > 1 { "busy" } else { "calm" }}
            }
        "#;
        let input = serde_json::json!({"tasks": [{"t": "a"}, {"t": "b"}]});
        let (outcome, _) = run(source, input, &[], ResourceLimits::default());
        let outcome = outcome.unwrap();
        assert_eq!(
            outcome.state,
            serde_json::json!({"total": 2, "label": "busy"})
        );
    }

    #[test]
    fn sdk_requires_capabilities() {
        let source = r#"
            pub fn main(sdk, input) {
                sdk.state_set("k", "1");
                sdk.state_get("k")
            }
        "#;
        let (denied, _) = run(source, serde_json::json!({}), &[], ResourceLimits::default());
        assert!(matches!(
            denied,
            Err(ExtensionError::CapabilityDenied { .. })
        ));

        let (allowed, _) = run(
            source,
            serde_json::json!({}),
            &["widget:storage"],
            ResourceLimits::default(),
        );
        assert_eq!(allowed.unwrap().state, Json::from(1));
    }

    #[test]
    fn sdk_collects_events_and_metrics() {
        let source = r#"
            pub fn main(sdk, input) {
                sdk.event_put("digest.ready", "{\"lines\": 3}");
                sdk.metric_set("load", 0.25);
                sdk.metric_get("load")
            }
        "#;
        let (outcome, _) = run(
            source,
            serde_json::json!({}),
            &["events:write", "metrics:compute"],
            ResourceLimits::default(),
        );
        let outcome = outcome.unwrap();
        assert_eq!(outcome.state, Json::from(0.25));
        assert_eq!(outcome.events.len(), 1);
        assert_eq!(outcome.events[0].kind, "digest.ready");
        assert_eq!(outcome.metrics.get("load"), Some(&0.25));
    }

    #[test]
    fn no_os_file_or_network_access() {
        for source in [
            "pub fn main(sdk, input) { std::fs::read_to_string(\"/etc/passwd\") }",
            "pub fn main(sdk, input) { std::process::Command::new(\"sh\") }",
            "pub fn main(sdk, input) { http::get(\"https://example.com\") }",
            "pub fn main(sdk, input) { fs_read(\"/etc/passwd\") }",
        ] {
            let (outcome, _) = run(source, serde_json::json!({}), &[], ResourceLimits::default());
            assert!(
                matches!(outcome, Err(ExtensionError::Script(_))),
                "script with OS access must fail: {source}"
            );
        }
    }

    #[test]
    fn step_budget_stops_endless_loop() {
        let source = "pub fn main(sdk, input) { loop { } }";
        let env = ExecEnv::new(
            "ext-rune",
            CapabilitySet::new(),
            ResourceLimits::default(),
            BTreeMap::new(),
            BTreeMap::new(),
            CancelHandle::new(),
        )
        .with_step_budget(50);
        let request = ScriptRequest::new(
            ScriptKind::EventHandler,
            EngineKind::Rune,
            source,
            serde_json::json!({}),
        );
        let error = RuneEngine.run(&request, &env).unwrap_err();
        assert!(matches!(
            error,
            ExtensionError::ResourceLimit {
                kind: LimitKind::CpuTime,
                ..
            }
        ));
    }

    #[test]
    fn wall_clock_timeout_stops_endless_loop() {
        let source = "pub fn main(sdk, input) { loop { } }";
        let env = ExecEnv::new(
            "ext-rune",
            CapabilitySet::new(),
            ResourceLimits {
                max_memory_bytes: 64 * 1024,
                max_cpu_time_ms: 1,
            },
            BTreeMap::new(),
            BTreeMap::new(),
            CancelHandle::new(),
        )
        .with_step_budget(u64::MAX);
        let request = ScriptRequest::new(
            ScriptKind::EventHandler,
            EngineKind::Rune,
            source,
            serde_json::json!({}),
        );
        assert!(matches!(
            RuneEngine.run(&request, &env),
            Err(ExtensionError::Timeout { .. })
        ));
    }

    #[test]
    fn cancelled_run_stops() {
        let source = "pub fn main(sdk, input) { loop { } }";
        let cancel = CancelHandle::new();
        let env = ExecEnv::new(
            "ext-rune",
            CapabilitySet::new(),
            ResourceLimits {
                max_memory_bytes: 64 * 1024,
                max_cpu_time_ms: crate::manifest::MAX_CPU_TIME_MS,
            },
            BTreeMap::new(),
            BTreeMap::new(),
            cancel.clone(),
        )
        .with_step_budget(u64::MAX);
        let request = ScriptRequest::new(
            ScriptKind::EventHandler,
            EngineKind::Rune,
            source,
            serde_json::json!({}),
        );
        std::thread::scope(|scope| {
            scope.spawn(|| {
                std::thread::sleep(std::time::Duration::from_millis(20));
                cancel.cancel();
            });
            assert!(matches!(
                RuneEngine.run(&request, &env),
                Err(ExtensionError::Cancelled)
            ));
        });
    }

    #[test]
    fn memory_limit_is_enforced() {
        let source = r#"
            pub fn main(sdk, input) {
                sdk.state_set("big", input["blob"]);
                ()
            }
        "#;
        let input = serde_json::json!({"blob": "x".repeat(4096)});
        let (outcome, _) = run(
            source,
            input,
            &["widget:storage"],
            ResourceLimits {
                max_memory_bytes: 256,
                max_cpu_time_ms: crate::manifest::MAX_CPU_TIME_MS,
            },
        );
        assert!(matches!(
            outcome,
            Err(ExtensionError::ResourceLimit {
                kind: LimitKind::Memory,
                ..
            })
        ));
    }

    #[test]
    fn state_is_persisted_per_extension() {
        let source = r#"
            pub fn main(sdk, input) {
                sdk.state_set("runs", "3");
                sdk.state_get("runs")
            }
        "#;
        let (outcome, env) = run(
            source,
            serde_json::json!({}),
            &["widget:storage"],
            ResourceLimits::default(),
        );
        assert_eq!(outcome.unwrap().state, Json::from(3));
        let effects = env.finish();
        assert_eq!(effects.storage.get("runs"), Some(&Json::from(3)));
    }

    #[test]
    fn validate_reports_compile_errors() {
        assert!(RuneEngine.validate("pub fn main(sdk, input) { 1 + 1 }").is_ok());
        assert!(RuneEngine.validate("pub fn main(sdk, input) { 1 + }").is_err());
    }
}
