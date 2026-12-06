//! Иполнитель `shell` (§10.4): tokio::process, потоковый вывод, exit code, отмена, таймаут.
//!
//! PTY: best-effort. PTY-крейт в workspace не добавляется (запрет новых зависимостей),
//! поэтому используется детерминированный fallback на pipes — stdout/stderr раздельно,
//! без эмуляции терминала. Отмена убивает группу процессов (setpgid + killpg-семантика).

use std::collections::BTreeMap;
use std::path::PathBuf;
use std::process::Stdio;
use std::sync::Arc;

use thiserror::Error;
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWriteExt};
use tokio::process::Command;

use super::{send_chunk, CancelToken, ChunkSink, ExecOutput, OutputBudget, OutputStream, RunLimits};

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct ShellCommand {
    pub program: String,
    pub args: Vec<String>,
    pub cwd: Option<PathBuf>,
    pub stdin_data: Option<String>,
    pub env: BTreeMap<String, String>,
}

impl ShellCommand {
    /// Детерминированный запуск строки команды через `/bin/sh -c`.
    pub fn sh(command: &str) -> Self {
        Self {
            program: "/bin/sh".to_string(),
            args: vec!["-c".to_string(), command.to_string()],
            ..Default::default()
        }
    }
}

#[derive(Debug, Error)]
pub enum ShellError {
    #[error("не удалось запустить процесс: {0}")]
    Spawn(String),
}

/// Минимальное окружение: только необходимые переменные, без наследования окружения агента.
pub fn minimal_env(extra: &BTreeMap<String, String>) -> BTreeMap<String, String> {
    let mut env = BTreeMap::new();
    for key in ["PATH", "HOME", "USER", "TMPDIR", "SHELL"] {
        if let Ok(value) = std::env::var(key) {
            env.insert(key.to_string(), value);
        }
    }
    env.entry("PATH".to_string())
        .or_insert_with(|| "/usr/local/bin:/usr/bin:/bin".to_string());
    env.insert("LANG".to_string(), "C.UTF-8".to_string());
    for (key, value) in extra {
        env.insert(key.clone(), value.clone());
    }
    env
}

pub async fn run(
    cmd: &ShellCommand,
    limits: &RunLimits,
    cancel: &CancelToken,
    sink: Option<&ChunkSink>,
) -> Result<ExecOutput, ShellError> {
    let mut command = Command::new(&cmd.program);
    command
        .args(&cmd.args)
        .stdin(if cmd.stdin_data.is_some() {
            Stdio::piped()
        } else {
            Stdio::null()
        })
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .env_clear()
        .envs(minimal_env(&cmd.env))
        .kill_on_drop(true);
    if let Some(cwd) = &cmd.cwd {
        command.current_dir(cwd);
    }
    #[cfg(unix)]
    command.process_group(0);

    let mut child = command
        .spawn()
        .map_err(|e| ShellError::Spawn(format!("{}: {e}", cmd.program)))?;

    if let Some(data) = cmd.stdin_data.clone() {
        if let Some(mut stdin) = child.stdin.take() {
            tokio::spawn(async move {
                let _ = stdin.write_all(data.as_bytes()).await;
                let _ = stdin.flush().await;
            });
        }
    }

    let budget = OutputBudget::new(limits.max_output_bytes);
    let out_handle = match child.stdout.take() {
        Some(stdout) => Some(spawn_reader(stdout, OutputStream::Stdout, budget.clone(), sink.cloned())),
        None => None,
    };
    let err_handle = match child.stderr.take() {
        Some(stderr) => Some(spawn_reader(stderr, OutputStream::Stderr, budget.clone(), sink.cloned())),
        None => None,
    };

    let mut cancelled = false;
    let mut timed_out = false;
    let status = {
        let wait = child.wait();
        tokio::pin!(wait);
        tokio::select! {
            res = &mut wait => Some(res.map_err(|e| ShellError::Spawn(e.to_string()))?),
            _ = cancel.cancelled() => {
                cancelled = true;
                None
            }
            _ = tokio::time::sleep(limits.timeout) => {
                timed_out = true;
                None
            }
        }
    };

    if cancelled || timed_out {
        kill_group(&mut child).await;
        let _ = child.wait().await;
    }

    let (stdout, out_trunc) = match out_handle {
        Some(handle) => handle.await.unwrap_or_default(),
        None => (String::new(), false),
    };
    let (stderr, err_trunc) = match err_handle {
        Some(handle) => handle.await.unwrap_or_default(),
        None => (String::new(), false),
    };

    Ok(ExecOutput {
        exit_code: status.and_then(|s| s.code()),
        stdout,
        stderr,
        truncated: out_trunc || err_trunc,
        cancelled,
        timed_out,
    })
}

fn spawn_reader<R: AsyncRead + Unpin + Send + 'static>(
    reader: R,
    stream: OutputStream,
    budget: Arc<OutputBudget>,
    sink: Option<ChunkSink>,
) -> tokio::task::JoinHandle<(String, bool)> {
    tokio::spawn(async move { read_stream(reader, stream, budget, sink).await })
}

async fn read_stream<R: AsyncRead + Unpin>(
    mut reader: R,
    stream: OutputStream,
    budget: Arc<OutputBudget>,
    sink: Option<ChunkSink>,
) -> (String, bool) {
    let mut buf = [0u8; 8192];
    let mut out = String::new();
    let mut truncated = false;
    loop {
        let n = match reader.read(&mut buf).await {
            Ok(0) | Err(_) => break,
            Ok(n) => n,
        };
        let text = String::from_utf8_lossy(&buf[..n]);
        let (chunk, chunk_truncated) = budget.take(&text);
        truncated |= chunk_truncated;
        out.push_str(&chunk);
        send_chunk(sink.as_ref(), stream, chunk).await;
    }
    (out, truncated)
}

async fn kill_group(child: &mut tokio::process::Child) {
    #[cfg(unix)]
    if let Some(pid) = child.id() {
        // killpg-семантика: группа создана через process_group(0).
        unsafe {
            kill(-(pid as i32), 9);
        }
    }
    let _ = child.start_kill();
}

#[cfg(unix)]
unsafe extern "C" {
    fn kill(pid: i32, sig: i32) -> i32;
}

#[cfg(test)]
mod tests {
    use super::*;
    use tokio::sync::mpsc::channel;

    fn limits() -> RunLimits {
        RunLimits {
            timeout: std::time::Duration::from_secs(5),
            max_output_bytes: 64 * 1024,
        }
    }

    #[tokio::test]
    async fn echo_streams_stdout_chunks() {
        let (tx, mut rx) = channel(16);
        let out = run(&ShellCommand::sh("echo hello"), &limits(), &CancelToken::new(), Some(&tx))
            .await
            .unwrap();
        assert_eq!(out.exit_code, Some(0));
        assert_eq!(out.stdout, "hello\n");
        let mut collected = String::new();
        while let Ok(chunk) = rx.try_recv() {
            assert_eq!(chunk.stream, OutputStream::Stdout);
            collected.push_str(&chunk.text);
        }
        assert_eq!(collected, "hello\n");
    }

    #[tokio::test]
    async fn cat_reads_stdin() {
        let mut cmd = ShellCommand::sh("cat");
        cmd.stdin_data = Some("ping\n".to_string());
        let out = run(&cmd, &limits(), &CancelToken::new(), None).await.unwrap();
        assert_eq!(out.exit_code, Some(0));
        assert_eq!(out.stdout, "ping\n");
    }

    #[tokio::test]
    async fn reports_exit_code_and_stderr() {
        let out = run(
            &ShellCommand::sh("echo err >&2; exit 3"),
            &limits(),
            &CancelToken::new(),
            None,
        )
        .await
        .unwrap();
        assert_eq!(out.exit_code, Some(3));
        assert_eq!(out.stderr, "err\n");
    }

    #[tokio::test]
    async fn cancel_kills_long_running_command() {
        let cancel = CancelToken::new();
        let token = cancel.clone();
        let started = std::time::Instant::now();
        let handle = tokio::spawn(async move {
            run(&ShellCommand::sh("sleep 30"), &limits(), &token, None).await.unwrap()
        });
        tokio::time::sleep(std::time::Duration::from_millis(100)).await;
        cancel.cancel();
        let out = tokio::time::timeout(std::time::Duration::from_secs(5), handle)
            .await
            .unwrap()
            .unwrap();
        assert!(out.cancelled);
        assert!(started.elapsed() < std::time::Duration::from_secs(5));
    }

    #[tokio::test]
    async fn timeout_stops_command() {
        let short = RunLimits {
            timeout: std::time::Duration::from_millis(200),
            max_output_bytes: 1024,
        };
        let out = run(&ShellCommand::sh("sleep 30"), &short, &CancelToken::new(), None)
            .await
            .unwrap();
        assert!(out.timed_out);
        assert!(!out.cancelled);
    }

    #[tokio::test]
    async fn truncates_output_over_budget() {
        let mut cmd = ShellCommand::sh("cat");
        cmd.stdin_data = Some("x".repeat(1000));
        let small = RunLimits {
            timeout: std::time::Duration::from_secs(5),
            max_output_bytes: 10,
        };
        let out = run(&cmd, &small, &CancelToken::new(), None).await.unwrap();
        assert!(out.truncated);
        assert_eq!(out.stdout.len(), 10);
    }
}
