import { describe, expect, it } from "vitest";

import type { PlanningSuggestion } from "../../api/types";
import {
  initialSuggestionsState,
  suggestionFingerprint,
  suggestionsReducer,
} from "./suggestions";

function suggestion(id: string): PlanningSuggestion {
  return {
    id,
    kind: "change_priority",
    summary: `Suggestion ${id}`,
    target_ids: ["task-1"],
    requires_authority: false,
  };
}

describe("suggestionsReducer", () => {
  it("loads suggestions into the active list", () => {
    const state = suggestionsReducer(initialSuggestionsState, {
      type: "load",
      suggestions: [suggestion("s1"), suggestion("s2")],
    });
    expect(state.active.map((s) => s.id)).toEqual(["s1", "s2"]);
  });

  it("accepts and dismisses exactly once", () => {
    let state = suggestionsReducer(initialSuggestionsState, {
      type: "load",
      suggestions: [suggestion("s1"), suggestion("s2")],
    });
    state = suggestionsReducer(state, { type: "accept", id: "s1" });
    state = suggestionsReducer(state, { type: "accept", id: "s1" });
    state = suggestionsReducer(state, { type: "dismiss", id: "s2" });
    state = suggestionsReducer(state, { type: "dismiss", id: "s2" });

    expect(state.active).toEqual([]);
    expect(state.accepted).toEqual(["s1"]);
    expect(state.dismissed).toEqual(["s2"]);
  });

  it("does not resurrect handled suggestions on reload", () => {
    let state = suggestionsReducer(initialSuggestionsState, {
      type: "load",
      suggestions: [suggestion("s1")],
    });
    state = suggestionsReducer(state, { type: "dismiss", id: "s1" });
    state = suggestionsReducer(state, {
      type: "load",
      suggestions: [suggestion("s1"), suggestion("s2")],
    });
    expect(state.active.map((s) => s.id)).toEqual(["s2"]);
  });
});

describe("suggestionsReducer: ненавязчивость (§14.5)", () => {
  it("отпечаток не зависит от порядка target_ids", () => {
    expect(suggestionFingerprint({ kind: "k", target_ids: ["b", "a"] })).toBe("k:a,b");
    expect(suggestionFingerprint({ kind: "k", target_ids: ["a", "b"] })).toBe("k:a,b");
  });

  it("snooze прячет предложение до истечения паузы, затем возвращает", () => {
    let state = suggestionsReducer(initialSuggestionsState, {
      type: "load",
      suggestions: [suggestion("s1")],
      at: "2026-01-05T09:00:00.000Z",
    });
    state = suggestionsReducer(state, {
      type: "snooze",
      id: "s1",
      until: "2026-01-06T09:00:00.000Z",
    });
    expect(state.active).toEqual([]);
    expect(state.snoozed).toEqual([{ id: "s1", until: "2026-01-06T09:00:00.000Z" }]);

    state = suggestionsReducer(state, {
      type: "load",
      suggestions: [suggestion("s1")],
      at: "2026-01-06T08:00:00.000Z",
    });
    expect(state.active).toEqual([]);

    state = suggestionsReducer(state, {
      type: "load",
      suggestions: [suggestion("s1")],
      at: "2026-01-06T09:00:00.000Z",
    });
    expect(state.active.map((s) => s.id)).toEqual(["s1"]);
  });

  it("suppress подавляет повторы того же предложения по отпечатку", () => {
    const fingerprint = suggestionFingerprint({ kind: "change_priority", target_ids: ["task-1"] });
    let state = suggestionsReducer(initialSuggestionsState, {
      type: "load",
      suggestions: [suggestion("s1")],
    });
    state = suggestionsReducer(state, { type: "suppress", id: "s1", fingerprint });
    expect(state.active).toEqual([]);
    expect(state.suppressed).toEqual([fingerprint]);

    state = suggestionsReducer(state, {
      type: "load",
      suggestions: [suggestion("s1"), suggestion("s-new")],
    });
    expect(state.active).toEqual([]);
  });

  it("accept снимает отложение и не дублирует записи", () => {
    let state = suggestionsReducer(initialSuggestionsState, {
      type: "load",
      suggestions: [suggestion("s1")],
    });
    state = suggestionsReducer(state, {
      type: "snooze",
      id: "s1",
      until: "2026-01-06T09:00:00.000Z",
    });
    state = suggestionsReducer(state, { type: "accept", id: "s1" });
    state = suggestionsReducer(state, { type: "accept", id: "s1" });
    expect(state.snoozed).toEqual([]);
    expect(state.accepted).toEqual(["s1"]);

    state = suggestionsReducer(state, {
      type: "load",
      suggestions: [suggestion("s1")],
      at: "2026-01-10T09:00:00.000Z",
    });
    expect(state.active).toEqual([]);
  });
});
