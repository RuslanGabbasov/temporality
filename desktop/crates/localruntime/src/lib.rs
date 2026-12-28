//! Local Runtime (§10 ТЗ): исполнение операций на пользовательской машине.
//!
//! - [`node`] — Local Execution Node: идентичность, регистрация, состояние;
//! - [`tool_request`] — Tool Request lifecycle, неизменяемость после авторизации;
//! - [`policy`] — локальная политика (независима от серверных решений, §17.2);
//! - [`executor`] — исполнители: Shell/PTY, Docker, Docker Compose, HTTP, Files;
//! - [`monitor`] — Runtime Monitor: фактическое поведение процессов, ФС, сети;
//! - [`inspect`] — обёртка Result Inspection перед передачей результата;
//! - [`session`] — сессии исполнения, отмена, таймауты, evidence.
//!
//! Точка интеграции для Tauri-слоя — [`session::LocalRuntimeService`].

pub mod executor;
pub mod inspect;
pub mod monitor;
pub mod node;
pub mod paths;
pub mod policy;
pub mod session;
pub mod terminal;
pub mod tool_request;

pub use paths::{expand_user_path, home_dir};
pub use policy::LocalPolicy;
pub use session::{LocalRuntimeService, RunError, SessionRecord};
pub use terminal::{TerminalInfo, TerminalRegistry};
pub use tool_request::{HumanDecision, HumanVerdict};
