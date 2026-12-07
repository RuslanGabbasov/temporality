/**
 * Week View (§4.3): планирование рабочей недели и оценка загрузки по дням.
 */

import { useMemo } from "react";

import type { CalendarConflict, CalendarEvent, TimeBlock } from "../../api/types";

import { layoutItems, columnLeft, columnWidth, type LayoutSpan } from "./layout";
import type { CreateBlockInput } from "./model";
import { workingMinutes } from "./model";
import { fitWindow, isWorkday, type DayWindow } from "./weekWindow";
import { TASK_DRAG_MIME, type TaskDragPayload } from "./TaskTray";
import { MIN_BLOCK_MINUTES, snapMinutes } from "./snap";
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
  onOpenDay: (day: Date) => void;
  /** Рабочая неделя: показывать только Пн–Пт (настройка календаря). */
  workWeek?: boolean;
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
  onOpenDay,
  workWeek = true,
}: WeekViewProps) {
  const { t } = useLocale();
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
          return (
            <div
              key={day.toISOString()}
              className="cal-week-col"
              style={{ height: (dayWindow.endMinutes - dayWindow.startMinutes) * PX_PER_MIN }}
              onDragOver={(event) => {
                event.preventDefault();
                event.dataTransfer.dropEffect = "copy";
              }}
              onDrop={(event) => {
                event.preventDefault();
                const raw = event.dataTransfer.getData(TASK_DRAG_MIME);
                if (!raw) return;
                let payload: TaskDragPayload;
                try {
                  payload = JSON.parse(raw) as TaskDragPayload;
                } catch {
                  return;
                }
                const rect = event.currentTarget.getBoundingClientRect();
                const rawStart = dayWindow.startMinutes + (event.clientY - rect.top) / PX_PER_MIN;
                const startMin = Math.max(
                  0,
                  Math.min(24 * 60 - MIN_BLOCK_MINUTES, snapMinutes(rawStart, 15)),
                );
                onCreateBlock({
                  title: payload.title,
                  start: dateAtMinutes(day, startMin),
                  end: dateAtMinutes(day, Math.min(24 * 60, startMin + Math.max(MIN_BLOCK_MINUTES, payload.durationMinutes))),
                  taskId: payload.taskId,
                });
              }}
            >
              {placed.map(({ item: span, column, columns: total }) => (
                <div
                  key={span.id}
                  className={span.isBlock ? "cal-week-bar cal-week-bar--block" : "cal-week-bar"}
                  style={{
                    top: (minutesOfDay(span.start) - dayWindow.startMinutes) * PX_PER_MIN,
                    height: Math.max(10, ((span.end.getTime() - span.start.getTime()) / 60_000) * PX_PER_MIN),
                    left: `${columnLeft(column, total)}%`,
                    width: `${columnWidth(total)}%`,
                    borderLeftColor: span.color,
                  }}
                  title={`${span.title} (${formatTimeRange(span.start, span.end)})`}
                  onDoubleClick={() => onOpenDay(day)}
                >
                  {span.focus && <span title={t("calendar.sugg.focusTime")}>★ </span>}
                  {span.title}
                  <small>{formatTime(span.start)}</small>
                </div>
              ))}
            </div>
          );
        })}
      </div>

      <p className="cal-hint">
        Загрузка — обязательства дня относительно рабочего времени {formatDuration(budget)}.
        Двойной клик по дню открывает Day View.
      </p>
    </section>
  );
}

function addDaysIndex(date: Date, days: number): Date {
  const next = new Date(date);
  next.setDate(next.getDate() + days);
  return next;
}
