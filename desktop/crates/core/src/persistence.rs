//! Персистентность синхронизации (§16.3, §18.3 ТЗ): offline-очередь и курсор событий
//! сохраняются на диск и восстанавливаются при старте.
//!
//! JSON-файл с атомарной записью (tmp + rename) и правами 0600 — подход
//! [`crate::auth::FileSecretStore`]; файл не содержит секретов.

use std::fs;
use std::io::Write;
use std::path::{Path, PathBuf};

use serde::{Deserialize, Serialize};
use thiserror::Error;

use crate::state::QueuedMutation;

#[derive(Debug, Error)]
pub enum PersistenceError {
    #[error("хранилище синхронизации {path}: {source}")]
    Store { path: PathBuf, source: std::io::Error },
    #[error("хранилище синхронизации {path}: {source}")]
    Malformed { path: PathBuf, source: serde_json::Error },
}

/// Снимок синхронизации для сохранения на диск.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct PersistedSync {
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub pending: Vec<QueuedMutation>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub applied_ids: Vec<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub event_cursor: Option<String>,
    /// Пометка: состояние восстановлено с диска и требует reconcile при соединении.
    pub restored: bool,
}

/// Дисковое хранилище снимка синхронизации.
#[derive(Debug, Clone)]
pub struct SyncPersistence {
    path: PathBuf,
}

impl SyncPersistence {
    pub fn new(path: impl Into<PathBuf>) -> Self {
        Self { path: path.into() }
    }

    pub fn path(&self) -> &Path {
        &self.path
    }

    /// Стандартное расположение: `~/.config/temporality-desktop/sync-state.json`.
    pub fn default_path() -> PathBuf {
        let home = std::env::var("HOME")
            .map(PathBuf::from)
            .unwrap_or_else(|_| std::env::temp_dir());
        home.join(".config/temporality-desktop/sync-state.json")
    }

    /// `Ok(None)` — файла ещё нет (первый запуск).
    pub fn load(&self) -> Result<Option<PersistedSync>, PersistenceError> {
        match fs::read(&self.path) {
            Ok(bytes) => serde_json::from_slice(&bytes)
                .map(Some)
                .map_err(|source| PersistenceError::Malformed { path: self.path.clone(), source }),
            Err(source) if source.kind() == std::io::ErrorKind::NotFound => Ok(None),
            Err(source) => Err(PersistenceError::Store { path: self.path.clone(), source }),
        }
    }

    pub fn save(&self, state: &PersistedSync) -> Result<(), PersistenceError> {
        let map_io = |source: std::io::Error| PersistenceError::Store { path: self.path.clone(), source };
        if let Some(parent) = self.path.parent() {
            fs::create_dir_all(parent).map_err(map_io)?;
        }
        let tmp = self.path.with_extension("tmp");
        let bytes = serde_json::to_vec(state)
            .map_err(|source| PersistenceError::Malformed { path: self.path.clone(), source })?;
        write_private(&tmp, &bytes).map_err(map_io)?;
        fs::rename(&tmp, &self.path).map_err(map_io)?;
        restrict_permissions(&self.path);
        Ok(())
    }
}

fn write_private(path: &Path, bytes: &[u8]) -> std::io::Result<()> {
    use std::fs::OpenOptions;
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

impl Default for SyncPersistence {
    fn default() -> Self {
        Self::new(Self::default_path())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn temp_store() -> SyncPersistence {
        let path = std::env::temp_dir().join(format!("temporality-sync-{}.json", uuid::Uuid::new_v4()));
        SyncPersistence::new(path)
    }

    fn sample() -> PersistedSync {
        PersistedSync {
            pending: vec![QueuedMutation::new("task", "t1", "tasks.update", serde_json::json!({}))],
            applied_ids: vec!["m0".into()],
            event_cursor: Some("42".into()),
            restored: true,
        }
    }

    #[test]
    fn save_load_roundtrip() {
        let store = temp_store();
        let state = sample();
        store.save(&state).unwrap();
        assert_eq!(store.load().unwrap(), Some(state));
        let _ = fs::remove_file(store.path());
    }

    #[test]
    fn load_missing_file_returns_none() {
        let store = temp_store();
        assert_eq!(store.load().unwrap(), None);
    }

    #[test]
    fn load_malformed_file_is_error() {
        let store = temp_store();
        fs::write(store.path(), b"{not json").unwrap();
        assert!(matches!(store.load(), Err(PersistenceError::Malformed { .. })));
        let _ = fs::remove_file(store.path());
    }
}
