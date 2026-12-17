import { describe, expect, it } from "vitest";

import { foldDelegationNodes, type RunEventLike } from "./runTree";

const ev = (event_type: string, data: Record<string, unknown>): RunEventLike => ({ event_type, data });

describe("foldDelegationNodes (P-03)", () => {
  it("складывает события делегирования в узлы с серверными статусами", () => {
    const nodes = foldDelegationNodes([
      ev("delegation.started", { child_run_id: "run-child-1", agent_id: "agent-b", ordinal: 1 }),
      ev("delegation.started", { child_run_id: "run-child-2", agent_id: "agent-c", ordinal: 2 }),
      ev("delegation.completed", {
        child_run_id: "run-child-1",
        child_status: "completed",
        turns: 3,
        verdict: "accepted",
      }),
      ev("delegation.failed", { child_run_id: "run-child-2", error: "tool denied" }),
    ]);
    expect(nodes).toEqual([
      {
        childRunId: "run-child-1",
        agentId: "agent-b",
        ordinal: 1,
        status: "completed",
        turns: 3,
        verdict: "accepted",
      },
      {
        childRunId: "run-child-2",
        agentId: "agent-c",
        ordinal: 2,
        status: "failed",
        error: "tool denied",
      },
    ]);
  });

  it("plan-задачи привязаны к дочернему Run через task_id (rework возобновляет узел)", () => {
    const nodes = foldDelegationNodes([
      ev("plan.task.started", { task_id: "pt-1", agent_id: "agent-b", round: 1, child_run_id: "run-x" }),
      ev("plan.task.rejected", { task_id: "pt-1", round: 1 }),
      ev("plan.task.completed", { task_id: "pt-1", child_status: "turn_limit", turns: 5, round: 2 }),
    ]);
    expect(nodes).toHaveLength(1);
    expect(nodes[0]).toMatchObject({
      childRunId: "run-x",
      taskId: "pt-1",
      status: "incomplete",
      turns: 5,
      round: 2,
    });
  });

  it("принудительный финал по лимиту политики не считается выполнением", () => {
    const nodes = foldDelegationNodes([
      ev("delegation.started", { child_run_id: "run-y", agent_id: "a" }),
      ev("delegation.completed", { child_run_id: "run-y", child_status: "budget_limit" }),
    ]);
    expect(nodes[0]?.status).toBe("incomplete");
  });

  it("игнорирует посторонние события и события без дочернего рана", () => {
    expect(
      foldDelegationNodes([
        ev("model.text_delta", { text: "…" }),
        ev("delegation.completed", { turns: 1 }),
      ]),
    ).toEqual([]);
  });
});
