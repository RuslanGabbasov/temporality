import { describe, expect, it } from "vitest";

import type { Project, Repository, RepositoryProbe, SagaBrief, Task } from "../../api/types";
import {
  displayPath,
  folderMention,
  openTickets,
  projectOfRepository,
  repoHealth,
  repoTitle,
  sagaTitle,
  sagasOfRepository,
  sortRepositories,
  summarizeProbe,
  ticketsOfRepository,
  validateFolderPath,
} from "./reposModel";

function repo(patch: Partial<Repository> = {}): Repository {
  return {
    id: "repo-1",
    name: "temporality",
    path: "/Users/dev/Projects/temporality",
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

describe("repoHealth", () => {
  it("порядок бед: папки нет → вне дома → не git → всё хорошо", () => {
    expect(repoHealth(repo(), { path: "", exists: false, is_dir: false, is_git: false, name: "", under_home: true }))
      .toEqual({ health: "missing", messageKey: "repo.health.missing" });
    expect(repoHealth(repo({ under_home: false, branch: "main" })).health).toBe("outside-home");
    expect(repoHealth(repo()).health).toBe("not-git");
    expect(repoHealth(repo({ branch: "main" }))).toEqual({ health: "ok", messageKey: "repo.health.ok" });
    expect(repoHealth(repo({ remote: "git@github.com:me/x.git" })).health).toBe("ok");
  });
});

describe("имя и путь", () => {
  it("имя берётся из папки, а не из пустого поля", () => {
    expect(repoTitle(repo())).toBe("temporality");
    expect(repoTitle(repo({ name: "  " }))).toBe("temporality");
  });

  it("домашний каталог показывается как ~", () => {
    expect(displayPath("/Users/dev/Projects/temporality", "/Users/dev")).toBe("~/Projects/temporality");
    expect(displayPath("/Users/dev/Projects/temporality/", "/Users/dev/")).toBe("~/Projects/temporality");
    expect(displayPath("/Users/dev", "/Users/dev")).toBe("~");
    expect(displayPath("/opt/x", "/Users/dev")).toBe("/opt/x");
    expect(displayPath("/Users/dev/x")).toBe("/Users/dev/x");
  });

  it("упоминание папки — то же, что понимает ядро", () => {
    expect(folderMention(repo())).toBe("@folder:/Users/dev/Projects/temporality ");
  });
});

describe("связь с проектом", () => {
  it("тикеты берутся только у связанного проекта", () => {
    const tasks = [task(), task({ id: "task-2", project_id: "other" })];
    expect(ticketsOfRepository(repo({ project_id: "omni" }), tasks).map((t) => t.id)).toEqual(["task-1"]);
    expect(ticketsOfRepository(repo(), tasks)).toEqual([]);
  });

  it("открытые тикеты исключают завершённые и отменённые", () => {
    const tasks = [
      task({ id: "a", status: "in_progress" }),
      task({ id: "b", status: "completed" }),
      task({ id: "c", status: "cancelled" }),
      task({ id: "d", status: "inbox" }),
    ];
    expect(openTickets(tasks).map((t) => t.id)).toEqual(["a", "d"]);
  });

  it("эпики показываются только при связи с проектом", () => {
    const sagas: SagaBrief[] = [{ saga_id: "saga-1", title: "Миграция" }];
    expect(sagasOfRepository(repo({ project_id: "omni" }), sagas)).toEqual(sagas);
    expect(sagasOfRepository(repo(), sagas)).toEqual([]);
  });

  it("название эпика не бывает пустым", () => {
    expect(sagaTitle({ saga_id: "saga-1", title: "Миграция" })).toBe("Миграция");
    expect(sagaTitle({ saga_id: "saga-2", title: "  " })).toBe("saga-2");
    expect(sagaTitle({ saga_id: "saga-3" })).toBe("saga-3");
  });

  it("проект репозитория находится по связи", () => {
    const projects = [{ id: "omni", name: "Omni", task_ids: [], members: [], workspace_ids: [], agent_ids: [], artifact_ids: [], created_at: "", updated_at: "" } as unknown as Project];
    expect(projectOfRepository(repo({ project_id: "omni" }), projects)?.name).toBe("Omni");
    expect(projectOfRepository(repo(), projects)).toBeUndefined();
  });
});

describe("добавление папки", () => {
  it("путь обязан быть абсолютным или домашним", () => {
    expect(validateFolderPath("/Users/dev/proj").ok).toBe(true);
    expect(validateFolderPath("~/proj").ok).toBe(true);
    expect(validateFolderPath("   ")).toEqual({ ok: false, messageKey: "repo.add.pathRequired" });
    expect(validateFolderPath("proj")).toEqual({ ok: false, messageKey: "repo.add.pathMustBeAbsolute" });
  });

  it("осмотр объясняет, что нашли", () => {
    const base: RepositoryProbe = { path: "/Users/dev/p", exists: true, is_dir: true, is_git: true, name: "p", branch: "main", remote: "git@x", under_home: true };
    expect(summarizeProbe(base)).toEqual({ name: "p", isGit: true, branch: "main", remote: "git@x", usable: true, warningKey: undefined });
    expect(summarizeProbe({ ...base, exists: false })).toMatchObject({ usable: false, warningKey: "repo.probe.missing" });
    expect(summarizeProbe({ ...base, is_dir: false })).toMatchObject({ usable: false, warningKey: "repo.probe.notADirectory" });
    // Папка вне дома годится как запись, но локальное исполнение её не разрешит.
    expect(summarizeProbe({ ...base, under_home: false })).toMatchObject({ usable: true, warningKey: "repo.probe.outsideHome" });
  });
});

describe("sortRepositories", () => {
  it("связанные с проектом выше, дальше по имени", () => {
    const sorted = sortRepositories([
      repo({ id: "a", name: "zeta" }),
      repo({ id: "b", name: "alpha" }),
      repo({ id: "c", name: "beta", project_id: "omni" }),
    ]);
    expect(sorted.map((r) => r.id)).toEqual(["c", "b", "a"]);
  });
});
