import { describe, expect, it } from "vitest";

import type { AgentTask, Task } from "../../api/types";
import { groupTasksForDay, isRecentCompletion, sortTasks, splitDelegated, todayLoadMinutes } from "./grouping";

const NOW = new Date(2026, 11, 6, 14, 30); // 6 Dec 2026, Sun

function task(overrides: Partial<Task> & { id: string }): Task {
  return {
    title: `Task ${overrides.id}`,
    status: "planned",
    priority: "normal",
    workspace_ids: [],
    created_at: "2026-12-01T09:00:00.000Z",
    updated_at: "2026-12-01T09:00:00.000Z",
    ...overrides,
  };
}

function iso(y: number, m: number, d: number, h = 18, min = 0): string {
  return new Date(y, m, d, h, min, 0, 0).toISOString();
}

describe("groupTasksForDay", () => {
  it("splits tasks into day groups", () => {
    const tasks = [
      task({ id: "overdue", due_at: iso(2026, 11, 5) }),
      task({ id: "due-today", due_at: iso(2026, 11, 6, 18) }),
      task({ id: "sched", scheduled_at: iso(2026, 11, 6, 9) }),
      task({ id: "free" }),
      task({ id: "later", due_at: iso(2026, 11, 20) }),
      task({ id: "delegated", status: "delegated", delegated_agent_id: "agent-1" }),
      task({ id: "done", status: "completed", completed_at: iso(2026, 11, 6, 10) }),
      task({ id: "cancelled", status: "cancelled" }),
    ];
    const groups = groupTasksForDay(tasks, NOW);

    expect(groups.overdue.map((t) => t.id)).toEqual(["overdue"]);
    expect(groups.dueToday.map((t) => t.id)).toEqual(["due-today"]);
    expect(groups.scheduledToday.map((t) => t.id)).toEqual(["sched"]);
    expect(groups.unscheduled.map((t) => t.id)).toEqual(["free"]);
    expect(groups.upcoming.map((t) => t.id)).toEqual(["later"]);
    expect(groups.delegated.map((t) => t.id)).toEqual(["delegated"]);
    expect(groups.completed.map((t) => t.id)).toEqual(["done"]);
  });

  it("keeps delegated tasks with delegated_agent_id even in planned status", () => {
    const groups = groupTasksForDay([task({ id: "d", delegated_agent_id: "agent-2" })], NOW);
    expect(groups.delegated.map((t) => t.id)).toEqual(["d"]);
    expect(groups.unscheduled).toEqual([]);
  });

  it("shows recent completions but not old ones", () => {
    const recent = task({ id: "recent", status: "completed", completed_at: iso(2026, 11, 5, 12) });
    const old = task({ id: "old", status: "completed", completed_at: iso(2026, 10, 1, 12) });
    const groups = groupTasksForDay([recent, old], NOW);
    expect(groups.completed.map((t) => t.id)).toEqual(["recent"]);
  });
});

describe("isRecentCompletion", () => {
  it("covers the completion window", () => {
    expect(isRecentCompletion(task({ id: "a", status: "completed", completed_at: iso(2026, 11, 6, 9) }), NOW)).toBe(true);
    expect(isRecentCompletion(task({ id: "b", status: "completed", completed_at: iso(2026, 9, 30, 9) }), NOW)).toBe(false);
    expect(isRecentCompletion(task({ id: "c", status: "planned" }), NOW)).toBe(false);
    expect(isRecentCompletion(task({ id: "d", status: "completed", completed_at: iso(2026, 11, 30, 9) }), NOW)).toBe(false);
  });
});

describe("sortTasks", () => {
  it("sorts by priority, then due, then creation", () => {
    const tasks = [
      task({ id: "normal-1", priority: "normal", due_at: iso(2026, 11, 8) }),
      task({ id: "high-1", priority: "high" }),
      task({ id: "critical-1", priority: "critical", due_at: iso(2026, 11, 20) }),
      task({ id: "high-2", priority: "high", due_at: iso(2026, 11, 7) }),
    ];
    expect(sortTasks(tasks).map((t) => t.id)).toEqual([
      "critical-1",
      "high-2",
      "high-1",
      "normal-1",
    ]);
  });

  it("does not mutate the input", () => {
    const tasks = [task({ id: "b", priority: "high" }), task({ id: "a", priority: "low" })];
    const sorted = sortTasks(tasks);
    expect(tasks.map((t) => t.id)).toEqual(["b", "a"]);
    expect(sorted.map((t) => t.id)).toEqual(["b", "a"]);
  });
});

describe("todayLoadMinutes", () => {
  it("sums estimates of today's obligations", () => {
    const tasks = [
      task({ id: "a", due_at: iso(2026, 11, 6, 18), estimate_minutes: 30 }),
      task({ id: "b", due_at: iso(2026, 11, 5), estimate_minutes: 45 }),
      task({ id: "c", scheduled_at: iso(2026, 11, 6, 9), estimate_minutes: 15 }),
    ];
    const groups = groupTasksForDay(tasks, NOW);
    expect(todayLoadMinutes(groups)).toBe(90);
  });
});

describe("splitDelegated", () => {
  const agentTask = (overrides: Partial<AgentTask> & { id: string }): AgentTask => ({
    agent_id: "agent-1",
    title: `Delegated ${overrides.id}`,
    status: "running",
    artifact_ids: [],
    created_at: iso(2026, 10, 1),
    updated_at: iso(2026, 11, 6, 12),
    ...overrides,
  });

  it("keeps live delegations for a week and completed ones for a day", () => {
    const items = [
      agentTask({ id: "live", updated_at: iso(2026, 11, 6, 12) }),
      agentTask({ id: "recent-blocked", status: "blocked", updated_at: iso(2026, 11, 5, 12) }),
      agentTask({ id: "stale-blocked", status: "blocked", updated_at: iso(2026, 10, 20, 12) }),
      agentTask({
        id: "fresh-done",
        status: "completed",
        completed_at: iso(2026, 11, 6, 10),
        updated_at: iso(2026, 11, 6, 10),
      }),
      agentTask({
        id: "old-done",
        status: "completed",
        completed_at: iso(2026, 10, 30, 10),
        updated_at: iso(2026, 10, 30, 10),
      }),
    ];
    const { attention, recent } = splitDelegated(items, NOW);
    expect(attention.map((task) => task.id)).toEqual(["live", "recent-blocked"]);
    expect(recent.map((task) => task.id)).toEqual(["fresh-done"]);
  });
});
