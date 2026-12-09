/**
 * Month View (§4.3): обзор месяца, загрузка дней и переход к Day View.
 */

import { useMemo } from "react";

import type { CalendarConflict, CalendarEvent, TimeBlock } from "../../api/types";
import { cx } from "../../design";

import { workingMinutes, type CreateBlockInput } from "./model";
import { isWorkday } from "./weekWindow";
import { TASK_DRAG_MIME, type TaskDragPayload } from "./TaskTray";
import { MIN_BLOCK_MINUTES } from "./snap";
import {
  addDays,
  dateAtMinutes,
  formatDayTitle,
  formatDuration,
  formatShortDate,
  isSameDay,
  monthGridDays,
  monthRange,
  startOfDay,
  unionMinutes,
} from "./time";
import { sourceColor } from "./sources";
import { useLocale } from "../../i18n";

export interface MonthViewProps {
  anchor: Date;
  events: CalendarEvent[];
  occurrences: TimeBlock[];
  conflictsForDay: (day: Date) => CalendarConflict[];
  onCreateBlock: (input: CreateBlockInput) => void;
  onOpenDay: (day: Date) => void;
  /** Рабочая неделя (Пн–Пт): настройка действует и на месяц — лишних
   *  колонок с субботами/воскресеньями в сетке нет. */
  workWeek: boolean;
}

const WEEKDAY_LABEL_KEYS = ["date.wd.1", "date.wd.2", "date.wd.3", "date.wd.4", "date.wd.5", "date.wd.6", "date.wd.0"] as const;

const MAX_CHIPS = 3;

export function MonthView({
  anchor,
  events,
  occurrences,
  conflictsForDay,
  onCreateBlock,
  onOpenDay,
  workWeek,
}: MonthViewProps) {
  const { t } = useLocale();
  const days = useMemo(() => {
    const all = monthGridDays(anchor);
    return workWeek ? all.filter(isWorkday) : all;
  }, [anchor, workWeek]);
  // Пн–Пт при рабочей неделе; полный набор — без неё.
  const weekdayKeys = workWeek ? WEEKDAY_LABEL_KEYS.slice(0, 5) : WEEKDAY_LABEL_KEYS;
  const month = useMemo(() => monthRange(anchor), [anchor]);

  const itemsByDay = useMemo(() => {
    const map = new Map<string, { id: string; title: string; start: Date; end: Date; color: string }[]>();
    for (const day of days) map.set(dayKey(day), []);
    const push = (id: string, title: string, start: Date, end: Date, color: string): void => {
      for (const day of days) {
        const dayMs = startOfDay(day).getTime();
        const nextMs = addDays(day, 1).getTime();
        if (start.getTime() < nextMs && end.getTime() > dayMs) {
          map.get(dayKey(day))?.push({ id, title, start, end, color });
        }
      }
    };
    for (const event of events) {
      push(
        event.id,
        event.title,
        new Date(event.start),
        new Date(event.end),
        sourceColor(event.calendar_id),
      );
    }
    for (const block of occurrences) {
      push(
        block.id,
        block.title,
        new Date(block.start),
        new Date(block.end),
        block.focus ? "var(--color-accent)" : "var(--color-info)",
      );
    }
    return map;
  }, [days, events, occurrences]);

  const budget = workingMinutes();

  return (
    <section className={cx("cal-month", workWeek && "cal-month--workweek")} aria-label={t("calendar.view.month")}>
      <div className="cal-month-weekdays" aria-hidden="true">
        {weekdayKeys.map((key) => (
          <span key={key}>{t(key)}</span>
        ))}
      </div>
      <div className="cal-month-grid">
        {days.map((day) => {
          const key = dayKey(day);
          const items = itemsByDay.get(key) ?? [];
          const inMonth = day.getTime() >= month.from.getTime() && day.getTime() < month.to.getTime();
          const busy = unionMinutes(items);
          const conflicts = conflictsForDay(day);
          return (
            <button
              key={key}
              type="button"
              className={[
                "cal-month-cell",
                inMonth ? "" : "cal-month-cell--outside",
                isSameDay(day, new Date()) ? "cal-month-cell--today" : "",
              ]
                .filter(Boolean)
                .join(" ")}
              onClick={() => onOpenDay(day)}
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
                onCreateBlock({
                  title: payload.title,
                  start: dateAtMinutes(day, 9 * 60),
                  end: dateAtMinutes(day, 9 * 60 + Math.max(MIN_BLOCK_MINUTES, payload.durationMinutes)),
                  taskId: payload.taskId,
                });
              }}
            >
              <span className="cal-month-day">
                {formatShortDate(day)}
                {conflicts.length > 0 && <span className="cal-dot cal-dot--danger" title={t("calendar.hasConflicts")} />}
              </span>
              <span className={`cal-load cal-load--inline ${busy > budget ? "cal-load--over" : busy > budget * 0.75 ? "cal-load--high" : "cal-load--ok"}`}>
                {formatDuration(busy)}
              </span>
              {items.slice(0, MAX_CHIPS).map((item) => (
                <span key={item.id} className="cal-month-chip" style={{ borderLeftColor: item.color }}>
                  {item.title}
                </span>
              ))}
              {items.length > MAX_CHIPS && (
                <span className="cal-month-more">+{items.length - MAX_CHIPS}</span>
              )}
              <span className="cal-visually-hidden">{formatDayTitle(day)}</span>
            </button>
          );
        })}
      </div>
    </section>
  );
}

function dayKey(date: Date): string {
  return `${date.getFullYear()}-${date.getMonth()}-${date.getDate()}`;
}
