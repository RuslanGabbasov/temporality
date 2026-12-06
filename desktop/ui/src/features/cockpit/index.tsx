/**
 * Personal Cockpit (§12): &#1087;&#1077;&#1088;&#1089;&#1086;&#1085;&#1072;&#1083;&#1080;&#1079;&#1080;&#1088;&#1091;&#1077;&#1084;&#1086;&#1077; &#1088;&#1072;&#1073;&#1086;&#1095;&#1077;&#1077; &#1087;&#1088;&#1086;&#1089;&#1090;&#1088;&#1072;&#1085;&#1089;&#1090;&#1074;&#1086; &#1089; &#1074;&#1080;&#1076;&#1078;&#1077;&#1090;&#1072;&#1084;&#1080;.
 *
 * &#1041;&#1072;&#1079;&#1086;&#1074;&#1099;&#1077; &#1074;&#1080;&#1076;&#1078;&#1077;&#1090;&#1099; (§12.2), &#1087;&#1077;&#1088;&#1089;&#1086;&#1085;&#1072;&#1083;&#1080;&#1079;&#1072;&#1094;&#1080;&#1103; (§12.3: &#1076;&#1086;&#1073;&#1072;&#1074;&#1083;&#1077;&#1085;&#1080;&#1077;/&#1091;&#1076;&#1072;&#1083;&#1077;&#1085;&#1080;&#1077;, &#1088;&#1072;&#1079;&#1084;&#1077;&#1088;,
 * &#1088;&#1072;&#1089;&#1087;&#1086;&#1083;&#1086;&#1078;&#1077;&#1085;&#1080;&#1077;, &#1086;&#1073;&#1085;&#1086;&#1074;&#1083;&#1077;&#1085;&#1080;&#1077;, &#1089;&#1074;&#1086;&#1080; &#1087;&#1088;&#1077;&#1076;&#1089;&#1090;&#1072;&#1074;&#1083;&#1077;&#1085;&#1080;&#1103;), &#1072;&#1075;&#1077;&#1085;&#1090;&#1085;&#1099;&#1077; &#1087;&#1088;&#1077;&#1076;&#1083;&#1086;&#1078;&#1077;&#1085;&#1080;&#1103; (§12.4:
 * &#1091;&#1089;&#1090;&#1072;&#1085;&#1086;&#1074;&#1082;&#1072; &#1090;&#1086;&#1083;&#1100;&#1082;&#1086; &#1089; &#1089;&#1086;&#1075;&#1083;&#1072;&#1089;&#1080;&#1103;), &#1074;&#1080;&#1076;&#1078;&#1077;&#1090;&#1099;-&#1088;&#1072;&#1089;&#1096;&#1080;&#1088;&#1077;&#1085;&#1080;&#1103; (§11.4, ExtensionEngine).
 */

import { useCallback, useEffect, useMemo, useReducer, useState } from "react";

import type { WidgetPosition, WidgetSpec, WidgetSuggestion } from "../../api/types";
import { getDesktopClient } from "../../api/client";
import { Badge, Button, Card, Skeleton } from "../../design";
import { AddWidgetDialog } from "./AddWidgetDialog";
import { WidgetGrid } from "./WidgetGrid";
import { catalogEntry, widgetIdFor, type WidgetCatalogEntry } from "./catalog";
import { relayout, type GridItem } from "./grid";
import { initialWidgetsState, widgetFromSuggestion, widgetsReducer } from "./widgetsReducer";
import { useCockpitData } from "./widgetData";
import "./cockpit.css";

/** &#1041;&#1072;&#1079;&#1086;&#1074;&#1099;&#1081; &#1085;&#1072;&#1073;&#1086;&#1088; &#1074;&#1080;&#1076;&#1078;&#1077;&#1090;&#1086;&#1074; &#1085;&#1086;&#1074;&#1086;&#1075;&#1086; &#1087;&#1088;&#1086;&#1092;&#1080;&#1083;&#1103; (§12.2). */
const SEED_KINDS = [
  "my_day_summary",
  "upcoming_meetings",
  "today_tasks",
  "waiting_on_user",
  "active_workspaces",
  "active_agents",
  "agent_tasks",
  "execution_nodes",
];

let seededThisSession = false;

function specFromEntry(entry: WidgetCatalogEntry, y: number): WidgetSpec {
  return {
    id: widgetIdFor(entry.kind),
    kind: entry.kind,
    category: entry.category,
    title: entry.title,
    position: { x: 0, y, w: entry.size.w, h: entry.size.h },
    refresh_seconds: entry.refreshSeconds,
    config: entry.extension !== undefined ? (entry.extension as unknown as Record<string, unknown>) : {},
    granted_capabilities: [],
  };
}

function withNormalizedLayout(widgets: WidgetSpec[]): WidgetSpec[] {
  const positions = relayout(widgets as GridItem[]);
  return widgets.map((widget) => ({ ...widget, position: positions[widget.id] ?? widget.position }));
}

export function CockpitScreen() {
  const client = getDesktopClient();
  const [state, dispatch] = useReducer(widgetsReducer, initialWidgetsState);
  const [editing, setEditing] = useState(false);
  const [addOpen, setAddOpen] = useState(false);
  const [now, setNow] = useState(() => new Date());
  const { data, loading, reload } = useCockpitData();

  const saveWidget = useCallback(
    (widget: WidgetSpec, approvedCapabilities: string[]) => {
      void client
        .invoke("save_widget", {
          spec: widget,
          approvedCapabilities,
          approved_capabilities: approvedCapabilities,
        })
        .catch(() => undefined);
    },
    [client],
  );

  // &#1055;&#1077;&#1088;&#1074;&#1086;&#1085;&#1072;&#1095;&#1072;&#1083;&#1100;&#1085;&#1072;&#1103; &#1079;&#1072;&#1075;&#1088;&#1091;&#1079;&#1082;&#1072; &#1087;&#1088;&#1086;&#1092;&#1080;&#1083;&#1103;; &#1087;&#1091;&#1089;&#1090;&#1086;&#1081; &#1087;&#1088;&#1086;&#1092;&#1080;&#1083;&#1100; &#1087;&#1086;&#1083;&#1091;&#1095;&#1072;&#1077;&#1090; &#1073;&#1072;&#1079;&#1086;&#1074;&#1099;&#1077; &#1074;&#1080;&#1076;&#1078;&#1077;&#1090;&#1099;.
  useEffect(() => {
    let cancelled = false;
    Promise.all([
      client.invoke<WidgetSpec[]>("list_widgets").catch(() => [] as WidgetSpec[]),
      client
        .invoke<WidgetSuggestion[]>("list_widget_suggestions")
        .catch(() => [] as WidgetSuggestion[]),
    ])
      .then(([widgets, suggestions]) => {
        if (cancelled) return;
        let loaded = widgets;
        if (loaded.length === 0 && !seededThisSession) {
          seededThisSession = true;
          loaded = SEED_KINDS.map((kind, index) => {
            const entry = catalogEntry(kind);
            return entry !== undefined ? specFromEntry(entry, index * 2) : undefined;
          }).filter((widget): widget is WidgetSpec => widget !== undefined);
          for (const widget of loaded) saveWidget(widget, []);
        }
        dispatch({
          type: "load",
          widgets: withNormalizedLayout(loaded),
          suggestions,
        });
      })
      .catch(() => undefined);
    return () => {
      cancelled = true;
    };
  }, [client, saveWidget]);

  // &#1063;&#1072;&#1089;&#1099; &#1080; &#1072;&#1074;&#1090;&#1086;&#1086;&#1073;&#1085;&#1086;&#1074;&#1083;&#1077;&#1085;&#1080;&#1077; &#1076;&#1072;&#1085;&#1085;&#1099;&#1093; (&#1087;&#1086; &#1084;&#1080;&#1085;&#1080;&#1084;&#1072;&#1083;&#1100;&#1085;&#1086;&#1084;&#1091; &#1080;&#1085;&#1090;&#1077;&#1088;&#1074;&#1072;&#1083;&#1091; &#1074;&#1080;&#1076;&#1078;&#1077;&#1090;&#1086;&#1074;).
  const refreshInterval = useMemo(() => {
    const intervals = state.widgets
      .map((widget) => widget.refresh_seconds)
      .filter((seconds) => seconds > 0);
    return intervals.length > 0 ? Math.max(15, Math.min(...intervals)) * 1000 : 60_000;
  }, [state.widgets]);

  useEffect(() => {
    const clock = globalThis.setInterval(() => setNow(new Date()), 60_000);
    return () => globalThis.clearInterval(clock);
  }, []);

  useEffect(() => {
    const timer = globalThis.setInterval(reload, refreshInterval);
    return () => globalThis.clearInterval(timer);
  }, [reload, refreshInterval]);

  const persistPlace = useCallback(
    (widgets: WidgetSpec[]) => {
      for (const widget of widgets) saveWidget(widget, []);
    },
    [saveWidget],
  );

  const handlePlace = useCallback(
    (widgetId: string, position: WidgetPosition) => {
      const items: GridItem[] = state.widgets.map((widget) => ({
        id: widget.id,
        position: widget.position ?? { x: 0, y: 0, w: 4, h: 2 },
      }));
      const next = items.map((item) =>
        item.id === widgetId ? { ...item, position: { ...item.position, ...position } } : item,
      );
      const positions = relayout(next, widgetId);
      const updated = state.widgets.map((widget) => {
        const placed = positions[widget.id];
        return placed !== undefined && placed !== widget.position ? { ...widget, position: placed } : widget;
      });
      for (const widget of updated) {
        if (positions[widget.id] !== undefined) {
          dispatch({ type: "place", widgetId: widget.id, position: positions[widget.id] });
        }
      }
      persistPlace(updated);
    },
    [state.widgets, persistPlace],
  );

  const handleRemove = useCallback(
    (widgetId: string) => {
      dispatch({ type: "remove", widgetId });
      void client.invoke("remove_widget", { widgetId, widget_id: widgetId }).catch(() => undefined);
    },
    [client],
  );

  const handleToggleExtension = useCallback(
    (widgetId: string, enabled: boolean) => {
      dispatch({ type: "toggle_extension", widgetId, enabled });
      const widget = state.widgets.find((candidate) => candidate.id === widgetId);
      if (widget !== undefined) {
        saveWidget(
          {
            ...widget,
            config: {
              ...widget.config,
              manifest: { ...(widget.config.manifest as Record<string, unknown>), enabled },
            },
          },
          [],
        );
      }
    },
    [state.widgets, saveWidget],
  );

  const handleRefreshSeconds = useCallback(
    (widgetId: string, refreshSeconds: number) => {
      dispatch({ type: "set_refresh", widgetId, refreshSeconds });
      const widget = state.widgets.find((candidate) => candidate.id === widgetId);
      if (widget !== undefined) {
        saveWidget({ ...widget, refresh_seconds: refreshSeconds }, []);
      }
    },
    [state.widgets, saveWidget],
  );

  const handleAdd = useCallback(
    (widget: WidgetSpec, approvedCapabilities: string[]) => {
      dispatch({ type: "add", widget });
      saveWidget(widget, approvedCapabilities);
    },
    [saveWidget],
  );

  // §12.4: &#1087;&#1088;&#1077;&#1076;&#1083;&#1086;&#1078;&#1077;&#1085;&#1080;&#1077; &#1091;&#1089;&#1090;&#1072;&#1085;&#1072;&#1074;&#1083;&#1080;&#1074;&#1072;&#1077;&#1090;&#1089;&#1103; &#1090;&#1086;&#1083;&#1100;&#1082;&#1086; &#1087;&#1086; &#1103;&#1074;&#1085;&#1086;&#1084;&#1091; &#1089;&#1086;&#1075;&#1083;&#1072;&#1089;&#1080;&#1102; &#1087;&#1086;&#1083;&#1100;&#1079;&#1086;&#1074;&#1072;&#1090;&#1077;&#1083;&#1103;.
  const handleAcceptSuggestion = useCallback(
    (suggestion: WidgetSuggestion) => {
      const entry = catalogEntry(suggestion.widget_kind);
      const widget =
        entry !== undefined
          ? specFromEntry(entry, state.widgets.length * 2)
          : widgetFromSuggestion(suggestion, {
              position: { x: 0, y: state.widgets.length * 2, w: 4, h: 2 },
            });
      dispatch({ type: "accept_suggestion", suggestionId: suggestion.id, widget });
      saveWidget(widget, []);
    },
    [state.widgets.length, saveWidget],
  );

  const handleDeclineSuggestion = useCallback(
    (suggestion: WidgetSuggestion) => {
      dispatch({ type: "decline_suggestion", suggestionId: suggestion.id });
      void client
        .invoke("remove_widget", { widgetId: suggestion.id, widget_id: suggestion.id })
        .catch(() => undefined);
    },
    [client],
  );

  return (
    <div className="screen cockpit">
      <header className="screen-header">
        <div>
          <h1>Cockpit</h1>
          <div className="screen-subtitle">
            &#1055;&#1077;&#1088;&#1089;&#1086;&#1085;&#1072;&#1083;&#1100;&#1085;&#1086;&#1077; &#1088;&#1072;&#1073;&#1086;&#1095;&#1077;&#1077; &#1087;&#1088;&#1086;&#1089;&#1090;&#1088;&#1072;&#1085;&#1089;&#1090;&#1074;&#1086; · {state.widgets.length} &#1074;&#1080;&#1076;&#1078;&#1077;&#1090;
            {state.widgets.length === 1 ? "" : state.widgets.length < 5 ? "&#1072;" : "&#1086;&#1074;"}
          </div>
        </div>
        <div className="cockpit-toolbar">
          <Button onClick={() => setAddOpen(true)} variant="primary">
            &#1044;&#1086;&#1073;&#1072;&#1074;&#1080;&#1090;&#1100; &#1074;&#1080;&#1076;&#1078;&#1077;&#1090;
          </Button>
          <Button onClick={() => setEditing((value) => !value)} variant={editing ? "primary" : "secondary"}>
            {editing ? "&#1043;&#1086;&#1090;&#1086;&#1074;&#1086;" : "&#1048;&#1079;&#1084;&#1077;&#1085;&#1080;&#1090;&#1100;"}
          </Button>
          <Button onClick={reload} variant="ghost">
            &#1054;&#1073;&#1085;&#1086;&#1074;&#1080;&#1090;&#1100;
          </Button>
        </div>
      </header>

      {state.suggestions.length > 0 && (
        <section aria-label="&#1055;&#1088;&#1077;&#1076;&#1083;&#1086;&#1078;&#1077;&#1085;&#1080;&#1103; Supervisor" className="cockpit-suggestions">
          <h2>&#1055;&#1088;&#1077;&#1076;&#1083;&#1086;&#1078;&#1077;&#1085;&#1080;&#1103; Supervisor</h2>
          {state.suggestions.map((suggestion) => (
            <Card key={suggestion.id} title={suggestion.title} subtitle={suggestion.rationale}>
              <div className="cockpit-suggestion-actions">
                <Badge tone="accent">§12.4 · &#1090;&#1088;&#1077;&#1073;&#1091;&#1077;&#1090;&#1089;&#1103; &#1089;&#1086;&#1075;&#1083;&#1072;&#1089;&#1080;&#1077;</Badge>
                <Button size="sm" variant="primary" onClick={() => handleAcceptSuggestion(suggestion)}>
                  &#1059;&#1089;&#1090;&#1072;&#1085;&#1086;&#1074;&#1080;&#1090;&#1100;
                </Button>
                <Button size="sm" variant="ghost" onClick={() => handleDeclineSuggestion(suggestion)}>
                  &#1054;&#1090;&#1082;&#1083;&#1086;&#1085;&#1080;&#1090;&#1100;
                </Button>
              </div>
            </Card>
          ))}
        </section>
      )}

      {loading && state.widgets.length === 0 ? (
        <Skeleton lines={6} />
      ) : (
        <WidgetGrid
          widgets={state.widgets}
          data={data}
          now={now}
          editing={editing}
          onPlace={handlePlace}
          onRemove={handleRemove}
          onToggleExtension={handleToggleExtension}
          onRefreshSeconds={handleRefreshSeconds}
        />
      )}

      <AddWidgetDialog
        open={addOpen}
        existing={state.widgets}
        onClose={() => setAddOpen(false)}
        onAdd={handleAdd}
      />
    </div>
  );
}
