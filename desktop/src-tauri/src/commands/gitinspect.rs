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

/// Один вызов `git status --porcelain=v1 --branch` с таймаутом.
fn run_git_status(path: &Path) -> Result<String, String> {
    let mut child = Command::new("git")
        .arg("-C")
        .arg(path)
        .arg("status")
        .arg("--porcelain=v1")
        .arg("--branch")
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
    Ok(inspect_checkout_at(Path::new(path.trim())))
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
    list_worktrees_at(Path::new(path.trim()))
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
            let (diff, truncated) = truncate_diff(&output);
            CheckoutDiff { path: path_text, staged, file, diff, truncated, files, error: None }
        }
        Err(error) => CheckoutDiff { path: path_text, staged, file, files, error: Some(error), ..Default::default() },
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
    Ok(checkout_diff_at(Path::new(path.trim()), staged.unwrap_or(false), file.filter(|value| !value.trim().is_empty())))
}

/// Выполняет git в каталоге и возвращает stdout.
fn run_git(path: &Path, args: &[&str]) -> Result<String, String> {
    let output = Command::new("git")
        .arg("-C")
        .arg(path)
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
}
