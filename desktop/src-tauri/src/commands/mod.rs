//! Tauri-команды: единственный API доступа UI к системным возможностям (§11.3).
//!
//! Перечень команд зафиксирован в `lib.rs`; сигнатуры и реализация принадлежат
//! потокам разработки (см. docs/temporality-desktop-plan.md, §5).

pub mod agents;
pub mod calendar;
pub mod cockpit;
pub mod connection;
pub mod ecp;
pub mod environments;
pub mod execution;
pub mod gitinspect;
pub mod hitl;
pub mod inbox;
pub mod notifications;
pub mod repos;
pub mod secrets;
pub mod server;
pub mod settings;
pub mod targets;
pub mod tasks;
pub mod teamos;
pub mod worksessions;
pub mod terminal;

/// Путь, как его пишет человек, — в путь файловой системы.
///
/// UI показывает домашний каталог как `~` (так короче и привычнее), и этот же
/// путь человек называет в чате. Файловая система про `~` ничего не знает:
/// без раскрытия «~/Projects/workspace» превращался в «папка не найдена».
pub fn expand_user_path(raw: &str) -> std::path::PathBuf {
    let trimmed = raw.trim();
    if trimmed == "~" {
        return home_dir();
    }
    if let Some(rest) = trimmed.strip_prefix("~/") {
        return home_dir().join(rest);
    }
    std::path::PathBuf::from(trimmed)
}

/// Домашний каталог машины; если переменной нет — текущий каталог процесса.
fn home_dir() -> std::path::PathBuf {
    std::env::var("HOME")
        .map(std::path::PathBuf::from)
        .unwrap_or_else(|_| std::env::temp_dir())
}

#[cfg(test)]
mod path_tests {
    use super::expand_user_path;

    /// UI показывает домашний каталог как `~`, и человек называет его так же.
    /// Без раскрытия такой путь не находился — «папка не найдена» на ровном месте.
    #[test]
    fn expands_home_tilde_like_a_shell_does() {
        let home = std::env::var("HOME").expect("HOME is set in tests");
        assert_eq!(expand_user_path("~"), std::path::PathBuf::from(&home));
        assert_eq!(
            expand_user_path("~/Projects/workspace"),
            std::path::PathBuf::from(&home).join("Projects/workspace"),
        );
        // Абсолютный путь остаётся собой, а `~` в середине имени — это имя.
        assert_eq!(expand_user_path("/tmp/x"), std::path::PathBuf::from("/tmp/x"));
        assert_eq!(expand_user_path("/tmp/~x"), std::path::PathBuf::from("/tmp/~x"));
        assert_eq!(expand_user_path("  ~/app  "), std::path::PathBuf::from(&home).join("app"));
    }
}
