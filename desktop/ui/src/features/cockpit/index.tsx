/**
 * Personal Cockpit (§12): персонализируемое рабочее пространство с виджетами.
 *
 * Базовые виджеты (§12.2), персонализация (§12.3: добавление/удаление, размер,
 * расположение, обновление, свои представления), агентные предложения (§12.4:
 * установка только с согласия), виджеты-расширения (§11.4, ExtensionEngine).
 */

import { useCallback, useEffect, useMemo, useReducer, useState } from "react";

import type { WidgetPosition, WidgetSpec, WidgetSuggestion } from "../../api/types";
import { getDesktopClient } from "../../api/client";
import { Badge, Button, Card, Skeleton } from "../../design";
import { AddWidgetDialog } from "./AddWidgetDialog";
import { WidgetGrid } from "./WidgetGrid";
import { catalogEntry, widgetIdFor, type WidgetCatalogEntry } from "./catalog";
import { packWidgets, relayout, type GridItem } from "./grid";
import { initialWidgetsState, widgetFromSuggestion, widgetsReducer } from "./widgetsReducer";
import { useCockpitData } from "./widgetData";
import { t, tPlural, useLocale } from "../../i18n";
import "./cockpit.css";

/** Базовый набор виджетов нового профиля (§12.2). */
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
    title: t(entry.titleKey),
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
  const { t } = useLocale();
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

  // Первоначальная загрузка профиля; пустой профиль получает базовые виджеты.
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
          const seeded = SEED_KINDS.map((kind) => {
            const entry = catalogEntry(kind);
            return entry !== undefined ? specFromEntry(entry, 0) : undefined;
          }).filter((widget): widget is WidgetSpec => widget !== undefined);
          // Базовый набор встаёт сеткой в несколько колонок, а не лентой.
          const layout = packWidgets(seeded as GridItem[]);
          loaded = seeded.map((widget) => ({
            ...widget,
            position: layout[widget.id] ?? widget.position,
          }));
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

  // Часы и автообновление данных (по минимальному интервалу виджетов).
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

  // Упорядочить: раскладка виджетов сеткой в несколько колонок (для профилей,
  // накопленных вертикальной лентой в первой колонке).
  const handleArrange = useCallback(() => {
    const positions = packWidgets(state.widgets as GridItem[]);
    for (const widget of state.widgets) {
      const position = positions[widget.id];
      if (position !== undefined) {
        dispatch({ type: "place", widgetId: widget.id, position });
      }
    }
    persistPlace(
      state.widgets.map((widget) => ({ ...widget, position: positions[widget.id] ?? widget.position })),
    );
  }, [state.widgets, persistPlace]);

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

  // §12.4: предложение устанавливается только по явному согласию пользователя.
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
          <h1>{t("nav.cockpit")}</h1>
          <div className="screen-subtitle">
            {tPlural("cockpit.widgetCount", state.widgets.length)}
          </div>
        </div>
        <div className="cockpit-toolbar">
          <Button onClick={() => setAddOpen(true)} variant="primary">
            {t("cockpit.addWidget")}
          </Button>
          <Button onClick={() => setEditing((value) => !value)} variant={editing ? "primary" : "secondary"}>
            {editing ? t("cockpit.done") : t("cockpit.edit")}
          </Button>
          {editing && (
            <Button onClick={handleArrange} variant="secondary">
              {t("cockpit.arrange")}
            </Button>
          )}
          <Button onClick={reload} variant="ghost">
            {t("common.refresh")}
          </Button>
        </div>
      </header>

      {state.suggestions.length > 0 && (
        <section aria-label={t("cockpit.suggestions")} className="cockpit-suggestions">
          <h2>{t("cockpit.suggestions")}</h2>
          {state.suggestions.map((suggestion) => (
            <Card key={suggestion.id} title={suggestion.title} subtitle={suggestion.rationale}>
              <div className="cockpit-suggestion-actions">
                <Badge tone="accent">{t("cockpit.consentBadge")}</Badge>
                <Button size="sm" variant="primary" onClick={() => handleAcceptSuggestion(suggestion)}>
                  {t("cockpit.install")}
                </Button>
                <Button size="sm" variant="ghost" onClick={() => handleDeclineSuggestion(suggestion)}>
                  {t("cockpit.decline")}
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
