//! Репозитории разработчика и их локальные копии (§20).
//!
//! У проекта НЕСКОЛЬКО репозиториев, и они ОБЩИЕ для команды: каноническая
//! запись (имя, адрес, ветка по умолчанию) живёт на сервере —
//! `GET/POST /v1/workspace/projects/{id}/repositories`. Здесь только
//! ЛОКАЛЬНАЯ часть модели: копия (checkout) репозитория на этой машине.
//!
//! Копия — это путь на диске разработчика, его текущая ветка и то, разрешит
//! ли папку политика локального исполнения. Это свойство машины, а не
//! репозитория, поэтому в серверную базу оно не попадает: у коллеги те же
//! репозитории проекта лежат по своим путям.

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};

/// Локальная копия общего репозитория на этой машине (§20.2).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct RepositoryCheckout {
    /// Идентификатор ОБЩЕГО репозитория на сервере.
    pub repository_id: String,
    /// Абсолютный путь копии на этой машине.
    pub path: String,
    /// Ветка, зафиксированная при осмотре папки.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub branch: Option<String>,
    /// Папка внутри домашнего каталога: только такие каталоги разрешает
    /// политика локального исполнения по умолчанию (`allowed_working_dirs`).
    /// false — агенту тут работать не дадут, и об этом честно говорит UI.
    #[serde(default)]
    pub under_home: bool,
    pub added_at: DateTime<Utc>,
}

/// Результат осмотра папки перед добавлением в репозитории.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct RepositoryProbe {
    /// Нормализованный путь, который осматривали.
    pub path: String,
    /// Папка существует и доступна.
    pub exists: bool,
    /// Это каталог, а не файл.
    pub is_dir: bool,
    /// Внутри есть `.git` (каталог либо файл worktree/submodule).
    pub is_git: bool,
    /// Предлагаемое имя (имя папки).
    pub name: String,
    /// Текущая ветка git, если её удалось прочитать.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub branch: Option<String>,
    /// URL remote `origin`, если он настроен.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub remote: Option<String>,
    /// Папка внутри домашнего каталога (см. `Repository::under_home`).
    #[serde(default)]
    pub under_home: bool,
}
