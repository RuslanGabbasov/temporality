/**
 * Локальные модели представлений календаря (S3, §4).
 * Доменные типы (CalendarEvent, TimeBlock и т.д.) живут в `api/types.ts` и не дублируются.
 */

import type { CalendarEvent, RecurrenceRule, TaskId, TimeBlock } from "../../api/types";
import type { MessageKey } from "../../i18n";

/** Представления календаря (§4.3). */
export type CalendarViewId = "day" | "week" | "month" | "agenda";

export const CALENDAR_VIEWS: readonly CalendarViewId[] = ["day", "week", "month", "agenda"];

export const VIEW_TITLES: Record<CalendarViewId, MessageKey> = {
  day: "calendar.view.day",
  week: "calendar.view.week",
  month: "calendar.view.month",
  agenda: "calendar.view.agenda",
};

/**
 * Ввод для создания временного блока. Блок — выделение времени под существующее
 * обязательство; `taskId` опционален, блок не становится задачей (§4.4).
 */
export interface CreateBlockInput {
  title: string;
  start: Date;
  end: Date;
  taskId?: TaskId;
  focus?: boolean;
  recurrence?: RecurrenceRule;
}

export interface TimedItemBase {
  id: string;
  title: string;
  start: Date;
  end: Date;
}

/** Элемент временной шкалы: встреча из внешнего календаря. */
export interface EventItem extends TimedItemBase {
  kind: "event";
  event: CalendarEvent;
}

/** Элемент временной шкалы: временной блок (в т.ч. вхождение повторяющейся серии). */
export interface BlockItem extends TimedItemBase {
  kind: "block";
  block: TimeBlock;
  /** `true` для вхождений серии; перетаскивание сдвигает всю серию. */
  recurring: boolean;
  /** Номер вхождения в серии (0 — исходный блок). */
  occurrence: number;
}

export type TimedItem = EventItem | BlockItem;

/** Свободный интервал в пределах дня. */
export interface TimeGap {
  start: Date;
  end: Date;
}

/** Рабочее окно дня, используемое для загрузки, свободных интервалов и перегрузки. */
export const WORK_WINDOW = {
  startMinutes: 9 * 60,
  endMinutes: 18 * 60,
} as const;

export function workingMinutes(): number {
  return WORK_WINDOW.endMinutes - WORK_WINDOW.startMinutes;
}

export function itemMinutes(item: { start: Date; end: Date }): number {
  return Math.max(0, Math.round((item.end.getTime() - item.start.getTime()) / 60_000));
}
