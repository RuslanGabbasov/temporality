//! Аутентификация и хранение credentials (Secure Storage, §17 ТЗ).
//!
//! Реализации [`SecretStore`]: macOS Keychain через `security` CLI (best-effort)
//! и dev-fallback файл 0600 с атомарной записью.

use std::collections::BTreeMap;
use std::fs::{self, OpenOptions};
use std::io::Write;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::sync::Arc;

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};
use thiserror::Error;

/// Профиль подключения к Temporality Server.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ServerProfile {
    pub id: String,
    pub label: String,
    pub base_url: String,
    /// Использовать системное хранилище секретов (macOS Keychain); dev-fallback — файл 0600.
    pub use_keychain: bool,
}

/// Учётные данные пользователя (токен доступа).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Credentials {
    pub access_token: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub refresh_token: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub expires_at: Option<chrono::DateTime<chrono::Utc>>,
}

impl Credentials {
    /// Токен доступа действителен (с запасом 30 секунд на часы и сеть).
    pub fn is_valid(&self, now: DateTime<Utc>) -> bool {
        self.expires_at.is_none_or(|exp| exp > now + chrono::Duration::seconds(30))
    }
}

#[derive(Debug, Error)]
pub enum AuthError {
    #[error("secret store: {0}")]
    Store(String),
    #[error("malformed credentials: {0}")]
    Malformed(String),
}

/// Хранилище секретов (Secure Storage).
pub trait SecretStore: Send + Sync {
    fn get(&self, key: &str) -> Result<Option<String>, AuthError>;
    fn set(&self, key: &str, value: &str) -> Result<(), AuthError>;
    fn delete(&self, key: &str) -> Result<(), AuthError>;
}

// ---------------------------------------------------------------------------
// macOS Keychain (best-effort через `security` CLI)
// ---------------------------------------------------------------------------

/// Хранение секретов в macOS Keychain через `security` CLI (best-effort).
#[derive(Debug, Clone)]
pub struct KeychainStore {
    service: String,
}

impl KeychainStore {
    pub fn new(service: impl Into<String>) -> Self {
        Self {
            service: service.into(),
        }
    }

    #[cfg(target_os = "macos")]
    fn run(&self, args: &[&str]) -> Result<std::process::Output, AuthError> {
        Command::new("security")
            .args(args)
            .output()
            .map_err(|e| AuthError::Store(format!("security CLI: {e}")))
    }
}

impl Default for KeychainStore {
    fn default() -> Self {
        Self::new("temporality-desktop")
    }
}

impl SecretStore for KeychainStore {
    #[cfg(target_os = "macos")]
    fn get(&self, key: &str) -> Result<Option<String>, AuthError> {
        let output = self.run(&["find-generic-password", "-s", &self.service, "-a", key, "-w"])?;
        if output.status.success() {
            let value = String::from_utf8_lossy(&output.stdout).trim_end_matches('\n').to_string();
            Ok(Some(value))
        } else {
            Ok(None)
        }
    }

    #[cfg(target_os = "macos")]
    fn set(&self, key: &str, value: &str) -> Result<(), AuthError> {
        let output = self.run(&["add-generic-password", "-U", "-s", &self.service, "-a", key, "-w", value])?;
        if output.status.success() {
            Ok(())
        } else {
            Err(AuthError::Store(
                String::from_utf8_lossy(&output.stderr).trim().to_string(),
            ))
        }
    }

    #[cfg(target_os = "macos")]
    fn delete(&self, key: &str) -> Result<(), AuthError> {
        let output = self.run(&["delete-generic-password", "-s", &self.service, "-a", key])?;
        if output.status.success() || output.status.code() == Some(44) {
            Ok(())
        } else {
            Err(AuthError::Store(
                String::from_utf8_lossy(&output.stderr).trim().to_string(),
            ))
        }
    }

    #[cfg(not(target_os = "macos"))]
    fn get(&self, _key: &str) -> Result<Option<String>, AuthError> {
        Err(AuthError::Store("keychain is only supported on macOS".into()))
    }

    #[cfg(not(target_os = "macos"))]
    fn set(&self, _key: &str, _value: &str) -> Result<(), AuthError> {
        Err(AuthError::Store("keychain is only supported on macOS".into()))
    }

    #[cfg(not(target_os = "macos"))]
    fn delete(&self, _key: &str) -> Result<(), AuthError> {
        Err(AuthError::Store("keychain is only supported on macOS".into()))
    }
}

// ---------------------------------------------------------------------------
// Dev-fallback: файл 0600 с атомарной записью
// ---------------------------------------------------------------------------

/// Dev-fallback хранилище: JSON-файл с правами 0600, атомарная запись (tmp + rename).
#[derive(Debug, Clone)]
pub struct FileSecretStore {
    path: PathBuf,
}

impl FileSecretStore {
    pub fn new(path: impl Into<PathBuf>) -> Self {
        Self { path: path.into() }
    }

    pub fn path(&self) -> &Path {
        &self.path
    }

    fn read_all(&self) -> Result<BTreeMap<String, String>, AuthError> {
        match fs::read(&self.path) {
            Ok(bytes) => serde_json::from_slice(&bytes)
                .map_err(|e| AuthError::Malformed(format!("{}: {e}", self.path.display()))),
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(BTreeMap::new()),
            Err(e) => Err(AuthError::Store(format!("{}: {e}", self.path.display()))),
        }
    }

    fn write_all(&self, secrets: &BTreeMap<String, String>) -> Result<(), AuthError> {
        if let Some(parent) = self.path.parent() {
            fs::create_dir_all(parent).map_err(|e| AuthError::Store(format!("{}: {e}", parent.display())))?;
        }
        let tmp = self.path.with_extension("tmp");
        let bytes = serde_json::to_vec(secrets).map_err(|e| AuthError::Store(e.to_string()))?;
        write_private(&tmp, &bytes).map_err(|e| AuthError::Store(format!("{}: {e}", tmp.display())))?;
        fs::rename(&tmp, &self.path).map_err(|e| AuthError::Store(format!("{}: {e}", self.path.display())))?;
        restrict_permissions(&self.path);
        Ok(())
    }
}

fn write_private(path: &Path, bytes: &[u8]) -> std::io::Result<()> {
    let mut options = OpenOptions::new();
    options.write(true).create(true).truncate(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        options.mode(0o600);
    }
    let mut file = options.open(path)?;
    file.write_all(bytes)?;
    file.sync_all()
}

fn restrict_permissions(path: &Path) {
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        let _ = fs::set_permissions(path, fs::Permissions::from_mode(0o600));
    }
    #[cfg(not(unix))]
    let _ = path;
}

impl SecretStore for FileSecretStore {
    fn get(&self, key: &str) -> Result<Option<String>, AuthError> {
        Ok(self.read_all()?.get(key).cloned())
    }

    fn set(&self, key: &str, value: &str) -> Result<(), AuthError> {
        let mut secrets = self.read_all()?;
        secrets.insert(key.to_string(), value.to_string());
        self.write_all(&secrets)
    }

    fn delete(&self, key: &str) -> Result<(), AuthError> {
        let mut secrets = self.read_all()?;
        secrets.remove(key);
        self.write_all(&secrets)
    }
}

// ---------------------------------------------------------------------------
// Credentials
// ---------------------------------------------------------------------------

/// Обновляемые учётные данные профиля: сохранение, чтение, обновление токенов.
pub struct CredentialVault {
    store: Arc<dyn SecretStore>,
}

impl CredentialVault {
    pub fn new(store: Arc<dyn SecretStore>) -> Self {
        Self { store }
    }

    /// Хранилище для профиля: Keychain на macOS при `use_keychain`, иначе dev-fallback файл.
    pub fn for_profile(profile: &ServerProfile, fallback_path: PathBuf) -> Self {
        if profile.use_keychain && cfg!(target_os = "macos") {
            Self::new(Arc::new(KeychainStore::default()))
        } else {
            Self::new(Arc::new(FileSecretStore::new(fallback_path)))
        }
    }

    pub fn save(&self, profile_id: &str, credentials: &Credentials) -> Result<(), AuthError> {
        let value = serde_json::to_string(credentials).map_err(|e| AuthError::Malformed(e.to_string()))?;
        self.store.set(&secret_key(profile_id), &value)
    }

    pub fn load(&self, profile_id: &str) -> Result<Option<Credentials>, AuthError> {
        let Some(value) = self.store.get(&secret_key(profile_id))? else {
            return Ok(None);
        };
        serde_json::from_str(&value)
            .map(Some)
            .map_err(|e| AuthError::Malformed(e.to_string()))
    }

    pub fn update_tokens(
        &self,
        profile_id: &str,
        access_token: String,
        refresh_token: Option<String>,
        expires_at: Option<DateTime<Utc>>,
    ) -> Result<(), AuthError> {
        let mut credentials = self.load(profile_id)?.unwrap_or(Credentials {
            access_token: access_token.clone(),
            refresh_token: None,
            expires_at: None,
        });
        credentials.access_token = access_token;
        if refresh_token.is_some() {
            credentials.refresh_token = refresh_token;
        }
        if expires_at.is_some() {
            credentials.expires_at = expires_at;
        }
        self.save(profile_id, &credentials)
    }

    pub fn remove(&self, profile_id: &str) -> Result<(), AuthError> {
        self.store.delete(&secret_key(profile_id))
    }
}

fn secret_key(profile_id: &str) -> String {
    format!("credentials:{profile_id}")
}

#[cfg(test)]
mod tests {
    use super::*;

    fn temp_store(name: &str) -> FileSecretStore {
        let path = std::env::temp_dir().join(format!("temporality-secrets-{name}-{}.json", uuid::Uuid::new_v4()));
        FileSecretStore::new(path)
    }

    #[test]
    fn file_store_roundtrip_and_delete() {
        let store = temp_store("roundtrip");
        assert_eq!(store.get("token").unwrap(), None);

        store.set("token", "abc").unwrap();
        assert_eq!(store.get("token").unwrap().as_deref(), Some("abc"));
        store.set("token", "def").unwrap();
        assert_eq!(store.get("token").unwrap().as_deref(), Some("def"));

        store.delete("token").unwrap();
        assert_eq!(store.get("token").unwrap(), None);
    }

    #[cfg(unix)]
    #[test]
    fn file_store_uses_0600_permissions() {
        use std::os::unix::fs::PermissionsExt;
        let store = temp_store("perms");
        store.set("token", "abc").unwrap();
        let mode = fs::metadata(store.path()).unwrap().permissions().mode();
        assert_eq!(mode & 0o777, 0o600);
    }

    #[test]
    fn vault_saves_loads_and_updates_tokens() {
        let vault = CredentialVault::new(Arc::new(temp_store("vault")));
        let credentials = Credentials {
            access_token: "access-1".into(),
            refresh_token: Some("refresh-1".into()),
            expires_at: None,
        };
        vault.save("profile-1", &credentials).unwrap();
        assert_eq!(vault.load("profile-1").unwrap(), Some(credentials));

        vault
            .update_tokens("profile-1", "access-2".into(), None, Some(Utc::now() + chrono::Duration::hours(1)))
            .unwrap();
        let updated = vault.load("profile-1").unwrap().unwrap();
        assert_eq!(updated.access_token, "access-2");
        assert_eq!(updated.refresh_token.as_deref(), Some("refresh-1"));
        assert!(updated.expires_at.is_some());

        vault.remove("profile-1").unwrap();
        assert_eq!(vault.load("profile-1").unwrap(), None);
    }

    #[test]
    fn credentials_expiry_check() {
        let valid = Credentials {
            access_token: "a".into(),
            refresh_token: None,
            expires_at: Some(Utc::now() + chrono::Duration::hours(1)),
        };
        let expired = Credentials {
            access_token: "a".into(),
            refresh_token: None,
            expires_at: Some(Utc::now() - chrono::Duration::hours(1)),
        };
        assert!(valid.is_valid(Utc::now()));
        assert!(!expired.is_valid(Utc::now()));
    }
}
