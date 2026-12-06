/**
 * Интеллектуальное планирование (§4.5): карточки предложений Supervisor.
 * Данные `PlanningSuggestion` из API приоритетнее; при их отсутствии предложения
 * выводятся клиентски из задач, событий, блоков и конфликтов.
 *
 * Изменения, затрагивающие других участников, помечаются `requires_authority`
 * и требуют явного подтверждения: Supervisor не отменяет встречи и не меняет
 * договорённости сам (§4.5).
 */

import type {
  CalendarConflict,
  CalendarEvent,
  PlanningSuggestion,
  Task,
  TimeBlock,
} from "../../api/types";

import type { CreateBlockInput, TimeGap } from "./model";
import { workingMinutes } from "./model";
import { computeFreeGaps } from "./freebusy";
import { addMinutes, formatDuration, formatTime, startOfDay } from "./time";
import { deriveSupervisorCards } from "../myday/personal";
import { suggestionFingerprint } from "../myday/suggestions";

export interface SuggestionInput {
  day: Date;
  tasks: readonly Task[];
  events: readonly CalendarEvent[];
  blocks: readonly TimeBlock[];
  conflicts: readonly CalendarConflict[];
  timeZone?: string;
}

/** Клиентские предложения Supervisor для дня. */
export function deriveSuggestions(input: SuggestionInput): PlanningSuggestion[] {
  const suggestions: PlanningSuggestion[] = [];
  const { day, tasks, events, blocks, conflicts, timeZone } = input;
  const items = [
    ...events.map((e) => ({ start: new Date(e.start), end: new Date(e.end) })),
    ...blocks.map((b) => ({ start: new Date(b.start), end: new Date(b.end) })),
  ];

  for (const conflict of conflicts) {
    switch (conflict.kind) {
      case "deadline_risk": {
        const task = tasks.find((t) => conflict.overlapping_ids.includes(t.id));
        if (!task) break;
        suggestions.push({
          id: `local-deadline-${task.id}`,
          kind: "move_task",
          summary: `Освободить время под «${task.title}» до срока`,
          rationale: conflict.message,
          target_ids: [task.id],
          requires_authority: false,
        });
        break;
      }
      case "overload": {
        const involvesOthers = conflict.overlapping_ids.some((id) =>
          events.some((e) => e.id === id && e.attendees.length > 0),
        );
        suggestions.push({
          id: "local-overload",
          kind: "overload",
          summary: "Снизить загрузку дня",
          rationale: `${conflict.message}. Предлагается перенести часть обязательств на соседние дни.`,
          target_ids: conflict.overlapping_ids,
          requires_authority: involvesOthers,
        });
        break;
      }
      case "attendee_busy": {
        suggestions.push({
          id: `local-attendee-${conflict.overlapping_ids.join("-")}`,
          kind: "negotiate_time",
          summary: "Согласовать время с участниками",
          rationale: `${conflict.message}. Перенос встречи затрагивает других участников и требует вашего решения.`,
          target_ids: conflict.overlapping_ids,
          requires_authority: true,
        });
        break;
      }
      case "event_overlap":
        break;
    }
  }

  const hasFocusBlock = blocks.some((block) => block.focus);
  if (!hasFocusBlock && items.length > 0) {
    const gap = computeFreeGaps(day, items).find((g) => g.end.getTime() - g.start.getTime() >= 60 * 60_000);
    if (gap) {
      suggestions.push({
        id: "local-reserve-focus",
        kind: "reserve_focus",
        summary: "Зарезервировать фокус-время",
        rationale: `В дне есть свободное окно ${formatTime(gap.start, timeZone)}–${formatTime(gap.end, timeZone)}: стоит выделить время под сосредоточенную работу (§4.4).`,
        target_ids: [],
        requires_authority: false,
      });
    }
  }

  for (const task of tasks) {
    if (task.status === "completed" || task.status === "cancelled" || task.status === "delegated") continue;
    const estimate = task.estimate_minutes ?? 0;
    if (estimate >= 60 && !task.delegated_agent_id && (task.priority === "low" || task.priority === "normal")) {
      suggestions.push({
        id: `local-delegate-${task.id}`,
        kind: "delegate",
        summary: `Делегировать агенту «${task.title}»`,
        rationale: `Оценка ${formatDuration(estimate)} при приоритете «${task.priority}»: рутина может быть передана агенту, вы остаётесь согласующим (§5).`,
        target_ids: [task.id],
        requires_authority: false,
      });
    }
    if (task.due_at && !task.scheduled_at && task.status !== "inbox") {
      const due = new Date(task.due_at);
      if (due.getTime() > startOfDay(day).getTime()) {
        suggestions.push({
          id: `local-schedule-${task.id}`,
          kind: "reserve_time",
          summary: `Зарезервировать время под «${task.title}»`,
          rationale: `У задачи есть срок (${formatTime(due, timeZone)}), но нет запланированного времени.`,
          target_ids: [task.id],
          requires_authority: false,
        });
      }
    }
  }

  return suggestions;
}

/** API-предложения приоритетнее клиентских. */
export function pickSuggestions(
  apiSuggestions: readonly PlanningSuggestion[],
  localSuggestions: readonly PlanningSuggestion[],
): PlanningSuggestion[] {
  return apiSuggestions.length > 0 ? [...apiSuggestions] : [...localSuggestions];
}

/**
 * Итоговые предложения Supervisor для дня (§4.5): данные API приоритетнее
 * personal-выводов (§14), локальные fallback-предложения используются, когда
 * нет ни тех, ни других. Дубли по id и отпечатку не показываются (§14.5).
 */
export function mergeSuggestions(
  apiSuggestions: readonly PlanningSuggestion[],
  personalSuggestions: readonly PlanningSuggestion[],
  localSuggestions: readonly PlanningSuggestion[],
): PlanningSuggestion[] {
  const source =
    apiSuggestions.length > 0 || personalSuggestions.length > 0
      ? [...apiSuggestions, ...personalSuggestions]
      : [...localSuggestions];
  const merged: PlanningSuggestion[] = [];
  const seen = new Set<string>();
  for (const suggestion of source) {
    const fingerprint = suggestionFingerprint(suggestion);
    if (seen.has(suggestion.id) || seen.has(fingerprint)) continue;
    seen.add(suggestion.id);
    seen.add(fingerprint);
    merged.push(suggestion);
  }
  return merged;
}

/** Personal-выводы (§14) в контракте `PlanningSuggestion` для панели дня. */
export function personalSuggestions(input: SuggestionInput): PlanningSuggestion[] {
  return deriveSupervisorCards({
    now: input.day,
    tasks: input.tasks,
    events: input.events,
    blocks: input.blocks,
  }).map((card) => card.suggestion);
}

export type SuggestionAction =
  | { kind: "create_block"; input: CreateBlockInput; note: string }
  | { kind: "acknowledge"; note: string };

export interface ActionContext {
  day: Date;
  events: readonly CalendarEvent[];
  blocks: readonly TimeBlock[];
  tasks: readonly Task[];
  timeZone?: string;
}

/**
 * Локальное действие по предложению. Действия, затрагивающие других участников
 * (встречи), никогда не изменяют чужие события — только подтверждаются
 * или резервируют время в собственном календаре.
 */
export function planSuggestionAction(
  suggestion: PlanningSuggestion,
  context: ActionContext,
): SuggestionAction {
  const items = [
    ...context.events.map((e) => ({ start: new Date(e.start), end: new Date(e.end) })),
    ...context.blocks.map((b) => ({ start: new Date(b.start), end: new Date(b.end) })),
  ];
  const gaps = computeFreeGaps(context.day, items);

  switch (suggestion.kind) {
    case "reserve_focus": {
      const gap = gaps.find((g) => g.end.getTime() - g.start.getTime() >= 60 * 60_000) ?? gaps[0];
      if (!gap) {
        return { kind: "acknowledge", note: "В дне нет свободного окна — время не зарезервировано." };
      }
      return {
        kind: "create_block",
        input: {
          title: "Фокус-время",
          start: gap.start,
          end: addMinutes(gap.start, Math.min(60, gapMinutes(gap))),
          focus: true,
        },
        note: `Фокус-время зарезервировано на ${formatTime(gap.start, context.timeZone)}.`,
      };
    }
    case "move_task":
    case "reserve_time": {
      const taskId = suggestion.target_ids.find((id) => context.tasks.some((t) => t.id === id));
      const task = context.tasks.find((t) => t.id === taskId);
      if (!task) {
        return { kind: "acknowledge", note: "Задача не найдена в списке дня." };
      }
      const estimate = task.estimate_minutes && task.estimate_minutes > 0 ? task.estimate_minutes : 60;
      const gap = gaps.find((g) => gapMinutes(g) >= estimate);
      if (!gap) {
        return {
          kind: "acknowledge",
          note: `Свободного окна на ${formatDuration(estimate)} нет — перенесите обязательство вручную.`,
        };
      }
      return {
        kind: "create_block",
        input: {
          title: task.title,
          start: gap.start,
          end: addMinutes(gap.start, estimate),
          taskId: task.id,
        },
        note: `Время под «${task.title}» зарезервировано на ${formatTime(gap.start, context.timeZone)}.`,
      };
    }
    default:
      return {
        kind: "acknowledge",
        note: suggestion.requires_authority
          ? "Изменение отмечено: применение к календарю с участниками требует ваших полномочий и подтверждения участников."
          : "Предложение отмечено как рассмотренное.",
      };
  }
}

function gapMinutes(gap: TimeGap): number {
  return Math.round((gap.end.getTime() - gap.start.getTime()) / 60_000);
}

/** Дневная загрузка в процентах от рабочего времени (для Week/Month). */
export function dayLoadRatio(busyMinutes: number, budget: number = workingMinutes()): number {
  return budget > 0 ? busyMinutes / budget : 0;
}
