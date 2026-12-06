/**
 * Редьюсер виджетов Cockpit (§12.3): добавление/удаление, размер и расположение,
 * настройка обновления, свои представления, установка предложений Supervisor
 * (§12.4 — только с согласия), отключение расширений и отзыв capabilities (§17.4).
 */

import type { WidgetPosition, WidgetSpec, WidgetSuggestion } from "../../api/types";

export interface WidgetsState {
  widgets: WidgetSpec[];
  suggestions: WidgetSuggestion[];
}

export type WidgetsAction =
  | { type: "load"; widgets: WidgetSpec[]; suggestions: WidgetSuggestion[] }
  | { type: "add"; widget: WidgetSpec }
  | { type: "remove"; widgetId: string }
  | { type: "place"; widgetId: string; position: WidgetPosition }
  | { type: "set_refresh"; widgetId: string; refreshSeconds: number }
  | { type: "set_config"; widgetId: string; config: Record<string, unknown> }
  | { type: "accept_suggestion"; suggestionId: string; widget: WidgetSpec }
  | { type: "decline_suggestion"; suggestionId: string }
  | { type: "toggle_extension"; widgetId: string; enabled: boolean }
  | { type: "revoke_capability"; widgetId: string; capability: string };

export const initialWidgetsState: WidgetsState = { widgets: [], suggestions: [] };

function updateWidget(
  widgets: WidgetSpec[],
  widgetId: string,
  update: (widget: WidgetSpec) => WidgetSpec,
): WidgetSpec[] {
  return widgets.map((widget) => (widget.id === widgetId ? update(widget) : widget));
}

export function widgetsReducer(state: WidgetsState, action: WidgetsAction): WidgetsState {
  switch (action.type) {
    case "load":
      return { widgets: [...action.widgets], suggestions: [...action.suggestions] };
    case "add": {
      const exists = state.widgets.some((widget) => widget.id === action.widget.id);
      return {
        ...state,
        widgets: exists
          ? updateWidget(state.widgets, action.widget.id, () => action.widget)
          : [...state.widgets, action.widget],
      };
    }
    case "remove":
      return {
        ...state,
        widgets: state.widgets.filter((widget) => widget.id !== action.widgetId),
      };
    case "place":
      return {
        ...state,
        widgets: updateWidget(state.widgets, action.widgetId, (widget) => ({
          ...widget,
          position: action.position,
        })),
      };
    case "set_refresh":
      return {
        ...state,
        widgets: updateWidget(state.widgets, action.widgetId, (widget) => ({
          ...widget,
          refresh_seconds: action.refreshSeconds,
        })),
      };
    case "set_config":
      return {
        ...state,
        widgets: updateWidget(state.widgets, action.widgetId, (widget) => ({
          ...widget,
          config: action.config,
        })),
      };
    // Явное согласие пользователя: виджет устанавливается, предложение снимается.
    case "accept_suggestion":
      return {
        widgets: [...state.widgets, action.widget],
        suggestions: state.suggestions.filter(
          (suggestion) =>
            suggestion.id !== action.suggestionId && suggestion.widget_kind !== action.widget.kind,
        ),
      };
    case "decline_suggestion":
      return {
        ...state,
        suggestions: state.suggestions.filter(
          (suggestion) => suggestion.id !== action.suggestionId,
        ),
      };
    case "toggle_extension":
      return {
        ...state,
        widgets: updateWidget(state.widgets, action.widgetId, (widget) => ({
          ...widget,
          config: {
            ...widget.config,
            manifest: {
              ...(widget.config.manifest as Record<string, unknown> | undefined),
              enabled: action.enabled,
            },
          },
        })),
      };
    // Отзыв capability (§17.4): сузить набор можно, расширить — нельзя (см. save_widget).
    case "revoke_capability":
      return {
        ...state,
        widgets: updateWidget(state.widgets, action.widgetId, (widget) => ({
          ...widget,
          granted_capabilities: widget.granted_capabilities.filter(
            (capability) => capability !== action.capability,
          ),
        })),
      };
    default:
      return state;
  }
}

/** Виджет по умолчанию для предложения Supervisor (§12.4). */
export function widgetFromSuggestion(
  suggestion: WidgetSuggestion,
  spec: Partial<WidgetSpec>,
): WidgetSpec {
  return {
    id: `widget/${suggestion.widget_kind}`,
    kind: suggestion.widget_kind,
    category: "personal",
    title: suggestion.title,
    refresh_seconds: 60,
    config: {},
    granted_capabilities: [],
    ...spec,
  };
}
