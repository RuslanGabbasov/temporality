//! Репозитории и их локальные копии (§20).
//!
//! У проекта НЕСКОЛЬКО репозиториев, и они ОБЩИЕ для команды: каноническая
//! запись (имя, адрес, ветка по умолчанию) живёт на сервере
//! (`/v1/workspace/projects/{id}/repositories`). Здесь — только ЛОКАЛЬНАЯ
//! часть модели: копия (checkout) репозитория на этой машине. Путь на диске,
//! текущая ветка копии и то, разрешит ли папку политика локального
//! исполнения, — свойства машины, а не репозитория: у коллеги те же
//! репозитории проекта лежат по своим путям.
//!
//! Git читается без сторонних библиотек: `.git/HEAD` и `.git/config` — это
//! простые текстовые файлы, и всё, что нужно карточке копии, лежит в них.

use std::fs;
use std::path::{Path, PathBuf};

use chrono::Utc;
use protocol::{RepositoryCheckout, RepositoryProbe};
use serde::{Deserialize, Serialize};
use serde_json::Value;
use tauri::{AppHandle, Manager, State};

use crate::commands::server;
use crate::state::AppState;

/// Файл с локальными копиями репозиториев рядом с настройками приложения.
pub fn checkouts_path(app: &AppHandle) -> Result<PathBuf, String> {
    app.path()
        .app_config_dir()
        .map(|dir| dir.join("checkouts.json"))
        .map_err(|e| e.to_string())
}

// -- Осмотр папки -----------------------------------------------------------

/// Нормализует пользовательский ввод: раскрывает `~`, убирает завершающие
/// слэши. Относительный путь не принимается — репозиторий это конкретное
/// место на диске, а не «где-то относительно процесса».
pub fn normalize_folder(raw: &str, home: Option<&Path>) -> Option<PathBuf> {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return None;
    }
    let expanded = if trimmed == "~" {
        home?.to_path_buf()
    } else if let Some(rest) = trimmed.strip_prefix("~/") {
        home?.join(rest)
    } else {
        PathBuf::from(trimmed)
    };
    if !expanded.is_absolute() {
        return None;
    }
    Some(strip_trailing_separator(&expanded))
}

fn strip_trailing_separator(path: &Path) -> PathBuf {
    let text = path.to_string_lossy();
    if text.len() > 1 {
        if let Some(stripped) = text.strip_suffix('/') {
            return PathBuf::from(stripped);
        }
    }
    path.to_path_buf()
}

/// Лежит ли папка внутри домашнего каталога. Политика локального исполнения
/// по умолчанию (`LocalPolicy::desktop_default`) разрешает ТОЛЬКО домашний
/// каталог и текущий каталог процесса, поэтому папка вне дома — это честное
/// «агенту сюда хода не дадут», а не молчаливый отказ при первой же команде.
pub fn is_under_home(path: &Path, home: Option<&Path>) -> bool {
    let Some(home) = home else {
        return false;
    };
    // Канонизация с обеих сторон: симлинк (`/tmp` → `/private/tmp` на macOS)
    // иначе делал бы «внутри дома» и «вне дома» из одного и того же пути.
    let canonical_home = home.canonicalize().unwrap_or_else(|_| home.to_path_buf());
    let canonical = path.canonicalize().unwrap_or_else(|_| path.to_path_buf());
    canonical == canonical_home || canonical.starts_with(&canonical_home)
}

/// Читает текущую ветку из `.git/HEAD` (каталог `.git` либо файл worktree).
pub fn git_branch(repo: &Path) -> Option<String> {
    let head = git_dir(repo)?.join("HEAD");
    let text = fs::read_to_string(head).ok()?;
    let line = text.trim();
    if let Some(reference) = line.strip_prefix("ref:") {
        let reference = reference.trim();
        // `refs/heads/feature/x` → `feature/x`: ветка — это всё после
        // `refs/heads/`, а не последний сегмент (иначе имена со слэшем
        // превращались бы в своё окончание). Прочие ссылки (теги) — последним
        // сегментом, чтобы картонка не показывала полный ref.
        let name = reference
            .strip_prefix("refs/heads/")
            .unwrap_or_else(|| reference.rsplit('/').next().unwrap_or(reference));
        return (!name.is_empty()).then(|| name.to_string());
    }
    // Отделённый HEAD: сам хеш — укороченный, чтобы не засорять карточку.
    (!line.is_empty()).then(|| line.chars().take(7).collect())
}

/// Читает URL remote `origin` из `.git/config`.
pub fn git_remote(repo: &Path) -> Option<String> {
    let config = fs::read_to_string(git_dir(repo)?.join("config")).ok()?;
    let mut in_origin = false;
    for line in config.lines() {
        let trimmed = line.trim();
        if trimmed.starts_with('[') {
            in_origin = trimmed == "[remote \"origin\"]";
            continue;
        }
        if !in_origin {
            continue;
        }
        if let Some(url) = trimmed.strip_prefix("url") {
            let value = url.trim_start_matches([' ', '=']).trim();
            if !value.is_empty() {
                return Some(value.to_string());
            }
        }
    }
    None
}

/// Каталог `.git`: обычный каталог либо файл-указатель worktree/submodule
/// (`gitdir: /путь/к/настоящему/git`).
pub(crate) fn git_dir(repo: &Path) -> Option<PathBuf> {
    let dot_git = repo.join(".git");
    if dot_git.is_dir() {
        return Some(dot_git);
    }
    let pointer = fs::read_to_string(&dot_git).ok()?;
    let target = pointer.trim().strip_prefix("gitdir:")?.trim();
    if target.is_empty() {
        return None;
    }
    let target = PathBuf::from(target);
    Some(if target.is_absolute() { target } else { repo.join(target) })
}

/// Осматривает папку: существует ли, каталог ли это, git ли, ветка и remote.
pub fn probe(raw: &str, home: Option<&Path>) -> RepositoryProbe {
    let Some(path) = normalize_folder(raw, home) else {
        return RepositoryProbe {
            path: raw.trim().to_string(),
            exists: false,
            is_dir: false,
            is_git: false,
            name: String::new(),
            branch: None,
            remote: None,
            under_home: false,
        };
    };
    let meta = fs::metadata(&path).ok();
    let is_dir = meta.as_ref().map(|m| m.is_dir()).unwrap_or(false);
    let is_git = is_dir && git_dir(&path).is_some();
    RepositoryProbe {
        name: path
            .file_name()
            .map(|name| name.to_string_lossy().to_string())
            .unwrap_or_else(|| path.to_string_lossy().to_string()),
        branch: is_git.then(|| git_branch(&path)).flatten(),
        remote: is_git.then(|| git_remote(&path)).flatten(),
        under_home: is_under_home(&path, home),
        exists: meta.is_some(),
        is_dir,
        is_git,
        path: path.to_string_lossy().to_string(),
    }
}

/// Собирает запись локальной копии из осмотренной папки.
pub fn checkout_from_probe(repository_id: String, probe: RepositoryProbe) -> RepositoryCheckout {
    RepositoryCheckout {
        repository_id,
        path: probe.path,
        branch: probe.branch,
        under_home: probe.under_home,
        added_at: Utc::now(),
    }
}

// -- Хранение локальных копий ------------------------------------------------

pub fn load_checkouts(app: &AppHandle) -> Vec<RepositoryCheckout> {
    let Ok(path) = checkouts_path(app) else {
        return Vec::new();
    };
    let Ok(bytes) = fs::read(path) else {
        return Vec::new();
    };
    serde_json::from_slice::<Vec<RepositoryCheckout>>(&bytes).unwrap_or_default()
}

pub fn save_checkouts(app: &AppHandle, checkouts: &[RepositoryCheckout]) -> Result<(), String> {
    let path = checkouts_path(app)?;
    if let Some(parent) = path.parent() {
        fs::create_dir_all(parent).map_err(|e| e.to_string())?;
    }
    let bytes = serde_json::to_vec_pretty(checkouts).map_err(|e| e.to_string())?;
    fs::write(&path, bytes).map_err(|e| e.to_string())
}

fn home_dir() -> Option<PathBuf> {
    std::env::var_os("HOME").map(PathBuf::from)
}

// -- Команды: локальные копии ------------------------------------------------

#[tauri::command(rename_all = "snake_case")]
pub fn list_checkouts(app: AppHandle) -> Result<Vec<RepositoryCheckout>, String> {
    Ok(load_checkouts(&app))
}

/// Осмотр папки перед привязкой копии: UI показывает, что нашли, ДО того
/// как копия появится в списке.
#[tauri::command(rename_all = "snake_case")]
pub fn probe_folder(path: String) -> Result<RepositoryProbe, String> {
    Ok(probe(&path, home_dir().as_deref()))
}

/// Домашний каталог машины: UI показывает пути как `~/Projects/foo` — так же,
/// как их пишет разработчик и понимает упоминание `@folder:`.
#[tauri::command(rename_all = "snake_case")]
pub fn get_home_dir() -> Option<String> {
    home_dir().map(|path| path.to_string_lossy().to_string())
}

/// Привязывает к общему репозиторию локальную копию на этой машине.
///
/// У репозитория может быть НЕСКОЛЬКО рабочих копий (worktree, §6.2
/// переработки Desktop), поэтому копия опознаётся ПУТЁМ, а не репозиторием:
/// повторная привязка того же пути обновляет её, а не плодит дубликат, и
/// разные worktree одного репозитория уживаются рядом.
#[tauri::command(rename_all = "snake_case")]
pub fn set_checkout(
    app: AppHandle,
    repository_id: String,
    path: String,
) -> Result<RepositoryCheckout, String> {
    let repository_id = repository_id.trim().to_string();
    if repository_id.is_empty() {
        return Err("не указан репозиторий".into());
    }
    let probe = probe(&path, home_dir().as_deref());
    if !probe.exists {
        return Err(format!("папка не найдена: {}", probe.path));
    }
    if !probe.is_dir {
        return Err(format!("это не папка: {}", probe.path));
    }
    let checkout = checkout_from_probe(repository_id, probe);
    let mut checkouts = load_checkouts(&app);
    match checkouts.iter().position(|item| item.path == checkout.path) {
        Some(index) => checkouts[index] = checkout.clone(),
        None => checkouts.push(checkout.clone()),
    }
    save_checkouts(&app, &checkouts)?;
    Ok(checkout)
}

/// Забывает локальную копию по пути (сам репозиторий и папка на диске
/// остаются). Раньше удаление шло по repository_id и стирало ВСЕ копии
/// репозитория разом — при нескольких worktree это было бы потерей.
#[tauri::command(rename_all = "snake_case")]
pub fn remove_checkout(app: AppHandle, path: String) -> Result<(), String> {
    let path = normalize_folder(&path, home_dir().as_deref())
        .map(|path| path.to_string_lossy().to_string())
        .unwrap_or_else(|| path.trim().to_string());
    let mut checkouts = load_checkouts(&app);
    checkouts.retain(|item| item.path != path);
    save_checkouts(&app, &checkouts)
}

// -- Команды: общие репозитории проекта (сервер) ----------------------------

/// Общие репозитории проекта: `GET /v1/workspace/projects/{id}/repositories`.
#[tauri::command(rename_all = "snake_case")]
pub async fn list_project_repositories(
    state: State<'_, AppState>,
    project_id: String,
) -> Result<Vec<Value>, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    match api.list_project_repositories(project_id.trim()).await {
        Ok(value) => Ok(value
            .get("repositories")
            .and_then(Value::as_array)
            .cloned()
            .unwrap_or_default()),
        Err(error) => {
            server::mark_unavailable(&state, &error);
            Err(error.to_string())
        }
    }
}

/// Заводит общий репозиторий проекта (`POST …/repositories`).
#[tauri::command(rename_all = "snake_case")]
pub async fn create_project_repository(
    state: State<'_, AppState>,
    project_id: String,
    name: String,
    remote_url: Option<String>,
    default_branch: Option<String>,
    description: Option<String>,
) -> Result<Value, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    let body = serde_json::json!({
        "name": name,
        "remote_url": remote_url.unwrap_or_default(),
        "default_branch": default_branch.unwrap_or_default(),
        "description": description.unwrap_or_default(),
    });
    match api.create_project_repository(project_id.trim(), &body).await {
        Ok(value) => Ok(value.get("repository").cloned().unwrap_or(value)),
        Err(error) => {
            server::mark_unavailable(&state, &error);
            Err(error.to_string())
        }
    }
}

/// Правит общий репозиторий проекта (`PATCH /v1/workspace/repositories/{id}`).
#[tauri::command(rename_all = "snake_case")]
pub async fn update_project_repository(
    state: State<'_, AppState>,
    id: String,
    name: Option<String>,
    remote_url: Option<String>,
    default_branch: Option<String>,
    description: Option<String>,
) -> Result<Value, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    let body = serde_json::json!({
        "name": name.unwrap_or_default(),
        "remote_url": remote_url.unwrap_or_default(),
        "default_branch": default_branch.unwrap_or_default(),
        "description": description.unwrap_or_default(),
    });
    match api.update_project_repository(id.trim(), &body).await {
        Ok(value) => Ok(value.get("repository").cloned().unwrap_or(value)),
        Err(error) => {
            server::mark_unavailable(&state, &error);
            Err(error.to_string())
        }
    }
}

/// Удаляет общий репозиторий проекта (`DELETE /v1/workspace/repositories/{id}`).
/// Локальные копии у коллег при этом остаются — они про их машины.
#[tauri::command(rename_all = "snake_case")]
pub async fn delete_project_repository(state: State<'_, AppState>, id: String) -> Result<(), String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    match api.delete_project_repository(id.trim()).await {
        Ok(_) => Ok(()),
        Err(error) => {
            server::mark_unavailable(&state, &error);
            Err(error.to_string())
        }
    }
}

/// Саги (эпики) проекта: `GET /v1/workspace/sagas?project=…`. Живут на
/// сервере — в отличие от папок, эпики общие для команды.
#[tauri::command(rename_all = "snake_case")]
pub async fn list_sagas(state: State<'_, AppState>, project_id: String) -> Result<Vec<Value>, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    match api.list_sagas(project_id.trim()).await {
        Ok(value) => Ok(value
            .get("sagas")
            .and_then(Value::as_array)
            .cloned()
            .unwrap_or_default()),
        Err(error) => {
            server::mark_unavailable(&state, &error);
            Err(error.to_string())
        }
    }
}

// -- Дополнение путей (@folder:) --------------------------------------------

/// Кандидат дополнения: каталог, который можно подставить в `@folder:`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct FolderCandidate {
    /// Абсолютный путь.
    pub path: String,
    /// Путь для показа и вставки: домашний каталог — как `~`.
    pub display: String,
    /// Имя каталога.
    pub name: String,
    /// Каталог — git-репозиторий (на нём удобно заканчивать выбор).
    pub is_git: bool,
}

/// Ответ дополнения: что показать в меню.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct FolderCompletion {
    /// Каталог, содержимое которого перечислено (для заголовка меню).
    pub base: String,
    /// Сам набранный путь, если это существующий каталог: его можно выбрать,
    /// не углубляясь дальше.
    pub current: Option<FolderCandidate>,
    /// Подходящие подкаталоги.
    pub candidates: Vec<FolderCandidate>,
}

/// Предел числа подсказок: меню — это подсказка, а не браузер файловой
/// системы; уточнение ввода сужает список.
const FOLDER_CANDIDATE_LIMIT: usize = 40;

/// Дополнение пути для `@folder:` — как в редакторе: пользователь начинает с
/// домашнего каталога, и варианты подсказываются сразу, а не после того, как
/// он наберёт путь целиком.
///
/// Набранное трактуется так: `~` и абсолютный путь — как есть, всё
/// остальное — относительно домашнего каталога (`Pro` → `~/Projects`,
/// `Projects/tem` → `~/Projects/tem`). Пустой ввод означает домашний каталог.
pub fn complete_folder_prefix(prefix: &str, home: Option<&Path>) -> FolderCompletion {
    let home_path = home.map(Path::to_path_buf);
    let trimmed = prefix.trim();

    // Набранное разворачивается в абсолютный путь: `~` — дом, `/…` — как
    // есть, остальное — относительно дома (`Projects/tem` → `~/Projects/tem`).
    // Пустой ввод означает сам домашний каталог.
    let typed = expand_completion_input(trimmed, home_path.as_deref());
    let (base, partial) = split_typed_path(&typed, trimmed.is_empty() || trimmed.ends_with('/'));
    let display_base = display_with_home(&base, home_path.as_deref());

    // Сам набранный путь, если он уже существует как каталог: его можно
    // выбрать одной строкой меню, не углубляясь дальше.
    let current = fs::metadata(&typed)
        .ok()
        .filter(|meta| meta.is_dir())
        .map(|_| candidate(&typed, home_path.as_deref()));

    let mut candidates = Vec::new();
    if let Ok(entries) = fs::read_dir(&base) {
        let needle = partial.to_lowercase();
        let show_hidden = partial.starts_with('.');
        let mut matched: Vec<(u8, String, PathBuf)> = Vec::new();
        for entry in entries.flatten() {
            let path = entry.path();
            if !path.is_dir() {
                continue;
            }
            let name = entry.file_name().to_string_lossy().to_string();
            if name.starts_with('.') && !show_hidden {
                continue;
            }
            if let Some(rank) = match_rank(&name, &needle) {
                matched.push((rank, name, path));
            }
        }
        // Совпадение по началу имени выше просто содержащего и выше нечёткого,
        // дальше — по имени: список должен быть предсказуемым.
        matched.sort_by(|a, b| a.0.cmp(&b.0).then_with(|| a.1.to_lowercase().cmp(&b.1.to_lowercase())));
        for (_, _, path) in matched.into_iter().take(FOLDER_CANDIDATE_LIMIT) {
            candidates.push(candidate(&path, home_path.as_deref()));
        }
    }

    FolderCompletion { base: display_base, current, candidates }
}

/// Разворачивает набранное в абсолютный путь (каталог, о котором речь).
fn expand_completion_input(prefix: &str, home: Option<&Path>) -> PathBuf {
    if prefix.is_empty() {
        return home.map(Path::to_path_buf).unwrap_or_else(|| PathBuf::from("/"));
    }
    if prefix == "~" {
        return home.map(Path::to_path_buf).unwrap_or_else(|| PathBuf::from("~"));
    }
    if let Some(rest) = prefix.strip_prefix("~/") {
        return match home {
            Some(home) => home.join(rest),
            None => PathBuf::from(format!("~/{rest}")),
        };
    }
    if prefix.starts_with('/') {
        return PathBuf::from(prefix);
    }
    // Относительный ввод считаем от домашнего каталога: разработчик пишет
    // `Projects/tem`, а не `/Users/me/Projects/tem`.
    match home {
        Some(home) => home.join(prefix),
        None => PathBuf::from(prefix),
    }
}

/// Делит абсолютный путь на каталог, который перечисляем, и незаконченный
/// последний сегмент. `listing_self` — ввод пустой либо кончается слэшем:
/// тогда перечисляем сам этот каталог, а не его родителя.
fn split_typed_path(typed: &Path, listing_self: bool) -> (PathBuf, String) {
    if listing_self {
        return (typed.to_path_buf(), String::new());
    }
    let partial = typed
        .file_name()
        .map(|name| name.to_string_lossy().to_string())
        .unwrap_or_default();
    let base = typed.parent().map(Path::to_path_buf).unwrap_or_else(|| typed.to_path_buf());
    (base, partial)
}

/// Ранг совпадения имени с набранным: 0 — начинается с набранного, 1 —
/// содержит, 2 — нечёткая подпоследовательность (как дополнение в редакторе),
/// `None` — не подходит. Нечёткое совпадение включается от трёх символов:
/// на одной-двух буквах оно превращает список каталогов в шум (`te` ловило
/// `notes`).
fn match_rank(name: &str, needle: &str) -> Option<u8> {
    if needle.is_empty() {
        return Some(0);
    }
    let lowered = name.to_lowercase();
    if lowered.starts_with(needle) {
        return Some(0);
    }
    if lowered.contains(needle) {
        return Some(1);
    }
    if needle.chars().count() >= 3 && is_subsequence(&lowered, needle) {
        return Some(2);
    }
    None
}

/// Все символы `needle` встречаются в `name` по порядку (`tlp` → `temporality`).
fn is_subsequence(name: &str, needle: &str) -> bool {
    let mut chars = name.chars();
    needle.chars().all(|wanted| chars.any(|candidate| candidate == wanted))
}

/// Кандидат по пути: имя, путь для показа и признак git-репозитория.
fn candidate(path: &Path, home: Option<&Path>) -> FolderCandidate {
    FolderCandidate {
        path: path.to_string_lossy().to_string(),
        display: display_with_home(path, home),
        name: path
            .file_name()
            .map(|name| name.to_string_lossy().to_string())
            .unwrap_or_else(|| path.to_string_lossy().to_string()),
        is_git: git_dir(path).is_some(),
    }
}

/// Путь для показа: домашний каталог схлопывается в `~`.
fn display_with_home(path: &Path, home: Option<&Path>) -> String {
    let text = strip_trailing_separator(path).to_string_lossy().to_string();
    let Some(home) = home else {
        return text;
    };
    let home_text = strip_trailing_separator(home).to_string_lossy().to_string();
    if text == home_text {
        return "~".to_string();
    }
    match text.strip_prefix(&format!("{home_text}/")) {
        Some(rest) => format!("~/{rest}"),
        None => text,
    }
}

/// Дополнение пути `@folder:`: подсказки каталогов на машине пользователя.
#[tauri::command(rename_all = "snake_case")]
pub fn complete_folder(prefix: String) -> Result<FolderCompletion, String> {
    Ok(complete_folder_prefix(&prefix, home_dir().as_deref()))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn temp_repo(name: &str) -> PathBuf {
        let dir = std::env::temp_dir().join(format!("temporality-repos-{name}-{}", std::process::id()));
        let _ = fs::remove_dir_all(&dir);
        fs::create_dir_all(&dir).expect("temp dir");
        dir
    }

    #[test]
    fn normalizes_paths_and_expands_home() {
        let home = PathBuf::from("/Users/dev");
        assert_eq!(normalize_folder("/Users/dev/proj", Some(&home)), Some(PathBuf::from("/Users/dev/proj")));
        assert_eq!(normalize_folder("  /Users/dev/proj/  ", Some(&home)), Some(PathBuf::from("/Users/dev/proj")));
        assert_eq!(normalize_folder("~/proj", Some(&home)), Some(PathBuf::from("/Users/dev/proj")));
        assert_eq!(normalize_folder("~", Some(&home)), Some(home.clone()));
        // Относительный путь и пустой ввод — не репозиторий.
        assert_eq!(normalize_folder("proj", Some(&home)), None);
        assert_eq!(normalize_folder("   ", Some(&home)), None);
    }

    #[test]
    fn detects_git_branch_and_remote() {
        let dir = temp_repo("git");
        let git = dir.join(".git");
        fs::create_dir_all(&git).expect("git dir");
        fs::write(git.join("HEAD"), "ref: refs/heads/main\n").expect("head");
        fs::write(
            git.join("config"),
            "[core]\n\trepositoryformatversion = 0\n[remote \"origin\"]\n\turl = git@github.com:me/proj.git\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n",
        )
        .expect("config");

        assert_eq!(git_branch(&dir).as_deref(), Some("main"));
        assert_eq!(git_remote(&dir).as_deref(), Some("git@github.com:me/proj.git"));

        // Отделённый HEAD — короткий хеш вместо ветки.
        fs::write(git.join("HEAD"), "9f1c2ab5d4e3f2a1b0c9d8e7f6a5b4c3d2e1f0a9\n").expect("detached");
        assert_eq!(git_branch(&dir).as_deref(), Some("9f1c2ab"));

        let _ = fs::remove_dir_all(&dir);
    }

    #[test]
    fn reads_worktree_gitdir_pointer() {
        let dir = temp_repo("worktree");
        let real = dir.join("real-git");
        fs::create_dir_all(&real).expect("real git dir");
        fs::write(real.join("HEAD"), "ref: refs/heads/feature/x\n").expect("head");
        fs::write(dir.join(".git"), "gitdir: ./real-git\n").expect("pointer");

        assert_eq!(git_branch(&dir).as_deref(), Some("feature/x"));
        let _ = fs::remove_dir_all(&dir);
    }

    #[test]
    fn probes_a_plain_folder() {
        let dir = temp_repo("plain");
        let home = dir.parent().map(Path::to_path_buf);
        let found = probe(dir.to_string_lossy().as_ref(), home.as_deref());
        assert!(found.exists && found.is_dir);
        assert!(!found.is_git, "обычная папка не git-репозиторий");
        assert_eq!(found.branch, None);
        assert_eq!(found.name, dir.file_name().unwrap().to_string_lossy());

        let missing = probe(dir.join("nope").to_string_lossy().as_ref(), home.as_deref());
        assert!(!missing.exists);

        let _ = fs::remove_dir_all(&dir);
    }

    #[test]
    fn reports_whether_the_folder_is_allowed_for_local_execution() {
        let home = temp_repo("home");
        let inside = home.join("proj");
        fs::create_dir_all(&inside).expect("inside");
        let outside = temp_repo("outside");

        assert!(is_under_home(&inside, Some(&home)));
        assert!(is_under_home(&home, Some(&home)));
        assert!(!is_under_home(&outside, Some(&home)));
        assert!(!is_under_home(&inside, None), "без дома ничего не разрешено");

        let probe_inside = probe(inside.to_string_lossy().as_ref(), Some(&home));
        assert!(probe_inside.under_home);
        let probe_outside = probe(outside.to_string_lossy().as_ref(), Some(&home));
        assert!(!probe_outside.under_home, "папка вне дома — локальное исполнение её не разрешит");

        let _ = fs::remove_dir_all(&home);
        let _ = fs::remove_dir_all(&outside);
    }

    // Копия — свойство машины: путь, ветка и разрешение локального
    // исполнения. Канонический адрес и имя приходят с сервера и здесь не
    // хранятся.
    #[test]
    fn builds_a_checkout_record_from_a_probe() {
        let dir = temp_repo("record");
        let git = dir.join(".git");
        fs::create_dir_all(&git).expect("git dir");
        fs::write(git.join("HEAD"), "ref: refs/heads/dev\n").expect("head");
        let home = dir.parent().map(Path::to_path_buf);

        let found = probe(dir.to_string_lossy().as_ref(), home.as_deref());
        let checkout = checkout_from_probe("repo-shared-1".into(), found);
        assert_eq!(checkout.repository_id, "repo-shared-1");
        assert_eq!(checkout.path, dir.to_string_lossy());
        assert_eq!(checkout.branch.as_deref(), Some("dev"));
        assert!(checkout.under_home);
        let _ = fs::remove_dir_all(&dir);
    }

    // -- дополнение пути (@folder:) ----------------------------------------

    /// Домашний каталог с несколькими проектами и git-репозиторием внутри.
    fn home_fixture(name: &str) -> PathBuf {
        let home = temp_repo(name);
        for dir in ["Projects", "Projects/temporality", "Projects/infra", "Projects/notes", "Documents", ".config"] {
            fs::create_dir_all(home.join(dir)).expect("fixture dir");
        }
        fs::create_dir_all(home.join("Projects/temporality/.git")).expect("git dir");
        fs::write(home.join("Projects/temporality/.git/HEAD"), "ref: refs/heads/main\n").expect("head");
        home
    }

    fn names(completion: &FolderCompletion) -> Vec<String> {
        completion.candidates.iter().map(|item| item.name.clone()).collect()
    }

    // На пустом вводе подсказки идут СРАЗУ от домашнего каталога: человек
    // набирает `@folder:` и уже видит, куда можно пойти.
    #[test]
    fn completes_home_right_away() {
        let home = home_fixture("complete-home");
        let completion = complete_folder_prefix("", Some(&home));
        assert_eq!(completion.base, "~");
        assert!(names(&completion).contains(&"Projects".to_string()));
        assert!(names(&completion).contains(&"Documents".to_string()));
        assert!(!names(&completion).contains(&".config".to_string()), "скрытые каталоги не мешают");
        let _ = fs::remove_dir_all(&home);
    }

    #[test]
    fn completes_from_home_and_expands_tilde() {
        let home = home_fixture("complete-tilde");
        let expected: Vec<String> = ["infra", "notes", "temporality"].iter().map(|s| s.to_string()).collect();

        // Относительный ввод считается от дома — `Projects/` без `~/`.
        let relative = complete_folder_prefix("Projects/", Some(&home));
        assert_eq!(relative.base, "~/Projects");
        assert_eq!(names(&relative), expected);

        // И явный `~/Projects/` — то же самое.
        let absolute = complete_folder_prefix("~/Projects/", Some(&home));
        assert_eq!(names(&absolute), expected);

        // Абсолютный путь тоже работает.
        let full = complete_folder_prefix(&format!("{}/Projects/", home.to_string_lossy()), Some(&home));
        assert_eq!(names(&full), expected);
        let _ = fs::remove_dir_all(&home);
    }

    // Набранное сужает список, и совпадение по началу имени важнее просто
    // содержащего и нечёткого.
    #[test]
    fn narrows_by_prefix_and_ranks_it_above_fuzzy() {
        let home = home_fixture("complete-narrow");
        fs::create_dir_all(home.join("Projects/alpha-beta")).expect("dir");
        fs::create_dir_all(home.join("Projects/zulu")).expect("dir");

        // `al`: alpha-beta НАЧИНАЕТСЯ с него (ранг 0), temporality лишь
        // СОДЕРЖИТ его (ранг 1) — поэтому alpha-beta обязан идти первым, а
        // zulu, где такого сочетания нет, не показывается вовсе.
        let ranked = complete_folder_prefix("Projects/al", Some(&home));
        assert_eq!(names(&ranked), vec!["alpha-beta".to_string(), "temporality".to_string()]);

        // Нечёткое совпадение как дополнение в редакторе: `tmp` → temporality.
        let fuzzy = complete_folder_prefix("Projects/tmp", Some(&home));
        assert_eq!(names(&fuzzy), vec!["temporality".to_string()]);

        // На коротком вводе нечёткость не включается — иначе список тонет в
        // шуме: `zu` находит zulu по началу, но ничего не «додумывает».
        let short = complete_folder_prefix("Projects/zu", Some(&home));
        assert_eq!(names(&short), vec!["zulu".to_string()]);
        let _ = fs::remove_dir_all(&home);
    }

    // Набранный путь, который уже существует как каталог, можно выбрать, не
    // углубляясь: меню отдаёт его отдельной строкой `current`.
    #[test]
    fn reports_the_typed_folder_itself_when_it_exists() {
        let home = home_fixture("complete-current");
        let chosen = complete_folder_prefix("~/Projects/temporality", Some(&home));
        let current = chosen.current.expect("существующий каталог должен быть доступен для выбора");
        assert_eq!(current.display, "~/Projects/temporality");
        assert!(current.is_git, "git-репозиторий виден в подсказке");

        // Несуществующий путь выбрать нельзя — углубляться некуда.
        let missing = complete_folder_prefix("~/Projects/nope", Some(&home));
        assert!(missing.current.is_none());
        assert!(missing.candidates.is_empty());
        let _ = fs::remove_dir_all(&home);
    }

    #[test]
    fn shows_hidden_folders_only_when_asked() {
        let home = home_fixture("complete-hidden");
        let completion = complete_folder_prefix("~", Some(&home));
        assert!(!names(&completion).contains(&".config".to_string()));
        let hidden = complete_folder_prefix("~/.c", Some(&home));
        assert_eq!(names(&hidden), vec![".config".to_string()]);
        let _ = fs::remove_dir_all(&home);
    }
}
