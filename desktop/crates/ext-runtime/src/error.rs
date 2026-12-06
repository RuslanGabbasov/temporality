//! Ошибки исполнения расширений.

use thiserror::Error;

/// Вид исчерпанного ресурса песочницы.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum LimitKind {
    Memory,
    CpuTime,
}

impl LimitKind {
    pub fn as_str(self) -> &'static str {
        match self {
            LimitKind::Memory => "memory",
            LimitKind::CpuTime => "cpu_time",
        }
    }
}

impl std::fmt::Display for LimitKind {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(self.as_str())
    }
}

#[derive(Debug, Clone, Error, PartialEq)]
pub enum ExtensionError {
    #[error("invalid extension manifest: {0}")]
    Manifest(String),
    #[error("capability denied: {capability}")]
    CapabilityDenied { capability: String },
    #[error("resource limit exceeded: {kind} (limit {limit})")]
    ResourceLimit { kind: LimitKind, limit: u64 },
    #[error("execution timed out after {ms} ms")]
    Timeout { ms: u64 },
    #[error("execution cancelled")]
    Cancelled,
    #[error("extension is disabled")]
    Disabled,
    #[error("extension not found: {0}")]
    NotFound(String),
    #[error("script error: {0}")]
    Script(String),
    #[error("state isolation error: {0}")]
    Storage(String),
}
