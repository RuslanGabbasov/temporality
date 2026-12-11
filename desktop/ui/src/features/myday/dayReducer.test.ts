import { describe, expect, it } from "vitest";

import type { Task } from "../../api/types";
import { dayReducer, initialDayState } from "./dayReducer";

function task(overrides: Partial<Task> & { id: string }): Task {
  return {
    title: `Task ${overrides.id}`,
    status: "planned",
    priority: "normal",
    workspace_ids: [],
    created_at: "2026-12-06T09:00:00.000Z",
    updated_at: "2026-12-06T09:00:00.000Z",
    ...overrides,
  };
}

describe("dayReducer", () => {
  it("loads tasks", () => {
    const state = dayReducer(initialDayState, {
      type: "load",
      tasks: [task({ id: "t1" }), task({ id: "t2" })],
    });
    expect(state.tasks.map((t) => t.id)).toEqual(["t1", "t2"]);
    expect(state.pendingIds).toEqual([]);
  });

  it("adds optimistic task instantly and confirms it with the server copy", () => {
    const optimistic = task({ id: "tmp-1", title: "Quick", status: "inbox" });
    let state = dayReducer(initialDayState, { type: "add_optimistic", task: optimistic });
    expect(state.tasks[0].id).toBe("tmp-1");
    expect(state.pendingIds).toEqual(["tmp-1"]);

    state = dayReducer(state, {
      type: "confirm_add",
      tempId: "tmp-1",
      task: task({ id: "srv-9", title: "Quick", status: "inbox" }),
    });
    expect(state.tasks.map((t) => t.id)).toEqual(["srv-9"]);
    expect(state.pendingIds).toEqual([]);
  });

  it("drops optimistic task on failure", () => {
    let state = dayReducer(initialDayState, {
      type: "add_optimistic",
      task: task({ id: "tmp-2" }),
    });
    state = dayReducer(state, { type: "fail_add", tempId: "tmp-2" });
    expect(state.tasks).toEqual([]);
    expect(state.pendingIds).toEqual([]);
  });

  it("keeps pending optimistic tasks across reloads", () => {
    let state = dayReducer(initialDayState, {
      type: "add_optimistic",
      task: task({ id: "tmp-3", title: "Pending" }),
    });
    state = dayReducer(state, { type: "load", tasks: [task({ id: "srv-1" }), task({ id: "tmp-3", title: "Stale" })] });
    expect(state.tasks.map((t) => t.id).sort()).toEqual(["srv-1", "tmp-3"]);
    expect(state.tasks.find((t) => t.id === "tmp-3")?.title).toBe("Pending");
  });

  it("toggles completion without removing the task", () => {
    let state = dayReducer(initialDayState, { type: "load", tasks: [task({ id: "t1" })] });
    state = dayReducer(state, {
      type: "toggle_complete",
      taskId: "t1",
      completed: true,
      at: "2026-12-06T15:00:00.000Z",
    });
    expect(state.tasks[0].status).toBe("completed");
    expect(state.tasks[0].completed_at).toBe("2026-12-06T15:00:00.000Z");

    state = dayReducer(state, {
      type: "toggle_complete",
      taskId: "t1",
      completed: false,
      at: "2026-12-06T16:00:00.000Z",
    });
    expect(state.tasks[0].status).toBe("planned");
    expect(state.tasks[0].completed_at).toBeUndefined();
  });

  it("applies edits from the task editor in place", () => {
    let state = dayReducer(initialDayState, {
      type: "load",
      tasks: [task({ id: "t1" }), task({ id: "t2" })],
    });
    state = dayReducer(state, {
      type: "update",
      task: task({ id: "t1", title: "Новое имя", priority: "high", status: "planned" }),
    });
    expect(state.tasks.map((t) => t.id)).toEqual(["t1", "t2"]);
    expect(state.tasks[0].title).toBe("Новое имя");
    expect(state.tasks[0].priority).toBe("high");
  });

  it("removes deleted tasks from the list", () => {
    let state = dayReducer(initialDayState, {
      type: "load",
      tasks: [task({ id: "t1" }), task({ id: "t2" })],
    });
    state = dayReducer(state, { type: "remove", taskId: "t1" });
    expect(state.tasks.map((t) => t.id)).toEqual(["t2"]);
  });
});
