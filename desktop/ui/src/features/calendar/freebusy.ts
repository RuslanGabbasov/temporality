/**
 * Занятость участников и свободные интервалы (§4.3 Day View).
 * Данные FreeBusyInterval приходят из API; при их отсутствии занятость
 * выводится клиентски из событий, в которых участвует персона.
 */

import type { CalendarEvent, FreeBusyInterval, PersonId } from "../../api/types";

import type { TimeGap } from "./model";
import { WORK_WINDOW, itemMinutes } from "./model";
import {
  dateAtMinutes,
  endOfDay,
  intervalsOverlap,
  startOfDay,
  type Interval,
} from "./time";

/** Занятость участников по событиям дня: person → интервалы «занято». */
export function computeAttendeeBusy(
  events: readonly CalendarEvent[],
  personIds?: readonly PersonId[],
): FreeBusyInterval[] {
  const byPerson = new Map<PersonId, Interval[]>();
  for (const event of events) {
    for (const personId of event.attendees ?? []) {
      const list = byPerson.get(personId) ?? [];
      list.push({ start: new Date(event.start), end: new Date(event.end) });
      byPerson.set(personId, list);
    }
  }
  const ids = personIds ? [...personIds] : [...byPerson.keys()];
  const result: FreeBusyInterval[] = [];
  for (const personId of ids) {
    for (const interval of byPerson.get(personId) ?? []) {
      result.push({
        person_id: personId,
        start: interval.start.toISOString(),
        end: interval.end.toISOString(),
        busy: true,
      });
    }
  }
  return result.sort((a, b) => a.start.localeCompare(b.start));
}

/** Участники дня в порядке первого появления. */
export function dayAttendees(events: readonly CalendarEvent[]): PersonId[] {
  const seen = new Set<PersonId>();
  const result: PersonId[] = [];
  for (const event of events) {
    for (const personId of event.attendees ?? []) {
      if (!seen.has(personId)) {
        seen.add(personId);
        result.push(personId);
      }
    }
  }
  return result;
}

/**
 * Свободные интервалы дня внутри рабочего окна: промежутки между обязательствами.
 * Обязательства обрезаются по границам дня.
 */
export function computeFreeGaps(
  day: Date,
  items: readonly Interval[],
  window: { startMinutes: number; endMinutes: number } = WORK_WINDOW,
): TimeGap[] {
  const dayStart = startOfDay(day);
  const dayEnd = endOfDay(day);
  const clipped = items
    .map((item) => ({
      start: new Date(Math.max(item.start.getTime(), dayStart.getTime())),
      end: new Date(Math.min(item.end.getTime(), dayEnd.getTime())),
    }))
    .filter((item) => item.end.getTime() > item.start.getTime())
    .sort((a, b) => a.start.getTime() - b.start.getTime());

  const gaps: TimeGap[] = [];
  let cursor = dateAtMinutes(day, window.startMinutes);
  const limit = dateAtMinutes(day, window.endMinutes);
  for (const item of clipped) {
    if (item.end.getTime() <= cursor.getTime()) continue;
    if (item.start.getTime() >= limit.getTime()) break;
    if (item.start.getTime() > cursor.getTime()) {
      gaps.push({ start: cursor, end: new Date(Math.min(item.start.getTime(), limit.getTime())) });
    }
    cursor = new Date(Math.max(cursor.getTime(), item.end.getTime()));
    if (cursor.getTime() >= limit.getTime()) break;
  }
  if (cursor.getTime() < limit.getTime()) {
    gaps.push({ start: cursor, end: limit });
  }
  return gaps.filter((gap) => gap.end.getTime() - gap.start.getTime() >= 15 * 60_000);
}

/** Свободные минуты внутри окна [from, to) с учётом обязательств (без двойного счёта пересечений). */
export function freeMinutesBetween(from: Date, to: Date, items: readonly Interval[]): number {
  if (to.getTime() <= from.getTime()) return 0;
  const window: Interval = { start: from, end: to };
  const merged: Interval[] = [];
  for (const item of [...items].sort((a, b) => a.start.getTime() - b.start.getTime())) {
    const last = merged[merged.length - 1];
    if (last && item.start.getTime() <= last.end.getTime()) {
      if (item.end.getTime() > last.end.getTime()) last.end = item.end;
    } else {
      merged.push({ start: item.start, end: item.end });
    }
  }
  let busy = 0;
  for (const item of merged) {
    if (!intervalsOverlap(item, window)) continue;
    const start = Math.max(item.start.getTime(), from.getTime());
    const end = Math.min(item.end.getTime(), to.getTime());
    busy += Math.round((end - start) / 60_000);
  }
  return Math.max(0, Math.round((to.getTime() - from.getTime()) / 60_000) - busy);
}

/** Суммарная длительность обязательств дня (для оценки загрузки). */
export function busyMinutesOf(items: readonly Interval[]): number {
  return items.reduce((total, item) => total + itemMinutes(item), 0);
}
