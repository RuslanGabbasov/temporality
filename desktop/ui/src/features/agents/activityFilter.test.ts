import { describe, expect, it } from "vitest";

import type { AgentActivity, AgentTask } from "../../api/types";
import {
  collectAttention,
  filterSignificant,
  isSignificantActivity,
  latestSignificant,
} from "./activityFilter";

function activity(overrides: Partial<AgentActivity> = {}): AgentActivity {
  return {
    agent_id: "agent-1",
    agent_task_id: "at-1",
    occurred_at: "2026-12-06T10:00:00Z",
    kind: "stage",
    summary: "Переход к этапу анализа",
    ...overrides,
  };
}

function task(overrides: Partial<AgentTask> = {}): AgentTask {
  return {
    id: "at-1",
    agent_id: "agent-1",
    title: "Summarize meeting notes",
    status: "running",
    artifact_ids: [],
    created_at: "2026-12-06T08:00:00Z",
    updated_at: "2026-12-06T10:00:00Z",
    ...overrides,
  };
}

describe("isSignificantActivity (§6.3)", () => {
  it("keeps user-meaningful events", () => {
    for (const kind of ["started", "stage", "blocked", "help_requested", "artifact", "completed", "failed"]) {
      expect(isSignificantActivity(activity({ kind }))).toBe(true);
    }
  });

  it("filters technical noise events", () => {
    expect(isSignificantActivity(activity({ kind: "tool_call", summary: "tool call" }))).toBe(false);
    expect(isSignificantActivity(activity({ kind: "heartbeat" }))).toBe(false);
    expect(isSignificantActivity(activity({ kind: "unknown", summary: "retrying attempt 3" }))).toBe(
      false,
    );
    expect(
      isSignificantActivity(activity({ kind: "unknown", summary: "prompt tokens 1240 / context window 80%" })),
    ).toBe(false);
  });

  it("keeps unknown kinds when the summary is meaningful", () => {
    expect(isSignificantActivity(activity({ kind: "note", summary: "Согласован план работ" }))).toBe(
      true,
    );
  });
});

describe("filterSignificant / latestSignificant", () => {
  const events = [
    activity({ kind: "tool_call", summary: "tool_call", occurred_at: "2026-12-06T10:05:00Z" }),
    activity({ kind: "artifact", summary: "Черновик готов", occurred_at: "2026-12-06T10:04:00Z" }),
    activity({ kind: "blocked", summary: "Жду доступ", occurred_at: "2026-12-06T10:03:00Z" }),
  ];

  it("filters noise preserving order", () => {
    expect(filterSignificant(events).map((e) => e.kind)).toEqual(["artifact", "blocked"]);
  });

  it("sorts latest first and limits", () => {
    const latest = latestSignificant(events, 1);
    expect(latest).toHaveLength(1);
    expect(latest[0].kind).toBe("artifact");
  });
});

describe("collectAttention", () => {
  it("extracts blocked tasks and help requests", () => {
    const tasks = [
      task({ id: "at-1", status: "blocked", blocked_reason: "нет доступа к finance/q4" }),
      task({ id: "at-2", status: "running" }),
    ];
    const events = [
      activity({ kind: "help_requested", summary: "Нужен контекст по бюджету", agent_task_id: "at-2" }),
      activity({ kind: "stage", summary: "этап" }),
    ];
    const items = collectAttention(tasks, events);
    expect(items.map((i) => i.kind).sort()).toEqual(["blocked", "help_requested"]);
    expect(items.some((i) => i.summary.includes("finance/q4"))).toBe(true);
  });

  it("includes failed tasks", () => {
    const items = collectAttention([task({ status: "failed" })], []);
    expect(items[0].kind).toBe("failed");
  });
});
