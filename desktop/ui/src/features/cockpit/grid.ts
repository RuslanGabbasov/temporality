/**
 * Сетка рабочего пространства Cockpit (§12.3): расстановка, перенос и размер
 * виджетов без сторонних библиотек. Детерминированная математика раскладки — тестируема.
 */

import type { WidgetPosition } from "../../api/types";

export const GRID_COLUMNS = 12;
export const MIN_WIDGET_W = 2;
export const MAX_WIDGET_W = 12;
export const MIN_WIDGET_H = 1;
export const MAX_WIDGET_H = 8;

export interface GridItem {
  id: string;
  position: WidgetPosition;
}

export function clampPosition(
  position: WidgetPosition,
  columns: number = GRID_COLUMNS,
): WidgetPosition {
  const w = Math.min(Math.max(position.w, MIN_WIDGET_W), Math.min(MAX_WIDGET_W, columns));
  const h = Math.min(Math.max(position.h, MIN_WIDGET_H), MAX_WIDGET_H);
  const x = Math.min(Math.max(position.x, 0), columns - w);
  const y = Math.max(position.y, 0);
  return { x, y, w, h };
}

export function overlaps(a: WidgetPosition, b: WidgetPosition): boolean {
  return a.x < b.x + b.w && b.x < a.x + a.w && a.y < b.y + b.h && b.y < a.y + a.h;
}

/**
 * Перестановка виджетов: `priorityId` остаётся ровно там, где его оставил
 * пользователь, остальные подтягиваются вверх без пересечений.
 */
export function relayout(
  items: GridItem[],
  priorityId?: string,
  columns: number = GRID_COLUMNS,
): Record<string, WidgetPosition> {
  const result: Record<string, WidgetPosition> = {};
  const placed: WidgetPosition[] = [];

  const priority = items.find((item) => item.id === priorityId);
  const ordered = items
    .filter((item) => item.id !== priorityId)
    .map((item) => ({ ...item, position: clampPosition(item.position, columns) }))
    .sort((a, b) => a.position.y - b.position.y || a.position.x - b.position.x || a.id.localeCompare(b.id));

  if (priority) {
    const position = clampPosition(priority.position, columns);
    result[priority.id] = position;
    placed.push(position);
  }

  for (const item of ordered) {
    const { w, h, x } = item.position;
    let y = item.position.y;
    while (placed.some((other) => overlaps({ x, y, w, h }, other))) {
      y += 1;
    }
    while (y > 0 && !placed.some((other) => overlaps({ x, y: y - 1, w, h }, other))) {
      y -= 1;
    }
    const position = { x, y, w, h };
    result[item.id] = position;
    placed.push(position);
  }
  return result;
}

/**
 * Авто-раскладка: виджеты заполняют сетку слева направо и сверху вниз,
 * переносясь на новую строку, когда не помещаются по ширине.
 */
export function packWidgets(items: GridItem[], columns: number = GRID_COLUMNS): Record<string, WidgetPosition> {
  const result: Record<string, WidgetPosition> = {};
  let x = 0;
  let rowY = 0;
  let rowHeight = 0;
  const ordered = [...items].sort(
    (a, b) => a.position.y - b.position.y || a.position.x - b.position.x || a.id.localeCompare(b.id),
  );
  for (const item of ordered) {
    const { w, h } = clampPosition(item.position, columns);
    if (x + w > columns) {
      x = 0;
      rowY += rowHeight;
      rowHeight = 0;
    }
    result[item.id] = { x, y: rowY, w, h };
    x += w;
    rowHeight = Math.max(rowHeight, h);
  }
  return result;
}

/** Перенос виджета в колонку/строку сетки (drag&drop). */
export function moveItem(
  items: GridItem[],
  id: string,
  x: number,
  y: number,
  columns: number = GRID_COLUMNS,
): Record<string, WidgetPosition> {
  return relayout(
    items.map((item) =>
      item.id === id ? { ...item, position: { ...item.position, x, y } } : item,
    ),
    id,
    columns,
  );
}

/** Изменение размера виджета с ограничением по сетке. */
export function resizeItem(
  items: GridItem[],
  id: string,
  w: number,
  h: number,
  columns: number = GRID_COLUMNS,
): Record<string, WidgetPosition> {
  return relayout(
    items.map((item) =>
      item.id === id ? { ...item, position: { ...item.position, w, h } } : item,
    ),
    id,
    columns,
  );
}
