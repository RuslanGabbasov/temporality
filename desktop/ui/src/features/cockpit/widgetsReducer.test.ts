import { describe, expect, it } from "vitest";

import type { WidgetSpec, WidgetSuggestion } from "../../api/types";
import {
  initialWidgetsState,
  widgetFromSuggestion,
  widgetsReducer,
  type WidgetsState,
} from "./widgetsReducer";

function spec(id: string, overrides: Partial<WidgetSpec> = {}): WidgetSpec {
  return {
    id,
    kind: "my_day_summary",
    category: "personal",
    title: "My Day",
    position: { x: 0, y: 0, w: 4, h: 2 },
    refresh_seconds: 60,
    config: {},
    granted_capabilities: [],
    ...overrides,
  };
}

function suggestion(id: string, kind: string): WidgetSuggestion {
  return { id, widget_kind: kind, title: kind, rationale: "because" };
}

describe("widgetsReducer", () => {
  it("loads widgets and suggestions", () => {
    const state = widgetsReducer(initialWidgetsState, {
      type: "load",
      widgets: [spec("w1")],
      suggestions: [suggestion("s1", "ci_status")],
    });
    expect(state.widgets).toHaveLength(1);
    expect(state.suggestions).toHaveLength(1);
  });

  it("adds widgets and upserts by id", () => {
    let state = widgetsReducer(initialWidgetsState, { type: "add", widget: spec("w1") });
    expect(state.widgets).toHaveLength(1);
    state = widgetsReducer(state, {
      type: "add",
      widget: spec("w1", { title: "Updated", refresh_seconds: 10 }),
    });
    expect(state.widgets).toHaveLength(1);
    expect(state.widgets[0].title).toBe("Updated");
  });

  it("removes widgets", () => {
    const loaded: WidgetsState = {
      widgets: [spec("w1"), spec("w2")],
      suggestions: [],
    };
    const state = widgetsReducer(loaded, { type: "remove", widgetId: "w1" });
    expect(state.widgets.map((w) => w.id)).toEqual(["w2"]);
  });

  it("places widgets and updates refresh interval", () => {
    let state = widgetsReducer(initialWidgetsState, { type: "add", widget: spec("w1") });
    state = widgetsReducer(state, {
      type: "place",
      widgetId: "w1",
      position: { x: 4, y: 2, w: 6, h: 3 },
    });
    expect(state.widgets[0].position).toEqual({ x: 4, y: 2, w: 6, h: 3 });
    state = widgetsReducer(state, { type: "set_refresh", widgetId: "w1", refreshSeconds: 5 });
    expect(state.widgets[0].refresh_seconds).toBe(5);
  });

  it("accepting a suggestion installs the widget and clears the proposal", () => {
    const loaded: WidgetsState = {
      widgets: [],
      suggestions: [suggestion("s1", "ci_status"), suggestion("s2", "other")],
    };
    const widget = widgetFromSuggestion(loaded.suggestions[0], { category: "team" });
    const state = widgetsReducer(loaded, {
      type: "accept_suggestion",
      suggestionId: "s1",
      widget,
    });
    expect(state.widgets).toHaveLength(1);
    expect(state.suggestions.map((s) => s.id)).toEqual(["s2"]);
  });

  it("declining a suggestion leaves widgets untouched", () => {
    const loaded: WidgetsState = {
      widgets: [spec("w1")],
      suggestions: [suggestion("s1", "ci_status")],
    };
    const state = widgetsReducer(loaded, { type: "decline_suggestion", suggestionId: "s1" });
    expect(state.widgets).toHaveLength(1);
    expect(state.suggestions).toHaveLength(0);
  });

  it("toggles extension enablement in the manifest", () => {
    const extension = spec("ext1", {
      category: "extension",
      config: { manifest: { id: "widgets.pulse", enabled: true }, engine: "expr", script: "1" },
    });
    let state = widgetsReducer(initialWidgetsState, { type: "add", widget: extension });
    state = widgetsReducer(state, {
      type: "toggle_extension",
      widgetId: "ext1",
      enabled: false,
    });
    const manifest = state.widgets[0].config.manifest as { enabled: boolean; id: string };
    expect(manifest.enabled).toBe(false);
    expect(manifest.id).toBe("widgets.pulse");
  });

  it("revokes capabilities", () => {
    const widget = spec("w1", {
      granted_capabilities: ["widget:storage", "metrics:compute"],
    });
    let state = widgetsReducer(initialWidgetsState, { type: "add", widget });
    state = widgetsReducer(state, {
      type: "revoke_capability",
      widgetId: "w1",
      capability: "widget:storage",
    });
    expect(state.widgets[0].granted_capabilities).toEqual(["metrics:compute"]);
  });
});
