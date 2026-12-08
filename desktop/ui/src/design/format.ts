/**
 * Форматирование дат и длительностей для экранов.
 * Чистые функции — тестируются без DOM. Локаль берётся из i18n-слоя.
 */

import { t } from "../i18n";

const DAY_MS = 24 * 60 * 60 * 1000;

export function startOfDay(date: Date): Date {
  const d = new Date(date);
  d.setHours(0, 0, 0, 0);
  return d;
}

/** Локальная дата `YYYY-MM-DD` — для сравнения «тот же день». */
export function dayKey(date: Date): string {
  const y = date.getFullYear();
  const m = String(date.getMonth() + 1).padStart(2, "0");
  const d = String(date.getDate()).padStart(2, "0");
  return `${y}-${m}-${d}`;
}

export function isSameDay(a: Date, b: Date): boolean {
  return dayKey(a) === dayKey(b);
}

export function addDays(date: Date, days: number): Date {
  return new Date(date.getTime() + days * DAY_MS);
}

const WEEKDAY_KEYS = ["date.wd.0", "date.wd.1", "date.wd.2", "date.wd.3", "date.wd.4", "date.wd.5", "date.wd.6"] as const;
const MONTH_KEYS = [
  "date.mon.0",
  "date.mon.1",
  "date.mon.2",
  "date.mon.3",
  "date.mon.4",
  "date.mon.5",
  "date.mon.6",
  "date.mon.7",
  "date.mon.8",
  "date.mon.9",
  "date.mon.10",
  "date.mon.11",
] as const;

/** «Mon, 8 Dec» / «12 Dec» в зависимости от близости дня. */
export function formatDayLabel(date: Date, now: Date = new Date()): string {
  const today = startOfDay(now);
  const target = startOfDay(date);
  const diffDays = Math.round((target.getTime() - today.getTime()) / DAY_MS);
  if (diffDays === 0) return t("date.today");
  if (diffDays === 1) return t("date.tomorrow");
  if (diffDays === -1) return t("date.yesterday");
  const weekday = t(WEEKDAY_KEYS[target.getDay()]);
  const day = target.getDate();
  const month = t(MONTH_KEYS[target.getMonth()]);
  return diffDays > 1 && diffDays < 7 ? `${weekday}, ${day} ${month}` : `${day} ${month}`;
}

/** «09:30». */
export function formatTime(date: Date): string {
  const h = String(date.getHours()).padStart(2, "0");
  const m = String(date.getMinutes()).padStart(2, "0");
  return `${h}:${m}`;
}

/** «Today 18:00», «Tomorrow», «8 Dec» — подпись срока. */
export function formatDue(dueAt: string | undefined, now: Date = new Date()): string {
  if (!dueAt) return "";
  const due = new Date(dueAt);
  if (Number.isNaN(due.getTime())) return "";
  const label = formatDayLabel(due, now);
  return isSameDay(due, now) ? `${label} ${formatTime(due)}` : label;
}

export function isOverdue(dueAt: string | undefined, now: Date = new Date()): boolean {
  if (!dueAt) return false;
  const due = new Date(dueAt);
  return !Number.isNaN(due.getTime()) && due.getTime() < now.getTime();
}

/** 45 → «45m», 90 → «1h 30m». */
export function formatMinutes(minutes: number | undefined): string {
  if (minutes === undefined || !Number.isFinite(minutes) || minutes <= 0) return "";
  const total = Math.round(minutes);
  const h = Math.floor(total / 60);
  const m = total % 60;
  if (h === 0) return t("date.minutesShort", { m });
  if (m === 0) return t("date.hoursShort", { h });
  return t("date.hoursMinutesShort", { h, m });
}

/** «0.4» → «40%». */
export function formatPercent(value: number | undefined): string {
  if (value === undefined || !Number.isFinite(value)) return "";
  return `${Math.round(Math.min(1, Math.max(0, value)) * 100)}%`;
}

/** Значение уже в ПРОЦЕНТАХ 0..100 (считает сервер, §5.2): «60» → «60%», absent → «—». */
export function formatPercentValue(value: number | undefined): string {
  if (value === undefined || !Number.isFinite(value)) return "—";
  return `${Math.round(Math.min(100, Math.max(0, value)))}%`;
}
