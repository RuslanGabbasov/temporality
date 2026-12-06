//! Иполнитель `docker_compose` (§10.4): обнаружение проектов (compose-файлы),
//! config, up/down/restart, logs, ps. Проект обязан находиться в разрешённом каталоге;
//! запуск идёт через локальный CLI `docker compose`.

use std::path::{Path, PathBuf};

use thiserror::Error;

use super::shell::{self, ShellCommand};
use super::{CancelToken, ChunkSink, ExecOutput, RunLimits};

pub const COMPOSE_FILES: &[&str] = &[
    "docker-compose.yml",
    "docker-compose.yaml",
    "compose.yml",
    "compose.yaml",
];

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ComposeAction {
    Config,
    Up,
    Down,
    Restart,
    Logs,
    Ps,
}

impl ComposeAction {
    pub fn parse(value: &str) -> Option<Self> {
        match value {
            "config" => Some(Self::Config),
            "up" => Some(Self::Up),
            "down" => Some(Self::Down),
            "restart" => Some(Self::Restart),
            "logs" => Some(Self::Logs),
            "ps" => Some(Self::Ps),
            _ => None,
        }
    }

    pub fn as_str(self) -> &'static str {
        match self {
            Self::Config => "config",
            Self::Up => "up",
            Self::Down => "down",
            Self::Restart => "restart",
            Self::Logs => "logs",
            Self::Ps => "ps",
        }
    }
}

#[derive(Debug, Error)]
pub enum ComposeError {
    #[error("каталог проекта не разрешён локальной политикой: {0}")]
    DirectoryNotAllowed(String),
    #[error("проект не входит в локальный allowlist: {0}")]
    ProjectNotAllowed(String),
    #[error("compose-файл не найден в {0}")]
    ComposeFileNotFound(String),
    #[error("операция требует каталог проекта")]
    DirectoryRequired,
    #[error(transparent)]
    Shell(#[from] shell::ShellError),
}

/// Поиск compose-файла проекта (§10.4).
pub fn find_compose_file(dir: &Path) -> Option<PathBuf> {
    COMPOSE_FILES
        .iter()
        .map(|name| dir.join(name))
        .find(|path| path.is_file())
}

fn dir_allowed(dir: &Path, allowed_roots: &[PathBuf]) -> bool {
    allowed_roots.iter().any(|root| dir.starts_with(root))
}

#[allow(clippy::too_many_arguments)]
pub async fn run(
    action: ComposeAction,
    project_dir: Option<&Path>,
    allowed_roots: &[PathBuf],
    allowed_projects: &[String],
    limits: &RunLimits,
    cancel: &CancelToken,
    sink: Option<&ChunkSink>,
) -> Result<ExecOutput, ComposeError> {
    let dir = project_dir.ok_or(ComposeError::DirectoryRequired)?;
    if !dir_allowed(dir, allowed_roots) {
        return Err(ComposeError::DirectoryNotAllowed(dir.display().to_string()));
    }
    if !allowed_projects.is_empty() {
        let name = dir
            .file_name()
            .map(|n| n.to_string_lossy().to_string())
            .unwrap_or_default();
        if !allowed_projects.iter().any(|p| p == &name) {
            return Err(ComposeError::ProjectNotAllowed(name));
        }
    }
    let compose_file =
        find_compose_file(dir).ok_or_else(|| ComposeError::ComposeFileNotFound(dir.display().to_string()))?;

    let mut args: Vec<String> = vec![
        "compose".into(),
        "-f".into(),
        compose_file.display().to_string(),
    ];
    args.push(action.as_str().into());
    if action == ComposeAction::Up {
        args.push("-d".into());
    }
    if action == ComposeAction::Logs {
        args.push("--tail".into());
        args.push("200".into());
    }
    if action == ComposeAction::Ps {
        args.push("-a".into());
    }

    let cmd = ShellCommand {
        program: "docker".to_string(),
        args,
        cwd: Some(dir.to_path_buf()),
        ..Default::default()
    };
    Ok(shell::run(&cmd, limits, cancel, sink).await?)
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::atomic::{AtomicU64, Ordering};
    use std::time::{Duration, SystemTime, UNIX_EPOCH};

    fn limits() -> RunLimits {
        RunLimits {
            timeout: Duration::from_secs(5),
            max_output_bytes: 4096,
        }
    }

    fn temp_dir() -> PathBuf {
        static SEQ: AtomicU64 = AtomicU64::new(0);
        let stamp = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .unwrap()
            .as_nanos();
        let seq = SEQ.fetch_add(1, Ordering::Relaxed);
        let dir = std::env::temp_dir().join(format!("localruntime-compose-{stamp}-{seq}"));
        std::fs::create_dir_all(&dir).unwrap();
        dir
    }

    #[test]
    fn finds_compose_file() {
        let dir = temp_dir();
        std::fs::write(dir.join("compose.yaml"), "services: {}\n").unwrap();
        assert_eq!(
            find_compose_file(&dir),
            Some(dir.join("compose.yaml"))
        );
    }

    #[tokio::test]
    async fn refuses_directory_outside_allowed_roots() {
        let dir = temp_dir();
        let err = run(
            ComposeAction::Ps,
            Some(&dir),
            &[PathBuf::from("/allowed")],
            &[],
            &limits(),
            &CancelToken::new(),
            None,
        )
        .await
        .unwrap_err();
        assert!(matches!(err, ComposeError::DirectoryNotAllowed(_)));
    }

    #[tokio::test]
    async fn refuses_project_not_in_allowlist() {
        let dir = temp_dir();
        std::fs::write(dir.join("compose.yml"), "services: {}\n").unwrap();
        let err = run(
            ComposeAction::Ps,
            Some(&dir),
            &[dir.clone()],
            &["other".to_string()],
            &limits(),
            &CancelToken::new(),
            None,
        )
        .await
        .unwrap_err();
        assert!(matches!(err, ComposeError::ProjectNotAllowed(_)));
    }

    #[tokio::test]
    async fn fails_without_compose_file() {
        let dir = temp_dir();
        let err = run(
            ComposeAction::Config,
            Some(&dir),
            &[dir.clone()],
            &[],
            &limits(),
            &CancelToken::new(),
            None,
        )
        .await
        .unwrap_err();
        assert!(matches!(err, ComposeError::ComposeFileNotFound(_)));
    }
}
