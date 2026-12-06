import { describe, expect, it } from "vitest";

import type { AgentTask, Artifact, Goal, Task } from "../../api/types";
import {
  buildTeamWaiting,
  groupTeamWaiting,
  teamWaitingCount,
} from "./teamWaiting";
import type { WorkspaceBundle } from "./types";

const NOW = new Date("2026-12-06T12:00:00Z");

const bundle: WorkspaceBundle = {
  workspace: {
    id: "ws-1",
    name: "Q4 Planning",
    members: [],
    goal_ids: [],
    task_ids: [],
    project_ids: [],
    agent_ids: [],
    artifact_ids: [],
    created_at: "2026-12-01T00:00:00Z",
    updated_at: "2026-12-06T00:00:00Z",
  },
  budget: { limit_usd: 100, used_usd: 50 },
  stages: [],
  decisions: [],
  discussions: [],
  dependencies: [],
};

function task(overrides: Partial<Task> = {}): Task {
  return {
    id: "task-1",
    title: "Task",
    status: "planned",
    priority: "normal",
    workspace_ids: ["ws-1"],
    created_at: "2026-12-01T00:00:00Z",
    updated_at: "2026-12-06T10:00:00Z",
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

function agentTask(overrides: Partial<AgentTask> = {}): AgentTask {
  return {
    id: "at-1",
    agent_id: "agent-1",
    title: "Agent task",
    status: "running",
    artifact_ids: [],
    created_at: "2026-12-01T00:00:00Z",
    updated_at: "2026-12-06T10:00:00Z",
    ...overrides,
  };
}

function artifact(overrides: Partial<Artifact> = {}): Artifact {
  return {
    id: "art-1",
    kind: "report",
    title: "Report",
    created_at: "2026-12-06T09:00:00Z",
    current_version: "v1",
    versions: [],
    review_state: "pending",
    workspace_id: "ws-1",
    ...overrides,
  };
}

const empty = { bundles: [bundle], goals: [], tasks: [], agentTasks: [], artifacts: [] };

describe("buildTeamWaiting (§5.3)", () => {
  it("collects goals at risk and missed", () => {
    const items = buildTeamWaiting(
      {
        ...empty,
        goals: [
          goal({ id: "g1", status: "at_risk", due_at: "2026-12-07T00:00:00Z" }),
          goal({ id: "g2", status: "missed", due_at: "2026-12-01T00:00:00Z" }),
          goal({ id: "g3", status: "active" }),
        ],
      },
      NOW,
    );
    expect(items.map((i) => i.id)).toEqual(["goal:g2", "goal:g1"]);
    expect(items[0].urgency).toBe("overdue");
    expect(items[1].urgency).toBe("due_soon");
  });

  it("collects stalled and overdue obligations", () => {
    const items = buildTeamWaiting(
      {
        ...empty,
        tasks: [
          task({ id: "t1", updated_at: "2026-12-01T00:00:00Z" }),
          task({ id: "t2", due_at: "2026-12-05T00:00:00Z", priority: "critical" }),
          task({ id: "t3", updated_at: "2026-12-06T11:00:00Z", due_at: "2026-12-20T00:00:00Z" }),
        ],
      },
      NOW,
    );
    expect(items.map((i) => i.id).sort()).toEqual(["task:t1", "task:t2"]);
    expect(items.find((i) => i.id === "task:t2")?.urgency).toBe("critical");
  });

  it("collects blocked agent tasks and pending artifact reviews", () => {
    const items = buildTeamWaiting(
      {
        ...empty,
        agentTasks: [
          agentTask({ id: "at-1", status: "blocked", blocked_reason: "нет доступа" }),
          agentTask({ id: "at-2", status: "failed" }),
          agentTask({ id: "at-3", status: "running" }),
        ],
        artifacts: [artifact({ id: "art-1" }), artifact({ id: "art-2", review_state: "approved" })],
      },
      NOW,
    );
    expect(items.map((i) => i.kind).sort()).toEqual([
      "agent_blocked",
      "agent_blocked",
      "artifact_review",
    ]);
    expect(items.find((i) => i.id === "agent:at-2")?.urgency).toBe("critical");
    expect(items.find((i) => i.id === "agent:at-1")?.detail).toContain("нет доступа");
  });

  it("flags budget overrun", () => {
    const over: WorkspaceBundle = {
      ...bundle,
      budget: { limit_usd: 100, used_usd: 120 },
    };
    const items = buildTeamWaiting({ ...empty, bundles: [over] }, NOW);
    expect(items).toHaveLength(1);
    expect(items[0].kind).toBe("budget_risk");
    expect(items[0].urgency).toBe("critical");
    expect(items[0].workspace_name).toBe("Q4 Planning");
  });
});

describe("groupTeamWaiting / teamWaitingCount", () => {
  it("groups by urgency with stable order", () => {
    const items = buildTeamWaiting(
      {
        ...empty,
        goals: [
          goal({ id: "g1", status: "at_risk" }),
          goal({ id: "g2", status: "missed" }),
        ],
        tasks: [task({ id: "t1", due_at: "2026-12-05T00:00:00Z", priority: "critical" })],
      },
      NOW,
    );
    const groups = groupTeamWaiting(items);
    expect(groups.map((g) => g.urgency)).toEqual(["critical", "overdue", "normal"]);
    expect(teamWaitingCount(items)).toBe(3);
  });
});
