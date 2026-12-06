//! Иполнитель `files` (§10.4): чтение/запись только в явно разрешённых каталогах.
//!
//! Путь нормализуется лексически, существующие пути каноникализируются (защита от
//! symlink-escape); выход за пределы allowlist — отказ до каких-либо операций с ФС.

use std::path::{Component, Path, PathBuf};

use thiserror::Error;
use tokio::io::AsyncWriteExt;

use super::RunLimits;

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum FileOp {
    Read { path: PathBuf },
    Write { path: PathBuf, content: String },
    Append { path: PathBuf, content: String },
    List { path: PathBuf },
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct FileResult {
    pub output: String,
    pub bytes: u64,
    pub truncated: bool,
}

#[derive(Debug, Error)]
pub enum FilesError {
    #[error("путь вне разрешённых каталогов: {0}")]
    PathNotAllowed(String),
    #[error("некорректный путь: {0}")]
    InvalidPath(String),
    #[error("размер превышает лимит {0} бай")]
    TooLarge(usize),
    #[error("ошибка файловой системы: {0}")]
    Io(String),
}

/// Лексическая нормализация: абсолютный путь без `..` и `.`.
pub fn normalize(path: &Path) -> Result<PathBuf, FilesError> {
    let absolute = if path.is_absolute() {
        path.to_path_buf()
    } else {
        std::env::current_dir()
            .map_err(|e| FilesError::Io(e.to_string()))?
            .join(path)
    };
    let mut out = PathBuf::new();
    for component in absolute.components() {
        match component {
            Component::ParentDir => {
                if !out.pop() {
                    return Err(FilesError::InvalidPath(path.display().to_string()));
                }
            }
            Component::CurDir => {}
            other => out.push(other.as_os_str()),
        }
    }
    Ok(out)
}

fn is_under_roots(path: &Path, allowed_roots: &[PathBuf]) -> bool {
    allowed_roots.iter().any(|root| path.starts_with(root))
}

/// Проверка пути: нормализация, каноникализация (для существующих объектов), allowlist.
pub fn ensure_allowed(
    path: &Path,
    allowed_roots: &[PathBuf],
    for_write: bool,
) -> Result<PathBuf, FilesError> {
    let normalized = normalize(path)?;
    if !is_under_roots(&normalized, allowed_roots) {
        return Err(FilesError::PathNotAllowed(normalized.display().to_string()));
    }
    let canonical = if normalized.exists() {
        normalized
            .canonicalize()
            .map_err(|e| FilesError::Io(e.to_string()))?
    } else if for_write {
        let parent = normalized
            .parent()
            .ok_or_else(|| FilesError::InvalidPath(normalized.display().to_string()))?;
        let canonical_parent = parent
            .canonicalize()
            .map_err(|e| FilesError::Io(e.to_string()))?;
        let name = normalized
            .file_name()
            .ok_or_else(|| FilesError::InvalidPath(normalized.display().to_string()))?;
        canonical_parent.join(name)
    } else {
        return Err(FilesError::PathNotAllowed(normalized.display().to_string()));
    };
    if !is_under_roots(&canonical, allowed_roots) {
        return Err(FilesError::PathNotAllowed(canonical.display().to_string()));
    }
    Ok(canonical)
}

pub async fn execute(
    op: &FileOp,
    allowed_roots: &[PathBuf],
    limits: &RunLimits,
) -> Result<FileResult, FilesError> {
    match op {
        FileOp::Read { path } => {
            let path = ensure_allowed(path, allowed_roots, false)?;
            let mut truncated = false;
            let bytes = tokio::fs::read(&path)
                .await
                .map_err(|e| FilesError::Io(e.to_string()))?;
            let mut bounded = bytes;
            if bounded.len() > limits.max_output_bytes {
                bounded.truncate(limits.max_output_bytes);
                truncated = true;
            }
            Ok(FileResult {
                output: String::from_utf8_lossy(&bounded).to_string(),
                bytes: bounded.len() as u64,
                truncated,
            })
        }
        FileOp::Write { path, content } | FileOp::Append { path, content } => {
            if content.len() > limits.max_output_bytes {
                return Err(FilesError::TooLarge(limits.max_output_bytes));
            }
            let append = matches!(op, FileOp::Append { .. });
            let path = ensure_allowed(path, allowed_roots, true)?;
            if append {
                let mut file = tokio::fs::OpenOptions::new()
                    .append(true)
                    .create(true)
                    .open(&path)
                    .await
                    .map_err(|e| FilesError::Io(e.to_string()))?;
                file.write_all(content.as_bytes())
                    .await
                    .map_err(|e| FilesError::Io(e.to_string()))?;
            } else {
                tokio::fs::write(&path, content.as_bytes())
                    .await
                    .map_err(|e| FilesError::Io(e.to_string()))?;
            }
            Ok(FileResult {
                output: format!("записано {} байт: {}", content.len(), path.display()),
                bytes: content.len() as u64,
                truncated: false,
            })
        }
        FileOp::List { path } => {
            let path = ensure_allowed(path, allowed_roots, false)?;
            let mut entries = tokio::fs::read_dir(&path)
                .await
                .map_err(|e| FilesError::Io(e.to_string()))?;
            let mut names = Vec::new();
            while let Some(entry) = entries
                .next_entry()
                .await
                .map_err(|e| FilesError::Io(e.to_string()))?
            {
                names.push(entry.file_name().to_string_lossy().to_string());
            }
            names.sort();
            Ok(FileResult {
                output: names.join("\n"),
                bytes: 0,
                truncated: false,
            })
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::time::{Duration, SystemTime, UNIX_EPOCH};

    fn limits() -> RunLimits {
        RunLimits {
            timeout: Duration::from_secs(5),
            max_output_bytes: 1024,
        }
    }

    fn temp_root() -> PathBuf {
        static SEQ: std::sync::atomic::AtomicU64 = std::sync::atomic::AtomicU64::new(0);
        let stamp = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .unwrap()
            .as_nanos();
        let seq = SEQ.fetch_add(1, std::sync::atomic::Ordering::Relaxed);
        let dir = std::env::temp_dir().join(format!("localruntime-files-{stamp}-{seq}"));
        std::fs::create_dir_all(&dir).unwrap();
        dir.canonicalize().unwrap()
    }

    #[tokio::test]
    async fn writes_then_reads_allowed_file() {
        let root = temp_root();
        let file = root.join("note.txt");
        execute(
            &FileOp::Write {
                path: file.clone(),
                content: "hello".into(),
            },
            &[root.clone()],
            &limits(),
        )
        .await
        .unwrap();
        let result = execute(&FileOp::Read { path: file }, &[root], &limits())
            .await
            .unwrap();
        assert_eq!(result.output, "hello");
    }

    #[tokio::test]
    async fn appends_to_file() {
        let root = temp_root();
        let file = root.join("log.txt");
        for content in ["a", "b"] {
            execute(
                &FileOp::Append {
                    path: file.clone(),
                    content: content.into(),
                },
                &[root.clone()],
                &limits(),
            )
            .await
            .unwrap();
        }
        let result = execute(&FileOp::Read { path: file }, &[root], &limits())
            .await
            .unwrap();
        assert_eq!(result.output, "ab");
    }

    #[tokio::test]
    async fn denies_path_outside_roots() {
        let root = temp_root();
        let err = execute(
            &FileOp::Read {
                path: PathBuf::from("/etc/hosts"),
            },
            &[root],
            &limits(),
        )
        .await
        .unwrap_err();
        assert!(matches!(err, FilesError::PathNotAllowed(_)));
    }

    #[tokio::test]
    async fn denies_traversal_escape() {
        let root = temp_root();
        let err = execute(
            &FileOp::Read {
                path: root.join("../../etc/hosts"),
            },
            &[root],
            &limits(),
        )
        .await
        .unwrap_err();
        assert!(matches!(err, FilesError::PathNotAllowed(_)));
    }

    #[tokio::test]
    async fn denies_oversized_write() {
        let root = temp_root();
        let err = execute(
            &FileOp::Write {
                path: root.join("big.bin"),
                content: "x".repeat(2048),
            },
            &[root],
            &limits(),
        )
        .await
        .unwrap_err();
        assert!(matches!(err, FilesError::TooLarge(1024)));
    }

    #[tokio::test]
    async fn lists_directory() {
        let root = temp_root();
        std::fs::write(root.join("b.txt"), "b").unwrap();
        std::fs::write(root.join("a.txt"), "a").unwrap();
        let result = execute(&FileOp::List { path: root.clone() }, &[root], &limits())
            .await
            .unwrap();
        assert_eq!(result.output, "a.txt\nb.txt");
    }
}
