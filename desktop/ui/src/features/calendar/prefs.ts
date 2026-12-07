/**
 * Настройки представлений календаря (UI-предпочтения, localStorage).
 * Хранение такое же аккуратное, как у темы: без localStorage настройка
 * действует только на текущий сеанс.
 */

const WORK_WEEK_KEY = "temporality.calendar.workWeek";

/** Рабочая неделя (Пн–Пт) включена по умолчанию — выходные прячутся из шкалы. */
export function loadWorkWeek(): boolean {
  try {
    const raw = globalThis.localStorage?.getItem(WORK_WEEK_KEY);
    return raw !== "0";
  } catch {
    return true;
  }
}

export function storeWorkWeek(value: boolean): void {
  try {
    globalThis.localStorage?.setItem(WORK_WEEK_KEY, value ? "1" : "0");
  } catch {
    // localStorage недоступен (приватный режим) — настройка живёт в сеансе.
  }
}
