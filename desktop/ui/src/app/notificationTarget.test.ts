import { describe, expect, it, vi } from "vitest";

import { onDialogJump } from "../features/agents/navigation";
import { openNotificationTarget, parseNotificationTarget } from "./notificationTarget";

describe("parseNotificationTarget", () => {
  it("parses task routes with an optional question fragment", () => {
    expect(parseNotificationTarget("task://task-1")).toEqual({ taskId: "task-1" });
    expect(parseNotificationTarget("task://task-1#hreq-req-9")).toEqual({
      taskId: "task-1",
      questionId: "hreq-req-9",
    });
  });

  it("ignores unknown fragments but keeps task navigation", () => {
    expect(parseNotificationTarget("task://task-1#other")).toEqual({ taskId: "task-1" });
  });

  it("rejects non-task routes and empty ids", () => {
    expect(parseNotificationTarget("settings://notifications")).toBeNull();
    expect(parseNotificationTarget("task://")).toBeNull();
    expect(parseNotificationTarget("")).toBeNull();
  });
});

describe("openNotificationTarget", () => {
  it("jumps to the dialog for navigable routes", () => {
    const listener = vi.fn();
    const unsubscribe = onDialogJump(listener);
    expect(openNotificationTarget("task://task-1#hreq-req-9")).toBe(true);
    expect(listener).toHaveBeenCalledWith({ taskId: "task-1", questionId: "hreq-req-9" });
    unsubscribe();
  });

  it("returns false for routes it cannot navigate to", () => {
    expect(openNotificationTarget("settings://notifications")).toBe(false);
  });
});
