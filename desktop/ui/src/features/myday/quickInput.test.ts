import { describe, expect, it } from "vitest";

import { buildCreateTaskCmd, parseQuickTask } from "./quickInput";

// 6 Dec 2026 — воскресенье.
const NOW = new Date(2026, 11, 6, 14, 30);

function iso(y: number, m: number, d: number, h = 18, min = 0): string {
  return new Date(y, m, d, h, min, 0, 0).toISOString();
}

describe("parseQuickTask", () => {
  it("keeps plain text as the title", () => {
    const parsed = parseQuickTask("Write the quarterly summary", NOW);
    expect(parsed.title).toBe("Write the quarterly summary");
    expect(parsed.dueAt).toBeUndefined();
    expect(parsed.projectTag).toBeUndefined();
    expect(parsed.tokens).toEqual([]);
  });

  it("recognises tomorrow, time, project, priority and estimate", () => {
    const parsed = parseQuickTask("Send report tomorrow at 15:00 #reporting !high ~30m", NOW);
    expect(parsed.title).toBe("Send report");
    expect(parsed.dueAt).toBe(iso(2026, 11, 7, 15, 0));
    expect(parsed.projectTag).toBe("reporting");
    expect(parsed.priority).toBe("high");
    expect(parsed.estimateMinutes).toBe(30);
    expect(parsed.tokens.map((t) => t.kind).sort()).toEqual(
      ["due", "estimate", "priority", "project", "time"].sort(),
    );
  });

  it("recognises Russian date words", () => {
    const parsed = parseQuickTask("созвон завтра в 12:00", NOW);
    expect(parsed.title).toBe("созвон");
    expect(parsed.dueAt).toBe(iso(2026, 11, 7, 12, 0));
  });

  it("resolves weekdays to the next occurrence", () => {
    const parsed = parseQuickTask("Review budget by Friday", NOW);
    expect(parsed.title).toBe("Review budget");
    expect(parsed.dueAt).toBe(iso(2026, 11, 11)); // пт 11 Dec, 18:00
  });

  it("resolves relative days and defaults to 18:00", () => {
    expect(parseQuickTask("Pay rent in 3 days", NOW).dueAt).toBe(iso(2026, 11, 9));
    expect(parseQuickTask("Plan next week", NOW).title).toBe("Plan");
    expect(parseQuickTask("Plan next week", NOW).dueAt).toBe(iso(2026, 11, 13));
    expect(parseQuickTask("Сделать сегодня", NOW).dueAt).toBe(iso(2026, 11, 6));
  });

  it("keeps weekday-today as today", () => {
    expect(parseQuickTask("Report Sunday", NOW).dueAt).toBe(iso(2026, 11, 6));
  });

  it("parses a bare time as today", () => {
    const parsed = parseQuickTask("Call the studio 20:30", NOW);
    expect(parsed.title).toBe("Call the studio");
    expect(parsed.dueAt).toBe(iso(2026, 11, 6, 20, 30));
  });

  it("parses priority marks", () => {
    expect(parseQuickTask("!! fix server", NOW).priority).toBe("high");
    expect(parseQuickTask("!!! fix server", NOW).priority).toBe("critical");
    expect(parseQuickTask("Water plants !low", NOW).priority).toBe("low");
  });

  it("parses estimates in compact and Russian forms", () => {
    expect(parseQuickTask("Gym ~1.5h", NOW).estimateMinutes).toBe(90);
    expect(parseQuickTask("Разбор почты ~30мин", NOW).estimateMinutes).toBe(30);
    expect(parseQuickTask("Deep work ~2h", NOW).estimateMinutes).toBe(120);
  });

  it("collects mentions", () => {
    const parsed = parseQuickTask("Sync with @anna and @boris tomorrow", NOW);
    expect(parsed.mentions).toEqual(["anna", "boris"]);
    expect(parsed.title).toBe("Sync with and");
  });

  it("returns an empty title for token-only input", () => {
    const parsed = parseQuickTask("#proj !! ~30m", NOW);
    expect(parsed.title).toBe("");
    expect(parsed.projectTag).toBe("proj");
    expect(parsed.priority).toBe("high");
    expect(parsed.estimateMinutes).toBe(30);
  });

  it("leaves unknown #tags out of the title", () => {
    const parsed = parseQuickTask("Refine deck #marketing", NOW);
    expect(parsed.title).toBe("Refine deck");
    expect(parsed.projectTag).toBe("marketing");
  });
});

describe("buildCreateTaskCmd", () => {
  it("maps parsed fields onto the command contract", () => {
    const parsed = parseQuickTask("Send report tomorrow #reporting ~30m", NOW);
    const cmd = buildCreateTaskCmd(parsed, "proj-7", { source_inbox_item_id: "inbox-3" });
    expect(cmd.text).toBe("Send report");
    expect(cmd.due_at).toBe(iso(2026, 11, 7));
    expect(cmd.project_id).toBe("proj-7");
    expect(cmd.estimate_minutes).toBe(30);
    expect(cmd.source_inbox_item_id).toBe("inbox-3");
    expect(cmd.scheduled_at).toBeUndefined();
  });

  it("omits absent fields", () => {
    const cmd = buildCreateTaskCmd(parseQuickTask("Plain task", NOW));
    expect(cmd).toEqual({ text: "Plain task" });
  });

  it("carries parsed priority in the create command", () => {
    const cmd = buildCreateTaskCmd(parseQuickTask("!! fix server", NOW));
    expect(cmd.priority).toBe("high");
  });
});
