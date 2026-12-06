/**
 * Multi-calendar (§4.3): объединение календарей с визуальным различием источников.
 * Источник определяется по `calendar_id` / `source.system`; цвет назначается детерминированно.
 */

import type { CalendarEvent, TimeBlock } from "../../api/types";

export interface CalendarSource {
  id: string;
  label: string;
  /** Внешняя система (Google, M365 и т.п.) или «local». */
  system: string;
  /** CSS-переменная цвета из calendar.css (--cal-N). */
  color: string;
  eventsCount: number;
  blocksCount: number;
}

export const CALENDAR_COLOR_COUNT = 8;

/** Детерминированная палитра источников: цвет стабилен между сессиями. */
export function sourceColor(id: string): string {
  let hash = 0;
  for (let i = 0; i < id.length; i += 1) {
    hash = (hash * 31 + id.charCodeAt(i)) | 0;
  }
  const index = (Math.abs(hash) % CALENDAR_COLOR_COUNT) + 1;
  return `var(--cal-${index})`;
}

const LOCAL_CALENDAR_ID = "local";

/** Источники из событий и блоков, отсортированные по id. */
export function collectSources(
  events: readonly CalendarEvent[],
  blocks: readonly TimeBlock[],
): CalendarSource[] {
  const map = new Map<string, CalendarSource>();
  const ensure = (calendarId: string | undefined, system: string | undefined): CalendarSource => {
    const id = calendarId ?? LOCAL_CALENDAR_ID;
    const existing = map.get(id);
    if (existing) return existing;
    const source: CalendarSource = {
      id,
      label: id,
      system: system ?? "local",
      color: sourceColor(id),
      eventsCount: 0,
      blocksCount: 0,
    };
    map.set(id, source);
    return source;
  };
  for (const event of events) {
    const source = ensure(event.calendar_id, event.source?.system);
    source.eventsCount += 1;
  }
  for (const block of blocks) {
    const source = ensure(block.calendar_id, undefined);
    source.blocksCount += 1;
  }
  return [...map.values()].sort((a, b) => a.id.localeCompare(b.id));
}

interface HasCalendar {
  calendar_id?: string;
}

/**
 * Фильтр по видимым источникам. `visible === null` — показать все.
 * Блоки без `calendar_id` относятся к локальному источнику.
 */
export function filterBySources<T extends HasCalendar>(
  items: readonly T[],
  visible: ReadonlySet<string> | null,
): T[] {
  if (visible === null) return [...items];
  return items.filter((item) => visible.has(item.calendar_id ?? LOCAL_CALENDAR_ID));
}

export { LOCAL_CALENDAR_ID };
