//! Реестр расширений (§11.4, §17.4): установка с согласия пользователя,
//! версионирование, выдача/отзыв capabilities, возможность отключения.

use std::cmp::Ordering;
use std::collections::BTreeMap;

use serde::{Deserialize, Serialize};

use crate::capabilities::CapabilitySet;
use crate::error::ExtensionError;
use crate::manifest::{compare_versions, ExtensionManifest};

/// Факт отзыва выданной возможности.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Revocation {
    pub extension_id: String,
    pub capability: String,
    /// Ревизия конфигурации расширения на момент отзыва.
    pub revision: u64,
}

/// Установленное расширение.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct InstalledExtension {
    pub manifest: ExtensionManifest,
    pub capabilities: CapabilitySet,
    /// Ревизия: растёт при каждой смене capabilities/версии.
    pub revision: u64,
}

/// Реестр установленных расширений.
#[derive(Debug, Default, Clone)]
pub struct ExtensionRegistry {
    extensions: BTreeMap<String, InstalledExtension>,
    revocations: Vec<Revocation>,
}

impl ExtensionRegistry {
    pub fn new() -> Self {
        Self::default()
    }

    /// Установка расширения (согласие пользователя — передача `approved`).
    /// Возможности выдаются только из `approved ∩ requested_permissions`:
    /// расширение не может выдать себе полномочия само (§11.4).
    pub fn install(
        &mut self,
        manifest: ExtensionManifest,
        approved: &[String],
    ) -> Result<(), ExtensionError> {
        manifest.validate()?;
        if self.extensions.contains_key(&manifest.id) {
            return Err(ExtensionError::Manifest(format!(
                "extension already installed: {} (use update)",
                manifest.id
            )));
        }
        let capabilities = Self::approved_capabilities(&manifest, approved)?;
        self.extensions.insert(
            manifest.id.clone(),
            InstalledExtension {
                manifest,
                capabilities,
                revision: 1,
            },
        );
        Ok(())
    }

    /// Обновление расширения: версия должна быть строго выше (версионирование).
    /// Возможности, исчезнувшие из новой конфигурации, фиксируются как отзыв.
    pub fn update(
        &mut self,
        manifest: ExtensionManifest,
        approved: &[String],
    ) -> Result<(), ExtensionError> {
        manifest.validate()?;
        let existing = self
            .extensions
            .get(&manifest.id)
            .ok_or_else(|| ExtensionError::NotFound(manifest.id.clone()))?;
        if compare_versions(&manifest.version, &existing.manifest.version)? != Ordering::Greater {
            return Err(ExtensionError::Manifest(format!(
                "version must increase: {} -> {}",
                existing.manifest.version, manifest.version
            )));
        }
        let capabilities = Self::approved_capabilities(&manifest, approved)?;
        let extension = self.extensions.get_mut(&manifest.id).expect("checked");
        for old in extension.capabilities.list() {
            if !capabilities.has(&old) {
                self.revocations.push(Revocation {
                    extension_id: manifest.id.clone(),
                    capability: old,
                    revision: extension.revision + 1,
                });
            }
        }
        extension.revision += 1;
        extension.manifest = manifest;
        extension.capabilities = capabilities;
        Ok(())
    }

    /// Удаление расширения: все возможности отзываются.
    pub fn uninstall(&mut self, extension_id: &str) -> bool {
        let Some(extension) = self.extensions.remove(extension_id) else {
            return false;
        };
        for capability in extension.capabilities.list() {
            self.revocations.push(Revocation {
                extension_id: extension_id.to_string(),
                capability,
                revision: extension.revision + 1,
            });
        }
        true
    }

    /// Включение/отключение расширения (§11.4: возможность отключения).
    pub fn set_enabled(&mut self, extension_id: &str, enabled: bool) -> Result<(), ExtensionError> {
        let extension = self
            .extensions
            .get_mut(extension_id)
            .ok_or_else(|| ExtensionError::NotFound(extension_id.to_string()))?;
        extension.manifest.enabled = enabled;
        extension.revision += 1;
        Ok(())
    }

    /// Выдать возможность из запрошенных манифестом (по явному согласию).
    pub fn grant(&mut self, extension_id: &str, capability: &str) -> Result<u32, ExtensionError> {
        let extension = self
            .extensions
            .get_mut(extension_id)
            .ok_or_else(|| ExtensionError::NotFound(extension_id.to_string()))?;
        if !extension.manifest.requested_permissions.iter().any(|p| p == capability) {
            return Err(ExtensionError::Manifest(format!(
                "capability {capability} is not in requested_permissions of {extension_id}"
            )));
        }
        let version = extension.capabilities.grant(capability)?;
        extension.revision += 1;
        Ok(version)
    }

    /// Отозвать возможность (§17.4: расширения могут быть отозваны).
    pub fn revoke(&mut self, extension_id: &str, capability: &str) -> Result<(), ExtensionError> {
        let extension = self
            .extensions
            .get_mut(extension_id)
            .ok_or_else(|| ExtensionError::NotFound(extension_id.to_string()))?;
        if let Some(_version) = extension.capabilities.revoke(capability) {
            extension.revision += 1;
            self.revocations.push(Revocation {
                extension_id: extension_id.to_string(),
                capability: capability.to_string(),
                revision: extension.revision,
            });
            Ok(())
        } else {
            Err(ExtensionError::CapabilityDenied {
                capability: capability.to_string(),
            })
        }
    }

    pub fn get(&self, extension_id: &str) -> Option<&InstalledExtension> {
        self.extensions.get(extension_id)
    }

    pub fn list(&self) -> Vec<&InstalledExtension> {
        self.extensions.values().collect()
    }

    pub fn is_enabled(&self, extension_id: &str) -> bool {
        self.extensions
            .get(extension_id)
            .is_some_and(|e| e.manifest.enabled)
    }

    pub fn revocations(&self) -> &[Revocation] {
        &self.revocations
    }

    fn approved_capabilities(
        manifest: &ExtensionManifest,
        approved: &[String],
    ) -> Result<CapabilitySet, ExtensionError> {
        let mut capabilities = CapabilitySet::new();
        for capability in approved {
            if !manifest.requested_permissions.iter().any(|p| p == capability) {
                return Err(ExtensionError::Manifest(format!(
                    "capability {capability} is not requested by {} and cannot be granted",
                    manifest.id
                )));
            }
            capabilities.grant(capability)?;
        }
        Ok(capabilities)
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::capabilities::{CAP_METRICS_COMPUTE, CAP_WIDGET_STORAGE};
    use crate::manifest::ResourceLimits;

    fn manifest(version: &str) -> ExtensionManifest {
        ExtensionManifest {
            id: "widgets.pulse".into(),
            version: version.into(),
            description: "Pulse widget".into(),
            requested_permissions: vec![CAP_METRICS_COMPUTE.into(), CAP_WIDGET_STORAGE.into()],
            resource_limits: ResourceLimits::default(),
            enabled: true,
        }
    }

    #[test]
    fn install_grants_only_approved() {
        let mut registry = ExtensionRegistry::new();
        registry
            .install(manifest("1.0.0"), &[CAP_WIDGET_STORAGE.into()])
            .unwrap();
        let extension = registry.get("widgets.pulse").unwrap();
        assert!(extension.capabilities.has(CAP_WIDGET_STORAGE));
        assert!(!extension.capabilities.has(CAP_METRICS_COMPUTE));
        assert_eq!(extension.revision, 1);
    }

    #[test]
    fn cannot_grant_unrequested_capability() {
        let mut registry = ExtensionRegistry::new();
        let error = registry
            .install(manifest("1.0.0"), &["events:write".into()])
            .unwrap_err();
        assert!(matches!(error, ExtensionError::Manifest(_)));
        assert!(registry.get("widgets.pulse").is_none());
    }

    #[test]
    fn revoke_is_recorded_and_effective() {
        let mut registry = ExtensionRegistry::new();
        registry
            .install(
                manifest("1.0.0"),
                &[CAP_WIDGET_STORAGE.into(), CAP_METRICS_COMPUTE.into()],
            )
            .unwrap();
        registry.revoke("widgets.pulse", CAP_METRICS_COMPUTE).unwrap();
        let extension = registry.get("widgets.pulse").unwrap();
        assert!(!extension.capabilities.has(CAP_METRICS_COMPUTE));
        assert_eq!(extension.revision, 2);
        assert_eq!(registry.revocations().len(), 1);
        assert_eq!(registry.revocations()[0].capability, CAP_METRICS_COMPUTE);
    }

    #[test]
    fn update_requires_version_bump_and_revokes_removed() {
        let mut registry = ExtensionRegistry::new();
        registry
            .install(
                manifest("1.0.0"),
                &[CAP_WIDGET_STORAGE.into(), CAP_METRICS_COMPUTE.into()],
            )
            .unwrap();

        let same = registry
            .update(manifest("1.0.0"), &[CAP_WIDGET_STORAGE.into()])
            .unwrap_err();
        assert!(matches!(same, ExtensionError::Manifest(_)));

        registry
            .update(manifest("1.1.0"), &[CAP_WIDGET_STORAGE.into()])
            .unwrap();
        let extension = registry.get("widgets.pulse").unwrap();
        assert_eq!(extension.manifest.version, "1.1.0");
        assert!(!extension.capabilities.has(CAP_METRICS_COMPUTE));
        assert_eq!(extension.revision, 2);
        assert_eq!(registry.revocations().len(), 1);
    }

    #[test]
    fn extension_can_be_disabled_and_reenabled() {
        let mut registry = ExtensionRegistry::new();
        registry.install(manifest("1.0.0"), &[]).unwrap();
        assert!(registry.is_enabled("widgets.pulse"));
        registry.set_enabled("widgets.pulse", false).unwrap();
        assert!(!registry.is_enabled("widgets.pulse"));
        registry.set_enabled("widgets.pulse", true).unwrap();
        assert!(registry.is_enabled("widgets.pulse"));
    }

    #[test]
    fn uninstall_revokes_everything() {
        let mut registry = ExtensionRegistry::new();
        registry
            .install(manifest("1.0.0"), &[CAP_WIDGET_STORAGE.into()])
            .unwrap();
        assert!(registry.uninstall("widgets.pulse"));
        assert!(!registry.uninstall("widgets.pulse"));
        assert_eq!(registry.revocations().len(), 1);
    }

    #[test]
    fn grant_limited_to_requested_permissions() {
        let mut registry = ExtensionRegistry::new();
        registry.install(manifest("1.0.0"), &[]).unwrap();
        assert!(registry.grant("widgets.pulse", CAP_WIDGET_STORAGE).is_ok());
        assert!(registry.grant("widgets.pulse", "events:write").is_err());
    }
}
