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
fn git_dir(repo: &Path) -> Option<PathBuf> {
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

/// Привязывает к общему репозиторию локальную копию на этой машине. Повторная
/// привязка того же репозитория заменяет путь, а не плодит вторые копии:
/// у разработчика одна копия репозитория на машину.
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
    let checkout = checkout_from_probe(repository_id.clone(), probe);
    let mut checkouts = load_checkouts(&app);
    match checkouts.iter().position(|item| item.repository_id == repository_id) {
        Some(index) => checkouts[index] = checkout.clone(),
        None => checkouts.push(checkout.clone()),
    }
    save_checkouts(&app, &checkouts)?;
    Ok(checkout)
}

/// Забывает локальную копию (сам репозиторий и его копия на диске остаются).
#[tauri::command(rename_all = "snake_case")]
pub fn remove_checkout(app: AppHandle, repository_id: String) -> Result<(), String> {
    let mut checkouts = load_checkouts(&app);
    checkouts.retain(|item| item.repository_id != repository_id);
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
}
