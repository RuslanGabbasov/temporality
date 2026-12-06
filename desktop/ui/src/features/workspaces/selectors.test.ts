import { describe, expect, it } from "vitest";

import type { Goal, Task, Workspace } from "../../api/types";
import {
  computeWorkspaceProgress,
  kanbanColumns,
  roleInWorkspace,
  stagesProgress,
  summarizeWorkspace,
  timelineBuckets,
} from "./selectors";
import type { WorkspaceBundle } from "./types";

const FROM = new Date(2026, 11, 7);
const TO = new Date(2026, 11, 11);

function workspace(overrides: Partial<Workspace> = {}): Workspace {
  return {
    id: "ws-1",
    name: "Q4 Planning",
    purpose: "Подготовить план на квартал",
    expected_outcome: "Согласованный план",
    members: [
      { person_id: "person-1", role: "owner", display_name: "Руслан" },
      { person_id: "person-2", role: "member" },
    ],
    goal_ids: [],
    task_ids: [],
    project_ids: [],
    agent_ids: ["agent-1"],
    artifact_ids: [],
    created_at: "2026-12-01T00:00:00Z",
    updated_at: "2026-12-06T00:00:00Z",
    ...overrides,
  };
}

function task(overrides: Partial<Task> = {}): Task {
  return {
    id: "task-1",
    title: "Task",
    status: "planned",
    priority: "normal",
    workspace_ids: ["ws-1"],
    created_at: "2026-12-01T00:00:00Z",
    updated_at: "2026-12-06T00:00:00Z",
    ...overrides,
  };
}

function goal(overrides: Partial<Goal> = {}): Goal {
  return {
    id: "goal-1",
    workspace_id: "ws-1",
    title: "Goal",
    status: "active",
    updated_at: "2026-12-06T00:00:00Z",
    ...overrides,
  };
}

const bundle: WorkspaceBundle = {
  workspace: workspace(),
  stages: [],
  decisions: [],
  discussions: [],
  dependencies: [],
};

describe("computeWorkspaceProgress", () => {
  it("computes done ratio from tasks", () => {
    const tasks = [
      task({ status: "completed" }),
      task({ status: "completed" }),
      task({ status: "in_progress" }),
      task({ status: "cancelled" }),
    ];
    expect(computeWorkspaceProgress(workspace(), tasks)).toBeCloseTo(0.75);
  });

  it("falls back to goals progress, then workspace progress", () => {
    expect(
      computeWorkspaceProgress(workspace(), [], [goal({ progress: 0.5 }), goal({ progress: 1 })]),
    ).toBeCloseTo(0.75);
    expect(computeWorkspaceProgress(workspace({ progress: 0.3 }), [])).toBeCloseTo(0.3);
  });
});

describe("roleInWorkspace", () => {
  it("returns the member role", () => {
    expect(roleInWorkspace(workspace(), "person-1")).toBe("owner");
    expect(roleInWorkspace(workspace(), "person-x")).toBeUndefined();
  });
});

describe("summarizeWorkspace", () => {
  it("counts tasks, goals at risk, members and agents", () => {
    const summary = summarizeWorkspace(
      bundle,
      [task({ status: "completed" }), task({ status: "in_progress" })],
      [goal({ status: "at_risk" })],
    );
    expect(summary).toMatchObject({
      tasksTotal: 2,
      tasksDone: 1,
      goalsAtRisk: 1,
      membersCount: 2,
      agentsCount: 1,
    });
    expect(summary.progress).toBeCloseTo(0.5);
  });
});

describe("kanbanColumns", () => {
  it("groups tasks by status, skipping empty and cancelled columns", () => {
    const columns = kanbanColumns([
      task({ id: "a", status: "inbox" }),
      task({ id: "b", status: "delegated" }),
      task({ id: "c", status: "delegated" }),
      task({ id: "d", status: "cancelled" }),
    ]);
    expect(columns.map((c) => c.key)).toEqual(["inbox", "delegated"]);
    expect(columns[1].tasks.map((t) => t.id)).toEqual(["b", "c"]);
  });
});

describe("timelineBuckets", () => {
  it("buckets tasks by day using scheduled_at or due_at", () => {
    const buckets = timelineBuckets(
      [
        task({ id: "a", scheduled_at: new Date(2026, 11, 8, 10).toISOString() }),
        task({ id: "b", due_at: new Date(2026, 11, 8, 18).toISOString() }),
        task({ id: "c", due_at: new Date(2026, 11, 10, 9).toISOString() }),
        task({ id: "no-dates" }),
      ],
      FROM,
      TO,
      "day",
    );
    expect(buckets).toHaveLength(4);
    expect(buckets[1].tasks.map((t) => t.id).sort()).toEqual(["a", "b"]);
    expect(buckets[3].tasks.map((t) => t.id)).toEqual(["c"]);
    expect(buckets[0].tasks).toHaveLength(0);
  });

  it("buckets by week", () => {
    const buckets = timelineBuckets(
      [
        task({ id: "a", due_at: new Date(2026, 11, 8, 10).toISOString() }),
        task({ id: "b", due_at: new Date(2026, 11, 10, 10).toISOString() }),
      ],
      new Date(2026, 11, 7),
      new Date(2026, 11, 14),
      "week",
    );
    expect(buckets).toHaveLength(1);
    expect(buckets[0].tasks).toHaveLength(2);
  });
});

describe("stagesProgress", () => {
  it("computes done share of stages", () => {
    expect(
      stagesProgress([
        { id: "s1", title: "A", status: "done" },
        { id: "s2", title: "B", status: "active" },
        { id: "s3", title: "C", status: "upcoming" },
      ]),
    ).toBeCloseTo(1 / 3);
    expect(stagesProgress([])).toBe(0);
  });
});
