/**
 * Week View (§4.3): планирование рабочей недели и оценка загрузки по дням.
 */

import { useMemo, useState } from "react";

import type { CalendarConflict, CalendarEvent, TimeBlock } from "../../api/types";

import { layoutItems, columnLeft, columnWidth, type LayoutSpan } from "./layout";
import type { CreateBlockInput } from "./model";
import { workingMinutes } from "./model";
import { fitWindow, isWorkday, type DayWindow } from "./weekWindow";
import { TASK_DRAG_MIME, draggingTaskDuration, type TaskDragPayload } from "./TaskTray";
import { DEFAULT_BLOCK_MINUTES, blockDropPlacement } from "./snap";
import {
  dateAtMinutes,
  formatDayTitle,
  formatDuration,
  formatTime,
  formatTimeRange,
  isSameDay,
  minutesOfDay,
  startOfDay,
  unionMinutes,
  weekRange,
} from "./time";
import { sourceColor } from "./sources";
import { useLocale } from "../../i18n";

const PX_PER_HOUR = 40;
const PX_PER_MIN = PX_PER_HOUR / 60;
const GUTTER_WIDTH = 44;

export interface WeekViewProps {
  anchor: Date;
  events: CalendarEvent[];
  occurrences: TimeBlock[];
  conflictsForDay: (day: Date) => CalendarConflict[];
  onCreateBlock: (input: CreateBlockInput) => void;
  /** Перенос запланированного блока на другой день/время (сдвигает серию). */
  onMoveOccurrence: (occurrence: TimeBlock, start: Date, end: Date) => void;
  /** Удаление запланированного блока (серия целиком). */
  onDeleteOccurrence?: (occurrence: TimeBlock) => void;
  /** Выделенный блок (id вхождения) и его снятие/установка. */
  selectedId?: string | null;
  onSelect?: (id: string | null) => void;
  onOpenDay: (day: Date) => void;
  /** Рабочая неделя: показывать только Пн–Пт (настройка календаря). */
  workWeek?: boolean;
}

/** Мим переноса уже запланированного блока между колонками недели. */
export const BLOCK_DRAG_MIME = "application/x-temporality-block";

interface BlockDragPayload {
  id: string;
  /** Захват внутри бара (минуты от его начала) — блок встаёт под курсор. */
  grabOffsetMin: number;
}

export type { BlockDragPayload };

/** Данные перетаскиваемого бара: dataTransfer в dragover нечитаем, держим в состоянии. */
interface BlockDragInfo {
  id: string;
  grabOffsetMin: number;
  durationMinutes: number;
}

/** Призрак посадки: куда встанет блок при дропе в колонку (минуты от полуночи). */
interface DropGhost {
  dayIso: string;
  startMin: number;
  endMin: number;
}

interface DayColumn {
  day: Date;
  spans: (LayoutSpan & { id: string; title: string; color: string; isBlock: boolean; focus: boolean })[];
}

export function WeekView({
  anchor,
  events,
  occurrences,
  conflictsForDay,
  onCreateBlock,
  onMoveOccurrence,
  onDeleteOccurrence,
  selectedId,
  onSelect,
  onOpenDay,
  workWeek = true,
}: WeekViewProps) {
  const { t } = useLocale();
  // Подсветка колонки-приёмника, призрак посадки и перетаскиваемый бар.
  const [dropDayIso, setDropDayIso] = useState<string | null>(null);
  const [dragInfo, setDragInfo] = useState<BlockDragInfo | null>(null);
  const [ghost, setGhost] = useState<DropGhost | null>(null);
  const { from } = useMemo(() => weekRange(anchor), [anchor]);
  const days = useMemo(() => {
    const week = Array.from({ length: 7 }, (_, index) => addDaysIndex(from, index));
    return workWeek ? week.filter(isWorkday) : week;
  }, [from, workWeek]);

  const columns = useMemo<DayColumn[]>(
    () =>
      days.map((day) => {
        const dayStartMs = day.getTime();
        const dayEndMs = addDaysIndex(day, 1).getTime();
        const spans: DayColumn["spans"] = [];
        for (const event of events) {
          const start = new Date(event.start);
          const end = new Date(event.end);
          if (event.all_day) continue;
          if (start.getTime() >= dayEndMs || end.getTime() <= dayStartMs) continue;
          spans.push({
            id: event.id,
            title: event.title,
            color: sourceColor(event.calendar_id),
            isBlock: false,
            focus: false,
            start: new Date(Math.max(start.getTime(), dayStartMs)),
            end: new Date(Math.min(end.getTime(), dayEndMs)),
          });
        }
        for (const block of occurrences) {
          const start = new Date(block.start);
          const end = new Date(block.end);
          if (start.getTime() >= dayEndMs || end.getTime() <= dayStartMs) continue;
          spans.push({
            id: block.id,
            title: block.title,
            color: block.focus ? "var(--color-accent)" : "var(--color-info)",
            isBlock: true,
            focus: block.focus,
            start: new Date(Math.max(start.getTime(), dayStartMs)),
            end: new Date(Math.min(end.getTime(), dayEndMs)),
          });
        }
        return { day, spans };
      }),
    [days, events, occurrences],
  );

  const budget = workingMinutes();

  // Окно дня по крайним событиям (стиль morgen.so): ночь сворачивается,
  // дню остаётся место. Общее окно — колонки делят одну шкалу.
  const dayWindow = useMemo<DayWindow>(() => {
    let earliest: number | undefined;
    let latest: number | undefined;
    for (const column of columns) {
      const dayMs = startOfDay(column.day).getTime();
      for (const span of column.spans) {
        const startMin = (span.start.getTime() - dayMs) / 60_000;
        const endMin = (span.end.getTime() - dayMs) / 60_000;
        earliest = earliest === undefined ? startMin : Math.min(earliest, startMin);
        latest = latest === undefined ? endMin : Math.max(latest, endMin);
      }
    }
    return fitWindow(earliest, latest);
  }, [columns]);

  const gridTemplate = `${GUTTER_WIDTH}px repeat(${columns.length}, 1fr)`;
  const hourMarks: number[] = [];
  for (let minute = dayWindow.startMinutes; minute < dayWindow.endMinutes; minute += 60) {
    hourMarks.push(minute);
  }

  return (
    <section className="cal-week" aria-label={t("calendar.weekPlanning")}>
      <div className="cal-week-head" style={{ gridTemplateColumns: gridTemplate }}>
        <span aria-hidden="true" />
        {columns.map(({ day, spans }) => {
          const busy = unionMinutes(spans);
          const ratio = busy / budget;
          const loadClass = ratio > 1 ? "cal-load--over" : ratio > 0.75 ? "cal-load--high" : "cal-load--ok";
          const conflictCount = conflictsForDay(day).length;
          return (
            <button
              key={day.toISOString()}
              type="button"
              className={`cal-week-day${isSameDay(day, new Date()) ? " cal-week-day--today" : ""}`}
              onClick={() => onOpenDay(day)}
              title={t("calendar.openDay", { day: formatDayTitle(day) })}
            >
              <span className="cal-week-day-title">{formatDayTitle(day)}</span>
              <span className={`cal-load ${loadClass}`}>
                {formatDuration(busy)} / {formatDuration(budget)}
              </span>
              {conflictCount > 0 && <span className="cal-badge cal-badge--danger">{conflictCount}</span>}
            </button>
          );
        })}
      </div>

      <div className="cal-week-body" style={{ gridTemplateColumns: gridTemplate }}>
        <div className="cal-week-gutter" aria-hidden="true">
          {hourMarks.map((minute) => (
            <span
              key={minute}
              className="cal-week-gutter-label"
              style={{ top: (minute - dayWindow.startMinutes) * PX_PER_MIN }}
            >
              {`${String(Math.floor(minute / 60)).padStart(2, "0")}:00`}
            </span>
          ))}
        </div>
        {columns.map(({ day, spans }) => {
          const placed = layoutItems(spans);
          const dayIso = day.toISOString();
          return (
            <div
              key={dayIso}
              className={`cal-week-col${dropDayIso === dayIso ? " cal-week-col--drop" : ""}`}
              style={{ height: (dayWindow.endMinutes - dayWindow.startMinutes) * PX_PER_MIN }}
              onClick={() => onSelect?.(null)}
              onDragOver={(event) => {
                event.preventDefault();
                const movingBlock = event.dataTransfer.types.includes(BLOCK_DRAG_MIME);
                event.dataTransfer.dropEffect = movingBlock ? "move" : "copy";
                setDropDayIso(dayIso);

                // Призрак посадки: читать dataTransfer в dragover нельзя, поэтому
                // длительность и захват берём из состояния (блок) или лотка (задача).
                const rect = event.currentTarget.getBoundingClientRect();
                const rawStart = dayWindow.startMinutes + (event.clientY - rect.top) / PX_PER_MIN;
                let placement: { startMin: number; endMin: number } | null = null;
                if (movingBlock && dragInfo) {
                  placement = blockDropPlacement(rawStart - dragInfo.grabOffsetMin, dragInfo.durationMinutes);
                } else if (event.dataTransfer.types.includes(TASK_DRAG_MIME)) {
                  placement = blockDropPlacement(rawStart, draggingTaskDuration() ?? DEFAULT_BLOCK_MINUTES);
                } else if (ghost?.dayIso === dayIso) {
                  setGhost(null);
                }
                if (placement) setGhost({ dayIso, startMin: placement.startMin, endMin: placement.endMin });
              }}
              onDragLeave={(event) => {
                // leave всплывает и от детей (баров) — чистим только при
                // уходе за пределы колонки.
                if (!event.currentTarget.contains(event.relatedTarget as Node | null)) {
                  setDropDayIso((current) => (current === dayIso ? null : current));
                  setGhost((current) => (current?.dayIso === dayIso ? null : current));
                }
              }}
              onDrop={(event) => {
                event.preventDefault();
                setDropDayIso(null);
                setGhost(null);
                const rect = event.currentTarget.getBoundingClientRect();

                // Перенос существующего блока: тот же день/время, где бросили.
                const blockRaw = event.dataTransfer.getData(BLOCK_DRAG_MIME);
                if (blockRaw) {
                  let payload: BlockDragPayload;
                  try {
                    payload = JSON.parse(blockRaw) as BlockDragPayload;
                  } catch {
                    return;
                  }
                  const occurrence = occurrences.find((block) => block.id === payload.id);
                  if (!occurrence) return;
                  const durationMinutes = Math.round(
                    (new Date(occurrence.end).getTime() - new Date(occurrence.start).getTime()) / 60_000,
                  );
                  const rawStart =
                    dayWindow.startMinutes + (event.clientY - rect.top) / PX_PER_MIN - payload.grabOffsetMin;
                  const { startMin, endMin } = blockDropPlacement(rawStart, durationMinutes);
                  onMoveOccurrence(occurrence, dateAtMinutes(day, startMin), dateAtMinutes(day, endMin));
                  return;
                }

                // Новая задача из лотка: создание блока под точку дропа.
                const raw = event.dataTransfer.getData(TASK_DRAG_MIME);
                if (!raw) return;
                let payload: TaskDragPayload;
                try {
                  payload = JSON.parse(raw) as TaskDragPayload;
                } catch {
                  return;
                }
                const rawStart = dayWindow.startMinutes + (event.clientY - rect.top) / PX_PER_MIN;
                const { startMin, endMin } = blockDropPlacement(rawStart, payload.durationMinutes);
                onCreateBlock({
                  title: payload.title,
                  start: dateAtMinutes(day, startMin),
                  end: dateAtMinutes(day, endMin),
                  taskId: payload.taskId,
                });
              }}
            >
              {ghost && ghost.dayIso === dayIso && (
                <div
                  className="cal-drop-ghost"
                  style={{
                    top: (ghost.startMin - dayWindow.startMinutes) * PX_PER_MIN,
                    height: Math.max(10, (ghost.endMin - ghost.startMin) * PX_PER_MIN),
                  }}
                  aria-hidden="true"
                />
              )}
              {placed.map(({ item: span, column, columns: total }) => (
                <div
                  key={span.id}
                  className={
                    span.isBlock
                      ? `cal-week-bar cal-week-bar--block${dragInfo?.id === span.id ? " cal-week-bar--dragging" : ""}${selectedId === span.id ? " cal-week-bar--selected" : ""}`
                      : "cal-week-bar"
                  }
                  style={{
                    top: (minutesOfDay(span.start) - dayWindow.startMinutes) * PX_PER_MIN,
                    height: Math.max(10, ((span.end.getTime() - span.start.getTime()) / 60_000) * PX_PER_MIN),
                    left: `${columnLeft(column, total)}%`,
                    width: `${columnWidth(total)}%`,
                    borderLeftColor: span.color,
                  }}
                  title={`${span.title} (${formatTimeRange(span.start, span.end)})`}
                  onDoubleClick={() => onOpenDay(day)}
                  onClick={(event) => {
                    if (!span.isBlock) return;
                    // Не считать кликом по колонке (снимает выделение).
                    event.stopPropagation();
                    onSelect?.(selectedId === span.id ? null : span.id);
                  }}
                  draggable={span.isBlock}
                  onDragStart={(event) => {
                    if (!span.isBlock) return;
                    const occurrence = occurrences.find((block) => block.id === span.id);
                    const durationMinutes = occurrence
                      ? Math.round((new Date(occurrence.end).getTime() - new Date(occurrence.start).getTime()) / 60_000)
                      : Math.round((span.end.getTime() - span.start.getTime()) / 60_000);
                    const rect = event.currentTarget.getBoundingClientRect();
                    const grabOffsetMin = Math.max(0, Math.min(durationMinutes, (event.clientY - rect.top) / PX_PER_MIN));
                    const payload: BlockDragPayload = { id: span.id, grabOffsetMin: Math.round(grabOffsetMin) };
                    event.dataTransfer.setData(BLOCK_DRAG_MIME, JSON.stringify(payload));
                    event.dataTransfer.effectAllowed = "move";
                    setDragInfo({ id: span.id, grabOffsetMin: payload.grabOffsetMin, durationMinutes });
                  }}
                  onDragEnd={() => {
                    setDragInfo(null);
                    setDropDayIso(null);
                    setGhost(null);
                  }}
                >
                  {span.focus && <span title={t("calendar.sugg.focusTime")}>★ </span>}
                  {span.title}
                  <small>{formatTime(span.start)}</small>
                  {span.isBlock && selectedId === span.id && (
                    <button
                      type="button"
                      className="cal-block-delete"
                      aria-label={t("calendar.deleteBlock")}
                      title={t("calendar.deleteBlock")}
                      onClick={(event) => {
                        event.stopPropagation();
                        const occurrence = occurrences.find((block) => block.id === span.id);
                        if (occurrence) onDeleteOccurrence?.(occurrence);
                        onSelect?.(null);
                      }}
                    >
                      ×
                    </button>
                  )}
                </div>
              ))}
            </div>
          );
        })}
      </div>

      <p className="cal-hint">
        Загрузка — обязательства дня относительно рабочего времени {formatDuration(budget)}. Перетаскивайте
        запланированные блоки между днями; двойной клик по дню открывает Day View.
      </p>
    </section>
  );
}

function addDaysIndex(date: Date, days: number): Date {
  const next = new Date(date);
  next.setDate(next.getDate() + days);
  return next;
}
