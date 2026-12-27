import { describe, expect, it } from "vitest";

import type { AgentRun, Artifact, HITLRequestWithContext, Task, WorkSession } from "../../api/types";
import {
  changeNeedsAttention,
  collectSessionChanges,
  groupSessionChanges,
  hasSessionChanges,
} from "./sessionRestore";

const LAST_SEEN = "2026-12-25T10:00:00Z";

const session: WorkSession = {
  id: "wsess-sync",
  title: "Переработка архитектуры синхронизации",
  created_at: "2026-12-20T10:00:00Z",
  links: [
    { session_id: "wsess-sync", kind: "dialog", ref_id: "at-1", added_at: "2026-12-20T10:00:00Z" },
    { session_id: "wsess-sync", kind: "task", ref_id: "task-1", added_at: "2026-12-20T10:00:00Z" },
    { session_id: "wsess-sync", kind: "run", ref_id: "run-1", added_at: "2026-12-20T10:00:00Z" },
  ],
};

function run(patch: Partial<AgentRun> = {}): AgentRun {
  return {
    run_id: "run-1",
    title: "Починить очередь синхронизации",
    status: "completed",
    completed_at: "2026-12-26T10:00:00Z",
    ...patch,
  } as AgentRun;
}

function artifact(patch: Partial<Artifact> = {}): Artifact {
  return {
    id: "art-1",
    kind: "document",
    title: "Отчёт по синхронизации",
    created_at: "2026-12-26T09:00:00Z",
    current_version: "v1",
    versions: [],
    review_state: "pending",
    agent_task_id: "at-1",
    ...patch,
  } as Artifact;
}

function hitl(patch: Partial<HITLRequestWithContext> = {}): HITLRequestWithContext {
  return {
    state: "pending",
    request: {
      id: "hreq-1",
      requester: "agent-1",
      reason: "Какую ветку использовать?",
      effect_summary: "агент создаст ветку",
      affected_resources: [],
      risks: [],
      reviewer_summaries: [],
      risk: "R2",
      run_id: "run-1",
      created_at: "2026-12-26T08:00:00Z",
      critical: false,
    },
    ...patch,
  } as HITLRequestWithContext;
}

function task(patch: Partial<Task> = {}): Task {
  return {
    id: "task-1",
    title: "Разобрать очередь",
    status: "in_progress",
    priority: "high",
    workspace_ids: [],
    created_at: "2026-12-20T10:00:00Z",
    updated_at: "2026-12-26T07:00:00Z",
    ...patch,
  } as Task;
}

describe("изменения с момента последнего посещения (§4.1)", () => {
  it("видит завершённый цикл, новый результат и вопрос агента", () => {
    const changes = collectSessionChanges({
      session,
      lastSeenAt: LAST_SEEN,
      runs: [run()],
      artifacts: [artifact()],
      hitl: [hitl()],
      tasks: [task()],
    });
    expect(changes.map((change) => change.kind)).toContain("run_completed");
    expect(changes.map((change) => change.kind)).toContain("result_appeared");
    expect(changes.map((change) => change.kind)).toContain("human_request");
    expect(changes.map((change) => change.kind)).toContain("work_item_changed");
    // Свежее сверху.
    expect(changes[0]!.at! >= changes[changes.length - 1]!.at!).toBe(true);
  });

  it("не показывает то, что было до последнего посещения", () => {
    const changes = collectSessionChanges({
      session,
      lastSeenAt: "2026-12-27T00:00:00Z",
      runs: [run()],
      artifacts: [artifact()],
      tasks: [task()],
    });
    expect(changes).toEqual([]);
    expect(hasSessionChanges(changes)).toBe(false);
  });

  it("чужие события проекта в резюме сессии не попадают", () => {
    const foreign = run({ run_id: "run-999", title: "Чужая работа" });
    const foreignArtifact = artifact({ id: "art-999", title: "Чужой результат", agent_task_id: "at-999" });
    const changes = collectSessionChanges({
      session,
      lastSeenAt: LAST_SEEN,
      runs: [foreign],
      artifacts: [foreignArtifact],
    });
    expect(changes).toEqual([]);
  });

  it("идущая работа и блокировка видны независимо от времени", () => {
    const changes = collectSessionChanges({
      session,
      lastSeenAt: "2026-12-27T00:00:00Z",
      runs: [run({ run_id: "run-1", status: "running", completed_at: undefined, started_at: "2026-12-01T00:00:00Z" })],
    });
    expect(changes.map((change) => change.kind)).toEqual(["run_running"]);
  });

  it("принятое решение — тоже изменение, которое человек пропустил", () => {
    const decided = hitl({ state: "decided" });
    const changes = collectSessionChanges({ session, lastSeenAt: LAST_SEEN, hitl: [decided] });
    expect(changes.map((change) => change.kind)).toEqual(["decision_made"]);
  });

  it("провал запуска несёт причину", () => {
    const failed = run({ status: "failed", error: "тесты не прошли" });
    const changes = collectSessionChanges({ session, lastSeenAt: LAST_SEEN, runs: [failed] });
    expect(changes[0]!.kind).toBe("run_failed");
    expect(changes[0]!.detail).toBe("тесты не прошли");
  });

  it("пустой вход не роняет сбор", () => {
    expect(collectSessionChanges({ session })).toEqual([]);
  });
});

describe("сводка после отсутствия (§11.2)", () => {
  it("показывает действия других участников команды", () => {
    const changes = collectSessionChanges({
      session,
      lastSeenAt: LAST_SEEN,
      memberChanges: [
        {
          event_id: "ev-1",
          occurred_at: "2026-12-26T09:30:00Z",
          actor: "Борис",
          actor_id: "boris",
          type: "decision.recorded",
          text: "принял решение по ветке релиза",
        },
        // До последнего посещения — не показывается.
        {
          event_id: "ev-old",
          occurred_at: "2026-12-20T09:30:00Z",
          actor: "Борис",
          actor_id: "boris",
          type: "decision.recorded",
          text: "старое действие",
        },
      ],
    });
    expect(changes.map((change) => change.kind)).toEqual(["member_action"]);
    expect(changes[0]!.title).toBe("принял решение по ветке релиза");
    expect(changes[0]!.detail).toBe("Борис");
    // Действие коллеги — не требование внимания, а то, что произошло.
    expect(changeNeedsAttention(changes[0]!)).toBe(false);
  });

  it("показывает изменения рабочих копий, не трогая их (§11.1)", () => {
    const changes = collectSessionChanges({
      session,
      lastSeenAt: LAST_SEEN,
      repositoryChanges: [
        {
          path: "/Users/dev/Projects/backend",
          changes: [{ kind: "branch_changed", detail: "main → release" }],
        },
      ],
    });
    expect(changes.map((change) => change.kind)).toEqual(["repository_changed"]);
    expect(changes[0]!.title).toBe("/Users/dev/Projects/backend");
    expect(changes[0]!.detail).toBe("main → release");
  });

  it("собирает всё, что требует §11.2: агенты, коллеги, результаты, внимание", () => {
    const changes = collectSessionChanges({
      session,
      lastSeenAt: LAST_SEEN,
      runs: [run()],
      artifacts: [artifact()],
      hitl: [hitl()],
      tasks: [task()],
      memberChanges: [
        {
          event_id: "ev-1",
          occurred_at: "2026-12-26T09:30:00Z",
          actor: "Борис",
          actor_id: "boris",
          type: "decision.recorded",
          text: "принял решение",
        },
      ],
      repositoryChanges: [
        { path: "/repo/backend", changes: [{ kind: "new_commits", detail: "abc1234 → def5678" }] },
      ],
    });
    const kinds = changes.map((change) => change.kind);
    expect(kinds).toContain("run_completed");
    expect(kinds).toContain("result_appeared");
    expect(kinds).toContain("member_action");
    expect(kinds).toContain("repository_changed");
    // Что требует внимания — отдельной группой.
    const groups = groupSessionChanges(changes);
    expect(groups.attention.map((change) => change.kind)).toContain("human_request");
  });
});

describe("группы сводки (§4.3)", () => {
  it("отделяет то, что требует внимания, от того, что просто произошло", () => {
    const changes = collectSessionChanges({
      session,
      lastSeenAt: LAST_SEEN,
      runs: [run({ status: "failed", error: "упало" }), run({ run_id: "run-1", status: "completed" })],
      hitl: [hitl()],
    });
    const groups = groupSessionChanges(changes);
    expect(groups.attention.map((change) => change.kind)).toEqual(["run_failed", "human_request"]);
    expect(groups.happened.map((change) => change.kind)).toEqual(["run_completed"]);
    expect(changeNeedsAttention(changes.find((change) => change.kind === "human_request")!)).toBe(true);
  });
});
