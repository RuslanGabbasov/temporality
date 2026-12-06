//! Команды Personal Cockpit и виджетов (S6/S7, §12).
//!
//! CRUD виджетов локального профиля и предложения Supervisor (§12.4):
//! предложение никогда не устанавливает виджет само — установка требует
//! явного согласия пользователя (команда сохранения виджета). Виджет-расширения
//! исполняются через `ext-runtime` (Rune/expr) в песочнице (§11.4, §17.4):
//! capabilities выдаются только явным согласием и могут быть отозваны.

use ext_runtime::{
    EngineKind, ExtensionEngine as _, ExtensionManifest, ExprEngine, RuneEngine,
};
use protocol::{WidgetCategory, WidgetSuggestion, WidgetSpec};
use serde::{Deserialize, Serialize};
use serde_json::Value as Json;
use tauri::State;

use crate::state::AppState;

/// Факт отзыва capability у виджета (аудит §17.4).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct CapabilityRevocation {
    pub widget_id: String,
    pub capability: String,
}

/// Описание виджета-расширения в `WidgetSpec.config` (§11.4).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct ExtensionConfig {
    pub manifest: ExtensionManifest,
    pub engine: EngineKind,
    pub script: String,
}

fn parse_extension_config(config: &Json) -> Result<ExtensionConfig, String> {
    let raw = config
        .get("manifest")
        .cloned()
        .ok_or_else(|| "extension widget config must contain 'manifest'".to_string())?;
    let manifest: ExtensionManifest =
        serde_json::from_value(raw).map_err(|e| format!("invalid extension manifest: {e}"))?;
    manifest.validate().map_err(|e| e.to_string())?;
    let engine: EngineKind = serde_json::from_value(
        config
            .get("engine")
            .cloned()
            .unwrap_or_else(|| Json::String("expr".into())),
    )
    .map_err(|e| format!("invalid extension engine: {e}"))?;
    let script = config
        .get("script")
        .and_then(|v| v.as_str())
        .ok_or_else(|| "extension widget config must contain 'script'".to_string())?
        .to_string();
    match engine {
        EngineKind::Expr => ExprEngine.validate(&script).map_err(|e| e.to_string())?,
        EngineKind::Rune => RuneEngine.validate(&script).map_err(|e| e.to_string())?,
    }
    Ok(ExtensionConfig {
        manifest,
        engine,
        script,
    })
}

/// Локальный профиль виджетов и предложения Supervisor.
#[derive(Debug, Clone)]
pub struct CockpitStore {
    widgets: Vec<WidgetSpec>,
    suggestions: Vec<WidgetSuggestion>,
    host: ext_runtime::ExtensionHost,
    revocations: Vec<CapabilityRevocation>,
}

impl Default for CockpitStore {
    fn default() -> Self {
        Self {
            widgets: Vec::new(),
            suggestions: vec![WidgetSuggestion {
                id: "supervisor-suggestion/ci-pipelines".into(),
                widget_kind: "ci_status".into(),
                title: "CI Pipeline Status".into(),
                rationale: "Ты регулярно следишь за состоянием трёх CI-пайплайнов. \
                     Предлагаю добавить компактный виджет их состояния."
                    .into(),
            }],
            host: ext_runtime::ExtensionHost::new(),
            revocations: Vec::new(),
        }
    }
}

impl CockpitStore {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn widgets(&self) -> Vec<WidgetSpec> {
        self.widgets.clone()
    }

    pub fn suggestions(&self) -> Vec<WidgetSuggestion> {
        self.suggestions.clone()
    }

    /// Отозванные capabilities (аудит).
    #[allow(dead_code)]
    pub fn revocations(&self) -> Vec<CapabilityRevocation> {
        self.revocations.clone()
    }

    /// Сохранение виджета (создание/обновление). Акт сохранения — явное
    /// согласие пользователя; соответствующее предложение снимается.
    /// Виджет не может сам себе выдать полномочия (§11.4).
    #[allow(dead_code)]
    pub fn upsert(&mut self, spec: WidgetSpec) -> Result<WidgetSpec, String> {
        self.save_with_consent(spec, &[])
    }

    /// Сохранение с явным согласием на capabilities (`approved` — возможности,
    /// подтверждённые пользователем в момент установки, §12.4).
    pub fn save_with_consent(
        &mut self,
        spec: WidgetSpec,
        approved: &[String],
    ) -> Result<WidgetSpec, String> {
        if spec.id.as_str().trim().is_empty() {
            return Err("widget id must not be empty".into());
        }
        if spec.kind.trim().is_empty() {
            return Err("widget kind must not be empty".into());
        }
        let existing = self.widgets.iter().find(|w| w.id == spec.id).cloned();
        let existing_caps: Vec<String> = existing
            .as_ref()
            .map(|w| w.granted_capabilities.clone())
            .unwrap_or_default();
        for capability in &spec.granted_capabilities {
            if !existing_caps.contains(capability) && !approved.contains(capability) {
                return Err(format!(
                    "widget '{}' cannot grant itself capability '{capability}'",
                    spec.id
                ));
            }
        }

        if spec.category == WidgetCategory::Extension {
            self.sync_extension(&spec, approved)?;
        }

        for capability in &existing_caps {
            if !spec.granted_capabilities.contains(capability) {
                self.revocations.push(CapabilityRevocation {
                    widget_id: spec.id.to_string(),
                    capability: capability.clone(),
                });
            }
        }

        self.suggestions.retain(|s| s.widget_kind != spec.kind);
        match self.widgets.iter_mut().find(|w| w.id == spec.id) {
            Some(slot) => {
                *slot = spec.clone();
            }
            None => self.widgets.push(spec.clone()),
        }
        Ok(spec)
    }

    /// Удаление виджета из локального профиля: его capabilities отзываются,
    /// расширение удаляется из рантайма.
    pub fn remove(&mut self, widget_id: &str) -> bool {
        let Some(widget) = self.widgets.iter().find(|w| w.id.as_str() == widget_id) else {
            return false;
        };
        let spec = widget.clone();
        self.widgets.retain(|w| w.id.as_str() != widget_id);
        for capability in &spec.granted_capabilities {
            self.revocations.push(CapabilityRevocation {
                widget_id: widget_id.to_string(),
                capability: capability.clone(),
            });
        }
        if spec.category == WidgetCategory::Extension {
            if let Some(config) = spec.config.as_object() {
                if let Some(id) = config
                    .get("manifest")
                    .and_then(|m| m.get("id"))
                    .and_then(|v| v.as_str())
                {
                    self.host.uninstall(id);
                }
            }
        }
        true
    }

    /// Отклонение предложения Supervisor (установка без согласия не происходит).
    pub fn dismiss_suggestion(&mut self, suggestion_id: &str) -> bool {
        let before = self.suggestions.len();
        self.suggestions.retain(|s| s.id != suggestion_id);
        self.suggestions.len() != before
    }

    /// Поступившее предложение Supervisor. Установка — только с согласия.
    #[allow(dead_code)]
    pub fn add_suggestion(&mut self, suggestion: WidgetSuggestion) {
        if !self.suggestions.iter().any(|s| s.id == suggestion.id) {
            self.suggestions.push(suggestion);
        }
    }

    /// Отзыв capability у виджета-расширения (§17.4).
    #[allow(dead_code)]
    pub fn revoke_capability(&mut self, widget_id: &str, capability: &str) -> Result<(), String> {
        let Some(widget) = self.widgets.iter_mut().find(|w| w.id.as_str() == widget_id) else {
            return Err(format!("widget not found: {widget_id}"));
        };
        widget.granted_capabilities.retain(|c| c != capability);
        self.revocations.push(CapabilityRevocation {
            widget_id: widget_id.to_string(),
            capability: capability.to_string(),
        });
        if widget.category == WidgetCategory::Extension {
            if let Some(id) = widget
                .config
                .get("manifest")
                .and_then(|m| m.get("id"))
                .and_then(|v| v.as_str())
            {
                self.host
                    .revoke(id, capability)
                    .map_err(|e| e.to_string())?;
            }
        }
        Ok(())
    }

    /// Синхронизация виджета-расширения с рантаймом: манифест (версионирование),
    /// синтаксис сценария, capabilities (только выданные), отключение.
    fn sync_extension(&mut self, spec: &WidgetSpec, approved: &[String]) -> Result<(), String> {
        let config = parse_extension_config(&spec.config)?;
        let id = config.manifest.id.clone();
        match self.host.registry.get(&id) {
            None => {
                self.host
                    .install(config.manifest.clone(), &spec.granted_capabilities)
                    .map_err(|e| e.to_string())?;
            }
            Some(installed) => {
                let mut old = installed.manifest.clone();
                old.enabled = true;
                let mut new = config.manifest.clone();
                new.enabled = true;
                if old != new {
                    // Изменение манифеста — только с повышением версии.
                    self.host
                        .update(config.manifest.clone(), &spec.granted_capabilities)
                        .map_err(|e| e.to_string())?;
                } else {
                    self.host
                        .set_enabled(&id, config.manifest.enabled)
                        .map_err(|e| e.to_string())?;
                }
            }
        }
        // capabilities виджета — единственный источник для рантайма.
        let current = self
            .host
            .registry
            .get(&id)
            .map(|e| e.capabilities.list())
            .unwrap_or_default();
        for capability in current {
            if !spec.granted_capabilities.contains(&capability) {
                self.host.revoke(&id, &capability).map_err(|e| e.to_string())?;
            }
        }
        for capability in &spec.granted_capabilities {
            if !self
                .host
                .registry
                .get(&id)
                .map(|e| e.capabilities.has(capability))
                .unwrap_or(false)
            {
                if !approved.contains(capability) {
                    return Err(format!(
                        "capability '{capability}' requires explicit user consent"
                    ));
                }
                self.host.grant(&id, capability).map_err(|e| e.to_string())?;
            }
        }
        Ok(())
    }

    /// Рантайм расширений (исполнение сценарий виджетов, §11.4).
    #[allow(dead_code)]
    pub fn extension_host(&self) -> &ext_runtime::ExtensionHost {
        &self.host
    }
}

#[tauri::command]
pub fn list_widgets(state: State<'_, AppState>) -> Result<Vec<WidgetSpec>, String> {
    let cockpit = state.cockpit.read().map_err(|e| e.to_string())?;
    Ok(cockpit.widgets())
}

/// Сохранение виджета. `approved_capabilities` — возможности, которые
/// пользователь явно подтвердил при установке (согласие §12.4).
#[tauri::command]
pub async fn save_widget(
    state: State<'_, AppState>,
    spec: WidgetSpec,
    approved_capabilities: Option<Vec<String>>,
) -> Result<WidgetSpec, String> {
    let mut cockpit = state.cockpit.write().map_err(|e| e.to_string())?;
    let approved = approved_capabilities.unwrap_or_default();
    cockpit.save_with_consent(spec, &approved)
}

/// Удаление виджета; идентификатор предложения Supervisor отклоняет его.
#[tauri::command]
pub async fn remove_widget(state: State<'_, AppState>, widget_id: String) -> Result<(), String> {
    let mut cockpit = state.cockpit.write().map_err(|e| e.to_string())?;
    if cockpit.remove(&widget_id) {
        Ok(())
    } else if cockpit.dismiss_suggestion(&widget_id) {
        Ok(())
    } else {
        Err(format!("widget not found: {widget_id}"))
    }
}

#[tauri::command]
pub fn list_widget_suggestions(state: State<'_, AppState>) -> Result<Vec<WidgetSuggestion>, String> {
    let cockpit = state.cockpit.read().map_err(|e| e.to_string())?;
    Ok(cockpit.suggestions())
}

#[cfg(test)]
mod tests {
    use super::*;
    use protocol::ids::{PersonId, WidgetId};
    use protocol::WidgetPosition;

    fn spec(id: &str, kind: &str) -> WidgetSpec {
        WidgetSpec {
            id: WidgetId::new(id),
            kind: kind.into(),
            category: WidgetCategory::Personal,
            title: "My Day".into(),
            position: Some(WidgetPosition { x: 0, y: 0, w: 4, h: 2 }),
            refresh_seconds: 60,
            config: serde_json::json!({}),
            granted_capabilities: vec![],
            owner: Some(PersonId::new("person-1")),
        }
    }

    fn extension_spec(id: &str) -> WidgetSpec {
        let mut spec = spec(id, "extension");
        spec.category = WidgetCategory::Extension;
        spec.config = serde_json::json!({
            "manifest": {
                "id": "widgets.pulse",
                "version": "1.0.0",
                "description": "Pulse",
                "requested_permissions": ["widget:storage", "metrics:compute"],
                "resource_limits": { "max_memory_bytes": 65536, "max_cpu_time_ms": 50 }
            },
            "engine": "expr",
            "script": "{\"score\": sum(tasks, 'estimate')}"
        });
        spec
    }

    #[test]
    fn save_requires_consent_and_clears_suggestion() {
        let mut store = CockpitStore::new();
        assert_eq!(store.suggestions().len(), 1);

        store.save_with_consent(spec("widget-1", "ci_status"), &[]).unwrap();
        assert_eq!(store.widgets().len(), 1);
        assert!(store.suggestions().is_empty());
    }

    #[test]
    fn widget_cannot_grant_itself_capabilities() {
        let mut store = CockpitStore::new();
        let mut self_granting = spec("widget-1", "custom");
        self_granting.granted_capabilities = vec!["network:external".into()];
        assert!(store.upsert(self_granting).is_err());
        assert!(store.widgets().is_empty());

        store.upsert(spec("widget-1", "custom")).unwrap();
        let mut widened = spec("widget-1", "custom");
        widened.granted_capabilities = vec!["network:external".into()];
        assert!(store.upsert(widened).is_err());
    }

    #[test]
    fn capabilities_require_explicit_consent_and_can_be_revoked() {
        let mut store = CockpitStore::new();
        let mut granted = spec("widget-1", "custom");
        granted.granted_capabilities = vec!["widget:storage".into()];
        // Без согласия — отказ.
        assert!(store.save_with_consent(granted.clone(), &[]).is_err());
        // С явным согласием — выдана.
        store
            .save_with_consent(granted.clone(), &["widget:storage".into()])
            .unwrap();
        assert_eq!(
            store.widgets()[0].granted_capabilities,
            vec!["widget:storage".to_string()]
        );

        // Отзыв: сужение списка проходит и фиксируется.
        let mut narrowed = granted;
        narrowed.granted_capabilities = vec![];
        store.save_with_consent(narrowed, &[]).unwrap();
        assert!(store.widgets()[0].granted_capabilities.is_empty());
        assert_eq!(
            store.revocations(),
            vec![CapabilityRevocation {
                widget_id: "widget-1".into(),
                capability: "widget:storage".into(),
            }]
        );
    }

    #[test]
    fn extension_widget_installs_and_validates_manifest() {
        let mut store = CockpitStore::new();
        let mut ext = extension_spec("widget-ext");
        ext.granted_capabilities = vec!["widget:storage".into()];
        store
            .save_with_consent(ext.clone(), &["widget:storage".into()])
            .unwrap();
        assert!(store.extension_host().registry.get("widgets.pulse").is_some());

        // Манифест с ОС-разрешением отклоняется.
        let mut bad = ext;
        bad.config["manifest"]["requested_permissions"] = serde_json::json!(["network:external"]);
        bad.config["manifest"]["version"] = serde_json::json!("1.0.1");
        assert!(store.save_with_consent(bad, &["widget:storage".into()]).is_err());
    }

    #[test]
    fn extension_widget_version_bump_required_for_manifest_change() {
        let mut store = CockpitStore::new();
        let mut ext = extension_spec("widget-ext");
        store.save_with_consent(ext.clone(), &[]).unwrap();

        ext.config["manifest"]["description"] = serde_json::json!("changed");
        assert!(store.save_with_consent(ext.clone(), &[]).is_err());

        ext.config["manifest"]["version"] = serde_json::json!("1.0.1");
        store.save_with_consent(ext, &[]).unwrap();
        assert_eq!(
            store.extension_host().registry.get("widgets.pulse").unwrap().manifest.version,
            "1.0.1"
        );
    }

    #[test]
    fn extension_widget_can_be_disabled() {
        let mut store = CockpitStore::new();
        let mut ext = extension_spec("widget-ext");
        store.save_with_consent(ext.clone(), &[]).unwrap();
        assert!(store.extension_host().registry.is_enabled("widgets.pulse"));

        ext.config["manifest"]["enabled"] = serde_json::json!(false);
        store.save_with_consent(ext, &[]).unwrap();
        assert!(!store.extension_host().registry.is_enabled("widgets.pulse"));
    }

    #[test]
    fn extension_script_syntax_is_validated() {
        let mut store = CockpitStore::new();
        let mut ext = extension_spec("widget-ext");
        ext.config["script"] = serde_json::json!("1 +");
        assert!(store.save_with_consent(ext, &[]).is_err());
    }

    #[test]
    fn removing_widget_revokes_capabilities_and_uninstalls_extension() {
        let mut store = CockpitStore::new();
        let mut ext = extension_spec("widget-ext");
        ext.granted_capabilities = vec!["widget:storage".into()];
        store
            .save_with_consent(ext, &["widget:storage".into()])
            .unwrap();
        assert!(store.remove("widget-ext"));
        assert!(store.widgets().is_empty());
        assert!(store.extension_host().registry.get("widgets.pulse").is_none());
        assert_eq!(store.revocations().len(), 1);
    }

    #[test]
    fn remove_widget_from_profile() {
        let mut store = CockpitStore::new();
        store.upsert(spec("widget-1", "my_day")).unwrap();
        assert!(store.remove("widget-1"));
        assert!(!store.remove("widget-1"));
        assert!(store.widgets().is_empty());
    }

    #[test]
    fn dismissing_suggestion_declines_installation() {
        let mut store = CockpitStore::new();
        let id = store.suggestions()[0].id.clone();
        assert!(store.dismiss_suggestion(&id));
        assert!(store.suggestions().is_empty());
        assert!(!store.dismiss_suggestion(&id));
    }
}
