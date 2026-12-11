/**
 * Agenda View (§4.3): короткое окно вокруг текущего момента — пара дней
 * назад (пройденное приглушено) и пара вперёд, «сейчас» в фокусе при
 * открытии. Прокрутка к краю или кнопки раскрывают окно дальше в обе
 * стороны — вся повестка целиком не вываливается.
 */

import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";

import type { CalendarConflict, CalendarEvent, TimeBlock } from "../../api/types";

import { conflictIdSet } from "./conflicts";
import type { CreateBlockInput, TimedItem } from "./model";
import { BLOCK_DRAG_MIME, type BlockDragPayload } from "./WeekView";
import { TASK_DRAG_MIME, type TaskDragPayload } from "./TaskTray";
import { MIN_BLOCK_MINUTES } from "./snap";
import {
  addDays,
  dateAtMinutes,
  formatDayTitle,
  formatTimeRange,
  isSameDay,
  minutesOfDay,
  startOfDay,
} from "./time";
import { sourceColor } from "./sources";
import { useLocale } from "../../i18n";

/** Начальное окно: дней назад (пройденные) и дней вперёд. */
const INITIAL_BACK = 2;
const INITIAL_FORWARD = 3;
/** Шаг раскрытия окна прокруткой/кнопкой. */
const EXPAND_DAYS = 7;

export interface AgendaViewProps {
  anchor: Date;
  events: CalendarEvent[];
  occurrences: TimeBlock[];
  conflicts: CalendarConflict[];
  conflictsForDay: (day: Date) => CalendarConflict[];
  /** Новая задача из лотка: дроп на день планирует блок в 9:00 этого дня. */
  onCreateBlock: (input: CreateBlockInput) => void;
  /** Перенос запланированного блока на другой день (время суток сохраняется). */
  onMoveOccurrence: (occurrence: TimeBlock, start: Date, end: Date) => void;
  /** Удаление запланированного блока (серия целиком). */
  onDeleteOccurrence?: (occurrence: TimeBlock) => void;
  /** Выделенный блок (id вхождения) и его снятие/установка. */
  selectedId?: string | null;
  onSelect?: (id: string | null) => void;
  onOpenDay: (day: Date) => void;
}

interface AgendaDay {
  day: Date;
  items: TimedItem[];
  conflicts: number;
}

export function AgendaView({
  anchor,
  events,
  occurrences,
  conflicts,
  conflictsForDay,
  onCreateBlock,
  onMoveOccurrence,
  onDeleteOccurrence,
  selectedId,
  onSelect,
  onOpenDay,
}: AgendaViewProps) {
  const { t } = useLocale();
  // Подсветка дня-приёмника и перетаскиваемого пункта.
  const [dropDayIso, setDropDayIso] = useState<string | null>(null);
  const [dragBlockId, setDragBlockId] = useState<string | null>(null);
  const conflicted = useMemo(() => conflictIdSet(conflicts), [conflicts]);
  const now = useRef(new Date()).current;
  const nowMs = now.getTime();
  const focusDay = startOfDay(anchor);

  const [back, setBack] = useState(INITIAL_BACK);
  const [forward, setForward] = useState(INITIAL_FORWARD);
  const scrollerRef = useRef<HTMLDivElement | null>(null);
  const nowRef = useRef<HTMLDivElement | null>(null);
  // Раскрытие назад не должно дёргать прокрутку: запоминаем высоту и
  // компенсируем добавленный сверху контент после рендера.
  const keepScroll = useRef<number | null>(null);
  const [scrolled, setScrolled] = useState(false);

  const days = useMemo<AgendaDay[]>(() => {
    const from = addDays(focusDay, -back);
    const to = addDays(focusDay, forward + 1);
    const result: AgendaDay[] = [];
    for (let day = from; day.getTime() < to.getTime(); day = addDays(day, 1)) {
      const dayMs = day.getTime();
      const nextMs = addDays(day, 1).getTime();
      const items: TimedItem[] = [];
      for (const event of events) {
        const start = new Date(event.start);
        const end = new Date(event.end);
        if (start.getTime() < nextMs && end.getTime() > dayMs) {
          items.push({ kind: "event", id: event.id, title: event.title, start, end, event });
        }
      }
      for (const block of occurrences) {
        const start = new Date(block.start);
        const end = new Date(block.end);
        if (start.getTime() < nextMs && end.getTime() > dayMs) {
          items.push({
            kind: "block",
            id: block.id,
            title: block.title,
            start,
            end,
            block,
            recurring: Boolean(block.recurrence),
            occurrence: 0,
          });
        }
      }
      items.sort((a, b) => a.start.getTime() - b.start.getTime());
      if (items.length > 0 || isSameDay(day, focusDay) || isSameDay(day, now)) {
        result.push({ day, items, conflicts: conflictsForDay(day).length });
      }
    }
    return result;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [anchor, events, occurrences, conflicts, conflictsForDay, back, forward]);

  // Фокус на моменте «сейчас» при открытии (и при переходе на сегодня).
  useEffect(() => {
    setScrolled(false);
    setBack(INITIAL_BACK);
    setForward(INITIAL_FORWARD);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [focusDay.getTime()]);

  useLayoutEffect(() => {
    const el = scrollerRef.current;
    if (el === null) return;
    if (keepScroll.current !== null) {
      el.scrollTop += el.scrollHeight - keepScroll.current;
      keepScroll.current = null;
      return;
    }
    if (scrolled) return;
    if (isSameDay(focusDay, now) && nowRef.current !== null) {
      nowRef.current.scrollIntoView({ block: "center" });
    } else {
      el.scrollTop = 0;
    }
    setScrolled(true);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [days]);

  const expandBack = (): void => {
    keepScroll.current = scrollerRef.current?.scrollHeight ?? null;
    setBack((value) => value + EXPAND_DAYS);
  };
  const expandForward = (): void => setForward((value) => value + EXPAND_DAYS);

  const onScroll = (): void => {
    const el = scrollerRef.current;
    if (el === null) return;
    if (el.scrollTop < 80 && el.scrollHeight > el.clientHeight) expandBack();
    else if (el.scrollHeight - el.scrollTop - el.clientHeight < 80) expandForward();
  };

  const nowLabel = t("calendar.agenda.now");

  return (
    <section className="cal-agenda" aria-label={t("calendar.view.agenda")}>
      <button type="button" className="cal-agenda-more" onClick={expandBack}>
        {t("calendar.agenda.earlier")}
      </button>
      <div className="cal-agenda-scroll" ref={scrollerRef} onScroll={onScroll}>
        {days.length === 0 ? (
          <p className="cal-empty">{t("calendar.agenda.empty")}</p>
        ) : (
          days.map(({ day, items, conflicts: conflictCount }) => {
            const dayPast = addDays(day, 1).getTime() <= nowMs;
            const dayIso = day.toISOString();
            return (
              <div
                key={dayIso}
                className={[
                  "cal-agenda-day",
                  dayPast ? "cal-agenda-day--past" : "",
                  dropDayIso === dayIso ? "cal-agenda-day--drop" : "",
                ]
                  .filter(Boolean)
                  .join(" ")}
                onDragOver={(event) => {
                  event.preventDefault();
                  const movingBlock = event.dataTransfer.types.includes(BLOCK_DRAG_MIME);
                  event.dataTransfer.dropEffect = movingBlock ? "move" : "copy";
                  setDropDayIso(dayIso);
                }}
                onDragLeave={(event) => {
                  if (!event.currentTarget.contains(event.relatedTarget as Node | null)) {
                    setDropDayIso((current) => (current === dayIso ? null : current));
                  }
                }}
                onDrop={(event) => {
                  event.preventDefault();
                  setDropDayIso(null);

                  // Перенос существующего блока: день меняется, время суток
                  // и длительность сохраняются (в повестке нет часовой шкалы).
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

                  // Новая задача из лотка: блок в 9:00 этого дня.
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
                <button type="button" className="cal-agenda-day-title" onClick={() => onOpenDay(day)}>
                  {formatDayTitle(day)}
                  {isSameDay(day, now) && <span className="cal-badge">{t("calendar.agenda.today")}</span>}
                  {conflictCount > 0 && <span className="cal-badge cal-badge--danger">{t("calendar.agenda.conflicts", { count: conflictCount })}</span>}
                </button>
                {items.length === 0 ? (
                  isSameDay(day, focusDay) && <p className="cal-empty">{t("calendar.agenda.freeDay")}</p>
                ) : (
                  <ul className="cal-agenda-list">
                    {items.map((item, index) => {
                      const past = item.end.getTime() <= nowMs;
                      const showNow =
                        isSameDay(day, now) && item.start.getTime() > nowMs && (index === 0 || items[index - 1]!.start.getTime() <= nowMs);
                      return (
                        <li key={item.id}>
                          {showNow && (
                            <div className="cal-agenda-now" ref={nowRef}>
                              <span className="cal-agenda-now-label">{nowLabel}</span>
                            </div>
                          )}
                          <div
                            className={[
                              "cal-agenda-item",
                              `cal-agenda-item--${item.kind}`,
                              past ? "cal-agenda-item--past" : "",
                              item.kind === "block" && dragBlockId === item.id ? "cal-agenda-item--dragging" : "",
                              item.kind === "block" && selectedId === item.id ? "cal-agenda-item--selected" : "",
                            ]
                              .filter(Boolean)
                              .join(" ")}
                            draggable={item.kind === "block" && !item.recurring}
                            onClick={() => {
                              if (item.kind !== "block") return;
                              onSelect?.(selectedId === item.id ? null : item.id);
                            }}
                            onDragStart={(event) => {
                              if (item.kind !== "block") return;
                              // В повестке нет часовой шкалы: время суток
                              // берётся из вхождения при дропе, захват не нужен.
                              const payload: BlockDragPayload = { id: item.id, grabOffsetMin: 0 };
                              event.dataTransfer.setData(BLOCK_DRAG_MIME, JSON.stringify(payload));
                              event.dataTransfer.effectAllowed = "move";
                              setDragBlockId(item.id);
                            }}
                            onDragEnd={() => {
                              setDragBlockId(null);
                              setDropDayIso(null);
                            }}
                          >
                            <span className="cal-agenda-time">{formatTimeRange(item.start, item.end)}</span>
                            <span
                              className="cal-agenda-dot"
                              style={{
                                background:
                                  item.kind === "event"
                                    ? sourceColor(item.event.calendar_id)
                                    : item.block.focus
                                      ? "var(--color-accent)"
                                      : "var(--color-info)",
                              }}
                              aria-hidden="true"
                            />
                            <span className="cal-agenda-title">
                              {item.kind === "block" && item.block.focus && <span title={t("calendar.sugg.focusTime")}>★ </span>}
                              {item.kind === "block" && item.recurring && <span title={t("calendar.recurringBlock")}>↻ </span>}
                              {item.title}
                            </span>
                            {item.kind === "event" && (item.event.attendees ?? []).length > 0 && (
                              <span className="cal-agenda-meta">{t("common.attendeesShort", { count: (item.event.attendees ?? []).length })}</span>
                            )}
                            {item.kind === "block" && item.block.task_id && (
                              <span className="cal-agenda-meta">{t("calendar.forTask")}</span>
                            )}
                            {conflicted.has(item.id) && <span className="cal-chip-conflict" title={t("calendar.conflictTitle")} />}
                            {item.kind === "block" && selectedId === item.id && (
                              <button
                                type="button"
                                className="cal-block-delete cal-block-delete--inline"
                                aria-label={t("calendar.deleteBlock")}
                                title={t("calendar.deleteBlock")}
                                onClick={(event) => {
                                  event.stopPropagation();
                                  onDeleteOccurrence?.(item.block);
                                  onSelect?.(null);
                                }}
                              >
                                ×
                              </button>
                            )}
                          </div>
                        </li>
                      );
                    })}
                    {isSameDay(day, now) && items[items.length - 1]!.start.getTime() <= nowMs && (
                      <li>
                        <div className="cal-agenda-now" ref={nowRef}>
                          <span className="cal-agenda-now-label">{nowLabel}</span>
                        </div>
                      </li>
                    )}
                  </ul>
                )}
              </div>
            );
          })
        )}
      </div>
      <button type="button" className="cal-agenda-more" onClick={expandForward}>
        {t("calendar.agenda.later")}
      </button>
    </section>
  );
}
