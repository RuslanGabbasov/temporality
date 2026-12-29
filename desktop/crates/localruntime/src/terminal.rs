//! Интерактивный терминал рабочего места (§8.4 ТЗ next-ux-refactoring2).
//!
//! «Терминалы и локальные сервисы должны быть доступны в контексте конкретной
//! рабочей сессии. Важно: не смешивать процессы разных сессий; не завершать
//! процессы при переключении; показывать фактическое состояние; позволять
//! вернуться к нужному терминалу; не создавать дубликаты сервисов при
//! повторном открытии сессии; не запускать процессы автоматически».
//!
//! Отсюда устройство: терминал — это настоящий PTY с оболочкой человека,
//! привязанный к id рабочей сессии. Реестр держит их по сессиям, переключение
//! сессий терминалы не трогает, закрытие приложения — завершает, и это сказано
//! прямо, а не спрятано.
//!
//! Отличие от `executor/shell.rs`: там выполняется разовая команда агента через
//! pipes с политикой и таймаутом, здесь — живой сеанс человека. Смешивать их
//! нельзя: у агента другие полномочия.

use std::collections::HashMap;
use std::io::{Read, Write};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};

use portable_pty::{native_pty_system, ChildKiller, CommandBuilder, MasterPty, PtySize};
use serde::{Deserialize, Serialize};
use thiserror::Error;

/// Сколько последних выводов держим в памяти терминала.
///
/// Терминал живёт дольше, чем открыта его вкладка: человек уходит в другую
/// сессию и возвращается. Хвост вывода нужен, чтобы вернуться к работе, а не
/// к пустому экрану. Ограничение — чтобы память не росла бесконечно.
const SCROLLBACK_LIMIT: usize = 256 * 1024;

#[derive(Debug, Error)]
pub enum TerminalError {
    #[error("не удалось открыть псевдотерминал: {0}")]
    Open(String),
    #[error("терминал не найден: {0}")]
    NotFound(String),
    #[error("терминал уже закрыт: {0}")]
    Closed(String),
    #[error("неверный рабочий каталог: {0}")]
    BadDirectory(String),
}

/// Что UI знает о терминале (§8.4 «показывать фактическое состояние»).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct TerminalInfo {
    pub id: String,
    /// Рабочая сессия, которой принадлежит терминал. Терминалы разных сессий
    /// не показываются вместе.
    pub session_id: String,
    pub cwd: String,
    /// Оболочка, которая реально запущена.
    pub shell: String,
    pub cols: u16,
    pub rows: u16,
    /// Процесс ещё жив. Закрытый терминал не притворяется работающим.
    pub alive: bool,
    /// Хвост вывода: то, что человек увидит, вернувшись в сессию.
    pub scrollback: String,
}

struct TerminalSession {
    info: TerminalInfo,
    master: Box<dyn MasterPty + Send>,
    writer: Box<dyn Write + Send>,
    killer: Box<dyn ChildKiller + Send + Sync>,
    /// Процесс завершился — вывод больше не придёт.
    finished: Arc<AtomicBool>,
}

/// Реестр терминалов по рабочим сессиям.
///
/// Один на приложение: терминал принадлежит машине и человеку, а не экрану.
/// Привязка к сессии — полем `session_id`, и это единственное, что связывает
/// терминал с работой.
#[derive(Default)]
pub struct TerminalRegistry {
    sessions: Mutex<HashMap<String, TerminalSession>>,
    counter: Mutex<u64>,
}

/// Что показать человеку, когда рабочий каталог не подошёл.
///
/// Если путь пришлось раскрыть (`~/…` → `/Users/me/…`), в отказе видны оба:
/// что человек написал и где именно искали. Иначе «папка не найдена» на
/// `~/Projects/workspace` неотличима от опечатки, и человек ищет её не там.
fn bad_directory_detail(typed: &str, resolved: &std::path::Path) -> String {
    let typed = typed.trim();
    let resolved = resolved.to_string_lossy().to_string();
    if typed.is_empty() {
        return "рабочий каталог не указан".to_string();
    }
    if typed == resolved {
        return resolved;
    }
    format!("{typed} (искали: {resolved})")
}

/// Куда уходит вывод терминала. Приложение передаёт сюда отправку события в
/// вебвью; тесты собирают вывод в память.
pub type OutputSink = Arc<dyn Fn(&str, &str) + Send + Sync>;

impl TerminalRegistry {
    pub fn new() -> Self {
        Self::default()
    }

    /// Открывает терминал в рабочем каталоге сессии.
    ///
    /// Ничего не запускается само: терминал появляется только по явному
    /// действию человека (§8.4 «не запускать процессы автоматически»).
    pub fn open(
        &self,
        session_id: &str,
        cwd: &str,
        cols: u16,
        rows: u16,
        sink: OutputSink,
    ) -> Result<TerminalInfo, TerminalError> {
        // Путь приходит от человека: UI показывает домашний каталог как `~`,
        // и человек называет его так же. Без раскрытия `PathBuf::from("~/…")`
        // искал бы каталог с именем «~» и честно отвечал «неверный рабочий
        // каталог: ~/Projects/workspace» — так и было до 2026-12-28.
        let dir = crate::paths::expand_user_path(cwd);
        if !dir.is_dir() {
            return Err(TerminalError::BadDirectory(bad_directory_detail(cwd, &dir)));
        }
        let shell = default_shell();
        let pair = native_pty_system()
            .openpty(PtySize {
                rows: rows.max(2),
                cols: cols.max(20),
                pixel_width: 0,
                pixel_height: 0,
            })
            .map_err(|error| TerminalError::Open(error.to_string()))?;

        let mut command = CommandBuilder::new(&shell);
        // Интерактивная оболочка: человек получил терминал, а не запуск скрипта.
        command.arg("-i");
        command.cwd(&dir);
        // Окружение человека, а не урезанное окружение агента: это его машина
        // и его оболочка (§9.2 «интеграция с рабочими инструментами»).
        for (key, value) in std::env::vars() {
            command.env(key, value);
        }
        command.env("TERM", "xterm-256color");

        let child = pair
            .slave
            .spawn_command(command)
            .map_err(|error| TerminalError::Open(error.to_string()))?;
        let killer = child.clone_killer();
        let mut reader = pair
            .master
            .try_clone_reader()
            .map_err(|error| TerminalError::Open(error.to_string()))?;
        let writer = pair
            .master
            .take_writer()
            .map_err(|error| TerminalError::Open(error.to_string()))?;

        let id = {
            let mut counter = self.counter.lock().expect("terminal counter poisoned");
            *counter += 1;
            format!("term-{}-{}", session_id, *counter)
        };
        let info = TerminalInfo {
            id: id.clone(),
            session_id: session_id.to_string(),
            cwd: dir.to_string_lossy().to_string(),
            shell: shell.clone(),
            cols: cols.max(20),
            rows: rows.max(2),
            alive: true,
            scrollback: String::new(),
        };

        let finished = Arc::new(AtomicBool::new(false));
        let reader_finished = Arc::clone(&finished);
        let reader_id = id.clone();
        std::thread::spawn(move || {
            let mut buffer = [0u8; 4096];
            loop {
                match reader.read(&mut buffer) {
                    Ok(0) | Err(_) => break,
                    Ok(size) => {
                        let chunk = String::from_utf8_lossy(&buffer[..size]).to_string();
                        sink(&reader_id, &chunk);
                    }
                }
            }
            // Процесс кончился: помечаем, чтобы UI показал это честно, а не
            // рисовал живой терминал поверх мёртвого.
            reader_finished.store(true, Ordering::SeqCst);
            sink(&reader_id, "");
        });

        self.sessions.lock().expect("terminals poisoned").insert(
            id.clone(),
            TerminalSession {
                info: info.clone(),
                master: pair.master,
                writer,
                killer,
                finished,
            },
        );
        Ok(info)
    }

    /// Дописывает вывод в хвост терминала и возвращает признак жизни.
    pub fn append_output(&self, id: &str, chunk: &str) -> Option<bool> {
        let mut sessions = self.sessions.lock().expect("terminals poisoned");
        let session = sessions.get_mut(id)?;
        if chunk.is_empty() {
            session.info.alive = false;
        } else {
            session.info.scrollback.push_str(chunk);
            if session.info.scrollback.len() > SCROLLBACK_LIMIT {
                let cut = session.info.scrollback.len() - SCROLLBACK_LIMIT;
                // Режем по границе символа, а не посреди UTF-8.
                let boundary = session
                    .info
                    .scrollback
                    .char_indices()
                    .map(|(index, _)| index)
                    .find(|index| *index >= cut)
                    .unwrap_or(cut);
                session.info.scrollback = session.info.scrollback[boundary..].to_string();
            }
        }
        Some(session.info.alive)
    }

    /// Ввод человека в терминал.
    pub fn write(&self, id: &str, data: &str) -> Result<(), TerminalError> {
        let mut sessions = self.sessions.lock().expect("terminals poisoned");
        let session = sessions
            .get_mut(id)
            .ok_or_else(|| TerminalError::NotFound(id.to_string()))?;
        if !session.info.alive {
            return Err(TerminalError::Closed(id.to_string()));
        }
        session
            .writer
            .write_all(data.as_bytes())
            .and_then(|()| session.writer.flush())
            .map_err(|error| TerminalError::Open(error.to_string()))
    }

    /// Размер окна терминала: приложение изменилось — PTY должен узнать.
    pub fn resize(&self, id: &str, cols: u16, rows: u16) -> Result<(), TerminalError> {
        let mut sessions = self.sessions.lock().expect("terminals poisoned");
        let session = sessions
            .get_mut(id)
            .ok_or_else(|| TerminalError::NotFound(id.to_string()))?;
        session
            .master
            .resize(PtySize {
                rows: rows.max(2),
                cols: cols.max(20),
                pixel_width: 0,
                pixel_height: 0,
            })
            .map_err(|error| TerminalError::Open(error.to_string()))?;
        session.info.cols = cols.max(20);
        session.info.rows = rows.max(2);
        Ok(())
    }

    /// Закрывает терминал: процесс завершается, запись остаётся до закрытия.
    pub fn close(&self, id: &str) -> Result<(), TerminalError> {
        let mut sessions = self.sessions.lock().expect("terminals poisoned");
        let mut session = sessions
            .remove(id)
            .ok_or_else(|| TerminalError::NotFound(id.to_string()))?;
        session.info.alive = false;
        let _ = session.killer.kill();
        Ok(())
    }

    /// Терминалы конкретной сессии. Переключение сессий чужие не показывает и
    /// не закрывает (§8.4).
    pub fn list(&self, session_id: &str) -> Vec<TerminalInfo> {
        let mut sessions = self.sessions.lock().expect("terminals poisoned");
        let mut out: Vec<TerminalInfo> = sessions
            .values_mut()
            .filter(|session| session.info.session_id == session_id)
            .map(|session| {
                // Фактическое состояние процесса, а не последнее записанное.
                if session.finished.load(Ordering::SeqCst) {
                    session.info.alive = false;
                }
                session.info.clone()
            })
            .collect();
        out.sort_by(|a, b| a.id.cmp(&b.id));
        out
    }

    /// Закрывает все терминалы сессии — по явному действию человека.
    pub fn close_session(&self, session_id: &str) -> usize {
        let ids: Vec<String> = {
            let sessions = self.sessions.lock().expect("terminals poisoned");
            sessions
                .values()
                .filter(|session| session.info.session_id == session_id)
                .map(|session| session.info.id.clone())
                .collect()
        };
        let mut closed = 0;
        for id in ids {
            if self.close(&id).is_ok() {
                closed += 1;
            }
        }
        closed
    }
}

/// Оболочка человека: берём его собственную, иначе системную.
fn default_shell() -> String {
    #[cfg(windows)]
    {
        std::env::var("COMSPEC").unwrap_or_else(|_| "cmd.exe".to_string())
    }
    #[cfg(not(windows))]
    {
        std::env::var("SHELL").unwrap_or_else(|_| "/bin/zsh".to_string())
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::path::PathBuf;
    use std::sync::mpsc;
    use std::time::Duration;

    /// Вывод терминала собирается в канал: тест ждёт конкретный ответ
    /// оболочки, а не спит «на всякий случай».
    fn collecting_sink() -> (OutputSink, mpsc::Receiver<String>) {
        let (tx, rx) = mpsc::channel::<String>();
        let sender = Mutex::new(tx);
        let sink: OutputSink = Arc::new(move |_id, chunk: &str| {
            let _ = sender.lock().expect("sink poisoned").send(chunk.to_string());
        });
        (sink, rx)
    }

    fn wait_for(rx: &mpsc::Receiver<String>, needle: &str) -> bool {
        let deadline = std::time::Instant::now() + Duration::from_secs(10);
        let mut collected = String::new();
        while std::time::Instant::now() < deadline {
            match rx.recv_timeout(Duration::from_millis(200)) {
                Ok(chunk) => {
                    collected.push_str(&chunk);
                    if collected.contains(needle) {
                        return true;
                    }
                }
                Err(mpsc::RecvTimeoutError::Timeout) => continue,
                Err(mpsc::RecvTimeoutError::Disconnected) => break,
            }
        }
        false
    }

    fn temp_dir(name: &str) -> PathBuf {
        let dir = std::env::temp_dir().join(format!("temporality-pty-{name}-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        std::fs::create_dir_all(&dir).expect("temp dir");
        dir
    }

    /// Настоящий PTY: оболочка выполняет команду человека и отвечает.
    #[test]
    fn runs_a_real_shell_and_returns_its_output() {
        let registry = TerminalRegistry::new();
        let dir = temp_dir("shell");
        let (sink, rx) = collecting_sink();

        let info = registry
            .open("wsess-a", &dir.to_string_lossy(), 80, 24, sink)
            .expect("терминал открывается");
        assert!(info.alive, "свежий терминал жив");
        assert_eq!(info.session_id, "wsess-a");

        registry
            .write(&info.id, "echo pty-$((6*7))-ok\n")
            .expect("ввод принимается");
        assert!(wait_for(&rx, "pty-42-ok"), "оболочка должна выполнить команду и ответить");

        registry.close(&info.id).expect("терминал закрывается");
        assert!(registry.list("wsess-a").is_empty(), "закрытый терминал исчезает из списка");
        let _ = std::fs::remove_dir_all(&dir);
    }

    /// Терминалы принадлежат сессиям и не смешиваются (§8.4).
    #[test]
    fn keeps_terminals_of_different_sessions_apart() {
        let registry = TerminalRegistry::new();
        let dir = temp_dir("isolation");
        let (sink_a, _rx_a) = collecting_sink();
        let (sink_b, _rx_b) = collecting_sink();

        let a = registry.open("wsess-a", &dir.to_string_lossy(), 80, 24, sink_a).expect("a");
        let b = registry.open("wsess-b", &dir.to_string_lossy(), 80, 24, sink_b).expect("b");

        let list_a = registry.list("wsess-a");
        let list_b = registry.list("wsess-b");
        assert_eq!(list_a.len(), 1);
        assert_eq!(list_b.len(), 1);
        assert_eq!(list_a[0].id, a.id);
        assert_eq!(list_b[0].id, b.id);
        assert!(!list_a.iter().any(|item| item.id == b.id), "чужой терминал не виден");

        // Закрытие сессии A не трогает терминал сессии B (§8.4 «не завершать
        // процессы при переключении»).
        assert_eq!(registry.close_session("wsess-a"), 1);
        assert!(registry.list("wsess-a").is_empty());
        assert_eq!(registry.list("wsess-b").len(), 1, "терминал другой сессии остался жив");

        registry.close_session("wsess-b");
        let _ = std::fs::remove_dir_all(&dir);
    }

    /// Хвост вывода остаётся в терминале: возвращение в сессию показывает
    /// работу, а не пустой экран.
    #[test]
    fn keeps_scrollback_for_returning_to_the_session() {
        let registry = TerminalRegistry::new();
        let dir = temp_dir("scrollback");
        let (sink, rx) = collecting_sink();

        let info = registry.open("wsess-a", &dir.to_string_lossy(), 80, 24, sink).expect("терминал");
        registry.write(&info.id, "echo scrollback-marker\n").expect("ввод");
        assert!(wait_for(&rx, "scrollback-marker"));

        // Приложение складывает пришедший вывод в терминал.
        registry.append_output(&info.id, "scrollback-marker\n");
        let listed = registry.list("wsess-a");
        assert!(listed[0].scrollback.contains("scrollback-marker"));

        registry.close_session("wsess-a");
        let _ = std::fs::remove_dir_all(&dir);
    }

    /// Несуществующий каталог — честный отказ, а не молчаливый запуск в корне.
    #[test]
    fn refuses_a_missing_working_directory() {
        let registry = TerminalRegistry::new();
        let (sink, _rx) = collecting_sink();
        let result = registry.open("wsess-a", "/nope/definitely/missing", 80, 24, sink);
        assert!(matches!(result, Err(TerminalError::BadDirectory(_))));
    }

    /// «неверный рабочий каталог: ~/Projects/workspace» на экране терминалов —
    /// этого больше не должно быть. `~` обязан раскрыться так же, как в
    /// оболочке: до 2026-12-28 терминал искал каталог с именем «~».
    #[test]
    fn expands_the_home_tilde_in_the_working_directory() {
        let Some(home) = crate::paths::home_dir() else {
            return; // без HOME раскрывать нечего — и это не ошибка теста
        };
        let registry = TerminalRegistry::new();
        let (sink, _rx) = collecting_sink();
        let typed = format!("~/temporality-pty-missing-{}", std::process::id());

        let error = registry
            .open("wsess-a", &typed, 80, 24, sink)
            .expect_err("такого каталога нет — ожидаем отказ");
        let detail = match error {
            TerminalError::BadDirectory(detail) => detail,
            other => panic!("ожидали отказ по каталогу, получили {other:?}"),
        };

        // Путь раскрыт: в отказе виден домашний каталог, а не только «~/…».
        assert!(
            detail.contains(&home.to_string_lossy().to_string()),
            "отказ должен показывать, где именно искали: {detail}",
        );
        // И человеку видно, что он написал, — иначе «папка не найдена»
        // неотличима от опечатки.
        assert!(detail.contains(&typed), "отказ должен показывать введённый путь: {detail}");
    }

    /// Живой сценарий человека целиком: каталог существует и записан через
    /// `~`. Терминал обязан открыться и назвать фактический, раскрытый путь.
    /// Проверка пропускается, если такого каталога на машине нет, — тест не
    /// должен зависеть от чужой файловой системы.
    #[test]
    fn opens_a_real_terminal_in_a_tilde_written_directory() {
        let Some(home) = crate::paths::home_dir() else {
            return;
        };
        // Любой настоящий подкаталог дома: берём первый попавшийся, ничего не
        // создавая и не трогая содержимое.
        let Some(existing) = std::fs::read_dir(&home).ok().and_then(|entries| {
            entries
                .filter_map(Result::ok)
                .map(|entry| entry.path())
                .find(|path| path.is_dir())
        }) else {
            return;
        };
        let Some(name) = existing.file_name().and_then(|name| name.to_str()) else {
            return;
        };
        let typed = format!("~/{name}");

        let registry = TerminalRegistry::new();
        let (sink, _rx) = collecting_sink();
        let info = registry
            .open("wsess-a", &typed, 80, 24, sink)
            .unwrap_or_else(|error| panic!("терминал должен открыться в {typed}: {error:?}"));

        assert_eq!(info.cwd, existing.to_string_lossy(), "оболочка открылась в раскрытом каталоге");
        assert!(info.alive);
        registry.close_session("wsess-a");
    }

    /// Абсолютный путь в отказе не обрастает пояснением: человек и так видит,
    /// где искали.
    #[test]
    fn keeps_a_plain_absolute_path_in_the_refusal() {
        let registry = TerminalRegistry::new();
        let (sink, _rx) = collecting_sink();
        let typed = "/nope/definitely/missing";
        let detail = match registry.open("wsess-a", typed, 80, 24, sink) {
            Err(TerminalError::BadDirectory(detail)) => detail,
            other => panic!("ожидали отказ по каталогу, получили {other:?}"),
        };
        assert_eq!(detail, typed);
    }

    /// Пустая строка — это «каталог не указан», а не запуск в каталоге процесса.
    #[test]
    fn refuses_an_empty_working_directory() {
        let registry = TerminalRegistry::new();
        let (sink, _rx) = collecting_sink();
        let detail = match registry.open("wsess-a", "   ", 80, 24, sink) {
            Err(TerminalError::BadDirectory(detail)) => detail,
            other => panic!("ожидали отказ по каталогу, получили {other:?}"),
        };
        assert_eq!(detail, "рабочий каталог не указан");
    }

    /// Ввод в закрытый терминал — отказ, а не тишина.
    #[test]
    fn refuses_input_into_a_closed_terminal() {
        let registry = TerminalRegistry::new();
        let dir = temp_dir("closed");
        let (sink, _rx) = collecting_sink();
        let info = registry.open("wsess-a", &dir.to_string_lossy(), 80, 24, sink).expect("терминал");
        registry.close(&info.id).expect("закрытие");
        assert!(matches!(
            registry.write(&info.id, "echo hi\n"),
            Err(TerminalError::NotFound(_))
        ));
        let _ = std::fs::remove_dir_all(&dir);
    }
}
