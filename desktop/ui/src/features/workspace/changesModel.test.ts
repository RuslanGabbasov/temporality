// @vitest-environment jsdom
/**
 * Логические потоки изменений (docs/worksessions.md §5, §6).
 *
 * «Логический поток изменений — это группа изменений, относящаяся к конкретной
 * подзадаче или агентской работе… Ручные изменения должны быть видны наравне с
 * агентскими и не приписываться ближайшему Agent Run.»
 */

import { describe, expect, it } from "vitest";

import type { CheckoutGitState, SessionGitActivity } from "../../api/types";
import { buildChangePicture, totalFiles, userStream } from "./changesModel";

function git(patch: Partial<CheckoutGitState> = {}): CheckoutGitState {
  return {
    path: "/repo",
    detached: false,
    ahead: 0,
    behind: 0,
    upstream_gone: false,
    no_commits: false,
    staged: [],
    unstaged: [],
    untracked: [],
    conflicted: [],
    changed_count: 0,
    clean: false,
    ...patch,
  } as CheckoutGitState;
}

function activity(events: SessionGitActivity["events"]): SessionGitActivity {
  return {
    session_id: "wsess-sync",
    events,
    commits: [],
    branches: [],
    repositories: [],
    files: [],
    conflicts: [],
  } as SessionGitActivity;
}

describe("логические потоки изменений", () => {
  it("изменения человека не приписываются агенту (§6.5)", () => {
    const picture = buildChangePicture({
      git: git({ unstaged: ["auth/session.ts", "мой-файл.md"], untracked: ["заметки/план.txt"] }),
      activity: activity([
        {
          event_id: "e1",
          occurred_at: "2026-12-28T10:00:00Z",
          run_id: "run-1",
          operation: "commit",
          result: "success",
          files: ["src/sync.rs"],
        },
      ]),
      agentNames: { "run-1": "Исправление синхронизации" },
    });

    const user = userStream(picture)!;
    expect(user.title).toBe("Мои изменения");
    expect(user.files.map((file) => file.path)).toEqual(["auth/session.ts", "мой-файл.md", "заметки/план.txt"]);
    // Агентский поток — только то, что агент действительно трогал.
    const agent = picture.streams.find((stream) => stream.origin === "agent")!;
    expect(agent.title).toBe("Исправление синхронизации");
    expect(agent.files.map((file) => file.path)).toEqual([]);
  });

  it("изменения агента собираются в его поток по событиям git", () => {
    const picture = buildChangePicture({
      git: git({ unstaged: ["auth/session.ts", "src/sync.rs"] }),
      activity: activity([
        {
          event_id: "e1",
          occurred_at: "2026-12-28T10:00:00Z",
          run_id: "run-1",
          operation: "commit",
          result: "success",
          files: ["src/sync.rs"],
        },
      ]),
      agentNames: { "run-1": "Правка синхронизации" },
    });

    const agent = picture.streams.find((stream) => stream.id === "run:run-1")!;
    expect(agent.files.map((file) => file.path)).toEqual(["src/sync.rs"]);
    expect(agent.files[0]!.attribution).toBe("agent");

    // §5.4 и §6.5: файл, который агент трогал, но который сейчас изменён в
    // рабочей копии, нельзя молча приписать агенту. Он виден и человеку —
    // с честной пометкой, что принадлежность не подтверждена.
    const user = userStream(picture)!;
    const shared = user.files.find((file) => file.path === "src/sync.rs")!;
    expect(shared.attribution).toBe("uncertain");
    expect(user.files.find((file) => file.path === "auth/session.ts")!.attribution).toBe("user");
  });

  it("несколько агентов — несколько потоков (§3.2)", () => {
    const picture = buildChangePicture({
      git: git({ unstaged: ["a.ts", "b.ts", "c.ts"] }),
      activity: activity([
        { event_id: "e1", occurred_at: "x", run_id: "run-1", operation: "commit", result: "success", files: ["a.ts"] },
        { event_id: "e2", occurred_at: "x", run_id: "run-2", operation: "commit", result: "success", files: ["b.ts"] },
      ]),
      agentNames: { "run-1": "Бэкенд", "run-2": "Тесты" },
    });
    expect(picture.streams.map((stream) => stream.title)).toEqual(["Мои изменения", "Бэкенд", "Тесты"]);
  });

  it("общий файл — это пересечение, а не конфликт (§6.3)", () => {
    const picture = buildChangePicture({
      git: git({ unstaged: ["общий.ts", "только-агенту.ts"] }),
      activity: activity([
        { event_id: "e1", occurred_at: "x", run_id: "run-1", operation: "commit", result: "success", files: ["общий.ts"] },
      ]),
      agentNames: { "run-1": "Агент" },
    });
    expect(picture.overlaps.map((overlap) => overlap.path)).toEqual(["общий.ts"]);
    expect(picture.overlaps[0]!.streams).toEqual(["user", "run:run-1"]);
    // Пересечение не делает поток конфликтным.
    const agent = picture.streams.find((stream) => stream.id === "run:run-1")!;
    expect(agent.state).toBe("needs-review");
    expect(agent.conflicts).toEqual([]);
  });

  it("настоящий конфликт git отличается от пересечения (§6.3)", () => {
    const picture = buildChangePicture({
      git: git({ unstaged: ["x.ts"], conflicted: ["x.ts"] }),
      activity: activity([
        { event_id: "e1", occurred_at: "x", run_id: "run-1", operation: "merge", result: "conflict", files: ["x.ts"] },
      ]),
      agentNames: { "run-1": "Агент" },
    });
    const agent = picture.streams.find((stream) => stream.id === "run:run-1")!;
    expect(agent.state).toBe("conflicted");
    expect(agent.conflicts).toEqual(["x.ts"]);
  });

  it("без git и без агентов картина пустая, но честная", () => {
    const picture = buildChangePicture({ git: git({ clean: true }), activity: undefined });
    expect(picture.streams).toHaveLength(1);
    expect(picture.streams[0]!.title).toBe("Мои изменения");
    expect(picture.streams[0]!.files).toEqual([]);
    expect(picture.streams[0]!.state).toBe("integrated");
    expect(totalFiles(picture)).toBe(0);
    expect(picture.overlaps).toEqual([]);
  });

  it("кириллица в путях не ломает потоки", () => {
    const picture = buildChangePicture({
      git: git({ unstaged: ["документация.md"], untracked: ["заметки/план.txt"] }),
    });
    expect(userStream(picture)!.files.map((file) => file.path)).toEqual(["документация.md", "заметки/план.txt"]);
    expect(totalFiles(picture)).toBe(2);
  });
});
