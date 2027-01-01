import { describe, expect, it } from "vitest";

import { parseWindowRoute } from "./windowRoute";

describe("parseWindowRoute", () => {
  it("main window stays the main app", () => {
    expect(parseWindowRoute("main", null)).toEqual({ kind: "main" });
    expect(parseWindowRoute("main", { kind: "review", artifactId: "a1" })).toEqual({ kind: "main" });
  });

  it("review window takes the artifact id from the payload", () => {
    expect(parseWindowRoute("review-a1", { kind: "review", artifactId: "a1", title: "Отчёт" })).toEqual({
      kind: "review",
      artifactId: "a1",
      title: "Отчёт",
    });
  });

  it("review window falls back to the label suffix without a payload", () => {
    expect(parseWindowRoute("review-a1", null)).toEqual({
      kind: "review",
      artifactId: "a1",
      title: undefined,
    });
  });

  it("storage window carries the place to open", () => {
    expect(
      parseWindowRoute("storage", {
        kind: "storage",
        project: "omni",
        area: "workspace",
        path: "reports",
      }),
    ).toEqual({ kind: "storage", project: "omni", area: "workspace", path: "reports" });
  });

  it("storage window drops unknown areas and missing payload fields", () => {
    expect(parseWindowRoute("storage", { kind: "storage", area: "scratch" })).toEqual({
      kind: "storage",
      project: undefined,
      area: undefined,
      path: undefined,
    });
    expect(parseWindowRoute("storage", null)).toEqual({
      kind: "storage",
      project: undefined,
      area: undefined,
      path: undefined,
    });
  });

  it("run window takes the run id from the payload", () => {
    expect(parseWindowRoute("run-r9", { kind: "run", entityId: "r9", title: "Сводка" })).toEqual({
      kind: "run",
      runId: "r9",
      title: "Сводка",
    });
  });

  it("run window falls back to the label suffix without a payload", () => {
    expect(parseWindowRoute("run-r9", null)).toEqual({ kind: "run", runId: "r9", title: undefined });
  });

  it("session window carries the tab and the dialog from the payload", () => {
    expect(parseWindowRoute("session-s7", { kind: "session", entityId: "s7", tab: "dialog", dialogId: "d3" })).toEqual({
      kind: "session",
      sessionId: "s7",
      tab: "dialog",
      dialogId: "d3",
    });
  });

  it("session window drops unknown tabs", () => {
    expect(parseWindowRoute("session-s7", { kind: "session", entityId: "s7", tab: "scratch" })).toEqual({
      kind: "session",
      sessionId: "s7",
      tab: undefined,
      dialogId: undefined,
    });
  });

  it("session window falls back to the label suffix without a payload", () => {
    expect(parseWindowRoute("session-s7", null)).toEqual({
      kind: "session",
      sessionId: "s7",
      tab: undefined,
      dialogId: undefined,
    });
  });

  it("intentional duplicates keep the entity from the payload, not the label (§4.6)", () => {
    // force_new добавляет к метке суффикс «-2»: суффикс не часть id сущности.
    expect(parseWindowRoute("session-s7-2", { kind: "session", entityId: "s7" })).toEqual({
      kind: "session",
      sessionId: "s7",
      tab: undefined,
      dialogId: undefined,
    });
    expect(parseWindowRoute("run-r9-3", { kind: "run", entityId: "r9" })).toEqual({
      kind: "run",
      runId: "r9",
      title: undefined,
    });
  });

  it("monitor window is role-only", () => {
    expect(parseWindowRoute("monitor", { kind: "monitor" })).toEqual({ kind: "monitor" });
    expect(parseWindowRoute("monitor", null)).toEqual({ kind: "monitor" });
  });
});
