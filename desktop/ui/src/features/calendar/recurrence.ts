/**
 * Повторяющиеся временные блоки (§4.4): разворачивание серии во вхождения
 * для видимого диапазона. Правило сериализуется в `RecurrenceRule` (api/types.ts).
 */

import type { RecurrenceRule, TimeBlock } from "../../api/types";

import {
  MS_PER_MINUTE,
  addDays,
  endOfDay,
  isSameDay,
  startOfDay,
  startOfWeek,
} from "./time";

const MS_PER_DAY = 24 * 60 * MS_PER_MINUTE;

const WEEKDAY_TO_ISO: Record<string, number> = {
  MO: 1,
  TU: 2,
  WE: 3,
  TH: 4,
  FR: 5,
  SA: 6,
  SU: 7,
};

/** Числовой ISO-день недели (1 = понедельник … 7 = воскресенье). */
export function isoWeekday(date: Date): number {
  const day = date.getDay();
  return day === 0 ? 7 : day;
}

export function weekdayCode(date: Date): string {
  return Object.keys(WEEKDAY_TO_ISO).find((code) => WEEKDAY_TO_ISO[code] === isoWeekday(date)) ?? "MO";
}

/** Правило серии: ежедневно или еженедельно по дням недели. */
export function makeRecurrence(
  frequency: "daily" | "weekly",
  base: Date,
  interval = 1,
): RecurrenceRule {
  return {
    frequency,
    interval,
    by_weekday: frequency === "weekly" ? [weekdayCode(base)] : [],
  };
}

/** Вхождение серии соответствует дню. */
export function matchesDay(rule: RecurrenceRule, base: Date, day: Date): boolean {
  if (day.getTime() < startOfDay(base).getTime()) return false;
  const interval = rule.interval && rule.interval > 0 ? rule.interval : 1;
  const baseDay = dayNumber(startOfDay(base));
  const diff = dayNumber(day) - baseDay;

  if (rule.frequency === "daily") {
    return diff % interval === 0;
  }
  if (rule.frequency === "weekly") {
    const baseWeek = dayNumber(startOfWeek(base));
    const weekDiff = Math.floor((dayNumber(startOfWeek(day)) - baseWeek) / 7);
    if (weekDiff % interval !== 0) return false;
    const codes = rule.by_weekday ?? [];
    if (codes.length === 0) return isSameDay(addDays(base, weekDiff * 7), day);
    return codes.some((code) => WEEKDAY_TO_ISO[code] === isoWeekday(day));
  }
  return false;
}

function dayNumber(date: Date): number {
  return Math.floor(Date.UTC(date.getFullYear(), date.getMonth(), date.getDate()) / MS_PER_DAY);
}

/**
 * Вхождения блока в диапазоне [from, to). У неповторяющегося блока — само блок,
 * если он пересекает диапазон. Вхождения получают id «base~n», где n — номер в серии.
 */
export function expandBlock(block: TimeBlock, from: Date, to: Date): TimeBlock[] {
  const start = new Date(block.start);
  const end = new Date(block.end);
  const durationMs = end.getTime() - start.getTime();
  if (durationMs <= 0) return [];

  const rule = block.recurrence;
  const inRange = (occStart: Date, occEnd: Date): boolean =>
    occStart.getTime() < to.getTime() && occEnd.getTime() > from.getTime();

  if (!rule || (rule.frequency !== "daily" && rule.frequency !== "weekly")) {
    return inRange(start, end) ? [block] : [];
  }

  const untilMs = rule.until ? new Date(rule.until).getTime() : Infinity;
  const maxOccurrences = rule.occurrences && rule.occurrences > 0 ? rule.occurrences : Infinity;
  const timeOfDayMs =
    start.getTime() - startOfDay(start).getTime();

  const occurrences: TimeBlock[] = [];
  const lastDay = endOfDay(new Date(Math.min(to.getTime() - 1, untilMs)));
  for (let day = startOfDay(start); day.getTime() <= lastDay.getTime(); day = addDays(day, 1)) {
    if (occurrences.length >= maxOccurrences) break;
    if (!matchesDay(rule, start, day)) continue;
    const occStart = new Date(day.getTime() + timeOfDayMs);
    const occEnd = new Date(occStart.getTime() + durationMs);
    if (occEnd.getTime() > untilMs) continue;
    if (!inRange(occStart, occEnd)) continue;
    occurrences.push({
      ...block,
      id: occurrences.length === 0 && isSameDay(occStart, start) ? block.id : `${block.id}~${occurrences.length + 1}`,
      start: occStart.toISOString(),
      end: occEnd.toISOString(),
    });
    if (occurrences.length >= maxOccurrences) break;
  }
  return occurrences;
}
