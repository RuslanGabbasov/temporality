//! Манифест расширения (§11.4): идентификатор, версия, описание, запрашиваемые
//! разрешения, ограничения ресурсов, возможность отключения.

use std::cmp::Ordering;

use serde::{Deserialize, Serialize};

use crate::capabilities::{is_known, KNOWN_CAPABILITIES};
use crate::error::ExtensionError;

/// Жёсткий потолок памяти на один запуск сценария (4 MiB).
pub const MAX_MEMORY_BYTES: u64 = 4 * 1024 * 1024;
/// Жёсткий потолок CPU-времени на один запуск сценария (250 мс).
pub const MAX_CPU_TIME_MS: u64 = 250;

pub const DEFAULT_MEMORY_BYTES: u64 = 256 * 1024;
pub const DEFAULT_CPU_TIME_MS: u64 = 50;

/// Ограничения ресурсов расширения (память, время выполнения).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub struct ResourceLimits {
    pub max_memory_bytes: u64,
    pub max_cpu_time_ms: u64,
}

impl Default for ResourceLimits {
    fn default() -> Self {
        Self {
            max_memory_bytes: DEFAULT_MEMORY_BYTES,
            max_cpu_time_ms: DEFAULT_CPU_TIME_MS,
        }
    }
}

impl ResourceLimits {
    /// Потолок сверху — защита в глубину: даже выданные лимиты не превысят
    /// жёсткие пределы рантайма.
    pub fn clamped(&self) -> Self {
        Self {
            max_memory_bytes: self.max_memory_bytes.min(MAX_MEMORY_BYTES).max(1),
            max_cpu_time_ms: self.max_cpu_time_ms.min(MAX_CPU_TIME_MS).max(1),
        }
    }
}

fn default_enabled() -> bool {
    true
}

/// Манифест расширения.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ExtensionManifest {
    pub id: String,
    pub version: String,
    pub description: String,
    /// Запрашиваемые разрешения (только из известного набора capabilities).
    pub requested_permissions: Vec<String>,
    /// Ограничения ресурсов (память, время выполнения).
    pub resource_limits: ResourceLimits,
    /// Возможность отключения (§11.4): расширение можно выключить.
    #[serde(default = "default_enabled")]
    pub enabled: bool,
}

impl ExtensionManifest {
    pub fn parse(json: &str) -> Result<Self, ExtensionError> {
        let manifest: Self = serde_json::from_str(json)
            .map_err(|e| ExtensionError::Manifest(format!("parse error: {e}")))?;
        manifest.validate()?;
        Ok(manifest)
    }

    pub fn validate(&self) -> Result<(), ExtensionError> {
        let id = self.id.trim();
        if id.is_empty() {
            return Err(ExtensionError::Manifest("id must not be empty".into()));
        }
        if !id
            .chars()
            .all(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || matches!(c, '.' | '_' | '-'))
        {
            return Err(ExtensionError::Manifest(format!(
                "id must be lowercase alphanumeric with '.', '_', '-': {id}"
            )));
        }
        parse_version(&self.version)?;
        if self.description.trim().is_empty() {
            return Err(ExtensionError::Manifest(
                "description must not be empty".into(),
            ));
        }
        for permission in &self.requested_permissions {
            if !is_known(permission) {
                return Err(ExtensionError::Manifest(format!(
                    "unknown requested permission: {permission} (known: {KNOWN_CAPABILITIES:?})"
                )));
            }
        }
        let mut sorted = self.requested_permissions.clone();
        sorted.sort();
        sorted.dedup();
        if sorted.len() != self.requested_permissions.len() {
            return Err(ExtensionError::Manifest(
                "requested_permissions must not contain duplicates".into(),
            ));
        }
        if self.resource_limits.max_memory_bytes == 0
            || self.resource_limits.max_memory_bytes > MAX_MEMORY_BYTES
        {
            return Err(ExtensionError::Manifest(format!(
                "max_memory_bytes must be within 1..={MAX_MEMORY_BYTES}"
            )));
        }
        if self.resource_limits.max_cpu_time_ms == 0
            || self.resource_limits.max_cpu_time_ms > MAX_CPU_TIME_MS
        {
            return Err(ExtensionError::Manifest(format!(
                "max_cpu_time_ms must be within 1..={MAX_CPU_TIME_MS}"
            )));
        }
        Ok(())
    }
}

/// Разбор версии вида `MAJOR.MINOR.PATCH` (допускаются сокращения `1`, `1.2`).
pub fn parse_version(version: &str) -> Result<(u64, u64, u64), ExtensionError> {
    let invalid = || ExtensionError::Manifest(format!("invalid version: {version}"));
    let mut parts = version.split('.');
    let mut numbers = [0u64; 3];
    let mut count = 0;
    for (slot, part) in numbers.iter_mut().zip(parts.by_ref()) {
        *slot = part.parse().map_err(|_| invalid())?;
        count += 1;
    }
    if count == 0 || parts.next().is_some() {
        return Err(invalid());
    }
    Ok((numbers[0], numbers[1], numbers[2]))
}

/// Сравнение версий для правила «обновление только с повышением версии».
pub fn compare_versions(a: &str, b: &str) -> Result<Ordering, ExtensionError> {
    Ok(parse_version(a)?.cmp(&parse_version(b)?))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn manifest_json(extra: &str) -> String {
        format!(
            r#"{{
                "id": "widgets.team-pulse",
                "version": "1.2.3",
                "description": "Team pulse widget",
                "requested_permissions": ["metrics:compute", "widget:storage"],
                "resource_limits": {{ "max_memory_bytes": 65536, "max_cpu_time_ms": 20 }}
                {extra}
            }}"#
        )
    }

    #[test]
    fn parses_and_validates_manifest() {
        let manifest = ExtensionManifest::parse(&manifest_json("")).unwrap();
        assert_eq!(manifest.id, "widgets.team-pulse");
        assert_eq!(manifest.version, "1.2.3");
        assert!(manifest.enabled);
        assert_eq!(manifest.requested_permissions.len(), 2);
    }

    #[test]
    fn enabled_flag_is_optional_and_disableable() {
        let manifest =
            ExtensionManifest::parse(&manifest_json(r#", "enabled": false"#)).unwrap();
        assert!(!manifest.enabled);
    }

    #[test]
    fn rejects_bad_id_and_version() {
        assert!(ExtensionManifest::parse(&manifest_json("").replace("widgets.team-pulse", "Bad ID")).is_err());
        assert!(ExtensionManifest::parse(&manifest_json("").replace("1.2.3", "not-a-version")).is_err());
    }

    #[test]
    fn rejects_os_level_permissions() {
        let json = manifest_json("").replace("metrics:compute", "network:external");
        let err = ExtensionManifest::parse(&json).unwrap_err();
        assert!(matches!(err, ExtensionError::Manifest(_)));
    }

    #[test]
    fn rejects_resource_limits_above_hard_caps() {
        let json = manifest_json("").replace("65536", &(MAX_MEMORY_BYTES + 1).to_string());
        assert!(matches!(
            ExtensionManifest::parse(&json),
            Err(ExtensionError::Manifest(_))
        ));
        let json = manifest_json("").replace("20", &(MAX_CPU_TIME_MS + 1).to_string());
        assert!(matches!(
            ExtensionManifest::parse(&json),
            Err(ExtensionError::Manifest(_))
        ));
    }

    #[test]
    fn clamped_never_exceeds_hard_caps() {
        let limits = ResourceLimits {
            max_memory_bytes: u64::MAX,
            max_cpu_time_ms: u64::MAX,
        }
        .clamped();
        assert_eq!(limits.max_memory_bytes, MAX_MEMORY_BYTES);
        assert_eq!(limits.max_cpu_time_ms, MAX_CPU_TIME_MS);
    }

    #[test]
    fn version_comparison() {
        use std::cmp::Ordering;
        assert_eq!(compare_versions("1.2.3", "1.2.3").unwrap(), Ordering::Equal);
        assert_eq!(compare_versions("1.10.0", "1.9.9").unwrap(), Ordering::Greater);
        assert_eq!(compare_versions("1.2", "1.2.1").unwrap(), Ordering::Less);
    }
}
