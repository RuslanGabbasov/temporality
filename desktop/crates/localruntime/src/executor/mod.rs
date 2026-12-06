//! Исполнители локальных инструментов (§10.4): Shell, Docker, Compose, HTTP, Files.
//!
//! Общие контракты: потоковый вывод чанками, ограничения времени и размера, отмена.

pub mod compose;
pub mod docker;
pub mod files;
pub mod http;
pub mod shell;

use std::sync::Arc;

use tokio::sync::{mpsc::Sender, watch};

/// Канал потокового вывода исполнителя.
pub type ChunkSink = Sender<OutputChunk>;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum OutputStream {
    Stdout,
    Stderr,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct OutputChunk {
    pub stream: OutputStream,
    pub text: String,
}

/// Ограничения одного запуска.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct RunLimits {
    pub timeout: std::time::Duration,
    pub max_output_bytes: usize,
}

impl Default for RunLimits {
    fn default() -> Self {
        Self {
            timeout: std::time::Duration::from_secs(60),
            max_output_bytes: 256 * 1024,
        }
    }
}

/// Отмена запуска: уведомление + флаг, без пропуска сигналов.
#[derive(Debug, Clone)]
pub struct CancelToken {
    tx: watch::Sender<bool>,
    rx: watch::Receiver<bool>,
}

impl Default for CancelToken {
    fn default() -> Self {
        Self::new()
    }
}

impl CancelToken {
    pub fn new() -> Self {
        let (tx, rx) = watch::channel(false);
        Self { tx, rx }
    }

    pub fn cancel(&self) {
        let _ = self.tx.send(true);
    }

    pub fn is_cancelled(&self) -> bool {
        *self.rx.borrow()
    }

    pub async fn cancelled(&self) {
        let mut rx = self.rx.clone();
        loop {
            if *rx.borrow() {
                return;
            }
            if rx.changed().await.is_err() {
                return;
            }
        }
    }
}

/// Итог запуска инструмента до Result Inspection (сырые, недоверенные данные).
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct ExecOutput {
    pub exit_code: Option<i32>,
    pub stdout: String,
    pub stderr: String,
    pub truncated: bool,
    pub cancelled: bool,
    pub timed_out: bool,
}

impl ExecOutput {
    /// Сырой объединённый вывод для инспекции (stderr — тоже данные, не инструкции).
    pub fn combined(&self) -> String {
        match (self.stdout.is_empty(), self.stderr.is_empty()) {
            (true, true) => String::new(),
            (false, true) => self.stdout.clone(),
            (true, false) => self.stderr.clone(),
            (false, false) => format!("{}\n{}", self.stdout, self.stderr),
        }
    }
}

/// Ограничение накопления вывода: общий бюджет на stdout+stderr.
#[derive(Debug, Default)]
pub struct OutputBudget {
    remaining: std::sync::atomic::AtomicUsize,
}

impl OutputBudget {
    pub fn new(max_bytes: usize) -> Arc<Self> {
        Arc::new(Self {
            remaining: std::sync::atomic::AtomicUsize::new(max_bytes),
        })
    }

    pub fn take(&self, text: &str) -> (String, bool) {
        use std::sync::atomic::Ordering;
        let mut remaining = self.remaining.load(Ordering::SeqCst);
        if remaining == 0 {
            return (String::new(), true);
        }
        let mut take = remaining.min(text.len());
        while take > 0 && !text.is_char_boundary(take) {
            take -= 1;
        }
        let chunk = text[..take].to_string();
        self.remaining.fetch_sub(take, Ordering::SeqCst);
        remaining -= take;
        let truncated = remaining == 0 && take < text.len();
        (chunk, truncated)
    }
}

pub(crate) async fn send_chunk(sink: Option<&ChunkSink>, stream: OutputStream, text: String) {
    if text.is_empty() {
        return;
    }
    if let Some(sink) = sink {
        let _ = sink.try_send(OutputChunk { stream, text });
    }
}
