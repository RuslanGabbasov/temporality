import { describe, expect, it } from "vitest";

import type { DialogMessage } from "../../api/types";
import { buildPlanView } from "./planView";

function event(id: string, name: string, data: Record<string, unknown>): DialogMessage {
  return {
    id,
    role: "system",
    content: "",
    created_at: "2026-12-10T10:00:00.000Z",
    done: true,
    attachment_ids: [],
    linked_task_ids: [],
    kind: "plan",
    event: name,
    data,
  };
}

describe("buildPlanView", () => {
  it("без событий плана — null", () => {
    expect(buildPlanView([])).toBeNull();
  });

  it("собирает задачи плана, их состояния и прогресс", () => {
    const view = buildPlanView([
      event("e1", "plan.started", {
        operation_id: "p1",
        goal: "Подготовить релиз",
        tasks: [
          { id: "t1", agent_id: "agent-a", depends_on: [] },
          { id: "t2", agent_id: "agent-b", depends_on: ["t1"] },
          { id: "t3", agent_id: "agent-b", depends_on: [] },
        ],
      }),
      event("e2", "plan.task.started", { operation_id: "p1", task_id: "t1" }),
      event("e3", "plan.task.completed", { operation_id: "p1", task_id: "t1" }),
      event("e4", "plan.task.started", { operation_id: "p1", task_id: "t2" }),
      event("e5", "plan.task.failed", { operation_id: "p1", task_id: "t2" }),
      event("e6", "plan.task.skipped", { operation_id: "p1", task_id: "t3", reason: "upstream" }),
    ]);
    expect(view).not.toBeNull();
    expect(view!.goal).toBe("Подготовить релиз");
    expect(view!.total).toBe(3);
    expect(view!.done).toBe(1);
    expect(view!.tasks.map((task) => task.state)).toEqual(["done", "failed", "skipped"]);
    expect(view!.tasks[0]!.agentId).toBe("agent-a");
  });

  it("дополнительные события без plan.started тоже строят план", () => {
    const view = buildPlanView([event("e1", "plan.task.rejected", { task_id: "t9" })]);
    expect(view!.tasks).toEqual([{ id: "t9", agentId: undefined, state: "rework" }]);
  });
});
