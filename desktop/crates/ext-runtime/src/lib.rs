//! Rune Runtime — пользовательские расширения и виджеты (§11.4, §17.4 ТЗ).
//!
//! Расширения не имеют прямого доступа к ОС: все возможности предоставляются через
//! ограниченный SDK (capabilities), ресурсы ограничены, полномочия нельзя выдать себе
//! самостоятельно. Реализация — Этап 6 (поток S7).
//!
//! Сценарии (§11.4): персональные виджеты, обработчики событий, вычисляемые
//! показатели, пользовательские представления, небольшие сценарии обработки данных.
//!
//! Движки:
//! - [`RuneEngine`] — Rune в песочнице (лимиты памяти/CPU, таймаут, отмена);
//! - [`ExprEngine`] — детерминированный мини-интерпретатор выражений
//!   (выражения, условия, агрегации) за тем же контрактом [`ExtensionEngine`].
//!
//! Песочница ([`ExecEnv`]) обеспечивает лимиты ресурсов, изоляцию состояния и
//! запрет сетевых/файловых API; реестр ([`ExtensionRegistry`]) — версионирование
//! и отзыв capabilities.

pub mod capabilities;
pub mod engine;
pub mod error;
pub mod expr;
pub mod manifest;
pub mod registry;
pub mod rune_engine;
pub mod sandbox;

use std::collections::BTreeMap;
use std::sync::{Arc, Mutex};

use serde_json::Value as Json;

pub use crate::capabilities::{
    CapabilityGrant, CapabilitySet, CAP_EVENTS_READ, CAP_EVENTS_WRITE, CAP_METRICS_COMPUTE,
    CAP_WIDGET_STORAGE, KNOWN_CAPABILITIES,
};
pub use crate::engine::{EngineKind, ExecOutcome, ExtensionEngine, ScriptKind, ScriptRequest};
pub use crate::error::{ExtensionError, LimitKind};
pub use crate::expr::ExprEngine;
pub use crate::manifest::{
    compare_versions, ExtensionManifest, ResourceLimits, DEFAULT_CPU_TIME_MS, DEFAULT_MEMORY_BYTES,
    MAX_CPU_TIME_MS, MAX_MEMORY_BYTES,
};
pub use crate::registry::{ExtensionRegistry, InstalledExtension, Revocation};
pub use crate::rune_engine::RuneEngine;
pub use crate::sandbox::{
    CancelHandle, EmittedEvent, ExecEnv, ExecUsage, RunEffects, StateStore,
};

/// Фасад рантайма расширений: реестр + движки + изолированное хранилище виджетов.
#[derive(Debug, Clone)]
pub struct ExtensionHost {
    pub registry: ExtensionRegistry,
    storage: Arc<Mutex<StateStore>>,
    rune: RuneEngine,
    expr: ExprEngine,
}

impl Default for ExtensionHost {
    fn default() -> Self {
        Self::new()
    }
}

impl ExtensionHost {
    pub fn new() -> Self {
        Self {
            registry: ExtensionRegistry::new(),
            storage: Arc::new(Mutex::new(StateStore::new())),
            rune: RuneEngine,
            expr: ExprEngine,
        }
    }

    /// Установить расширение по согласию пользователя (`approved` — выданные
    /// возможности; только они и только из запрошенных манифестом).
    pub fn install(
        &mut self,
        manifest: ExtensionManifest,
        approved: &[String],
    ) -> Result<(), ExtensionError> {
        self.registry.install(manifest, approved)
    }

    /// Обновить расширение (только с повышением версии).
    pub fn update(
        &mut self,
        manifest: ExtensionManifest,
        approved: &[String],
    ) -> Result<(), ExtensionError> {
        self.registry.update(manifest, approved)
    }

    pub fn uninstall(&mut self, extension_id: &str) -> bool {
        self.registry.uninstall(extension_id)
    }

    pub fn set_enabled(&mut self, extension_id: &str, enabled: bool) -> Result<(), ExtensionError> {
        self.registry.set_enabled(extension_id, enabled)
    }

    pub fn grant(&mut self, extension_id: &str, capability: &str) -> Result<u32, ExtensionError> {
        self.registry.grant(extension_id, capability)
    }

    pub fn revoke(&mut self, extension_id: &str, capability: &str) -> Result<(), ExtensionError> {
        self.registry.revoke(extension_id, capability)
    }

    /// Исполнить сценарий установленного расширения в песочнице.
    ///
    /// Состояние виджета изолировано по `extension_id` и переживает запуски;
    /// при ошибке изменения хранилища откатываются.
    pub fn run(
        &self,
        extension_id: &str,
        request: ScriptRequest,
    ) -> Result<ExecOutcome, ExtensionError> {
        self.run_cancellable(extension_id, request, CancelHandle::new())
    }

    /// Исполнить сценарий с внешней отменой (ручка проверяется между шагами).
    pub fn run_cancellable(
        &self,
        extension_id: &str,
        request: ScriptRequest,
        cancel: CancelHandle,
    ) -> Result<ExecOutcome, ExtensionError> {
        let extension = self
            .registry
            .get(extension_id)
            .ok_or_else(|| ExtensionError::NotFound(extension_id.to_string()))?;
        if !extension.manifest.enabled {
            return Err(ExtensionError::Disabled);
        }
        let granted = extension.capabilities.clone();
        let limits = extension.manifest.resource_limits.clamped();
        let storage = self
            .storage
            .lock()
            .unwrap_or_else(|e| e.into_inner())
            .snapshot(extension_id);

        let env = ExecEnv::new(extension_id, granted, limits, request.events.clone(), storage, cancel);
        let outcome = match request.engine {
            EngineKind::Rune => self.rune.run(&request, &env),
            EngineKind::Expr => self.expr.run(&request, &env),
        }?;
        let effects = env.clone().finish();
        self.storage
            .lock()
            .unwrap_or_else(|e| e.into_inner())
            .apply(extension_id, effects.storage);
        Ok(outcome)
    }

    /// Снимок изолированного хранилища расширения (диагностика).
    pub fn storage_snapshot(&self, extension_id: &str) -> BTreeMap<String, Json> {
        self.storage
            .lock()
            .unwrap_or_else(|e| e.into_inner())
            .snapshot(extension_id)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn manifest() -> ExtensionManifest {
        ExtensionManifest::parse(
            r#"{
                "id": "widgets.pulse",
                "version": "1.0.0",
                "description": "Pulse widget",
                "requested_permissions": ["widget:storage", "metrics:compute"],
                "resource_limits": { "max_memory_bytes": 65536, "max_cpu_time_ms": 50 }
            }"#,
        )
        .unwrap()
    }

    #[test]
    fn host_runs_widget_script_and_persists_state() {
        let mut host = ExtensionHost::new();
        host.install(manifest(), &[CAP_WIDGET_STORAGE.into()]).unwrap();

        let request = ScriptRequest::new(
            ScriptKind::Widget,
            EngineKind::Expr,
            "state_set('runs', coalesce(state_get('runs'), 0) + 1)",
            serde_json::json!({}),
        );
        host.run("widgets.pulse", request.clone()).unwrap();
        host.run("widgets.pulse", request).unwrap();
        let read = host
            .run(
                "widgets.pulse",
                ScriptRequest::new(
                    ScriptKind::Widget,
                    EngineKind::Expr,
                    "{\"runs\": state_get('runs')}",
                    serde_json::json!({}),
                ),
            )
            .unwrap();
        assert_eq!(read.state, serde_json::json!({"runs": 2}));
    }

    #[test]
    fn state_is_isolated_between_extensions() {
        let mut host = ExtensionHost::new();
        host.install(manifest(), &[CAP_WIDGET_STORAGE.into()]).unwrap();
        let mut other = manifest();
        other.id = "widgets.other".into();
        host.install(other, &[CAP_WIDGET_STORAGE.into()]).unwrap();

        host.run(
            "widgets.pulse",
            ScriptRequest::new(
                ScriptKind::Widget,
                EngineKind::Expr,
                "state_set('secret', 1)",
                serde_json::json!({}),
            ),
        )
        .unwrap();
        assert!(host.storage_snapshot("widgets.pulse").contains_key("secret"));
        assert!(host.storage_snapshot("widgets.other").is_empty());
    }

    #[test]
    fn rune_and_expr_engines_share_contract() {
        let mut host = ExtensionHost::new();
        host.install(manifest(), &[CAP_WIDGET_STORAGE.into()]).unwrap();

        host.run(
            "widgets.pulse",
            ScriptRequest::new(
                ScriptKind::ComputedMetric,
                EngineKind::Rune,
                r#"pub fn main(sdk, input) { sdk.state_set("from_rune", "42"); () }"#,
                serde_json::json!({}),
            ),
        )
        .unwrap();
        let outcome = host
            .run(
                "widgets.pulse",
                ScriptRequest::new(
                    ScriptKind::ComputedMetric,
                    EngineKind::Expr,
                    "state_get('from_rune')",
                    serde_json::json!({}),
                ),
            )
            .unwrap();
        assert_eq!(outcome.state, serde_json::json!(42));
    }

    #[test]
    fn disabled_extension_cannot_run() {
        let mut host = ExtensionHost::new();
        host.install(manifest(), &[]).unwrap();
        host.set_enabled("widgets.pulse", false).unwrap();
        let error = host
            .run(
                "widgets.pulse",
                ScriptRequest::new(ScriptKind::Widget, EngineKind::Expr, "1", serde_json::json!({})),
            )
            .unwrap_err();
        assert_eq!(error, ExtensionError::Disabled);
    }

    #[test]
    fn unknown_extension_cannot_run() {
        let host = ExtensionHost::new();
        assert!(matches!(
            host.run(
                "widgets.none",
                ScriptRequest::new(ScriptKind::Widget, EngineKind::Expr, "1", serde_json::json!({})),
            ),
            Err(ExtensionError::NotFound(_))
        ));
    }

    #[test]
    fn revoked_capability_is_denied_afterwards() {
        let mut host = ExtensionHost::new();
        host.install(manifest(), &[CAP_WIDGET_STORAGE.into()]).unwrap();
        host.revoke("widgets.pulse", CAP_WIDGET_STORAGE).unwrap();
        let error = host
            .run(
                "widgets.pulse",
                ScriptRequest::new(
                    ScriptKind::Widget,
                    EngineKind::Expr,
                    "state_get('k')",
                    serde_json::json!({}),
                ),
            )
            .unwrap_err();
        assert!(matches!(error, ExtensionError::CapabilityDenied { .. }));
    }

    #[test]
    fn errored_run_rolls_back_storage() {
        let mut host = ExtensionHost::new();
        host.install(manifest(), &[CAP_WIDGET_STORAGE.into()]).unwrap();
        let error = host
            .run(
                "widgets.pulse",
                ScriptRequest::new(
                    ScriptKind::Widget,
                    EngineKind::Expr,
                    "state_set('draft', 1) + missing",
                    serde_json::json!({}),
                ),
            )
            .unwrap_err();
        assert!(matches!(error, ExtensionError::Script(_)));
        assert!(host.storage_snapshot("widgets.pulse").is_empty());
    }

    #[test]
    fn cancelled_run_reports_cancellation() {
        let mut host = ExtensionHost::new();
        host.install(manifest(), &[]).unwrap();
        let cancel = CancelHandle::new();
        cancel.cancel();
        let error = host
            .run_cancellable(
                "widgets.pulse",
                ScriptRequest::new(ScriptKind::Widget, EngineKind::Expr, "1", serde_json::json!({})),
                cancel,
            )
            .unwrap_err();
        assert_eq!(error, ExtensionError::Cancelled);
    }
}
