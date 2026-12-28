//! Пути, как их пишет человек, — в пути файловой системы.
//!
//! UI показывает домашний каталог как `~` (так короче и привычнее), и этот же
//! путь человек называет в чате и в настройках сессии. Файловая система про
//! `~` и `$HOME` ничего не знает: без раскрытия «~/Projects/workspace»
//! превращалось в «неверный рабочий каталог» на ровном месте.
//!
//! Реализация одна на весь локальный runtime. Раньше их было несколько и они
//! расходились: `commands::expand_user_path` раскрывал тильду для сред и git,
//! `repos::normalize_folder` — для привязки копий, а `terminal::open` не
//! раскрывал её вовсе, и «Открыть в системном терминале» честно отвечало
//! «неверный рабочий каталог: ~/Projects/workspace».

use std::path::{Path, PathBuf};

/// Домашний каталог машины: `HOME`, иначе каталог процесса.
///
/// Каталог процесса — запасной вариант, а не выдумка: без `HOME` раскрывать
/// `~` не во что, и честнее оставить путь как есть, чем подставить случайное
/// место на диске. Тогда `is_dir()` честно ответит «каталога нет».
pub fn home_dir() -> Option<PathBuf> {
    std::env::var_os("HOME")
        .filter(|value| !value.is_empty())
        .map(PathBuf::from)
}

/// Путь, как его пишет человек, — в путь файловой системы.
///
/// Раскрывает `~` и `$HOME` так же, как это делает оболочка. Абсолютный путь
/// остаётся собой, а `~` в середине имени — это имя, а не дом (`/tmp/~x`).
pub fn expand_user_path(raw: &str) -> PathBuf {
    expand_user_path_with_home(raw, home_dir().as_deref())
}

/// То же, но с явно названным домашним каталогом — ради тестов: подменять
/// `HOME` в процессе нельзя, это общее состояние всех параллельных тестов.
pub fn expand_user_path_with_home(raw: &str, home: Option<&Path>) -> PathBuf {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return PathBuf::new();
    }
    if trimmed == "~" || trimmed == "$HOME" {
        if let Some(home) = home {
            return home.to_path_buf();
        }
        // Дома нет — путь остаётся字面ным: дальше его проверит файловая
        // система и честно скажет, что такого каталога нет.
        return PathBuf::from(trimmed);
    }
    for prefix in ["~/", "$HOME/"] {
        if let Some(rest) = trimmed.strip_prefix(prefix) {
            return match home {
                Some(home) => home.join(rest),
                None => PathBuf::from(trimmed),
            };
        }
    }
    PathBuf::from(trimmed)
}

#[cfg(test)]
mod tests {
    use super::{expand_user_path_with_home, home_dir};
    use std::path::{Path, PathBuf};

    fn home() -> PathBuf {
        PathBuf::from("/Users/dev")
    }

    /// Человек пишет `~/Projects/workspace` — файловая система должна увидеть
    /// то же, что увидела бы оболочка.
    #[test]
    fn expands_home_tilde_like_a_shell_does() {
        let home = home();
        let home = Some(home.as_path());
        assert_eq!(expand_user_path_with_home("~", home), PathBuf::from("/Users/dev"));
        assert_eq!(
            expand_user_path_with_home("~/Projects/workspace", home),
            PathBuf::from("/Users/dev/Projects/workspace"),
        );
        assert_eq!(
            expand_user_path_with_home("  ~/Projects/workspace  ", home),
            PathBuf::from("/Users/dev/Projects/workspace"),
        );
    }

    /// `$HOME` — то же самое написание, которым пользуются в скриптах.
    #[test]
    fn expands_dollar_home_too() {
        let home = home();
        let home = Some(home.as_path());
        assert_eq!(expand_user_path_with_home("$HOME", home), PathBuf::from("/Users/dev"));
        assert_eq!(
            expand_user_path_with_home("$HOME/Projects/workspace", home),
            PathBuf::from("/Users/dev/Projects/workspace"),
        );
    }

    /// Абсолютный путь остаётся собой, а `~` в середине имени — это имя.
    #[test]
    fn leaves_absolute_paths_and_inner_tildes_alone() {
        let home = home();
        let home = Some(home.as_path());
        assert_eq!(expand_user_path_with_home("/tmp/x", home), PathBuf::from("/tmp/x"));
        assert_eq!(expand_user_path_with_home("/tmp/~x", home), PathBuf::from("/tmp/~x"));
        assert_eq!(expand_user_path_with_home("~x", home), PathBuf::from("~x"));
        assert_eq!(expand_user_path_with_home("", home), PathBuf::new());
    }

    /// Без домашнего каталога путь не подменяется наугад: он остаётся
    ///字面ным, и файловая система честно ответит, что каталога нет.
    #[test]
    fn keeps_the_literal_path_without_a_home() {
        assert_eq!(expand_user_path_with_home("~/Projects", None), PathBuf::from("~/Projects"));
        assert_eq!(expand_user_path_with_home("~", None), PathBuf::from("~"));
        assert_eq!(expand_user_path_with_home("/tmp/x", None), PathBuf::from("/tmp/x"));
    }

    /// Живой `HOME` процесса раскрывается: именно этот путь и ломался в
    /// терминале.
    #[test]
    fn expands_using_the_real_home_of_this_process() {
        let Some(home) = home_dir() else {
            // Без HOME раскрывать нечего — и это не ошибка теста.
            return;
        };
        assert_eq!(
            super::expand_user_path("~/Projects/workspace"),
            home.join("Projects/workspace"),
        );
    }

    /// Путь — это не строка с пробелами по краям.
    #[test]
    fn trims_before_expanding() {
        let home = home();
        let home = Some(home.as_path());
        assert_eq!(expand_user_path_with_home("  /tmp/x  ", home), PathBuf::from("/tmp/x"));
        assert_eq!(expand_user_path_with_home("   ", home), PathBuf::new());
    }

    /// Симлинк-«дом» остаётся как есть: раскрытие не канонизирует путь,
    /// иначе `/tmp` на macOS превращался бы в `/private/tmp` на глазах.
    #[test]
    fn does_not_canonicalise_the_result() {
        let home = Path::new("/var/folders/x/y");
        assert_eq!(expand_user_path_with_home("~/a", Some(home)), PathBuf::from("/var/folders/x/y/a"));
    }
}
