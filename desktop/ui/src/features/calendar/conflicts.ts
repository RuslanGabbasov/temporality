/**
 * Детектор конфликтов расписания (§4.5, §21.2): пересечения, перегрузка дня,
 * риск срока, занятость участника. Данные `CalendarConflict` из API приоритетнее
 * клиентской детекции (см. mergeConflicts).
 */

import type {
  CalendarConflict,
  CalendarEvent,
  PersonId,
  Task,
  TimeBlock,
} from "../../api/types";
import { t } from "../../i18n";
import type { MessageKey } from "../../i18n";

import { workingMinutes } from "./model";
import { freeMinutesBetween } from "./freebusy";
import {
  endOfDay,
  formatDuration,
  formatTime,
  intervalsOverlap,
  startOfDay,
  unionMinutes,
} from "./time";

/** Метки видов конфликтов: общий словарь шкал и экрана дня (My Day). */
export const CONFLICT_KIND_LABELS: Record<CalendarConflict["kind"], MessageKey> = {
  event_overlap: "calendar.conflictKind.event_overlap",
  overload: "calendar.conflictKind.overload",
  deadline_risk: "calendar.conflictKind.deadline_risk",
  attendee_busy: "calendar.conflictKind.attendee_busy",
};

export interface ConflictInput {
  /** День, для которого выполняется детекция (локальная полночь). */
  day: Date;
  events: readonly CalendarEvent[];
  /** Временные блоки (вхождения серий уже развёрнуты). */
  blocks: readonly TimeBlock[];
  tasks: readonly Task[];
  /** Рабочее время дня в минутах; по умолчанию 8 часов. */
  workingMinutes?: number;
  /** Текущий момент для оценки риска срока; по умолчанию — сейчас. */
  now?: Date;
  /** Часовой пояс сообщений; по умолчанию локальный. */
  timeZone?: string;
}

interface Timed {
  id: string;
  title: string;
  start: Date;
  end: Date;
  attendees: readonly PersonId[];
}

function toTimed(events: readonly CalendarEvent[], blocks: readonly TimeBlock[]): Timed[] {
  const fromEvents: Timed[] = events.map((event) => ({
    id: event.id,
    title: event.title,
    start: new Date(event.start),
    end: new Date(event.end),
    attendees: event.attendees ?? [],
  }));
  const fromBlocks: Timed[] = blocks.map((block) => ({
    id: block.id,
    title: block.title,
    start: new Date(block.start),
    end: new Date(block.end),
    attendees: [],
  }));
  return [...fromEvents, ...fromBlocks].filter((item) => item.end > item.start);
}

/**
 * Пересечения: кластер перекрывающихся обязательств — один конфликт
 * (не пара на каждую пару: три блока в одном окне — одна строка, а не три).
 */
function detectOverlaps(items: readonly Timed[], timeZone?: string): CalendarConflict[] {
  const conflicts: CalendarConflict[] = [];
  const sorted = [...items].sort((a, b) => a.start.getTime() - b.start.getTime());
  let cluster: Timed[] = [];
  let clusterEnd = Number.NEGATIVE_INFINITY;
  const flush = () => {
    if (cluster.length >= 2) {
      const from = new Date(Math.min(...cluster.map((item) => item.start.getTime())));
      const to = new Date(Math.max(...cluster.map((item) => item.end.getTime())));
      conflicts.push({
        kind: "event_overlap",
        subject: cluster[0]!.title,
        start: from.toISOString(),
        end: to.toISOString(),
        overlapping_ids: cluster.map((item) => item.id),
        message: t("calendar.conflict.overlapCluster", {
          items: summarizeTitles(cluster),
          from: formatTime(from, timeZone),
          to: formatTime(to, timeZone),
        }),
      });
    }
    cluster = [];
    clusterEnd = Number.NEGATIVE_INFINITY;
  };
  for (const item of sorted) {
    if (cluster.length > 0 && item.start.getTime() >= clusterEnd) flush();
    cluster.push(item);
    clusterEnd = Math.max(clusterEnd, item.end.getTime());
  }
  flush();
  return conflicts;
}

/** «Фокус-время ×3» или «Встреча, Фокус-время» — сжатый состав кластера. */
function summarizeTitles(items: readonly Timed[]): string {
  const counts = new Map<string, number>();
  for (const item of items) {
    counts.set(item.title, (counts.get(item.title) ?? 0) + 1);
  }
  return [...counts.entries()]
    .map(([title, count]) => (count > 1 ? `${title} ×${count}` : title))
    .join(", ");
}

export interface RestackSlot {
  id: string;
  start: Date;
  end: Date;
}

/**
 * Раскладка кластера пересечений по времени (разрешение конфликта): блоки
 * выстраиваются в очередь после неподвижных встреч и друг друга,
 * длительности сохраняются. Возвращает только реально сдвигающиеся блоки.
 */
export function planOverlapRestack(
  items: readonly { id: string; start: Date; end: Date; movable: boolean }[],
): RestackSlot[] {
  const sorted = [...items].sort((a, b) => {
    const byStart = a.start.getTime() - b.start.getTime();
    if (byStart !== 0) return byStart;
    // Неподвижные (встречи) занимают место первыми — блоки обтекают их.
    return Number(a.movable) - Number(b.movable);
  });
  const moves: RestackSlot[] = [];
  let cursor = Number.NEGATIVE_INFINITY;
  for (const item of sorted) {
    const duration = item.end.getTime() - item.start.getTime();
    const start = item.movable ? Math.max(item.start.getTime(), cursor) : item.start.getTime();
    if (!item.movable) {
      cursor = Math.max(cursor, item.end.getTime());
      continue;
    }
    if (start !== item.start.getTime()) {
      moves.push({ id: item.id, start: new Date(start), end: new Date(start + duration) });
    }
    cursor = start + duration;
  }
  return moves;
}

/** Перегрузка дня: обязательств больше, чем рабочего времени. */
function detectOverload(
  items: readonly Timed[],
  budget: number,
  day: Date,
): CalendarConflict[] {
  const busy = unionMinutes(items);
  if (busy <= budget) return [];
  const sorted = [...items].sort((a, b) => a.start.getTime() - b.start.getTime());
  return [
    {
      kind: "overload",
      subject: t("calendar.conflict.overloadSubject"),
      start: startOfDay(day).toISOString(),
      end: endOfDay(day).toISOString(),
      overlapping_ids: sorted.map((item) => item.id),
      message: t("calendar.conflict.overloadMessage", { busy: formatDuration(busy), budget: formatDuration(budget) }),
    },
  ];
}

/** Риск срока: под задачу не хватает свободного времени до дедлайна. */
function detectDeadlineRisks(
  tasks: readonly Task[],
  items: readonly Timed[],
  day: Date,
  now: Date,
  timeZone?: string,
): CalendarConflict[] {
  const conflicts: CalendarConflict[] = [];
  const dayEnd = endOfDay(day);
  for (const task of tasks) {
    if (task.status === "completed" || task.status === "cancelled") continue;
    if (!task.due_at) continue;
    const due = new Date(task.due_at);
    if (due.getTime() > dayEnd.getTime()) continue;
    const estimate = task.estimate_minutes && task.estimate_minutes > 0 ? task.estimate_minutes : 30;
    const windowStart = new Date(Math.max(now.getTime(), startOfDay(day).getTime()));
    const windowEnd = new Date(Math.max(windowStart.getTime(), due.getTime()));
    const free = freeMinutesBetween(windowStart, windowEnd, items);
    if (estimate <= free) continue;
    conflicts.push({
      kind: "deadline_risk",
      subject: task.title,
      start: windowStart.toISOString(),
      end: due.toISOString(),
      overlapping_ids: [task.id],
      message: t("calendar.conflict.deadlineRisk", { title: task.title, due: formatTime(due, timeZone), free: formatDuration(free), estimate: formatDuration(estimate) }),
    });
  }
  return conflicts;
}

/** Занятость участника: персонаж участвует в двух пересекающихся событиях. */
function detectAttendeeBusy(items: readonly Timed[], timeZone?: string): CalendarConflict[] {
  const conflicts: CalendarConflict[] = [];
  const events = items
    .filter((item) => item.attendees.length > 0)
    .sort((a, b) => a.start.getTime() - b.start.getTime());
  for (let i = 0; i < events.length; i += 1) {
    for (let j = i + 1; j < events.length; j += 1) {
      const a = events[i]!;
      const b = events[j]!;
      if (b.start.getTime() >= a.end.getTime()) break;
      if (!intervalsOverlap(a, b)) continue;
      const shared = a.attendees.filter((person) => b.attendees.includes(person));
      if (shared.length === 0) continue;
      const from = new Date(Math.max(a.start.getTime(), b.start.getTime()));
      const to = new Date(Math.min(a.end.getTime(), b.end.getTime()));
      conflicts.push({
        kind: "attendee_busy",
        subject: b.title,
        start: from.toISOString(),
        end: to.toISOString(),
        overlapping_ids: [a.id, b.id],
        message: t("calendar.conflict.attendeeBusy", { names: shared.join(", "), a: a.title, b: b.title, from: formatTime(from, timeZone), to: formatTime(to, timeZone) }),
      });
    }
  }
  return conflicts;
}

/** Клиентская детекция всех типов конфликтов для дня. */
export function detectConflicts(input: ConflictInput): CalendarConflict[] {
  const items = toTimed(input.events, input.blocks);
  const budget = input.workingMinutes ?? workingMinutes();
  const now = input.now ?? new Date();
  return [
    ...detectOverlaps(items, input.timeZone),
    ...detectOverload(items, budget, input.day),
    ...detectDeadlineRisks(input.tasks, items, input.day, now, input.timeZone),
    ...detectAttendeeBusy(items, input.timeZone),
  ];
}

function sameTarget(a: CalendarConflict, b: CalendarConflict): boolean {
  if (a.kind !== b.kind) return false;
  const ids = new Set(a.overlapping_ids);
  return b.overlapping_ids.some((id) => ids.has(id));
}

/**
 * Объединение конфликтов: данные API имеют приоритет — клиентский конфликт
 * отбрасывается, если API уже сообщил о конфликте того же типа по тем же сущностям.
 */
export function mergeConflicts(
  apiConflicts: readonly CalendarConflict[],
  localConflicts: readonly CalendarConflict[],
): CalendarConflict[] {
  const merged: CalendarConflict[] = [...apiConflicts];
  for (const local of localConflicts) {
    if (apiConflicts.some((api) => sameTarget(api, local))) continue;
    merged.push(local);
  }
  return merged;
}

/** Идентификаторы сущностей, участвующих в конфликтах (для маркеров на шкале). */
export function conflictIdSet(conflicts: readonly CalendarConflict[]): Set<string> {
  const ids = new Set<string>();
  for (const conflict of conflicts) {
    for (const id of conflict.overlapping_ids) ids.add(id);
  }
  return ids;
}

/** Длительность конфликта в минутах. */
export function conflictMinutes(conflict: CalendarConflict): number {
  return Math.max(
    0,
    Math.round((new Date(conflict.end).getTime() - new Date(conflict.start).getTime()) / 60_000),
  );
}
