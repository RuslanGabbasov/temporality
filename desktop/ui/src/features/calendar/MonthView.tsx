/**
 * Month View (§4.3): обзор месяца, загрузка дней и переход к Day View.
 */

import { useMemo, useState } from "react";

import type { CalendarConflict, CalendarEvent, TimeBlock } from "../../api/types";
import { cx } from "../../design";

import { workingMinutes, type CreateBlockInput } from "./model";
import { isWorkday } from "./weekWindow";
import { BLOCK_DRAG_MIME, type BlockDragPayload } from "./WeekView";
import { TASK_DRAG_MIME, type TaskDragPayload } from "./TaskTray";
import { MIN_BLOCK_MINUTES } from "./snap";
import {
  addDays,
  dateAtMinutes,
  formatDayTitle,
  formatDuration,
  formatShortDate,
  isSameDay,
  minutesOfDay,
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
  /** Перенос запланированного блока на другой день (время суток сохраняется). */
  onMoveOccurrence: (occurrence: TimeBlock, start: Date, end: Date) => void;
  /** Удаление запланированного блока (серия целиком). */
  onDeleteOccurrence?: (occurrence: TimeBlock) => void;
  /** Выделенный блок (id вхождения) и его снятие/установка. */
  selectedId?: string | null;
  onSelect?: (id: string | null) => void;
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
  onMoveOccurrence,
  onDeleteOccurrence,
  selectedId,
  onSelect,
  onOpenDay,
  workWeek,
}: MonthViewProps) {
  const { t } = useLocale();
  // Подсветка ячейки-приёмника и перетаскиваемого чипа.
  const [dropDayKey, setDropDayKey] = useState<string | null>(null);
  const [dragBlockId, setDragBlockId] = useState<string | null>(null);
  const days = useMemo(() => {
    const all = monthGridDays(anchor);
    return workWeek ? all.filter(isWorkday) : all;
  }, [anchor, workWeek]);
  // Пн–Пт при рабочей неделе; полный набор — без неё.
  const weekdayKeys = workWeek ? WEEKDAY_LABEL_KEYS.slice(0, 5) : WEEKDAY_LABEL_KEYS;
  const month = useMemo(() => monthRange(anchor), [anchor]);

  const itemsByDay = useMemo(() => {
    const map = new Map<string, { id: string; title: string; start: Date; end: Date; color: string; isBlock: boolean }[]>();
    for (const day of days) map.set(dayKey(day), []);
    const push = (id: string, title: string, start: Date, end: Date, color: string, isBlock: boolean): void => {
      for (const day of days) {
        const dayMs = startOfDay(day).getTime();
        const nextMs = addDays(day, 1).getTime();
        if (start.getTime() < nextMs && end.getTime() > dayMs) {
          map.get(dayKey(day))?.push({ id, title, start, end, color, isBlock });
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
        false,
      );
    }
    for (const block of occurrences) {
      push(
        block.id,
        block.title,
        new Date(block.start),
        new Date(block.end),
        block.focus ? "var(--color-accent)" : "var(--color-info)",
        true,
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
                dropDayKey === key ? "cal-month-cell--drop" : "",
              ]
                .filter(Boolean)
                .join(" ")}
              onClick={() => onOpenDay(day)}
              onDragOver={(event) => {
                event.preventDefault();
                const movingBlock = event.dataTransfer.types.includes(BLOCK_DRAG_MIME);
                event.dataTransfer.dropEffect = movingBlock ? "move" : "copy";
                setDropDayKey(key);
              }}
              onDragLeave={(event) => {
                if (!event.currentTarget.contains(event.relatedTarget as Node | null)) {
                  setDropDayKey((current) => (current === key ? null : current));
                }
              }}
              onDrop={(event) => {
                event.preventDefault();
                setDropDayKey(null);

                // Перенос существующего блока: день меняется, время суток
                // и длительность сохраняются (в месяце нет часовой шкалы).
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
                  const startMin = minutesOfDay(new Date(occurrence.start));
                  const durationMinutes = Math.round(
                    (new Date(occurrence.end).getTime() - new Date(occurrence.start).getTime()) / 60_000,
                  );
                  onMoveOccurrence(occurrence, dateAtMinutes(day, startMin), dateAtMinutes(day, startMin + durationMinutes));
                  return;
                }

                // Новая задача из лотка: блок на этот день (9:00 по умолчанию).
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
                <span
                  key={item.id}
                  className={
                    item.isBlock
                      ? `cal-month-chip cal-month-chip--block${dragBlockId === item.id ? " cal-month-chip--dragging" : ""}${selectedId === item.id ? " cal-month-chip--selected" : ""}`
                      : "cal-month-chip"
                  }
                  style={{ borderLeftColor: item.color }}
                  title={item.title}
                  draggable={item.isBlock}
                  onClick={(event) => {
                    // Клик по чипу не должен открывать день (ячейка — button);
                    // вложенная button внутри button невалидна — селект/удаление span'ами.
                    if (!item.isBlock) return;
                    event.stopPropagation();
                    onSelect?.(selectedId === item.id ? null : item.id);
                  }}
                  onDragStart={(event) => {
                    if (!item.isBlock) return;
                    // В месяце нет часовой шкалы: время суток берётся из
                    // вхождения при дропе, захват не нужен.
                    const payload: BlockDragPayload = { id: item.id, grabOffsetMin: 0 };
                    event.dataTransfer.setData(BLOCK_DRAG_MIME, JSON.stringify(payload));
                    event.dataTransfer.effectAllowed = "move";
                    setDragBlockId(item.id);
                  }}
                  onDragEnd={() => {
                    setDragBlockId(null);
                    setDropDayKey(null);
                  }}
                >
                  {item.title}
                  {item.isBlock && selectedId === item.id && (
                    <span
                      role="button"
                      tabIndex={0}
                      className="cal-block-delete"
                      aria-label={t("calendar.deleteBlock")}
                      title={t("calendar.deleteBlock")}
                      onClick={(event) => {
                        event.stopPropagation();
                        const occurrence = occurrences.find((block) => block.id === item.id);
                        if (occurrence) onDeleteOccurrence?.(occurrence);
                        onSelect?.(null);
                      }}
                      onKeyDown={(event) => {
                        if (event.key !== "Enter" && event.key !== " " && event.key !== "Delete") return;
                        event.stopPropagation();
                        const occurrence = occurrences.find((block) => block.id === item.id);
                        if (occurrence) onDeleteOccurrence?.(occurrence);
                        onSelect?.(null);
                      }}
                    >
                      ×
                    </span>
                  )}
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
