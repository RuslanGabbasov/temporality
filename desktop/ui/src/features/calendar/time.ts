/**
 * Время и диапазоны: данные в UTC (ISO), отображение — локально через `Intl.DateTimeFormat`.
 * Чистые функции без DOM: покрываются vitest (time.test.ts).
 */

import { getLocaleTag, t } from "../../i18n";

export const MS_PER_MINUTE = 60_000;
export const MINUTES_PER_DAY = 24 * 60;

/** ISO-строка (UTC) → Date. */
export function parseIso(iso: string): Date {
  return new Date(iso);
}

/** Date → ISO-строка (UTC) для API. */
export function toIso(date: Date): string {
  return date.toISOString();
}

export function addMinutes(date: Date, minutes: number): Date {
  return new Date(date.getTime() + minutes * MS_PER_MINUTE);
}

export function addDays(date: Date, days: number): Date {
  const next = new Date(date);
  next.setDate(next.getDate() + days);
  return next;
}

export function addMonths(date: Date, months: number): Date {
  const next = new Date(date);
  next.setDate(1);
  next.setMonth(next.getMonth() + months);
  return next;
}

/** Локальная полночь дня, содержащего `date`. */
export function startOfDay(date: Date): Date {
  const day = new Date(date);
  day.setHours(0, 0, 0, 0);
  return day;
}

export function endOfDay(date: Date): Date {
  return addDays(startOfDay(date), 1);
}

export function isSameDay(a: Date, b: Date): boolean {
  return (
    a.getFullYear() === b.getFullYear() &&
    a.getMonth() === b.getMonth() &&
    a.getDate() === b.getDate()
  );
}

/** Минуты от локальной полуночи. */
export function minutesOfDay(date: Date): number {
  return date.getHours() * 60 + date.getMinutes();
}

/** Локальный день + минуты от полуночи (1440 — полночь следующего дня). */
export function dateAtMinutes(day: Date, minutes: number): Date {
  const result = startOfDay(day);
  result.setMinutes(minutes);
  return result;
}

/** Локальный ключ дня «YYYY-MM-DD». */
export function dayKey(date: Date): string {
  const y = date.getFullYear();
  const m = String(date.getMonth() + 1).padStart(2, "0");
  const d = String(date.getDate()).padStart(2, "0");
  return `${y}-${m}-${d}`;
}

/** Ключ дня «YYYY-MM-DD» → Date (локальная полночь). */
export function parseDayKey(key: string): Date {
  const [y, m, d] = key.split("-").map((part) => Number(part));
  return new Date(y, (m ?? 1) - 1, d ?? 1);
}

/** Понедельник — первый день недели. */
export const WEEK_STARTS_ON = 1;

/** Локальная полночь начала недели (1 = понедельник). */
export function startOfWeek(date: Date, weekStartsOn: number = WEEK_STARTS_ON): Date {
  const day = startOfDay(date);
  const shift = (day.getDay() - weekStartsOn + 7) % 7;
  return addDays(day, -shift);
}

export interface DateRange {
  from: Date;
  /** Эксклюзивная граница: `to` не входит в диапазон. */
  to: Date;
}

/** Диапазон недели: [понедельник 00:00, следующий понедельник 00:00). */
export function weekRange(anchor: Date, weekStartsOn: number = WEEK_STARTS_ON): DateRange {
  const from = startOfWeek(anchor, weekStartsOn);
  return { from, to: addDays(from, 7) };
}

/** Диапазон месяца: [1-е число 00:00, 1-е число следующего месяца). */
export function monthRange(anchor: Date): DateRange {
  const from = startOfDay(new Date(anchor.getFullYear(), anchor.getMonth(), 1));
  return { from, to: addMonths(from, 1) };
}

/** Сетка месяца: 42 дня (6 полных недель), покрывающих месяц. */
export function monthGridRange(anchor: Date, weekStartsOn: number = WEEK_STARTS_ON): DateRange {
  const from = startOfWeek(monthRange(anchor).from, weekStartsOn);
  return { from, to: addDays(from, 42) };
}

/** Дни сетки месяца. */
export function monthGridDays(anchor: Date, weekStartsOn: number = WEEK_STARTS_ON): Date[] {
  const { from, to } = monthGridRange(anchor, weekStartsOn);
  const days: Date[] = [];
  for (let day = from; day < to; day = addDays(day, 1)) days.push(day);
  return days;
}

/** Видимый диапазон представления. */
export function viewRange(
  view: "day" | "week" | "month" | "agenda",
  anchor: Date,
  weekStartsOn: number = WEEK_STARTS_ON,
): DateRange {
  switch (view) {
    case "day":
      return { from: startOfDay(anchor), to: endOfDay(anchor) };
    case "week":
      return weekRange(anchor, weekStartsOn);
    case "month":
    case "agenda":
      return monthGridRange(anchor, weekStartsOn);
  }
}

// --- Интервалы --------------------------------------------------------------

export interface Interval {
  start: Date;
  end: Date;
}

/** Полуоткрытые интервалы [start, end): касание границ — не пересечение. */
export function intervalsOverlap(a: Interval, b: Interval): boolean {
  return a.start.getTime() < b.end.getTime() && b.start.getTime() < a.end.getTime();
}

export function overlapMinutes(a: Interval, b: Interval): number {
  const start = Math.max(a.start.getTime(), b.start.getTime());
  const end = Math.min(a.end.getTime(), b.end.getTime());
  return Math.max(0, Math.round((end - start) / MS_PER_MINUTE));
}

/** Суммарная длина объединения интервалов (пересечения не считаются дважды). */
export function unionMinutes(intervals: readonly Interval[]): number {
  const sorted = [...intervals].sort((a, b) => a.start.getTime() - b.start.getTime());
  let total = 0;
  let cursor: Date | null = null;
  let end: Date | null = null;
  for (const interval of sorted) {
    if (cursor === null || end === null || interval.start.getTime() > end.getTime()) {
      if (cursor !== null && end !== null) {
        total += Math.round((end.getTime() - cursor.getTime()) / MS_PER_MINUTE);
      }
      cursor = interval.start;
      end = interval.end;
    } else if (interval.end.getTime() > end.getTime()) {
      end = interval.end;
    }
  }
  if (cursor !== null && end !== null) {
    total += Math.round((end.getTime() - cursor.getTime()) / MS_PER_MINUTE);
  }
  return total;
}

// --- Форматирование (данные в UTC, отображение локально) ---------------------

const timeFormatter = (timeZone?: string) =>
  new Intl.DateTimeFormat(getLocaleTag(), {
    hour: "2-digit",
    minute: "2-digit",
    hourCycle: "h23",
    timeZone,
  });

const dayTitleFormatter = (timeZone?: string) =>
  new Intl.DateTimeFormat(getLocaleTag(), {
    weekday: "short",
    day: "numeric",
    month: "long",
    timeZone,
  });

const monthTitleFormatter = (timeZone?: string) =>
  new Intl.DateTimeFormat(getLocaleTag(), { month: "long", year: "numeric", timeZone });

const shortDateFormatter = (timeZone?: string) =>
  new Intl.DateTimeFormat(getLocaleTag(), { day: "numeric", month: "short", timeZone });

/** «14:30». */
export function formatTime(date: Date, timeZone?: string): string {
  return timeFormatter(timeZone).format(date);
}

/** «пн, 5 января». */
export function formatDayTitle(date: Date, timeZone?: string): string {
  return dayTitleFormatter(timeZone).format(date);
}

/** «декабрь 2026». */
export function formatMonthTitle(date: Date, timeZone?: string): string {
  return monthTitleFormatter(timeZone).format(date);
}

/** «5 дек». */
export function formatShortDate(date: Date, timeZone?: string): string {
  return shortDateFormatter(timeZone).format(date);
}

/** «14:30 – 15:15». */
export function formatTimeRange(start: Date, end: Date, timeZone?: string): string {
  return `${formatTime(start, timeZone)} – ${formatTime(end, timeZone)}`;
}

/** «1 ч 30 мин» / «45 мин». */
export function formatDuration(minutes: number): string {
  const total = Math.max(0, Math.round(minutes));
  const hours = Math.floor(total / 60);
  const rest = total % 60;
  if (hours === 0) return t("date.minutesShort", { m: rest });
  if (rest === 0) return t("date.hoursShort", { h: hours });
  return t("date.hoursMinutesShort", { h: hours, m: rest });
}

/** Часовой пояс отображения (локальный). */
export function localTimeZone(): string {
  return Intl.DateTimeFormat().resolvedOptions().timeZone;
}
