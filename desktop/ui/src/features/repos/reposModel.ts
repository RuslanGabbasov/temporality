/**
 * Модель раздела «Репозитории» (§20): разработчик за своей машиной мыслит
 * репозиториями, эпиками (сагами) и тикетами, а не «проектами и задачами
 * менеджера». Здесь — чистая логика: как папка становится репозиторием, что
 * показывает его карточка и какие действия из неё следуют. Без React и без
 * транспорта, поэтому проверяется тестами напрямую.
 */

import type { Project, Repository, RepositoryProbe, SagaBrief, Task } from "../../api/types";

/** Состояние папки-репозитория: то, о чём честно говорит карточка. */
export type RepoHealth = "ok" | "not-git" | "outside-home" | "missing";

export interface RepoHealthView {
  health: RepoHealth;
  /** Ключ локализации пояснения (repo.health.*). */
  messageKey: string;
}

/** Что не так с репозиторием и как об этом сказать. Порядок важен: отсутствие
 *  папки перекрывает всё остальное — работать в ней нельзя вовсе. */
export function repoHealth(repository: Repository, probe?: RepositoryProbe): RepoHealthView {
  if (probe !== undefined && !probe.exists) {
    return { health: "missing", messageKey: "repo.health.missing" };
  }
  if (!repository.under_home) {
    return { health: "outside-home", messageKey: "repo.health.outsideHome" };
  }
  if (repository.branch === undefined && repository.remote === undefined) {
    return { health: "not-git", messageKey: "repo.health.notGit" };
  }
  return { health: "ok", messageKey: "repo.health.ok" };
}

/** Короткое имя папки для строки списка (хвост пути). */
export function repoTitle(repository: Repository): string {
  if (repository.name.trim() !== "") return repository.name;
  const parts = repository.path.split("/").filter(Boolean);
  return parts[parts.length - 1] ?? repository.path;
}

/** Путь для показа: домашний каталог схлопывается в `~` — так его пишет и сам
 *  разработчик, и упоминание `@folder:~/Projects/foo`. */
export function displayPath(path: string, home?: string): string {
  const normalized = path.replace(/\/+$/, "");
  if (home !== undefined && home !== "") {
    const base = home.replace(/\/+$/, "");
    if (normalized === base) return "~";
    if (normalized.startsWith(`${base}/`)) return `~${normalized.slice(base.length)}`;
  }
  return normalized;
}

/** Упоминание рабочей папки для черновика диалога и быстрой задачи. */
export function folderMention(repository: Repository): string {
  return `@folder:${repository.path} `;
}

/** Тикеты проекта, связанного с репозиторием. Без проекта — пусто: тикеты
 *  принадлежат проекту, а не папке на диске. */
export function ticketsOfRepository(repository: Repository, tasks: Task[]): Task[] {
  const projectId = repository.project_id;
  if (projectId === undefined || projectId === "") return [];
  return tasks.filter((task) => task.project_id === projectId);
}

/** Открытые тикеты: то, что разработчик считает своей работой. */
export function openTickets(tasks: Task[]): Task[] {
  return tasks.filter((task) => task.status !== "completed" && task.status !== "cancelled");
}

/** Эпики (саги) связанного проекта. Саги приходят по проекту, поэтому здесь
 *  только правило «есть ли связь» — фильтровать больше нечего. */
export function sagasOfRepository(repository: Repository, sagas: SagaBrief[]): SagaBrief[] {
  return repository.project_id === undefined || repository.project_id === "" ? [] : sagas;
}

/** Название эпика: заголовок, иначе его идентификатор — пустых строк в списке
 *  не бывает. */
export function sagaTitle(saga: SagaBrief): string {
  const title = (saga.title ?? "").trim();
  return title !== "" ? title : saga.saga_id;
}

/** Проект репозитория из списка проектов. */
export function projectOfRepository(repository: Repository, projects: Project[]): Project | undefined {
  const projectId = repository.project_id;
  if (projectId === undefined || projectId === "") return undefined;
  return projects.find((project) => project.id === projectId);
}

/** Проверка пути перед добавлением: абсолютный путь обязателен, а `~`
 *  разворачивается на стороне Rust — здесь только явная обратная связь. */
export function validateFolderPath(raw: string): { ok: boolean; messageKey?: string } {
  const path = raw.trim();
  if (path === "") return { ok: false, messageKey: "repo.add.pathRequired" };
  if (path.startsWith("/") || path.startsWith("~")) return { ok: true };
  return { ok: false, messageKey: "repo.add.pathMustBeAbsolute" };
}

/** Что показать в предпросмотре осмотра: путь, имя, git-признаки. */
export interface ProbeSummary {
  name: string;
  isGit: boolean;
  branch?: string;
  remote?: string;
  usable: boolean;
  /** Ключ локализации предупреждения (repo.probe.*) — undefined, когда всё хорошо. */
  warningKey?: string;
}

export function summarizeProbe(probe: RepositoryProbe): ProbeSummary {
  if (!probe.exists) {
    return { name: probe.name, isGit: false, usable: false, warningKey: "repo.probe.missing" };
  }
  if (!probe.is_dir) {
    return { name: probe.name, isGit: false, usable: false, warningKey: "repo.probe.notADirectory" };
  }
  return {
    name: probe.name,
    isGit: probe.is_git,
    branch: probe.branch,
    remote: probe.remote,
    usable: true,
    warningKey: probe.under_home ? undefined : "repo.probe.outsideHome",
  };
}

/** Сортировка списка: сначала связанные с проектом (у них есть эпики и
 *  тикеты), затем по имени — разработчик ищет глазами, а не по дате добавления. */
export function sortRepositories(repositories: Repository[]): Repository[] {
  return [...repositories].sort((a, b) => {
    const linked = Number(b.project_id !== undefined && b.project_id !== "") - Number(a.project_id !== undefined && a.project_id !== "");
    return linked !== 0 ? linked : repoTitle(a).localeCompare(repoTitle(b));
  });
}
