/**
 * Модель раздела «Репозитории» (§20): разработчик за своей машиной мыслит
 * репозиториями, эпиками (сагами) и тикетами, а не «проектами и задачами
 * менеджера».
 *
 * У проекта НЕСКОЛЬКО репозиториев, и они ОБЩИЕ для команды: каноническая
 * запись (имя, адрес, ветка по умолчанию) приходит с сервера. Локально у
 * каждого разработчика лежит только его КОПИЯ: путь на его диске, его текущая
 * ветка и то, разрешит ли папку политика локального исполнения. Здесь — чистая
 * логика этой модели, без React и без транспорта.
 */

import type {
  Project,
  ProjectRepository,
  RepositoryCheckout,
  RepositoryProbe,
  SagaBrief,
  Task,
} from "../../api/types";

/** Состояние локальной копии: то, о чём честно говорит карточка. */
export type CheckoutHealth = "ok" | "not-git" | "outside-home" | "missing" | "no-copy";

export interface CheckoutHealthView {
  health: CheckoutHealth;
  /** Ключ локализации пояснения (repo.health.*). */
  messageKey: string;
}

/** Что не так с локальной копией. Порядок важен: отсутствие копии перекрывает
 *  всё остальное — работать в ней негде. */
export function checkoutHealth(
  checkout: RepositoryCheckout | undefined,
  probe?: RepositoryProbe,
): CheckoutHealthView {
  if (checkout === undefined) {
    return { health: "no-copy", messageKey: "repo.health.noCopy" };
  }
  if (probe !== undefined && !probe.exists) {
    return { health: "missing", messageKey: "repo.health.missing" };
  }
  if (!checkout.under_home) {
    return { health: "outside-home", messageKey: "repo.health.outsideHome" };
  }
  if (checkout.branch === undefined) {
    return { health: "not-git", messageKey: "repo.health.notGit" };
  }
  return { health: "ok", messageKey: "repo.health.ok" };
}

/** Короткое имя репозитория: имя, иначе хвост адреса. */
export function repositoryTitle(repository: ProjectRepository): string {
  const name = repository.name.trim();
  if (name !== "") return name;
  const remote = (repository.remote_url ?? "").trim();
  const tail = remote.replace(/\/+$/, "").replace(/\.git$/, "").split(/[/:]/).filter(Boolean).pop();
  return tail ?? repository.id;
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

/** Упоминание рабочей папки для черновика диалога: путь ЛОКАЛЬНОЙ копии. */
export function folderMention(checkout: RepositoryCheckout): string {
  return `@folder:${checkout.path} `;
}

/** Локальные копии КОНКРЕТНОГО репозитория на этой машине (§6.2): у одного
 *  репозитория их может быть несколько — основной checkout и worktree. */
export function checkoutsOf(
  repository: ProjectRepository,
  checkouts: RepositoryCheckout[],
): RepositoryCheckout[] {
  return checkouts.filter((checkout) => checkout.repository_id === repository.id);
}

/** Локальная копия конкретного репозитория на этой машине. Оставлена для
 *  мест, где важна одна (первая) копия; для worktree — `checkoutsOf`. */
export function checkoutOf(
  repository: ProjectRepository,
  checkouts: RepositoryCheckout[],
): RepositoryCheckout | undefined {
  return checkoutsOf(repository, checkouts)[0];
}

/** Найти СВОЙ репозиторий по адресу папки: разработчик указывает локальный
 *  каталог, а запись о репозитории общая — совпадение по remote связывает их. */
export function matchRepositoryByRemote(
  remote: string | undefined,
  repositories: ProjectRepository[],
): ProjectRepository | undefined {
  const normalized = normalizeRemote(remote);
  if (normalized === undefined) return undefined;
  return repositories.find((repository) => normalizeRemote(repository.remote_url) === normalized);
}

/** Адрес в сравнимом виде: без завершающего `.git` и слэша. */
export function normalizeRemote(remote: string | undefined): string | undefined {
  const trimmed = (remote ?? "").trim().replace(/\/+$/, "").replace(/\.git$/, "");
  return trimmed === "" ? undefined : trimmed;
}

/** Репозитории одного проекта — то, чем он владеет. */
export function repositoriesOfProject(
  projectId: string,
  repositories: ProjectRepository[],
): ProjectRepository[] {
  return repositories.filter((repository) => repository.project_id === projectId);
}

/** Тикеты проекта, которому принадлежат репозитории. */
export function ticketsOfProject(projectId: string, tasks: Task[]): Task[] {
  if (projectId === "") return [];
  return tasks.filter((task) => task.project_id === projectId);
}

/** Открытые тикеты: то, что разработчик считает своей работой. */
export function openTickets(tasks: Task[]): Task[] {
  return tasks.filter((task) => task.status !== "completed" && task.status !== "cancelled");
}

/** Название эпика: заголовок, иначе его идентификатор — пустых строк в списке
 *  не бывает. */
export function sagaTitle(saga: SagaBrief): string {
  const title = (saga.title ?? "").trim();
  return title !== "" ? title : saga.saga_id;
}

/** Проект по идентификатору. */
export function projectById(projectId: string, projects: Project[]): Project | undefined {
  if (projectId === "") return undefined;
  return projects.find((project) => project.id === projectId);
}

/** Группа «проект → его репозитории»: единица навигации раздела. Эпики и
 *  тикеты принадлежат ПРОЕКТУ, а не отдельному репозиторию, поэтому в группе
 *  они одни на все его репозитории — и не дублируются на каждом. */
export interface ProjectGroup {
  project?: Project;
  projectId: string;
  repositories: ProjectRepository[];
}

/** Собирает группы: проекты, у которых есть репозитории. Порядок — по имени
 *  проекта: разработчик ищет глазами, а не по дате. */
export function groupByProject(
  repositories: ProjectRepository[],
  projects: Project[],
): ProjectGroup[] {
  const groups = new Map<string, ProjectRepository[]>();
  for (const repository of repositories) {
    const key = repository.project_id;
    groups.set(key, [...(groups.get(key) ?? []), repository]);
  }
  return [...groups.entries()]
    .map(([projectId, items]) => ({
      projectId,
      project: projectById(projectId, projects),
      repositories: [...items].sort((a, b) => repositoryTitle(a).localeCompare(repositoryTitle(b))),
    }))
    .sort((a, b) =>
      (a.project?.name ?? a.projectId).localeCompare(b.project?.name ?? b.projectId),
    );
}

/** Проверка пути перед привязкой копии: абсолютный путь обязателен, а `~`
 *  разворачивается на стороне Rust — здесь только явная обратная связь. */
export function validateFolderPath(raw: string): { ok: boolean; messageKey?: string } {
  const path = raw.trim();
  if (path === "") return { ok: false, messageKey: "repo.add.pathRequired" };
  if (path.startsWith("/") || path.startsWith("~")) return { ok: true };
  return { ok: false, messageKey: "repo.add.pathMustBeAbsolute" };
}

/** Что показать в предпросмотре осмотра папки копии. */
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

/** Годится ли осмотренная папка в копии этого репозитория: если у папки есть
 *  remote и он не совпал с каноническим адресом репозитория — это, скорее
 *  всего, не тот репозиторий, и об этом стоит предупредить. */
export function remoteMismatch(
  repository: ProjectRepository,
  probe: RepositoryProbe | undefined,
): boolean {
  const canonical = normalizeRemote(repository.remote_url);
  const actual = normalizeRemote(probe?.remote);
  if (canonical === undefined || actual === undefined) return false;
  return canonical !== actual;
}

/** Локальные копии, оставшиеся без своего репозитория (его удалили из
 *  проекта, а копия на диске осталась): UI показывает их отдельно и даёт
 *  забыть — молча терять пути разработчика нельзя. */
export function orphanedCheckouts(
  checkouts: RepositoryCheckout[],
  repositories: ProjectRepository[],
): RepositoryCheckout[] {
  const known = new Set(repositories.map((repository) => repository.id));
  return checkouts.filter((checkout) => !known.has(checkout.repository_id));
}
