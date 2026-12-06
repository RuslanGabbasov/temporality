/**
 * Состояние рекомендаций Supervisor: предложения, а не авто-действия (§14.5).
 * Принятые и отклонённые предложения скрываются из активного списка,
 * отложенные («Позже») возвращаются после паузы, «Не предлагать» подавляет
 * повторы того же предложения (по отпечатку) навсегда.
 */

import type { PlanningSuggestion } from "../../api/types";

export interface SnoozedSuggestion {
  id: string;
  /** Момент, когда предложение можно показать снова (ISO). */
  until: string;
}

export interface SuggestionsState {
  active: PlanningSuggestion[];
  accepted: string[];
  dismissed: string[];
  snoozed: SnoozedSuggestion[];
  /** Отпечатки «Не предлагать»: подавляются навсегда, включая новые id. */
  suppressed: string[];
}

export type SuggestionsAction =
  | { type: "load"; suggestions: PlanningSuggestion[]; at?: string }
  | { type: "accept"; id: string }
  | { type: "dismiss"; id: string }
  | { type: "snooze"; id: string; until: string }
  | { type: "suppress"; id: string; fingerprint?: string };

export const initialSuggestionsState: SuggestionsState = {
  active: [],
  accepted: [],
  dismissed: [],
  snoozed: [],
  suppressed: [],
};

/** Устойчивый отпечаток предложения: повторы одного и того же не дублируются. */
export function suggestionFingerprint(suggestion: {
  kind: string;
  target_ids: readonly string[];
}): string {
  return `${suggestion.kind}:${[...suggestion.target_ids].sort().join(",")}`;
}

function isHidden(state: SuggestionsState, suggestion: PlanningSuggestion, now: string): boolean {
  if (state.accepted.includes(suggestion.id) || state.dismissed.includes(suggestion.id)) return true;
  const fingerprint = suggestionFingerprint(suggestion);
  if (state.suppressed.includes(suggestion.id) || state.suppressed.includes(fingerprint)) return true;
  return state.snoozed.some((entry) => entry.id === suggestion.id && entry.until > now);
}

export function suggestionsReducer(state: SuggestionsState, action: SuggestionsAction): SuggestionsState {
  switch (action.type) {
    case "load": {
      // ISO-строки сравниваются лексикографически; без `at` отложенные скрыты.
      const now = action.at ?? "";
      return {
        ...state,
        active: action.suggestions.filter((s) => !isHidden(state, s, now)),
      };
    }
    case "accept":
      return {
        active: state.active.filter((s) => s.id !== action.id),
        accepted: state.accepted.includes(action.id) ? state.accepted : [...state.accepted, action.id],
        dismissed: state.dismissed,
        snoozed: state.snoozed.filter((entry) => entry.id !== action.id),
        suppressed: state.suppressed,
      };
    case "dismiss":
      return {
        active: state.active.filter((s) => s.id !== action.id),
        accepted: state.accepted,
        dismissed: state.dismissed.includes(action.id) ? state.dismissed : [...state.dismissed, action.id],
        snoozed: state.snoozed.filter((entry) => entry.id !== action.id),
        suppressed: state.suppressed,
      };
    case "snooze":
      return {
        active: state.active.filter((s) => s.id !== action.id),
        accepted: state.accepted,
        dismissed: state.dismissed,
        snoozed: [
          ...state.snoozed.filter((entry) => entry.id !== action.id),
          { id: action.id, until: action.until },
        ],
        suppressed: state.suppressed,
      };
    case "suppress": {
      const fingerprint = action.fingerprint ?? action.id;
      return {
        active: state.active.filter((s) => s.id !== action.id),
        accepted: state.accepted,
        dismissed: state.dismissed,
        snoozed: state.snoozed.filter((entry) => entry.id !== action.id),
        suppressed: state.suppressed.includes(fingerprint)
          ? state.suppressed
          : [...state.suppressed, fingerprint],
      };
    }
    default:
      return state;
  }
}
