//! Модель capabilities: расширение получает только выданные возможности (§17.4).
//!
//! Возможности выдаёт пользователь при установке; расширение не может выдать их
//! себе само. Выдача версионируется, отзыв фиксируется.

use serde::{Deserialize, Serialize};

use crate::error::ExtensionError;

pub const CAP_EVENTS_READ: &str = "events:read";
pub const CAP_EVENTS_WRITE: &str = "events:write";
pub const CAP_METRICS_COMPUTE: &str = "metrics:compute";
pub const CAP_WIDGET_STORAGE: &str = "widget:storage";

/// Известные возможности ограниченного SDK. Сетевых и файловых возможностей нет
/// и быть не может — их нельзя запросить в манифесте.
pub const KNOWN_CAPABILITIES: &[&str] = &[
    CAP_EVENTS_READ,
    CAP_EVENTS_WRITE,
    CAP_METRICS_COMPUTE,
    CAP_WIDGET_STORAGE,
];

pub fn is_known(capability: &str) -> bool {
    KNOWN_CAPABILITIES.contains(&capability)
}

/// Выданная возможность с версией выдачи (каждая перевыдача повышает версию).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct CapabilityGrant {
    pub capability: String,
    pub version: u32,
}

/// Набор выданных возможностей расширения.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct CapabilitySet {
    grants: Vec<CapabilityGrant>,
}

impl CapabilitySet {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn from_granted(capabilities: &[String]) -> Result<Self, ExtensionError> {
        let mut set = Self::new();
        for cap in capabilities {
            set.grant(cap)?;
        }
        Ok(set)
    }

    /// Выдать возможность (повторная выдача повышает версию).
    pub fn grant(&mut self, capability: &str) -> Result<u32, ExtensionError> {
        if !is_known(capability) {
            return Err(ExtensionError::Manifest(format!(
                "unknown capability: {capability}"
            )));
        }
        match self.grants.iter_mut().find(|g| g.capability == capability) {
            Some(grant) => {
                grant.version += 1;
                Ok(grant.version)
            }
            None => {
                self.grants.push(CapabilityGrant {
                    capability: capability.to_string(),
                    version: 1,
                });
                Ok(1)
            }
        }
    }

    /// Отозвать возможность. Возвращает версию отозванной выдачи.
    pub fn revoke(&mut self, capability: &str) -> Option<u32> {
        let index = self.grants.iter().position(|g| g.capability == capability)?;
        Some(self.grants.remove(index).version)
    }

    pub fn has(&self, capability: &str) -> bool {
        self.grants.iter().any(|g| g.capability == capability)
    }

    pub fn version(&self, capability: &str) -> Option<u32> {
        self.grants
            .iter()
            .find(|g| g.capability == capability)
            .map(|g| g.version)
    }

    pub fn list(&self) -> Vec<String> {
        self.grants.iter().map(|g| g.capability.clone()).collect()
    }

    pub fn is_empty(&self) -> bool {
        self.grants.is_empty()
    }

    /// Проверка доступа: невыданная возможность — отказ.
    pub fn check(&self, capability: &str) -> Result<(), ExtensionError> {
        if self.has(capability) {
            Ok(())
        } else {
            Err(ExtensionError::CapabilityDenied {
                capability: capability.to_string(),
            })
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn ungranted_capability_is_denied() {
        let set = CapabilitySet::new();
        assert_eq!(
            set.check(CAP_EVENTS_READ),
            Err(ExtensionError::CapabilityDenied {
                capability: CAP_EVENTS_READ.into()
            })
        );
    }

    #[test]
    fn grant_check_and_versioning() {
        let mut set = CapabilitySet::new();
        assert_eq!(set.grant(CAP_WIDGET_STORAGE).unwrap(), 1);
        assert!(set.has(CAP_WIDGET_STORAGE));
        assert_eq!(set.version(CAP_WIDGET_STORAGE), Some(1));

        assert_eq!(set.grant(CAP_WIDGET_STORAGE).unwrap(), 2);
        assert_eq!(set.version(CAP_WIDGET_STORAGE), Some(2));
    }

    #[test]
    fn revoke_removes_capability() {
        let mut set = CapabilitySet::from_granted(&[CAP_EVENTS_WRITE.into()]).unwrap();
        assert_eq!(set.revoke(CAP_EVENTS_WRITE), Some(1));
        assert!(!set.has(CAP_EVENTS_WRITE));
        assert_eq!(set.check(CAP_EVENTS_WRITE), Err(ExtensionError::CapabilityDenied {
            capability: CAP_EVENTS_WRITE.into()
        }));
        assert_eq!(set.revoke(CAP_EVENTS_WRITE), None);
    }

    #[test]
    fn unknown_capability_cannot_be_granted() {
        let mut set = CapabilitySet::new();
        assert!(matches!(
            set.grant("network:external"),
            Err(ExtensionError::Manifest(_))
        ));
        assert!(matches!(
            set.grant("fs:read"),
            Err(ExtensionError::Manifest(_))
        ));
        assert!(set.list().is_empty());
    }

    #[test]
    fn from_granted_rejects_unknown() {
        assert!(CapabilitySet::from_granted(&["os:shell".into()]).is_err());
    }
}
