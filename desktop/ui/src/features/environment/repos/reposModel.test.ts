import { describe, expect, it } from "vitest";

import type { Project, ProjectRepository, RepositoryCheckout, SagaBrief, Task } from "../../../api/types";
import {
  checkoutHealth,
  checkoutsOf,
  displayPath,
  folderMention,
  groupByProject,
  matchRepositoryByRemote,
  normalizeRemote,
  openTickets,
  orphanedCheckouts,
  remoteMismatch,
  repositoriesOfProject,
  repositoryTitle,
  sagaTitle,
  summarizeProbe,
  ticketsOfProject,
  validateFolderPath,
} from "./reposModel";

function repository(patch: Partial<ProjectRepository> = {}): ProjectRepository {
  return {
    id: "repo-backend",
    project_id: "omni",
    name: "backend",
    remote_url: "git@github.com:me/backend",
    default_branch: "main",
    created_at: "2026-12-26T10:00:00Z",
    ...patch,
  } as ProjectRepository;
}

function checkout(patch: Partial<RepositoryCheckout> = {}): RepositoryCheckout {
  return {
    repository_id: "repo-backend",
    path: "/Users/dev/Projects/backend",
    branch: "main",
    under_home: true,
    added_at: "2026-12-26T10:00:00Z",
    ...patch,
  };
}

function task(patch: Partial<Task> = {}): Task {
  return {
    id: "task-1",
    title: "Починить сборку",
    status: "in_progress",
    priority: "normal",
    project_id: "omni",
    workspace_ids: [],
    created_at: "2026-12-26T10:00:00Z",
    updated_at: "2026-12-26T10:00:00Z",
    ...patch,
  } as Task;
}

describe("checkoutHealth", () => {
  it("нет копии → папки нет → вне дома → не git → готов", () => {
    expect(checkoutHealth(undefined)).toEqual({ health: "no-copy", messageKey: "repo.health.noCopy" });
    expect(
      checkoutHealth(checkout(), { path: "", exists: false, is_dir: false, is_git: false, name: "", under_home: true }),
    ).toEqual({ health: "missing", messageKey: "repo.health.missing" });
    expect(checkoutHealth(checkout({ under_home: false })).health).toBe("outside-home");
    expect(checkoutHealth(checkout({ branch: undefined })).health).toBe("not-git");
    expect(checkoutHealth(checkout())).toEqual({ health: "ok", messageKey: "repo.health.ok" });
  });
});

describe("репозиторий и его копия", () => {
  it("имя берётся из записи, иначе из адреса", () => {
    expect(repositoryTitle(repository())).toBe("backend");
    expect(repositoryTitle(repository({ name: "  " }))).toBe("backend");
    expect(repositoryTitle(repository({ name: "", remote_url: "https://github.com/me/infra.git" }))).toBe("infra");
  });

  it("у репозитория может быть несколько копий (worktree, §6.2)", () => {
    const copies = [
      checkout(),
      checkout({ path: "/Users/dev/Projects/backend-wt", branch: "feature/x" }),
      checkout({ repository_id: "repo-other", path: "/Users/dev/other" }),
    ];
    expect(checkoutsOf(repository(), copies).map((c) => c.path)).toEqual([
      "/Users/dev/Projects/backend",
      "/Users/dev/Projects/backend-wt",
    ]);
    expect(checkoutsOf(repository({ id: "repo-missing" }), copies)).toEqual([]);
  });

  it("адрес сравнивается без .git и завершающего слэша", () => {
    expect(normalizeRemote("git@github.com:me/backend.git")).toBe("git@github.com:me/backend");
    expect(normalizeRemote(" https://github.com/me/infra/ ")).toBe("https://github.com/me/infra");
    expect(normalizeRemote("   ")).toBeUndefined();
    const found = matchRepositoryByRemote("git@github.com:me/backend.git", [repository()]);
    expect(found?.id).toBe("repo-backend");
    expect(matchRepositoryByRemote("git@github.com:me/other", [repository()])).toBeUndefined();
  });

  it("чужой remote папки — предупреждение о не той копии", () => {
    const probe = { path: "/Users/dev/x", exists: true, is_dir: true, is_git: true, name: "x", remote: "git@github.com:me/other.git", under_home: true };
    expect(remoteMismatch(repository(), probe)).toBe(true);
    expect(remoteMismatch(repository(), { ...probe, remote: "git@github.com:me/backend.git" })).toBe(false);
    // Без remote у папки судить не о чем — не пугаем зря.
    expect(remoteMismatch(repository(), { ...probe, remote: undefined })).toBe(false);
  });

  it("упоминание рабочей папки строится по пути копии", () => {
    expect(folderMention(checkout())).toBe("@folder:/Users/dev/Projects/backend ");
  });

  it("домашний каталог показывается как ~", () => {
    expect(displayPath("/Users/dev/Projects/backend", "/Users/dev")).toBe("~/Projects/backend");
    expect(displayPath("/opt/x", "/Users/dev")).toBe("/opt/x");
  });
});

describe("проект и его репозитории", () => {
  it("у проекта несколько репозиториев — они собираются в одну группу", () => {
    const projects = [{ id: "omni", name: "Omni" } as unknown as Project];
    const repositories = [
      repository({ id: "b", name: "backend" }),
      repository({ id: "f", name: "frontend", remote_url: "git@github.com:me/frontend" }),
      repository({ id: "i", name: "infra", project_id: "other" }),
    ];
    const groups = groupByProject(repositories, projects);
    expect(groups.map((g) => g.projectId)).toEqual(["omni", "other"]);
    expect(groups[0]!.repositories.map((r) => r.id)).toEqual(["b", "f"]);
    expect(groups[0]!.project?.name).toBe("Omni");
    expect(groups[1]!.repositories.map((r) => r.id)).toEqual(["i"]);
  });

  it("репозитории фильтруются по проекту", () => {
    const repositories = [repository({ id: "a" }), repository({ id: "b", project_id: "other" })];
    expect(repositoriesOfProject("omni", repositories).map((r) => r.id)).toEqual(["a"]);
  });

  it("эпики и тикеты принадлежат проекту, а не отдельному репозиторию", () => {
    const sagas: SagaBrief[] = [{ saga_id: "saga-1", title: "Миграция" }];
    expect(sagaTitle(sagas[0]!)).toBe("Миграция");
    expect(sagaTitle({ saga_id: "saga-2" })).toBe("saga-2");
    const tasks = [task(), task({ id: "task-2", project_id: "other" }), task({ id: "task-3", status: "completed" })];
    expect(ticketsOfProject("omni", tasks).map((t) => t.id)).toEqual(["task-1", "task-3"]);
    expect(openTickets(ticketsOfProject("omni", tasks)).map((t) => t.id)).toEqual(["task-1"]);
  });
});

describe("локальные копии", () => {
  it("копии без своего репозитория не теряются", () => {
    const repositories = [repository()];
    const checkouts = [checkout(), checkout({ repository_id: "repo-removed", path: "/Users/dev/old" })];
    expect(orphanedCheckouts(checkouts, repositories).map((c) => c.repository_id)).toEqual(["repo-removed"]);
  });

  it("путь копии обязан быть абсолютным или домашним", () => {
    expect(validateFolderPath("/Users/dev/proj").ok).toBe(true);
    expect(validateFolderPath("~/proj").ok).toBe(true);
    expect(validateFolderPath("   ")).toEqual({ ok: false, messageKey: "repo.add.pathRequired" });
    expect(validateFolderPath("proj")).toEqual({ ok: false, messageKey: "repo.add.pathMustBeAbsolute" });
  });

  it("осмотр объясняет, что нашли в папке", () => {
    const base = { path: "/Users/dev/p", exists: true, is_dir: true, is_git: true, name: "p", branch: "main", remote: "git@x", under_home: true };
    expect(summarizeProbe(base)).toEqual({ name: "p", isGit: true, branch: "main", remote: "git@x", usable: true, warningKey: undefined });
    expect(summarizeProbe({ ...base, exists: false })).toMatchObject({ usable: false, warningKey: "repo.probe.missing" });
    expect(summarizeProbe({ ...base, is_dir: false })).toMatchObject({ usable: false, warningKey: "repo.probe.notADirectory" });
    expect(summarizeProbe({ ...base, under_home: false })).toMatchObject({ usable: true, warningKey: "repo.probe.outsideHome" });
  });
});
