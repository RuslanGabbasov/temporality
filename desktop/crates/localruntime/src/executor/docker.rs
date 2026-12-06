//! Иполнитель `docker` (§10.4): состояние, ps, logs, inspect, управление разрешёнными
//! контейнерами, ограниченный exec. Только через локальный CLI `docker`; контейнер
//! обязан входить в allowlist — иначе запуск отклоняется до обращения к демону.

use std::path::PathBuf;

use thiserror::Error;

use super::shell::{self, ShellCommand};
use super::{CancelToken, ChunkSink, ExecOutput, RunLimits};

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum DockerAction {
    Ps,
    Logs,
    Inspect,
    Start,
    Stop,
    Restart,
    Exec,
}

impl DockerAction {
    pub fn parse(value: &str) -> Option<Self> {
        match value {
            "ps" => Some(Self::Ps),
            "logs" => Some(Self::Logs),
            "inspect" => Some(Self::Inspect),
            "start" => Some(Self::Start),
            "stop" => Some(Self::Stop),
            "restart" => Some(Self::Restart),
            "exec" => Some(Self::Exec),
            _ => None,
        }
    }

    pub fn as_str(self) -> &'static str {
        match self {
            Self::Ps => "ps",
            Self::Logs => "logs",
            Self::Inspect => "inspect",
            Self::Start => "start",
            Self::Stop => "stop",
            Self::Restart => "restart",
            Self::Exec => "exec",
        }
    }
}

#[derive(Debug, Error)]
pub enum DockerError {
    #[error("контейнер не входит в локальный allowlist: {0}")]
    ContainerNotAllowed(String),
    #[error("операция требует имя контейнера")]
    ContainerRequired,
    #[error("операция `exec` требует команду")]
    CommandRequired,
    #[error(transparent)]
    Shell(#[from] shell::ShellError),
}

fn require_container<'a>(
    container: Option<&'a str>,
    allowed: &[String],
) -> Result<&'a str, DockerError> {
    let container = container.ok_or(DockerError::ContainerRequired)?;
    if !allowed.iter().any(|c| c == container) {
        return Err(DockerError::ContainerNotAllowed(container.to_string()));
    }
    Ok(container)
}

fn build_command(action: DockerAction, container: Option<&str>, command: Option<&str>) -> ShellCommand {
    let mut args: Vec<String> = Vec::new();
    match action {
        DockerAction::Ps => {
            args.push("ps".into());
            args.push("-a".into());
        }
        DockerAction::Logs => {
            args.push("logs".into());
            args.push("--tail".into());
            args.push("200".into());
            args.push(container.unwrap_or_default().into());
        }
        DockerAction::Inspect => {
            args.push("inspect".into());
            args.push(container.unwrap_or_default().into());
        }
        DockerAction::Start | DockerAction::Stop | DockerAction::Restart => {
            args.push(action.as_str().into());
            args.push(container.unwrap_or_default().into());
        }
        DockerAction::Exec => {
            args.push("exec".into());
            args.push(container.unwrap_or_default().into());
            args.push("/bin/sh".into());
            args.push("-c".into());
            args.push(command.unwrap_or_default().into());
        }
    }
    ShellCommand {
        program: "docker".to_string(),
        args,
        ..Default::default()
    }
}

pub async fn run(
    action: DockerAction,
    container: Option<&str>,
    command: Option<&str>,
    cwd: Option<PathBuf>,
    allowed_containers: &[String],
    limits: &RunLimits,
    cancel: &CancelToken,
    sink: Option<&ChunkSink>,
) -> Result<ExecOutput, DockerError> {
    match action {
        DockerAction::Ps => {}
        DockerAction::Exec => {
            require_container(container, allowed_containers)?;
            if command.is_none_or(|c| c.trim().is_empty()) {
                return Err(DockerError::CommandRequired);
            }
        }
        _ => {
            require_container(container, allowed_containers)?;
        }
    }
    let mut cmd = build_command(action, container, command);
    cmd.cwd = cwd;
    Ok(shell::run(&cmd, limits, cancel, sink).await?)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn limits() -> RunLimits {
        RunLimits {
            timeout: std::time::Duration::from_secs(5),
            max_output_bytes: 4096,
        }
    }

    #[tokio::test]
    async fn refuses_container_outside_allowlist() {
        let err = run(
            DockerAction::Stop,
            Some("evil"),
            None,
            None,
            &["app".to_string()],
            &limits(),
            &CancelToken::new(),
            None,
        )
        .await
        .unwrap_err();
        assert!(matches!(err, DockerError::ContainerNotAllowed(name) if name == "evil"));
    }

    #[tokio::test]
    async fn refuses_exec_without_command() {
        let err = run(
            DockerAction::Exec,
            Some("app"),
            Some("  "),
            None,
            &["app".to_string()],
            &limits(),
            &CancelToken::new(),
            None,
        )
        .await
        .unwrap_err();
        assert!(matches!(err, DockerError::CommandRequired));
    }

    #[tokio::test]
    async fn refuses_missing_container_name() {
        let err = run(
            DockerAction::Inspect,
            None,
            None,
            None,
            &[],
            &limits(),
            &CancelToken::new(),
            None,
        )
        .await
        .unwrap_err();
        assert!(matches!(err, DockerError::ContainerRequired));
    }

    #[test]
    fn parses_known_actions_only() {
        assert_eq!(DockerAction::parse("logs"), Some(DockerAction::Logs));
        assert_eq!(DockerAction::parse("rm"), None);
    }
}
