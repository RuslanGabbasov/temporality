import { beforeAll, describe, expect, it } from "vitest";

import type { InboxItem, Task, TriageHint } from "../../api/types";
import { setLocale } from "../../i18n";
import {
  applyTriageAction,
  createTaskFromTriage,
  defaultInboxFilters,
  deriveTaskGrounds,
  filterInboxItems,
  formFromGrounds,
  fromLocalInputValue,
  groupHints,
  hasSufficientGrounds,
  inboxReducer,
  initialInboxState,
  queryMatches,
  sortInboxItems,
  toLocalInputValue,
  triageFormReducer,
} from "./triage";

function item(overrides: Partial<InboxItem> & { id: string }): InboxItem {
  return {
    source: { kind: "manual" },
    title: `Item ${overrides.id}`,
    received_at: "2026-12-06T09:00:00.000Z",
    state: "new",
    triage_hints: [],
    ...overrides,
  };
}

function hint(partial: Partial<TriageHint> & { kind: string }): TriageHint {
  return { value: "value", ...partial };
}

beforeAll(() => setLocale("en"));

describe("filterInboxItems", () => {
  const items = [
    item({ id: "1", source: { kind: "email" }, title: "Budget review", body: "before Friday", received_at: "2026-12-06T10:00:00.000Z" }),
    item({ id: "2", source: { kind: "meeting" }, title: "Standup notes", received_at: "2026-12-06T11:00:00.000Z" }),
    item({ id: "3", source: { kind: "email" }, title: "Newsletter", state: "processed", received_at: "2026-12-06T12:00:00.000Z" }),
    item({ id: "4", source: { kind: "note" }, title: "Budget ideas", state: "dismissed" }),
  ];

  it("hides processed and dismissed by default", () => {
    const result = filterInboxItems(items, defaultInboxFilters);
    expect(result.map((i) => i.id).sort()).toEqual(["1", "2"]);
  });

  it("filters by source", () => {
    const result = filterInboxItems(items, { ...defaultInboxFilters, source: "email", showProcessed: true });
    expect(result.map((i) => i.id).sort()).toEqual(["1", "3"]);
  });

  it("searches by title and body", () => {
    expect(queryMatches(items[0], "friday")).toBe(true);
    expect(queryMatches(items[0], "budget")).toBe(true);
    expect(queryMatches(items[1], "budget")).toBe(false);
    const result = filterInboxItems(items, { ...defaultInboxFilters, query: "budget", showProcessed: true });
    expect(result.map((i) => i.id).sort()).toEqual(["1", "4"]);
  });
});

describe("sortInboxItems", () => {
  const items = [
    item({ id: "old", received_at: "2026-12-05T09:00:00.000Z" }),
    item({ id: "new", received_at: "2026-12-06T09:00:00.000Z" }),
    item({ id: "done", state: "processed", received_at: "2026-12-07T09:00:00.000Z" }),
  ];

  it("sorts newest first and oldest first", () => {
    expect(sortInboxItems(items, "newest").map((i) => i.id)).toEqual(["done", "new", "old"]);
    expect(sortInboxItems(items, "oldest").map((i) => i.id)).toEqual(["old", "new", "done"]);
  });

  it("sorts by state attention first", () => {
    expect(sortInboxItems(items, "state").map((i) => i.id)).toEqual(["new", "old", "done"]);
  });
});

describe("groupHints", () => {
  it("groups hints by kind in stable order", () => {
    const groups = groupHints([
      hint({ kind: "duplicate", value: "inbox-1" }),
      hint({ kind: "obligation", value: "review budget" }),
      hint({ kind: "deadline", value: "Friday", due_at: "2026-12-11T18:00:00.000Z" }),
      hint({ kind: "obligation", value: "send summary" }),
    ]);
    expect(groups.map((g) => g.kind)).toEqual(["obligation", "deadline", "duplicate"]);
    expect(groups[0].label).toBe("Obligation");
    expect(groups[0].hints).toHaveLength(2);
    expect(groups[1].label).toBe("Deadline");
    expect(groups[2].label).toBe("Possible duplicate");
  });
});

describe("deriveTaskGrounds", () => {
  it("takes obligation and deadline hints as grounds", () => {
    const it_ = item({
      id: "x",
      title: "Request: budget review",
      triage_hints: [
        hint({ kind: "obligation", value: "Review budget file", confidence: 0.8 }),
        hint({ kind: "deadline", value: "Friday", due_at: "2026-12-11T18:00:00.000Z", confidence: 0.7 }),
        hint({ kind: "duplicate", value: "inbox-1" }),
      ],
    });
    const grounds = deriveTaskGrounds(it_);
    expect(grounds.title).toBe("Review budget file");
    expect(grounds.titleSource).toBe("hint");
    expect(grounds.dueAt).toBe("2026-12-11T18:00:00.000Z");
    expect(grounds.usedHints.map((h) => h.kind)).toEqual(["obligation", "deadline"]);
    expect(hasSufficientGrounds(grounds)).toBe(true);
  });

  it("falls back to the item title without hints", () => {
    const grounds = deriveTaskGrounds(item({ id: "y", title: "Manual note" }));
    expect(grounds.title).toBe("Manual note");
    expect(grounds.titleSource).toBe("item");
    expect(grounds.dueAt).toBeUndefined();
    expect(hasSufficientGrounds(grounds)).toBe(true);
  });

  it("flags insufficient grounds for empty titles", () => {
    expect(hasSufficientGrounds(deriveTaskGrounds(item({ id: "z", title: "   " })))).toBe(false);
  });
});

describe("triage form", () => {
  it("builds a form from grounds and edits fields", () => {
    const grounds = deriveTaskGrounds(
      item({
        id: "f",
        title: "Fallback",
        triage_hints: [hint({ kind: "obligation", value: "Do the thing" })],
      }),
    );
    let form = formFromGrounds(grounds);
    expect(form.title).toBe("Do the thing");

    form = triageFormReducer(form, { type: "set_title", title: "Edited" });
    form = triageFormReducer(form, { type: "set_priority", priority: "high" });
    form = triageFormReducer(form, { type: "set_agent", agentId: "agent-1" });
    expect(form).toMatchObject({ title: "Edited", priority: "high", agentId: "agent-1" });
  });

  it("round-trips datetime-local values", () => {
    const iso = "2026-12-11T18:00:00.000Z";
    const local = toLocalInputValue(iso);
    expect(local).toMatch(/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}$/);
    expect(fromLocalInputValue(local)).toBe(new Date(iso).toISOString());
    expect(fromLocalInputValue("")).toBeUndefined();
    expect(toLocalInputValue("garbage")).toBe("");
  });
});

describe("applyTriageAction / inboxReducer", () => {
  it("transitions item states", () => {
    expect(applyTriageAction("new", "process")).toBe("processed");
    expect(applyTriageAction("new", "dismiss")).toBe("dismissed");
    expect(applyTriageAction("processed", "reopen")).toBe("new");
  });

  it("applies state transitions optimistically and confirms", () => {
    let state = inboxReducer(initialInboxState, { type: "load", items: [item({ id: "i1" })] });
    state = inboxReducer(state, { type: "set_state", id: "i1", state: "processed", taskId: "task-9" });
    expect(state.items[0].state).toBe("processed");
    expect(state.items[0].extracted_task_id).toBe("task-9");
    expect(state.pendingIds).toEqual(["i1"]);

    state = inboxReducer(state, { type: "confirm", id: "i1" });
    expect(state.pendingIds).toEqual([]);
  });

  it("reverts on failure", () => {
    let state = inboxReducer(initialInboxState, { type: "load", items: [item({ id: "i1" })] });
    state = inboxReducer(state, { type: "set_state", id: "i1", state: "dismissed" });
    state = inboxReducer(state, { type: "fail", id: "i1", previousState: "new" });
    expect(state.items[0].state).toBe("new");
    expect(state.pendingIds).toEqual([]);
  });
});

describe("createTaskFromTriage", () => {
  const form = {
    title: "Send report",
    dueAt: "2026-12-07T15:00",
    priority: "high" as const,
    projectId: "proj-1",
    agentId: "agent-1",
  };

  function task(): Task {
    return {
      id: "task-1",
      title: "Send report",
      status: "inbox",
      priority: "high",
      workspace_ids: [],
      created_at: "2026-12-06T09:00:00.000Z",
      updated_at: "2026-12-06T09:00:00.000Z",
    };
  }

  it("passes priority in create_task and keeps follow-up commands", async () => {
    const calls: string[] = [];
    const invoke = async (cmd: string): Promise<unknown> => {
      calls.push(cmd);
      return cmd === "create_task" ? task() : undefined;
    };
    const outcome = await createTaskFromTriage(invoke, item({ id: "i1" }), form);
    expect(calls).toEqual(["create_task", "delegate_task", "triage_inbox_item"]);
    expect(outcome.task.id).toBe("task-1");
    expect(outcome.warnings).toEqual([]);
  });

  it("builds create_task command with priority, project and source link", async () => {
    const args: Record<string, unknown>[] = [];
    const invoke = async (_cmd: string, cmdArgs?: Record<string, unknown>): Promise<unknown> => {
      if (args.length === 0) args.push(cmdArgs ?? {});
      return task();
    };
    await createTaskFromTriage(invoke, item({ id: "i1" }), form);
    expect(args[0]).toEqual({
      cmd: {
        text: "Send report",
        project_id: "proj-1",
        due_at: new Date("2026-12-07T15:00").toISOString(),
        priority: "high",
        source_inbox_item_id: "i1",
      },
    });
  });

  it("keeps the created task when follow-up steps fail", async () => {
    const invoke = async (cmd: string): Promise<unknown> => {
      if (cmd === "create_task") return task();
      throw new Error("not implemented");
    };
    const outcome = await createTaskFromTriage(invoke, item({ id: "i1" }), form);
    expect(outcome.task.id).toBe("task-1");
    expect(outcome.warnings).toEqual(["delegation", "triage sync"]);
  });

  it("propagates create_task failure", async () => {
    const invoke = async (): Promise<unknown> => {
      throw new Error("offline");
    };
    await expect(
      createTaskFromTriage(invoke, item({ id: "i1" }), form),
    ).rejects.toThrow("offline");
  });
});
