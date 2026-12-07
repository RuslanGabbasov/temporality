/**
 * Раскладка календарной шкалы дня: позиции встреч и временных блоков,
 * разрешение пересечений по колонкам, линия «сейчас» (§19.1).
 * Чистые функции — тестируются без DOM.
 */

export interface TimelineEntry {
  id: string;
  kind: "event" | "block";
  title: string;
  start: Date;
  end: Date;
  focus?: boolean;
  meeting?: boolean;
}

export interface PositionedEntry extends TimelineEntry {
  /** Смещение от верха шкалы, 0..1. */
  top: number;
  /** Высота, 0..1 (с учётом минимальной видимой высоты). */
  height: number;
  /** Номер колонки внутри кластера пересечений, 0-based. */
  column: number;
  /** Всего колонок в кластере пересечений. */
  columns: number;
}

export interface TimelineLayout {
  dayStartHour: number;
  dayEndHour: number;
  hours: number[];
  entries: PositionedEntry[];
  /** Позиция текущего момента, 0..1, или null вне диапазона. */
  now: number | null;
}

export interface TimelineOptions {
  dayStartHour?: number;
  dayEndHour?: number;
  now?: Date;
  /** Минимальная высота блока, 0..1 (чтобы короткие встречи были видны). */
  minHeight?: number;
}

function clamp01(value: number): number {
  return Math.min(1, Math.max(0, value));
}

/**
 * Позиционирование записей шкалы. Пересекающиеся записи получают
 * соседние колонки внутри своего кластера пересечений.
 */
export function buildTimelineLayout(
  entries: TimelineEntry[],
  day: Date,
  options: TimelineOptions = {},
): TimelineLayout {
  const dayStartHour = options.dayStartHour ?? 7;
  const dayEndHour = options.dayEndHour ?? 22;
  const minHeight = options.minHeight ?? 0.012;
  const now = options.now;

  const windowStart = new Date(day);
  windowStart.setHours(dayStartHour, 0, 0, 0);
  const windowEnd = new Date(day);
  windowEnd.setHours(dayEndHour, 0, 0, 0);
  const spanMs = Math.max(1, windowEnd.getTime() - windowStart.getTime());

  const hours: number[] = [];
  for (let h = dayStartHour; h <= dayEndHour; h += 1) hours.push(h);

  const fraction = (date: Date): number => clamp01((date.getTime() - windowStart.getTime()) / spanMs);

  // 1. Сортировка по началу и группировка в кластеры пересечений.
  const sorted = [...entries].sort(
    (a, b) => a.start.getTime() - b.start.getTime() || a.end.getTime() - b.end.getTime(),
  );
  const clusters: TimelineEntry[][] = [];
  let cluster: TimelineEntry[] = [];
  let clusterEnd = -Infinity;
  for (const entry of sorted) {
    if (cluster.length > 0 && entry.start.getTime() >= clusterEnd) {
      clusters.push(cluster);
      cluster = [];
      clusterEnd = -Infinity;
    }
    cluster.push(entry);
    clusterEnd = Math.max(clusterEnd, entry.end.getTime());
  }
  if (cluster.length > 0) clusters.push(cluster);

  // 2. Назначение колонок внутри кластера.
  const positioned: PositionedEntry[] = [];
  for (const group of clusters) {
    const columnEnds: number[] = [];
    const assigned: Array<{ entry: TimelineEntry; column: number }> = [];
    for (const entry of group) {
      let column = 0;
      while (columnEnds[column] !== undefined && columnEnds[column] > entry.start.getTime()) {
        column += 1;
      }
      columnEnds[column] = entry.end.getTime();
      assigned.push({ entry, column });
    }
    for (const { entry, column } of assigned) {
      const top = fraction(entry.start);
      positioned.push({
        ...entry,
        top,
        height: Math.max(minHeight, fraction(entry.end) - top),
        column,
        columns: columnEnds.length,
      });
    }
  }

  // 3. Линия «сейчас».
  let nowFraction: number | null = null;
  if (now) {
    const t = now.getTime();
    if (t >= windowStart.getTime() && t <= windowEnd.getTime()) {
      nowFraction = (t - windowStart.getTime()) / spanMs;
    }
  }

  return { dayStartHour, dayEndHour, hours, entries: positioned, now: nowFraction };
}

/**
 * Смещение перетаскивания блока (минуты), приведённое к видимому окну дня:
 * блок не уезжает за шкалу.
 */
export function clampDragDelta(
  startMinutes: number,
  endMinutes: number,
  deltaMinutes: number,
  windowStartMinutes: number,
  windowEndMinutes: number,
): number {
  let delta = deltaMinutes;
  if (startMinutes + delta < windowStartMinutes) {
    delta = windowStartMinutes - startMinutes;
  }
  if (endMinutes + delta > windowEndMinutes) {
    delta = windowEndMinutes - endMinutes;
  }
  return delta;
}
