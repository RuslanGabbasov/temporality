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

/// Ключи, которыми система задаёт локаль. `LC_ALL` сильнее всех, `LC_CTYPE`
/// сильнее `LANG`, поэтому чинить надо то, что реально выставлено.
const LOCALE_KEYS: [&str; 3] = ["LC_ALL", "LC_CTYPE", "LANG"];

fn is_utf8_locale(value: &str) -> bool {
    let upper = value.to_ascii_uppercase();
    upper.contains("UTF-8") || upper.contains("UTF8")
}

/// Локаль с UTF-8, сохраняющая язык человека.
///
/// «ru_RU», «ru_RU.KOI8-R», «ru_RU@euro» → «ru_RU.UTF-8»: меняется только
/// кодировка, а не язык, на котором оболочка говорит с человеком. Локали
/// `C`/`POSIX` и пустая строка语言м не считаются — тогда берём нейтральную
/// `en_US.UTF-8`: она есть и на macOS, и в обычной Linux-системе.
fn utf8_locale_for(current: Option<&str>) -> String {
    let base = current
        .map(str::trim)
        .map(|value| value.split('.').next().unwrap_or(""))
        .map(|value| value.split('@').next().unwrap_or(""))
        .map(str::trim)
        .unwrap_or("");
    if base.is_empty() || base.eq_ignore_ascii_case("C") || base.eq_ignore_ascii_case("POSIX") {
        return "en_US.UTF-8".to_string();
    }
    format!("{base}.UTF-8")
}

/// Даёт оболочке локаль с UTF-8, если её нет.
///
/// Приложение, запущенное из Finder или из док-панели, НЕ наследует окружение
/// оболочки человека: в нём нет ни `LANG`, ни `LC_*`. zsh без локали работает
/// в `C`, и тогда `ls` печатает `?` вместо каждой русской буквы —
/// «????????????????????.md» вместо «документация.md». Это и было «терминал не
/// поддерживает кириллицу» (жалоба 2026-12-28).
///
/// Если человек уже настроил UTF-8 сами (в `LANG` или сильнее), ничего не
/// трогаем: его выбор важнее нашего умолчания.
fn ensure_utf8_locale(command: &mut CommandBuilder) {
    let configured: Vec<(&str, String)> = LOCALE_KEYS
        .iter()
        .filter_map(|key| std::env::var(key).ok().map(|value| (*key, value)))
        .collect();
    if configured.iter().any(|(_, value)| is_utf8_locale(value)) {
        return;
    }
    let lang = configured
        .iter()
        .find(|(key, _)| *key == "LANG")
        .map(|(_, value)| value.as_str());
    let locale = utf8_locale_for(lang);
    command.env("LANG", &locale);
    // LC_ALL и LC_CTYPE перекрывают LANG: если они выставлены в не-UTF-8,
    // одного LANG не хватит, поэтому чиним и их.
    for (key, _) in &configured {
        if *key != "LANG" {
            command.env(key, &locale);
        }
    }
}

/// Забирает из буфера только целые символы UTF-8, оставляя недобранный хвост
/// до следующего чтения.
///
/// Если в буфере не начало многобайтовой последовательности, а настоящий мусор
/// (недопустимый байт в середине), он отдаётся сразу с заменой — иначе такой
/// хвост копился бы бесконечно и вывод застревал бы навсегда.
fn take_whole_utf8(pending: &mut Vec<u8>) -> String {
    if pending.is_empty() {
        return String::new();
    }
    match std::str::from_utf8(pending) {
        Ok(text) => {
            let text = text.to_string();
            pending.clear();
            text
        }
        Err(error) => {
            // error_len() == None означает «последовательность не дописана»,
            // то есть хвост надо сохранить. Some(_) — байты неисправимы.
            let complete = error.error_len().is_none();
            let take = if complete { error.valid_up_to() } else { pending.len() };
            if take == 0 {
                return String::new();
            }
            let text = String::from_utf8_lossy(&pending[..take]).to_string();
            pending.drain(..take);
            text
        }
    }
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
        // Оболочка ВХОДА, а не просто интерактивная. Приложение, запущенное
        // из Finder или из док-панели, не наследует окружение оболочки
        // человека: PATH в нём урезан до системного минимума. Без login-оболочки
        // не читаются /etc/zprofile и ~/.zprofile, где path_helper и профиль
        // собирают настоящий PATH, — и в терминале не находился даже `go`,
        // который зовёт .zshrc (жалоба 2026-12-28: «command not found: go»).
        // Так же поступают Terminal.app и iTerm.
        command.arg("-l");
        command.arg("-i");
        command.cwd(&dir);
        // Окружение человека, а не урезанное окружение агента: это его машина
        // и его оболочка (§9.2 «интеграция с рабочими инструментами»).
        for (key, value) in std::env::vars() {
            command.env(key, value);
        }
        command.env("TERM", "xterm-256color");
        // …но локаль обязана быть с UTF-8, и её в этом окружении обычно нет.
        ensure_utf8_locale(&mut command);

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
            // Недобранный хвост многобайтового символа между чтениями. PTY
            // отдаёт поток байтов кусками произвольной длины, и граница
            // чтения легко попадает в середину русской буквы: `«до» | «ку»`.
            // Раньше каждый кусок разбирался сам по себе через from_utf8_lossy,
            // и разорванная буква превращалась в «», а вывод — в мусор.
            let mut pending: Vec<u8> = Vec::new();
            loop {
                match reader.read(&mut buffer) {
                    Ok(0) | Err(_) => break,
                    Ok(size) => {
                        pending.extend_from_slice(&buffer[..size]);
                        let chunk = take_whole_utf8(&mut pending);
                        if !chunk.is_empty() {
                            sink(&reader_id, &chunk);
                        }
                    }
                }
            }
            // Хвост, оставшийся без пары, отдаём как есть: молчать о нём хуже,
            // чем показать его с заменой.
            if !pending.is_empty() {
                let chunk = String::from_utf8_lossy(&pending).to_string();
                sink(&reader_id, &chunk);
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

    /// Цвета — это escape-последовательности в потоке вывода: если PTY или
    /// чтение их теряют, терминал остаётся бесцветным без единой ошибки.
    #[test]
    fn keeps_ansi_color_sequences_in_the_output() {
        let registry = TerminalRegistry::new();
        let dir = temp_dir("ansi");
        let (sink, rx) = collecting_sink();

        let info = registry
            .open("wsess-a", &dir.to_string_lossy(), 80, 24, sink)
            .expect("терминал открывается");
        registry
            .write(&info.id, "printf '\\033[31mansi-red\\033[0m\\n'\n")
            .expect("ввод принимается");
        assert!(
            wait_for(&rx, "\u{1b}[31mansi-red\u{1b}[0m"),
            "оболочка отдаёт цвета как есть: ESC, а не заменённый символ"
        );

        // Цвет включают только те инструменты, которым виден настоящий терминал:
        // без TERM=xterm-256color в окружении запущенного из Finder приложения
        // git и ls молча печатают чёрным по белому.
        registry
            .write(&info.id, "printf 'TERM=%s\\n' \"$TERM\"\n")
            .expect("ввод принимается");
        assert!(wait_for(&rx, "TERM=xterm-256color"), "оболочка видит TERM=xterm-256color");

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



    /// Кириллица доходит через настоящий PTY без потерь — и без UTF-8 в
    /// исходном окружении. Это и было «терминал не поддерживает кириллицу»:
    /// приложение из Finder не наследует LANG, zsh работает в C, и `ls`
    /// печатал «????????????????????.md» вместо «документация.md».
    #[test]
    fn shows_cyrillic_even_without_a_locale_in_the_environment() {
        let dir = temp_dir("cyrillic");
        std::fs::write(dir.join("документация.md"), "x").expect("файл");
        std::fs::write(dir.join("проект.md"), "x").expect("файл");

        // Окружение как у приложения, запущенного из Finder: без LANG и LC_*.
        let pair = native_pty_system()
            .openpty(PtySize { rows: 30, cols: 100, pixel_width: 0, pixel_height: 0 })
            .expect("pty");
        let mut command = CommandBuilder::new(&default_shell());
        command.arg("-l");
        command.arg("-i");
        command.cwd(&dir);
        command.env_clear();
        command.env("HOME", std::env::var("HOME").unwrap_or_default());
        command.env("TERM", "xterm-256color");
        // Локаль выставляет сам терминал — так же, как в open().
        ensure_utf8_locale(&mut command);

        let mut child = pair.slave.spawn_command(command).expect("оболочка");
        drop(pair.slave);
        let mut reader = pair.master.try_clone_reader().expect("чтение");
        let mut writer = pair.master.take_writer().expect("запись");
        std::thread::spawn(move || { let _ = writer.write_all(b"ls\n"); });

        let mut collected: Vec<u8> = Vec::new();
        let mut buffer = [0u8; 4096];
        let deadline = std::time::Instant::now() + Duration::from_secs(8);
        while std::time::Instant::now() < deadline {
            match reader.read(&mut buffer) {
                Ok(0) => break,
                Ok(size) => {
                    collected.extend_from_slice(&buffer[..size]);
                    let text = String::from_utf8_lossy(&collected);
                    if text.contains("документация") && text.contains("проект") {
                        break;
                    }
                }
                Err(_) => break,
            }
        }
        let text = String::from_utf8_lossy(&collected).to_string();
        let _ = child.kill();
        let _ = std::fs::remove_dir_all(&dir);

        assert!(text.contains("документация.md"), "кириллица должна доходить как есть: {text:?}");
        assert!(text.contains("проект.md"), "и второе имя тоже: {text:?}");
        assert!(!text.contains("????"), "вопросительные знаки вместо букв недопустимы: {text:?}");
    }

    /// Оболочка входа читает профиль человека — а значит, PATH в терминале
    /// настоящий. Без login-оболочки не читались /etc/zprofile и ~/.zprofile,
    /// где path_helper и профиль собирают PATH, и в терминале не находился
    /// даже `go`, который зовёт .zshrc (жалоба 2026-12-28).
    ///
    /// Проверяется следствие, а не флаг: во временном доме лежит профиль,
    /// который ставит метку, и оболочка обязана её увидеть. Профили написаны
    /// и для zsh, и для bash — тест не привязан к одной оболочке.
    #[test]
    fn starts_a_login_shell_so_the_users_profile_is_read() {
        let home = temp_dir("login-home");
        std::fs::write(
            home.join(".zprofile"),
            "export TEMPORALITY_LOGIN_MARKER=profile-was-read\n",
        )
        .expect(".zprofile");
        std::fs::write(
            home.join(".bash_profile"),
            "export TEMPORALITY_LOGIN_MARKER=profile-was-read\n",
        )
        .expect(".bash_profile");
        let workdir = temp_dir("login-cwd");

        let pair = native_pty_system()
            .openpty(PtySize { rows: 30, cols: 100, pixel_width: 0, pixel_height: 0 })
            .expect("pty");
        let mut command = CommandBuilder::new(&default_shell());
        // Ровно те же флаги, что ставит open(): вход + интерактивность.
        command.arg("-l");
        command.arg("-i");
        command.cwd(&workdir);
        command.env_clear();
        command.env("HOME", &home);
        command.env("TERM", "xterm-256color");
        ensure_utf8_locale(&mut command);

        let mut child = pair.slave.spawn_command(command).expect("оболочка");
        drop(pair.slave);
        let mut reader = pair.master.try_clone_reader().expect("чтение");
        let mut writer = pair.master.take_writer().expect("запись");
        std::thread::spawn(move || {
            let _ = writer.write_all(b"echo MARKER=$TEMPORALITY_LOGIN_MARKER\n");
        });

        let mut collected: Vec<u8> = Vec::new();
        let mut buffer = [0u8; 4096];
        let deadline = std::time::Instant::now() + Duration::from_secs(8);
        while std::time::Instant::now() < deadline {
            match reader.read(&mut buffer) {
                Ok(0) => break,
                Ok(size) => {
                    collected.extend_from_slice(&buffer[..size]);
                    if String::from_utf8_lossy(&collected).contains("MARKER=profile-was-read") {
                        break;
                    }
                }
                Err(_) => break,
            }
        }
        let text = String::from_utf8_lossy(&collected).to_string();
        let _ = child.kill();
        let _ = std::fs::remove_dir_all(&home);
        let _ = std::fs::remove_dir_all(&workdir);

        assert!(
            text.contains("MARKER=profile-was-read"),
            "оболочка входа обязана прочитать профиль человека: {text:?}",
        );
    }

    /// Граница чтения рвёт многобайтовую букву — вывод не должен превращаться
    /// в «». Проверяем саму сборку на искусственно разорванном символе.
    #[test]
    fn reassembles_a_cyrillic_letter_split_across_reads() {
        let whole = "документация".as_bytes().to_vec();
        let mut pending: Vec<u8> = Vec::new();
        let mut out = String::new();
        // Режем по одному байту: каждая русская буква разорвана гарантированно.
        for byte in &whole {
            pending.push(*byte);
            out.push_str(&take_whole_utf8(&mut pending));
        }
        assert_eq!(out, "документация");
        assert!(pending.is_empty(), "хвоста остаться не должно");

        // Половина буквы ещё не пришла — наружу ничего не отдаём.
        let mut half: Vec<u8> = Vec::new();
        half.push("д".as_bytes()[0]);
        assert_eq!(take_whole_utf8(&mut half), "");
        half.extend_from_slice(&"д".as_bytes()[1..]);
        assert_eq!(take_whole_utf8(&mut half), "д");

        // Настоящий мусор не должен копиться бесконечно.
        let mut garbage = vec![0xffu8, 0xfe, 0xfd];
        let text = take_whole_utf8(&mut garbage);
        assert!(!text.is_empty(), "мусор отдаётся сразу, а не копится");
        assert!(garbage.is_empty());
    }

    /// Локаль человека сохраняется, меняется только кодировка.
    #[test]
    fn keeps_the_users_language_when_forcing_utf8() {
        assert_eq!(utf8_locale_for(Some("ru_RU")), "ru_RU.UTF-8");
        assert_eq!(utf8_locale_for(Some("ru_RU.KOI8-R")), "ru_RU.UTF-8");
        assert_eq!(utf8_locale_for(Some("ru_RU@euro")), "ru_RU.UTF-8");
        // Пусто, C и POSIX — не язык: берём нейтральную.
        assert_eq!(utf8_locale_for(None), "en_US.UTF-8");
        assert_eq!(utf8_locale_for(Some("")), "en_US.UTF-8");
        assert_eq!(utf8_locale_for(Some("C")), "en_US.UTF-8");
        assert_eq!(utf8_locale_for(Some("POSIX")), "en_US.UTF-8");
    }

    /// Уже настроенный UTF-8 не трогаем: выбор человека важнее.
    #[test]
    fn recognises_an_existing_utf8_locale() {
        assert!(is_utf8_locale("ru_RU.UTF-8"));
        assert!(is_utf8_locale("en_US.UTF8"));
        assert!(!is_utf8_locale("C"));
        assert!(!is_utf8_locale("ru_RU.KOI8-R"));
        assert!(!is_utf8_locale(""));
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
