//! Репозитории разработчика (§20 «Репозитории, эпики, тикеты»).
//!
//! Разработчик за своей машиной мыслит не «проектами и задачами менеджера», а
//! репозиториями, эпиками (сагами) и тикетами. Репозиторий — это ПАПКА на его
//! машине, связанная с проектом Temporality: сервер диска разработчика не
//! видит, поэтому сущность живёт в конфиге приложения, а не в серверной базе.
//! Связь «репозиторий ↔ проект» — то, что даёт репозиторию его эпики и тикеты.

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};

use crate::ids::ProjectId;

/// Папка-репозиторий на машине разработчика, связанная с проектом.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Repository {
    /// Устойчивый идентификатор записи (не имя папки — оно меняется).
    pub id: String,
    /// Имя: имя папки либо имя из git-remote.
    pub name: String,
    /// Абсолютный путь папки на машине разработчика.
    pub path: String,
    /// Проект Temporality, с которым связан репозиторий: его саги и тикеты
    /// показываются в карточке репозитория. Пусто — связь не выбрана.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub project_id: Option<ProjectId>,
    /// git-remote `origin`, если папка — git-репозиторий.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub remote: Option<String>,
    /// Ветка, зафиксированная при добавлении/обновлении.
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
