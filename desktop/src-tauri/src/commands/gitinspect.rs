//! Инспекция Git рабочей копии (§4.2, §6.3 переработки Desktop).
//!
//! Раньше о репозитории было известно только то, что прочиталось при
//! добавлении каталога: ветка из `.git/HEAD` и remote из `.git/config`. Для
//! восстановления сессии этого мало: человеку нужно знать, на каком он
//! коммите, что не закоммичено, есть ли конфликты и отстал ли он от удалённой
//! ветки.
//!
//! Состояние читается одним вызовом `git status --porcelain=v1 --branch` и
//! разбором его вывода — тяжёлых операций (и тем более `git pull`) здесь нет:
//! §4.2 прямо запрещает безусловное обновление при открытии сессии. Разбор
//! вывода — чистая функция, поэтому проверяется тестами без самого git.

use std::path::Path;
use std::process::{Command, Stdio};
use std::time::Duration;

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};

use crate::commands::repos::{git_branch, git_dir};

/// Сколько ждать `git status`: команда на большом репозитории может занять
/// секунды, но открытие сессии не должно из-за неё подвисать.
const GIT_STATUS_TIMEOUT: Duration = Duration::from_secs(10);

/// Состояние Git одной рабочей копии (§4.2).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize, Default)]
pub struct CheckoutGitState {
    pub path: String,
    /// Текущая ветка; `None` — отсоединённый HEAD или не репозиторий.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub branch: Option<String>,
    /// Короткий хеш текущего коммита.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub commit: Option<String>,
    #[serde(default)]
    pub detached: bool,
    /// Удалённая ветка, за которой следит локальная (`origin/main`).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub upstream: Option<String>,
    #[serde(default)]
    pub ahead: u32,
    #[serde(default)]
    pub behind: u32,
    /// Удалённая ветка исчезла — обновляться не откуда.
    #[serde(default)]
    pub upstream_gone: bool,
    /// В репозитории ещё нет коммитов.
    #[serde(default)]
    pub no_commits: bool,
    /// Изменения в индексе (staged).
    #[serde(default)]
    pub staged: Vec<String>,
    /// Изменения в рабочей директории (unstaged).
    #[serde(default)]
    pub unstaged: Vec<String>,
    #[serde(default)]
    pub untracked: Vec<String>,
    /// Файлы с конфликтами слияния — их нельзя трогать автоматически.
    #[serde(default)]
    pub conflicted: Vec<String>,
    /// Всего изменённых файлов (staged + unstaged + conflicted).
    #[serde(default)]
    pub changed_count: usize,
    /// Рабочая директория чистая.
    #[serde(default)]
    pub clean: bool,
    /// Что помешало прочитать состояние: нет git, путь не найден, не
    /// репозиторий. Состояние не выдумывается — оно честно отсутствует.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub error: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub checked_at: Option<DateTime<Utc>>,
}

/// Разобранный вывод `git status --porcelain=v1 --branch`.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct ParsedGitStatus {
    pub branch: Option<String>,
    pub detached: bool,
    pub upstream: Option<String>,
    pub ahead: u32,
    pub behind: u32,
    pub upstream_gone: bool,
    pub no_commits: bool,
    pub staged: Vec<String>,
    pub unstaged: Vec<String>,
    pub untracked: Vec<String>,
    pub conflicted: Vec<String>,
}

/// Разбирает вывод `git status --porcelain=v1 --branch`.
///
/// Формат: первая строка `## …` описывает ветку, дальше по строке на файл с
/// двухбуквенным кодом состояния (X — индекс, Y — рабочая директория).
/// Пути с пробелами и спецсимволами git экранирует кавычками — кавычки
/// снимаются, чтобы человек видел имя файла, а не его экранирование.
pub fn parse_status_porcelain(output: &str) -> ParsedGitStatus {
    let mut parsed = ParsedGitStatus::default();
    for line in output.lines() {
        if let Some(header) = line.strip_prefix("## ") {
            parse_branch_header(header, &mut parsed);
            continue;
        }
        if line.len() < 4 {
            continue;
        }
        let code: Vec<char> = line.chars().take(2).collect();
        let x = code[0];
        let y = code[1];
        let path = unquote_path(line[3..].trim());
        if path.is_empty() {
            continue;
        }
        // Конфликты слияния: DD, AU, UD, UA, DU, AA, UU — их нельзя трогать
        // автоматически, человек разрешает их сам.
        if is_conflict(x, y) {
            parsed.conflicted.push(path);
            continue;
        }
        if x == '?' && y == '?' {
            parsed.untracked.push(path);
            continue;
        }
        if x != ' ' && x != '?' && x != '!' {
            parsed.staged.push(path.clone());
        }
        if y != ' ' && y != '?' && y != '!' {
            parsed.unstaged.push(path);
        }
    }
    parsed
}

/// Разбирает заголовок ветки `## main...origin/main [ahead 2, behind 1]`.
fn parse_branch_header(header: &str, parsed: &mut ParsedGitStatus) {
    let text = header.trim();
    if let Some(rest) = text.strip_prefix("No commits yet on ") {
        parsed.branch = Some(rest.trim().to_string());
        parsed.no_commits = true;
        return;
    }
    if text.starts_with("HEAD (no branch)") {
        parsed.detached = true;
        return;
    }
    let (names, brackets) = match text.find(" [") {
        Some(index) => (&text[..index], Some(text[index + 2..].trim_end_matches(']'))),
        None => (text, None),
    };
    match names.split_once("...") {
        Some((branch, upstream)) => {
            parsed.branch = Some(branch.trim().to_string());
            parsed.upstream = Some(upstream.trim().to_string());
        }
        None => parsed.branch = Some(names.trim().to_string()),
    }
    if let Some(flags) = brackets {
        for flag in flags.split(',') {
            let flag = flag.trim();
            if flag == "gone" {
                parsed.upstream_gone = true;
            } else if let Some(value) = flag.strip_prefix("ahead ") {
                parsed.ahead = value.trim().parse().unwrap_or(0);
            } else if let Some(value) = flag.strip_prefix("behind ") {
                parsed.behind = value.trim().parse().unwrap_or(0);
            }
        }
    }
}

/// Конфликтные состояния слияния по паре статусов X/Y.
fn is_conflict(x: char, y: char) -> bool {
    matches!(
        (x, y),
        ('D', 'D') | ('A', 'U') | ('U', 'D') | ('U', 'A') | ('D', 'U') | ('A', 'A') | ('U', 'U')
    )
}

/// Снимает кавычки, которыми git экранирует пути с пробелами и не-ASCII.
fn unquote_path(raw: &str) -> String {
    let trimmed = raw.trim();
    let unquoted = trimmed
        .strip_prefix('"')
        .and_then(|value| value.strip_suffix('"'))
        .unwrap_or(trimmed);
    // Переименование приходит как «old -> new»: человеку важно новое имя.
    match unquoted.rsplit_once(" -> ") {
        Some((_, new_name)) => new_name.trim().to_string(),
        None => unquoted.to_string(),
    }
}

/// Читает короткий хеш текущего коммита из файлов `.git`, без лишнего процесса.
/// Отсоединённый HEAD хранит хеш прямо в `HEAD`, ветка — в `refs/heads/<имя>`
/// либо в `packed-refs`.
pub fn read_commit(repo: &Path) -> Option<String> {
    let git_dir = git_dir(repo)?;
    let head = std::fs::read_to_string(git_dir.join("HEAD")).ok()?;
    let head = head.trim();
    if let Some(reference) = head.strip_prefix("ref:") {
        let reference = reference.trim();
        let ref_file = git_dir.join(reference);
        if let Ok(hash) = std::fs::read_to_string(&ref_file) {
            return Some(short_hash(hash.trim()));
        }
        // Ссылки могут быть упакованы: ищем строку с нужным именем.
        let packed = std::fs::read_to_string(git_dir.join("packed-refs")).ok()?;
        for line in packed.lines() {
            if line.starts_with('#') || line.starts_with('^') {
                continue;
            }
            let (hash, name) = line.split_once(' ')?;
            if name.trim() == reference {
                return Some(short_hash(hash.trim()));
            }
        }
        return None;
    }
    Some(short_hash(head))
}

fn short_hash(hash: &str) -> String {
    hash.chars().take(7).collect()
}

/// Собирает состояние копии из разобранного статуса.
pub fn state_from_status(path: String, parsed: ParsedGitStatus, commit: Option<String>) -> CheckoutGitState {
    let changed_count = parsed.staged.len() + parsed.unstaged.len() + parsed.conflicted.len();
    CheckoutGitState {
        path,
        branch: parsed.branch,
        commit,
        detached: parsed.detached,
        upstream: parsed.upstream,
        ahead: parsed.ahead,
        behind: parsed.behind,
        upstream_gone: parsed.upstream_gone,
        no_commits: parsed.no_commits,
        staged: parsed.staged,
        unstaged: parsed.unstaged,
        untracked: parsed.untracked,
        conflicted: parsed.conflicted,
        changed_count,
        clean: changed_count == 0,
        error: None,
        checked_at: Some(Utc::now()),
    }
}

/// Читает состояние Git рабочей копии. Ничего не меняет: ни `pull`, ни
/// `fetch`, ни `checkout` — только чтение (§4.2).
pub fn inspect_checkout_at(path: &Path) -> CheckoutGitState {
    let path_text = path.to_string_lossy().to_string();
    if !path.exists() {
        return CheckoutGitState {
            path: path_text,
            error: Some("папка не найдена".to_string()),
            checked_at: Some(Utc::now()),
            ..Default::default()
        };
    }
    if !path.is_dir() {
        return CheckoutGitState {
            path: path_text,
            error: Some("это не папка".to_string()),
            checked_at: Some(Utc::now()),
            ..Default::default()
        };
    }
    if git_dir(path).is_none() {
        return CheckoutGitState {
            path: path_text,
            error: Some("не git-репозиторий".to_string()),
            checked_at: Some(Utc::now()),
            ..Default::default()
        };
    }
    let output = match run_git_status(path) {
        Ok(output) => output,
        Err(error) => {
            return CheckoutGitState {
                path: path_text,
                // Состояние не выдумываем: не смогли прочитать — так и говорим.
                error: Some(error),
                checked_at: Some(Utc::now()),
                ..Default::default()
            };
        }
    };
    let parsed = parse_status_porcelain(&output);
    let commit = read_commit(path);
    let mut state = state_from_status(path_text, parsed, commit);
    // Ветка из HEAD надёжнее заголовка статуса в репозитории без коммитов.
    if state.branch.is_none() && !state.detached {
        state.branch = git_branch(path);
    }
    state
}

/// Настройки git, с которыми мы его вызываем.
///
/// `core.quotepath=false` — без этого git экранирует не-ASCII пути в выводе
/// `status` и `diff`: файл «документация.md» приходит как
/// «\320\264\320\276\320\272\321\203\320\274\320\265\320\275\321\202\320\260\321\206\320\270\321\217.md».
/// В интерфейсе это и было видно вместо нормальных русских имён.
///
/// Цвет выключаем: мы читаем вывод текстом, и escape-последовательности
/// подсветки попали бы прямо в имена файлов и в diff.
const GIT_COMMON_ARGS: [&str; 4] = ["-c", "core.quotepath=false", "-c", "color.ui=false"];

/// git в указанном каталоге, с нашими общими настройками.
fn git_command(path: &Path) -> Command {
    let mut command = Command::new("git");
    command.arg("-C").arg(path).args(GIT_COMMON_ARGS);
    command
}

/// Один вызов `git status --porcelain=v1 --branch` с таймаутом.
fn run_git_status(path: &Path) -> Result<String, String> {
    let mut child = git_command(path)
        .arg("status")
        .arg("--porcelain=v1")
        .arg("--branch")
        // -uall: без него git сворачивает неотслеживаемый каталог в одну
        // запись «заметки/», и список файлов в изменениях получается неполным.
        // Для общей картины изменений нужны отдельные файлы.
        .arg("-uall")
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .map_err(|error| format!("git недоступен: {error}"))?;

    // Ждём ограниченное время: открытие сессии не должно зависнуть из-за
    // огромного репозитория.
    let deadline = std::time::Instant::now() + GIT_STATUS_TIMEOUT;
    loop {
        match child.try_wait() {
            Ok(Some(_)) => break,
            Ok(None) => {
                if std::time::Instant::now() >= deadline {
                    let _ = child.kill();
                    let _ = child.wait();
                    return Err("git status не ответил вовремя".to_string());
                }
                std::thread::sleep(Duration::from_millis(20));
            }
            Err(error) => return Err(format!("git status не выполнился: {error}")),
        }
    }

    let output = child
        .wait_with_output()
        .map_err(|error| format!("git status не выполнился: {error}"))?;
    if !output.status.success() {
        let message = String::from_utf8_lossy(&output.stderr).trim().to_string();
        return Err(if message.is_empty() {
            "git status завершился с ошибкой".to_string()
        } else {
            message
        });
    }
    Ok(String::from_utf8_lossy(&output.stdout).to_string())
}

/// Состояние Git рабочей копии по пути (§4.2, §6.3).
#[tauri::command(rename_all = "snake_case")]
pub fn inspect_checkout(path: String) -> Result<CheckoutGitState, String> {
    Ok(inspect_checkout_at(&crate::commands::expand_user_path(&path)))
}

// -- Worktree репозитория (§6.2) --------------------------------------------

/// Одна рабочая копия репозитория: основной checkout или дополнительный
/// worktree.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize, Default)]
pub struct RepoWorktree {
    pub path: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub branch: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub commit: Option<String>,
    #[serde(default)]
    pub detached: bool,
    /// Основной worktree репозитория (первый в списке).
    #[serde(default)]
    pub main: bool,
    /// Запертый или повреждённый worktree (`prunable`).
    #[serde(default)]
    pub prunable: bool,
}

/// Разбирает вывод `git worktree list --porcelain`.
///
/// Формат: блоки, разделённые пустой строкой; внутри блока строки `worktree
/// <путь>`, `HEAD <хеш>`, `branch refs/heads/<имя>`, `detached`, `prunable …`.
pub fn parse_worktree_list(output: &str) -> Vec<RepoWorktree> {
    let mut result: Vec<RepoWorktree> = Vec::new();
    let mut current: Option<RepoWorktree> = None;
    for line in output.lines() {
        let line = line.trim_end();
        if line.is_empty() {
            if let Some(worktree) = current.take() {
                result.push(worktree);
            }
            continue;
        }
        if let Some(path) = line.strip_prefix("worktree ") {
            if let Some(worktree) = current.take() {
                result.push(worktree);
            }
            current = Some(RepoWorktree { path: path.trim().to_string(), ..Default::default() });
            continue;
        }
        let Some(worktree) = current.as_mut() else { continue };
        if let Some(hash) = line.strip_prefix("HEAD ") {
            worktree.commit = Some(short_hash(hash.trim()));
        } else if let Some(reference) = line.strip_prefix("branch ") {
            let reference = reference.trim();
            worktree.branch = Some(
                reference
                    .strip_prefix("refs/heads/")
                    .unwrap_or(reference)
                    .to_string(),
            );
        } else if line == "detached" {
            worktree.detached = true;
        } else if line.starts_with("prunable") {
            worktree.prunable = true;
        }
    }
    if let Some(worktree) = current.take() {
        result.push(worktree);
    }
    if let Some(first) = result.first_mut() {
        first.main = true;
    }
    result
}

/// Все рабочие копии репозитория, которому принадлежит папка (§6.2).
/// Читается, ничего не создаёт и не удаляет.
pub fn list_worktrees_at(path: &Path) -> Result<Vec<RepoWorktree>, String> {
    if git_dir(path).is_none() {
        return Err("не git-репозиторий".to_string());
    }
    let output = run_git(path, &["worktree", "list", "--porcelain"])?;
    Ok(parse_worktree_list(&output))
}

#[tauri::command(rename_all = "snake_case")]
pub fn list_repo_worktrees(path: String) -> Result<Vec<RepoWorktree>, String> {
    list_worktrees_at(&crate::commands::expand_user_path(&path))
}

// -- Diff рабочей копии (§6.3, §6.4) ----------------------------------------

/// Предел размера diff: просмотр, а не выгрузка всего репозитория в память
/// интерфейса. Больший diff честно помечается обрезанным.
const DIFF_LIMIT_BYTES: usize = 200 * 1024;

/// Diff рабочей копии — для просмотра по запросу (§9.2, уровень 3).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize, Default)]
pub struct CheckoutDiff {
    pub path: String,
    /// Показан diff индекса (`staged = true`) или рабочей директории.
    #[serde(default)]
    pub staged: bool,
    /// Diff по одному файлу, если он запрошен.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub file: Option<String>,
    /// Текст unified diff.
    #[serde(default)]
    pub diff: String,
    /// Diff обрезан по размеру — показан не полностью.
    #[serde(default)]
    pub truncated: bool,
    /// Файлы, которых касается diff.
    #[serde(default)]
    pub files: Vec<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub error: Option<String>,
}

/// Читает diff рабочей копии. Ничего не меняет: только `git diff`.
///
/// Неотслеживаемый файл `git diff` не показывает вовсе — для него diff
/// синтезируется как добавление файла, иначе клик по новому файлу в списке
/// изменений открывал пустоту.
pub fn checkout_diff_at(path: &Path, staged: bool, file: Option<String>) -> CheckoutDiff {
    let path_text = path.to_string_lossy().to_string();
    if git_dir(path).is_none() {
        return CheckoutDiff {
            path: path_text,
            staged,
            file,
            error: Some("не git-репозиторий".to_string()),
            ..Default::default()
        };
    }
    let mut args: Vec<String> = vec!["diff".to_string()];
    if staged {
        args.push("--cached".to_string());
    }
    // Только имена файлов — для списка; затем сам текст diff.
    let mut names_args = args.clone();
    names_args.push("--name-only".to_string());
    if let Some(name) = file.as_ref() {
        names_args.push("--".to_string());
        names_args.push(name.clone());
    }
    let arg_refs: Vec<&str> = names_args.iter().map(String::as_str).collect();
    let files = run_git(path, &arg_refs)
        .map(|output| output.lines().map(|line| line.trim().to_string()).filter(|line| !line.is_empty()).collect())
        .unwrap_or_default();

    if let Some(name) = file.as_ref() {
        args.push("--".to_string());
        args.push(name.clone());
    }
    args.push("--no-color".to_string());
    let arg_refs: Vec<&str> = args.iter().map(String::as_str).collect();
    match run_git(path, &arg_refs) {
        Ok(output) => {
            // Новый файл ещё не в индексе: `git diff` о нём молчит, поэтому
            // показываем его как добавление — иначе в списке изменений он
            // есть, а по клику пусто.
            let output = if output.trim().is_empty() && !staged {
                match file.as_ref() {
                    Some(name) if is_untracked(path, name) => added_file_diff(path, name),
                    _ => output,
                }
            } else {
                output
            };
            let (diff, truncated) = truncate_diff(&output);
            CheckoutDiff { path: path_text, staged, file, diff, truncated, files, error: None }
        }
        Err(error) => CheckoutDiff { path: path_text, staged, file, files, error: Some(error), ..Default::default() },
    }
}

/// Файл не отслеживается git: `git ls-files --error-unmatch` о нём не знает.
fn is_untracked(path: &Path, file: &str) -> bool {
    run_git(path, &["ls-files", "--error-unmatch", "--", file]).is_err()
}

/// Diff добавленного файла: `git diff --no-index` против пустого файла.
///
/// Код возврата 1 здесь означает «файлы различаются», а не ошибку, поэтому
/// вывод принимается при любом статусе, пока он есть. Путь в заголовке
/// приводится к пути внутри репозитория, чтобы заголовок был таким же, как
/// у обычного diff.
fn added_file_diff(path: &Path, file: &str) -> String {
    let absolute = path.join(file);
    if !absolute.is_file() {
        return String::new();
    }
    let output = git_command(path)
        .args(["diff", "--no-color", "--no-index", "--", null_device(), &absolute.to_string_lossy()])
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .output();
    let Ok(output) = output else {
        return String::new();
    };
    let text = String::from_utf8_lossy(&output.stdout).to_string();
    if text.trim().is_empty() {
        return String::new();
    }
    // Заголовок `diff --git a/… b/…` несёт временные и абсолютные пути —
    // заменяем их на путь внутри репозитория.
    let normalized = file.replace('\\', "/");
    let mut out = String::with_capacity(text.len());
    for line in text.lines() {
        let rewritten = if line.starts_with("diff --git ") {
            format!("diff --git a/{normalized} b/{normalized}")
        } else if line.starts_with("--- ") {
            "--- /dev/null".to_string()
        } else if line.starts_with("+++ ") {
            format!("+++ b/{normalized}")
        } else {
            line.to_string()
        };
        out.push_str(&rewritten);
        out.push('\n');
    }
    out
}

/// Пустое устройство для `git diff --no-index`: `/dev/null` на unix.
fn null_device() -> &'static str {
    if cfg!(windows) {
        "NUL"
    } else {
        "/dev/null"
    }
}

/// Обрезает diff по размеру, не разрезая посередине строки, и сообщает об
/// обрезке — человек должен знать, что видит не всё.
fn truncate_diff(output: &str) -> (String, bool) {
    if output.len() <= DIFF_LIMIT_BYTES {
        return (output.to_string(), false);
    }
    let mut end = DIFF_LIMIT_BYTES;
    while end > 0 && !output.is_char_boundary(end) {
        end -= 1;
    }
    let slice = &output[..end];
    let cut = slice.rfind('\n').map(|index| &slice[..index]).unwrap_or(slice);
    (cut.to_string(), true)
}

#[tauri::command(rename_all = "snake_case")]
pub fn checkout_diff(path: String, staged: Option<bool>, file: Option<String>) -> Result<CheckoutDiff, String> {
    Ok(checkout_diff_at(&crate::commands::expand_user_path(&path), staged.unwrap_or(false), file.filter(|value| !value.trim().is_empty())))
}

// -- Применение результата агента (§7.2) -----------------------------------

/// Результат проверки патча: можно ли применить его к этой рабочей копии.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize, Default)]
pub struct PatchCheck {
    pub path: String,
    /// Патч ложится чисто — применять можно.
    #[serde(default)]
    pub clean: bool,
    /// Почему не ложится: конфликт с текущим состоянием, не патч, не
    /// репозиторий. Причина показывается человеку, а не прячется.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub reason: Option<String>,
    /// Файлы, которых касается патч.
    #[serde(default)]
    pub files: Vec<String>,
}

/// Результат применения патча.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize, Default)]
pub struct PatchApplyResult {
    pub path: String,
    #[serde(default)]
    pub applied: bool,
    /// Файлы, изменённые применением.
    #[serde(default)]
    pub files: Vec<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub reason: Option<String>,
}

/// Проверяет, ляжет ли патч на рабочую копию, НИЧЕГО не меняя.
///
/// §7.2: «До применения изменений система должна проверить совместимость с
/// текущим состоянием рабочей копии». Проверка — `git apply --check`, тот же
/// разбор, что и при применении.
pub fn check_patch_at(path: &Path, patch: &str) -> PatchCheck {
    let path_text = path.to_string_lossy().to_string();
    if patch.trim().is_empty() {
        return PatchCheck { path: path_text, reason: Some("пустой патч".to_string()), ..Default::default() };
    }
    if git_dir(path).is_none() {
        return PatchCheck { path: path_text, reason: Some("не git-репозиторий".to_string()), ..Default::default() };
    }
    let files = patch_files(patch);
    match run_git_with_stdin(path, &["apply", "--check", "--whitespace=nowarn", "-"], patch) {
        Ok(_) => PatchCheck { path: path_text, clean: true, files, reason: None },
        Err(reason) => PatchCheck { path: path_text, clean: false, files, reason: Some(reason) },
    }
}

/// Применяет патч к рабочей копии.
///
/// §7.2 прямо требует: не перезаписывать локальные изменения автоматически и
/// при конфликте показать причину. Поэтому здесь НЕТ `--force` и нет обхода
/// проверки: сначала та же проверка, что и у человека, и только потом
/// применение. Применяется в рабочую директорию (без `--index`) и ничего не
/// коммитит — решение о коммите остаётся за человеком.
pub fn apply_patch_at(path: &Path, patch: &str) -> PatchApplyResult {
    let path_text = path.to_string_lossy().to_string();
    let check = check_patch_at(path, patch);
    if !check.clean {
        return PatchApplyResult {
            path: path_text,
            applied: false,
            files: check.files,
            reason: check.reason.or_else(|| Some("патч не ложится на текущее состояние".to_string())),
        };
    }
    match run_git_with_stdin(path, &["apply", "--whitespace=nowarn", "-"], patch) {
        Ok(_) => PatchApplyResult { path: path_text, applied: true, files: check.files, reason: None },
        Err(reason) => PatchApplyResult { path: path_text, applied: false, files: check.files, reason: Some(reason) },
    }
}

/// Имена файлов, которых касается патч: строки `+++ b/<путь>` unified diff.
pub fn patch_files(patch: &str) -> Vec<String> {
    let mut files: Vec<String> = Vec::new();
    for line in patch.lines() {
        let Some(rest) = line.strip_prefix("+++ ") else { continue };
        let name = rest.trim().trim_start_matches("b/").trim_matches('"');
        if name.is_empty() || name == "/dev/null" {
            continue;
        }
        if !files.iter().any(|existing| existing == name) {
            files.push(name.to_string());
        }
    }
    files
}

#[tauri::command(rename_all = "snake_case")]
pub fn check_apply_patch(path: String, patch: String) -> Result<PatchCheck, String> {
    Ok(check_patch_at(&crate::commands::expand_user_path(&path), &patch))
}

#[tauri::command(rename_all = "snake_case")]
pub fn apply_patch(path: String, patch: String) -> Result<PatchApplyResult, String> {
    Ok(apply_patch_at(&crate::commands::expand_user_path(&path), &patch))
}

/// Выполняет git в каталоге, подавая вход в stdin, и возвращает stdout.
fn run_git_with_stdin(path: &Path, args: &[&str], stdin: &str) -> Result<String, String> {
    use std::io::Write;
    let mut child = git_command(path)
        .args(args)
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .map_err(|error| format!("git недоступен: {error}"))?;
    if let Some(mut pipe) = child.stdin.take() {
        pipe.write_all(stdin.as_bytes())
            .map_err(|error| format!("не удалось передать патч git: {error}"))?;
    }
    let output = child
        .wait_with_output()
        .map_err(|error| format!("git не выполнился: {error}"))?;
    if !output.status.success() {
        let message = String::from_utf8_lossy(&output.stderr).trim().to_string();
        return Err(if message.is_empty() {
            "git завершился с ошибкой".to_string()
        } else {
            message
        });
    }
    Ok(String::from_utf8_lossy(&output.stdout).to_string())
}
fn run_git(path: &Path, args: &[&str]) -> Result<String, String> {
    let output = git_command(path)
        .args(args)
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .output()
        .map_err(|error| format!("git недоступен: {error}"))?;
    if !output.status.success() {
        let message = String::from_utf8_lossy(&output.stderr).trim().to_string();
        return Err(if message.is_empty() {
            "git завершился с ошибкой".to_string()
        } else {
            message
        });
    }
    Ok(String::from_utf8_lossy(&output.stdout).to_string())
}

#[cfg(test)]
mod tests {
    use std::path::PathBuf;

    use super::*;

    #[test]
    fn parses_branch_with_upstream_and_divergence() {
        let parsed = parse_status_porcelain("## main...origin/main [ahead 2, behind 1]\n");
        assert_eq!(parsed.branch.as_deref(), Some("main"));
        assert_eq!(parsed.upstream.as_deref(), Some("origin/main"));
        assert_eq!(parsed.ahead, 2);
        assert_eq!(parsed.behind, 1);
        assert!(!parsed.detached);
    }

    #[test]
    fn parses_detached_head_and_fresh_repository() {
        let detached = parse_status_porcelain("## HEAD (no branch)\n");
        assert!(detached.detached);
        assert!(detached.branch.is_none());

        let fresh = parse_status_porcelain("## No commits yet on main\n");
        assert_eq!(fresh.branch.as_deref(), Some("main"));
        assert!(fresh.no_commits);

        let plain = parse_status_porcelain("## feature/x\n");
        assert_eq!(plain.branch.as_deref(), Some("feature/x"));
        assert_eq!(plain.upstream, None);

        let gone = parse_status_porcelain("## main...origin/main [gone]\n");
        assert!(gone.upstream_gone);
    }

    #[test]
    fn splits_staged_unstaged_untracked_and_conflicts() {
        let output = "\
## main...origin/main
M  staged.rs
 M unstaged.rs
MM both.rs
?? new.txt
UU conflict.txt
DD deleted-both.txt
A  added.rs
";
        let parsed = parse_status_porcelain(output);
        assert_eq!(parsed.staged, vec!["staged.rs", "both.rs", "added.rs"]);
        assert_eq!(parsed.unstaged, vec!["unstaged.rs", "both.rs"]);
        assert_eq!(parsed.untracked, vec!["new.txt"]);
        assert_eq!(parsed.conflicted, vec!["conflict.txt", "deleted-both.txt"]);
    }

    #[test]
    fn unquotes_paths_and_follows_renames() {
        let output = "\
## main
 M \"dir/file with spaces.txt\"
R  old name.rs -> new name.rs
";
        let parsed = parse_status_porcelain(output);
        assert_eq!(parsed.unstaged, vec!["dir/file with spaces.txt"]);
        assert_eq!(parsed.staged, vec!["new name.rs"]);
    }

    #[test]
    fn reports_missing_folder_and_plain_directory() {
        let missing = inspect_checkout_at(Path::new("/nope/definitely/missing"));
        assert_eq!(missing.error.as_deref(), Some("папка не найдена"));
        assert!(missing.branch.is_none());

        let plain = std::env::temp_dir();
        let state = inspect_checkout_at(&plain);
        assert!(state.error.is_some(), "обычная папка — не git-репозиторий");
        assert!(!state.clean);
    }

    #[test]
    fn state_is_clean_only_when_nothing_changed() {
        let clean = state_from_status("/tmp/repo".into(), parse_status_porcelain("## main...origin/main\n"), Some("abc1234".into()));
        assert!(clean.clean);
        assert_eq!(clean.changed_count, 0);
        assert_eq!(clean.commit.as_deref(), Some("abc1234"));

        let dirty = state_from_status("/tmp/repo".into(), parse_status_porcelain("## main\n M a.rs\n?? b.txt\n"), None);
        assert!(!dirty.clean);
        assert_eq!(dirty.changed_count, 1, "неотслеживаемый файл не считается изменением отслеживаемого");
        assert_eq!(dirty.untracked, vec!["b.txt"]);
    }

    #[test]
    fn reads_commit_from_git_files() {
        let dir = std::env::temp_dir().join(format!("temporality-gitinspect-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        let git = dir.join(".git");
        std::fs::create_dir_all(git.join("refs/heads")).expect("git dir");
        std::fs::write(git.join("HEAD"), "ref: refs/heads/main\n").expect("head");
        std::fs::write(git.join("refs/heads/main"), "9f1c2ab5d4e3f2a1b0c9d8e7f6a5b4c3d2e1f0a9\n").expect("ref");
        assert_eq!(read_commit(&dir).as_deref(), Some("9f1c2ab"));

        // Упакованные ссылки тоже читаются.
        std::fs::remove_file(git.join("refs/heads/main")).expect("remove ref");
        std::fs::write(
            git.join("packed-refs"),
            "# pack-refs with: peeled fully-peeled sorted\n1234567890abcdef1234567890abcdef12345678 refs/heads/main\n",
        )
        .expect("packed");
        assert_eq!(read_commit(&dir).as_deref(), Some("1234567"));

        let _ = std::fs::remove_dir_all(&dir);
    }

    // -- worktree (§6.2) ----------------------------------------------------

    #[test]
    fn parses_worktree_list_with_main_and_extra_copies() {
        let output = "worktree /Users/dev/Projects/temporality\nHEAD 9f1c2ab5d4e3f2a1b0c9d8e7f6a5b4c3d2e1f0a9\nbranch refs/heads/main\n\nworktree /Users/dev/Projects/temporality-wt-feature\nHEAD 1234567890abcdef1234567890abcdef12345678\nbranch refs/heads/feature/x\n\nworktree /Users/dev/Projects/temporality-detached\nHEAD abcdef1234567890abcdef1234567890abcdef12\ndetached\n\nworktree /Users/dev/Projects/old-worktree\nHEAD deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\nbranch refs/heads/old\nprunable gitdir file points to non-existent location\n";
        let worktrees = parse_worktree_list(output);
        assert_eq!(worktrees.len(), 4);
        assert!(worktrees[0].main, "первый worktree — основной");
        assert_eq!(worktrees[0].branch.as_deref(), Some("main"));
        assert_eq!(worktrees[0].commit.as_deref(), Some("9f1c2ab"));
        assert_eq!(worktrees[1].branch.as_deref(), Some("feature/x"));
        assert!(!worktrees[1].main);
        assert!(worktrees[2].detached);
        assert!(worktrees[3].prunable, "повреждённый worktree виден как prunable");
    }

    #[test]
    fn parses_single_worktree_without_trailing_blank_line() {
        let worktrees = parse_worktree_list("worktree /repo\nHEAD 1234567890abcdef1234567890abcdef12345678\nbranch refs/heads/main\n");
        assert_eq!(worktrees.len(), 1);
        assert!(worktrees[0].main);
    }

    // -- diff (§6.3, §6.4) --------------------------------------------------

    #[test]
    fn diff_reports_error_for_a_plain_folder() {
        let diff = checkout_diff_at(&std::env::temp_dir(), false, None);
        assert_eq!(diff.error.as_deref(), Some("не git-репозиторий"));
        assert!(diff.diff.is_empty(), "состояние не выдумывается");
    }

    #[test]
    fn truncates_large_diff_on_a_line_boundary() {
        let line = "+ строка изменения\n";
        let big = line.repeat(20_000);
        let (diff, truncated) = truncate_diff(&big);
        assert!(truncated, "большой diff помечается обрезанным");
        assert!(diff.len() < big.len());
        assert!(big.starts_with(&diff), "обрезка идёт по границе строки");
        assert!(!diff.ends_with("стро"), "строка не разорвана посередине");

        let (small, truncated_small) = truncate_diff("+ маленький diff\n");
        assert!(!truncated_small);
        assert_eq!(small, "+ маленький diff\n");
    }

    // -- применение результата агента (§7.2) --------------------------------

    /// Настоящий git-репозиторий с одним файлом: проверяем на живом git, а не
    /// на его имитации — тут ошибаться нельзя.
    fn real_repo(name: &str) -> PathBuf {
        let dir = std::env::temp_dir().join(format!("temporality-patch-{name}-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        std::fs::create_dir_all(&dir).expect("repo dir");
        let run = |args: &[&str]| {
            let status = Command::new("git").arg("-C").arg(&dir).args(args).output().expect("git");
            assert!(status.status.success(), "git {:?}: {}", args, String::from_utf8_lossy(&status.stderr));
        };
        run(&["init", "-q"]);
        run(&["config", "user.email", "dev@example.com"]);
        run(&["config", "user.name", "Dev"]);
        std::fs::write(dir.join("note.txt"), "первая строка\n").expect("file");
        run(&["add", "."]);
        run(&["commit", "-qm", "начало"]);
        dir
    }

    const ADD_LINE_PATCH: &str = "--- a/note.txt\n+++ b/note.txt\n@@ -1 +1,2 @@\n первая строка\n+вторая строка от агента\n";

    /// Кириллические имена файлов читаются как есть.
    ///
    /// «Вкладка Изменения кириллицу не поддерживает» — вместо «документация.md»
    /// в интерфейсе было «\320\264\320\276\320\272\321\203…». Причина:
    /// git по умолчанию экранирует не-ASCII пути (core.quotepath=true).
    #[test]
    fn reads_cyrillic_file_names_without_octal_escapes() {
        let dir = real_repo("cyrillic");
        std::fs::create_dir_all(dir.join("заметки")).expect("dir");
        std::fs::write(dir.join("документация.md"), "строка\n").expect("file");
        std::fs::write(dir.join("заметки/план.txt"), "план\n").expect("file");

        let state = inspect_checkout_at(&dir);
        let names: Vec<String> = state.untracked.clone();
        assert!(
            names.iter().any(|name| name == "документация.md"),
            "кириллическое имя должно приходить как есть: {names:?}",
        );
        assert!(
            names.iter().any(|name| name == "заметки/план.txt"),
            "и путь с кириллицей в каталоге тоже: {names:?}",
        );
        assert!(
            !names.iter().any(|name| name.contains("\\320")),
            "восьмеричных экранов в именах быть не должно: {names:?}",
        );

        // И diff по такому файлу читается тем же способом.
        let diff = checkout_diff_at(&dir, false, Some("документация.md".to_string()));
        let text = format!("{diff:?}");
        assert!(!text.contains("\\320"), "в diff тоже не должно быть восьмеричных экранов: {text}");
        let _ = std::fs::remove_dir_all(&dir);
    }

    /// Клик по новому файлу в списке изменений открывает его diff.
    ///
    /// «Клик на изменённый элемент ничего не открывает» — новый файл в списке
    /// есть, а `git diff` о нём молчит: он ещё не в индексе. Пустой diff и был
    /// причиной пустого диалога.
    #[test]
    fn shows_added_file_diff_for_untracked_file() {
        let dir = real_repo("untracked");
        std::fs::write(dir.join("Персональный организатор работы.md"), "# План\nпервая строка\n").expect("file");

        let diff = checkout_diff_at(&dir, false, Some("Персональный организатор работы.md".to_string()));
        assert_eq!(diff.error, None, "ошибки быть не должно: {:?}", diff.error);
        assert!(
            diff.diff.contains("+первая строка"),
            "новый файл должен показываться как добавленный: {:?}",
            diff.diff,
        );
        assert!(
            diff.diff.contains("+++ b/Персональный организатор работы.md"),
            "заголовок diff должен нести путь в репозитории: {:?}",
            diff.diff,
        );
        assert!(
            !diff.diff.contains("/dev/null\n+++ /"),
            "в заголовке не должно остаться абсолютных путей: {:?}",
            diff.diff,
        );
        let _ = std::fs::remove_dir_all(&dir);
    }

    /// Отслеживаемый изменённый файл показывается обычным diff, без подмены.
    #[test]
    fn keeps_regular_diff_for_tracked_file() {
        let dir = real_repo("tracked");
        std::fs::write(dir.join("note.txt"), "первая строка\nвторая строка\n").expect("file");

        let diff = checkout_diff_at(&dir, false, Some("note.txt".to_string()));
        assert!(diff.diff.contains("+вторая строка"), "обычный diff должен остаться: {:?}", diff.diff);
        assert!(!diff.diff.contains("--- /dev/null"), "отслеживаемый файл не добавлен: {:?}", diff.diff);
        let _ = std::fs::remove_dir_all(&dir);
    }

    #[test]
    fn checks_and_applies_a_clean_patch() {
        let repo = real_repo("clean");

        let check = check_patch_at(&repo, ADD_LINE_PATCH);
        assert!(check.clean, "патч должен ложиться: {:?}", check.reason);
        assert_eq!(check.files, vec!["note.txt"]);

        let applied = apply_patch_at(&repo, ADD_LINE_PATCH);
        assert!(applied.applied, "применение должно пройти: {:?}", applied.reason);
        let content = std::fs::read_to_string(repo.join("note.txt")).expect("file");
        assert!(content.contains("вторая строка от агента"), "изменение агента должно быть в файле");

        // Применение НЕ коммитит: решение о коммите остаётся за человеком.
        let state = inspect_checkout_at(&repo);
        assert!(!state.clean, "изменение лежит в рабочей директории, а не в коммите");
        let _ = std::fs::remove_dir_all(&repo);
    }

    #[test]
    fn refuses_a_conflicting_patch_and_changes_nothing() {
        let repo = real_repo("conflict");
        // Локальная правка человека, с которой патч агента несовместим.
        std::fs::write(repo.join("note.txt"), "совсем другая строка\n").expect("file");

        let check = check_patch_at(&repo, ADD_LINE_PATCH);
        assert!(!check.clean, "несовместимый патч не должен считаться чистым");
        assert!(check.reason.is_some(), "причина отказа обязана быть названа");

        let applied = apply_patch_at(&repo, ADD_LINE_PATCH);
        assert!(!applied.applied);
        assert!(applied.reason.is_some());
        let content = std::fs::read_to_string(repo.join("note.txt")).expect("file");
        assert_eq!(content, "совсем другая строка\n", "локальная работа человека не перезаписана");
        let _ = std::fs::remove_dir_all(&repo);
    }

    #[test]
    fn refuses_empty_patch_and_plain_folder() {
        let repo = real_repo("empty");
        assert!(!check_patch_at(&repo, "   ").clean);
        let plain = std::env::temp_dir();
        let check = check_patch_at(&plain, ADD_LINE_PATCH);
        assert_eq!(check.reason.as_deref(), Some("не git-репозиторий"));
        let _ = std::fs::remove_dir_all(&repo);
    }

    #[test]
    fn lists_files_touched_by_a_patch() {
        let patch = "--- a/one.rs\n+++ b/one.rs\n@@ -1 +1 @@\n-a\n+b\n--- a/two.rs\n+++ b/two.rs\n@@ -1 +1 @@\n-a\n+b\n--- a/one.rs\n+++ b/one.rs\n";
        assert_eq!(patch_files(patch), vec!["one.rs", "two.rs"], "без повторов");
        assert!(patch_files("просто текст без diff").is_empty());
    }
}
