/**
 * Вертикальное окно шкалы недели (стиль morgen.so): ночь без событий
 * сворачивается, дню достаётся место. Чистые функции — тестируются без DOM.
 */

import { WORK_WINDOW } from "./model";

export interface DayWindow {
  /** Начало видимого окна, минуты от полуночи. */
  startMinutes: number;
  /** Конец видимого окна, минуты от полуночи. */
  endMinutes: number;
}

const HOUR = 60;
const TOTAL_MINUTES = 24 * HOUR;
/** Отступ от крайних событий и границ рабочего окна. */
export const WINDOW_PADDING = HOUR;
/** Окно не уже4 часов — иначе шкала превращается в полоску. */
export const MIN_WINDOW_MINUTES = 4 * HOUR;

/** Будни (Пн–Пт): колонки рабочей недели. */
export function isWorkday(date: Date): boolean {
  const day = date.getDay();
  return day >= 1 && day <= 5;
}

/**
 * Окно дня по крайним событиям: рабочее время ± час и дальше, если события
 * выходят за него. Границы выравниваются по часам и не выходят за сутки.
 */
export function fitWindow(earliestMinute?: number, latestMinute?: number): DayWindow {
  let start = WORK_WINDOW.startMinutes - WINDOW_PADDING;
  let end = WORK_WINDOW.endMinutes + WINDOW_PADDING;
  if (earliestMinute !== undefined) start = Math.min(start, earliestMinute);
  if (latestMinute !== undefined) end = Math.max(end, latestMinute);
  start = Math.floor(Math.max(0, start) / HOUR) * HOUR;
  end = Math.ceil(Math.min(TOTAL_MINUTES, end) / HOUR) * HOUR;
  if (end - start < MIN_WINDOW_MINUTES) {
    if (end + (MIN_WINDOW_MINUTES - (end - start)) <= TOTAL_MINUTES) {
      end = start + MIN_WINDOW_MINUTES;
    } else {
      start = Math.max(0, end - MIN_WINDOW_MINUTES);
    }
  }
  return { startMinutes: start, endMinutes: end };
}
