/**
 * Day View (§4.3): основное представление дня — временная шкала (герой экрана)
 * с тонкой контекстной строкой сверху: свободно/занято/конфликты.
 * Конфликты отмечены значком «!» прямо на элементах шкалы (описание —
 * по наведению), занятость участников раскрывается по требованию,
 * задачи дня живут в правом лотке. Свободное место видно на самой шкале:
 * наведение на пустой слот показывает «+», клик создаёт блок.
 *
 * Time blocking (§4.4): drag&drop задач на шкалу, перетаскивание и изменение
 * длительности блоков мышью с snap 5/15 минут, клик/двойной клик по слоту —
 * быстрое создание, клавиатурная навигация по шкале.
 */

import { useEffect, useMemo, useRef, useState } from "react";
import type { DragEvent, KeyboardEvent, PointerEvent } from "react";

import type {
  CalendarConflict,
  CalendarEvent,
  Task,
  TimeBlock,
} from "../../api/types";

import { CONFLICT_KIND_LABELS as CONFLICT_LABELS } from "./conflicts";
import { computeAttendeeBusy, computeFreeGaps, dayAttendees } from "./freebusy";
import { layoutItems, columnLeft, columnWidth, type LayoutSpan } from "./layout";
import type { CreateBlockInput, TimedItem } from "./model";
import { baseBlockId, recurrenceFor } from "./store";
import { TASK_DRAG_MIME, draggingTaskDuration, type TaskDragPayload } from "./TaskTray";
import {
  DEFAULT_BLOCK_MINUTES,
  MIN_BLOCK_MINUTES,
  type SnapStep,
  blockDropPlacement,
  deltaToMinutes,
  snapMinutes,
  snapDuration,
} from "./snap";
import {
  addMinutes,
  dateAtMinutes,
  endOfDay,
  formatDayTitle,
  formatDuration,
  formatTime,
  formatTimeRange,
  isSameDay,
  minutesOfDay,
  startOfDay,
  unionMinutes,
} from "./time";
import { sourceColor } from "./sources";
import { tPlural, useLocale } from "../../i18n";

export const PX_PER_HOUR = 52;
const PX_PER_MIN = PX_PER_HOUR / 60;

export interface DayViewProps {
  day: Date;
  events: CalendarEvent[];
  /** Вхождения временных блоков (серии развёрнуты) для дня. */
  occurrences: TimeBlock[];
  tasks: Task[];
  conflicts: CalendarConflict[];
  snap: SnapStep;
  isUnsynced: (id: string) => boolean;
  onCreateBlock: (input: CreateBlockInput) => void;
  /** Перемещение/изменение размера вхождения; контейнер сдвигает серию целиком. */
  onMoveOccurrence: (occurrence: TimeBlock, start: Date, end: Date) => void;
  /** Удаление запланированного блока (серия целиком). */
  onDeleteOccurrence?: (occurrence: TimeBlock) => void;
  /** Выделенный блок (id вхождения) и его снятие/установка. */
  selectedId?: string | null;
  onSelect?: (id: string | null) => void;
}

interface DisplaySpan extends LayoutSpan {
  item: TimedItem;
}

interface Draft {
  title: string;
  startMin: number;
  endMin: number;
  focus: boolean;
  repeat: "none" | "daily" | "weekly";
  taskId: string;
}

interface DragState {
  id: string;
  mode: "move" | "resize";
  startY: number;
  deltaMin: number;
  originStart: Date;
  originEnd: Date;
}

function minutesToInput(minutes: number): string {
  const clamped = Math.min(24 * 60 - 1, Math.max(0, Math.round(minutes)));
  return `${String(Math.floor(clamped / 60)).padStart(2, "0")}:${String(clamped % 60).padStart(2, "0")}`;
}

function inputToMinutes(value: string): number {
  const [hours, minutes] = value.split(":").map((part) => Number(part));
  return (hours ?? 0) * 60 + (minutes ?? 0);
}

export function DayView({
  day,
  events,
  occurrences,
  tasks,
  conflicts,
  snap,
  isUnsynced,
  onCreateBlock,
  onMoveOccurrence,
  onDeleteOccurrence,
  selectedId,
  onSelect,
}: DayViewProps) {
  const { t } = useLocale();
  const gridRef = useRef<HTMLDivElement | null>(null);
  const scrollRef = useRef<HTMLDivElement | null>(null);
  const dragRef = useRef<DragState | null>(null);
  const [drag, setDrag] = useState<DragState | null>(null);
  const [cursorMin, setCursorMin] = useState(() => Math.round(minutesOfDay(new Date()) / 30) * 30);
  const [draft, setDraft] = useState<Draft | null>(null);
  // Призрак посадки задачи из лотка (минуты от полуночи).
  const [dropGhost, setDropGhost] = useState<{ startMin: number; endMin: number } | null>(null);
  // Вторичные данные (занятость участников) — по требованию.
  const [showDetails, setShowDetails] = useState(false);

  const dayStart = startOfDay(day);
  const dayEnd = endOfDay(day);
  const now = new Date();
  const isToday = isSameDay(now, day);

  const allDayEvents = useMemo(() => events.filter((event) => event.all_day), [events]);
  const timedEvents = useMemo(() => events.filter((event) => !event.all_day), [events]);

  const spans = useMemo<DisplaySpan[]>(() => {
    const items: TimedItem[] = [
      ...timedEvents.map((event) => ({
        kind: "event" as const,
        id: event.id,
        title: event.title,
        start: new Date(event.start),
        end: new Date(event.end),
        event,
      })),
      ...occurrences.map((block) => ({
        kind: "block" as const,
        id: block.id,
        title: block.title,
        start: new Date(block.start),
        end: new Date(block.end),
        block,
        recurring: Boolean(block.recurrence),
        occurrence: 0,
      })),
    ];
    return items
      .map((item) => ({
        item,
        start: new Date(Math.max(item.start.getTime(), dayStart.getTime())),
        end: new Date(Math.min(item.end.getTime(), dayEnd.getTime())),
      }))
      .filter((span) => span.end.getTime() > span.start.getTime())
      .sort((a, b) => a.start.getTime() - b.start.getTime());
  }, [timedEvents, occurrences, dayKey(day)]);

  const placed = useMemo(() => layoutItems(spans), [spans]);
  const freeGaps = useMemo(() => computeFreeGaps(day, spans), [day, spans]);
  const attendees = useMemo(() => dayAttendees(timedEvents), [timedEvents]);
  const busyByPerson = useMemo(() => computeAttendeeBusy(timedEvents), [timedEvents]);
  // Конфликтные элементы: id → подписи для подсказки при наведении на «!».
  const conflictNotes = useMemo(() => {
    const notes = new Map<string, string[]>();
    for (const conflict of conflicts) {
      const label = `${t(CONFLICT_LABELS[conflict.kind])}: ${conflict.message}`;
      for (const id of conflict.overlapping_ids) {
        const list = notes.get(id) ?? [];
        list.push(label);
        notes.set(id, list);
      }
    }
    return notes;
  }, [conflicts, t]);

  // Автопрокрутка к текущему времени/рабочему окну при открытии дня.
  useEffect(() => {
    const scroller = scrollRef.current;
    if (!scroller) return;
    const targetMin = isToday ? Math.max(0, minutesOfDay(new Date()) - 90) : 8 * 60;
    scroller.scrollTop = targetMin * PX_PER_MIN;
  }, [dayKey(day), isToday]);

  const minuteFromEvent = (clientY: number): number => {
    const grid = gridRef.current;
    if (!grid) return 0;
    const rect = grid.getBoundingClientRect();
    return Math.max(0, Math.min(24 * 60, (clientY - rect.top) / PX_PER_MIN));
  };

  const openDraft = (startMin: number, endMin: number, taskId = ""): void => {
    setDraft({
      title: "",
      startMin: snapMinutes(startMin, snap),
      endMin: snapMinutes(endMin, snap),
      focus: false,
      repeat: "none",
      taskId,
    });
  };

  const submitDraft = (): void => {
    if (!draft) return;
    const start = dateAtMinutes(day, draft.startMin);
    const end = dateAtMinutes(day, Math.max(draft.startMin + MIN_BLOCK_MINUTES, draft.endMin));
    const input: CreateBlockInput = {
      title: draft.title.trim() || (draft.taskId ? t("calendar.timeForTask") : t("calendar.newBlock")),
      start,
      end,
      focus: draft.focus,
    };
    const recurrence = recurrenceFor(draft.repeat, day);
    if (recurrence) input.recurrence = recurrence;
    if (draft.taskId) input.taskId = draft.taskId;
    onCreateBlock(input);
    setDraft(null);
  };

  // --- Перетаскивание блоков мышью (pointer events, без библиотек) ----------

  const beginDrag = (
    event: PointerEvent<HTMLDivElement>,
    span: DisplaySpan,
    mode: "move" | "resize",
  ): void => {
    if (event.button !== 0 || span.item.kind !== "block") return;
    event.preventDefault();
    event.stopPropagation();
    event.currentTarget.setPointerCapture(event.pointerId);
    const state: DragState = {
      id: span.item.id,
      mode,
      startY: event.clientY,
      deltaMin: 0,
      originStart: span.item.start,
      originEnd: span.item.end,
    };
    dragRef.current = state;
    setDrag(state);
  };

  const handleDragMove = (event: PointerEvent<HTMLDivElement>): void => {
    const state = dragRef.current;
    if (!state) return;
    const deltaMin = deltaToMinutes(event.clientY - state.startY, PX_PER_HOUR, snap);
    if (deltaMin === state.deltaMin) return;
    const next = { ...state, deltaMin };
    dragRef.current = next;
    setDrag(next);
  };

  const endDrag = (): void => {
    const state = dragRef.current;
    dragRef.current = null;
    setDrag(null);
    if (!state) return;
    const occurrence = occurrences.find((block) => block.id === state.id);
    if (!occurrence) return;
    const bounds = draggedBounds(state);
    onMoveOccurrence(occurrence, bounds.start, bounds.end);
  };

  const draggedBounds = (state: DragState): { start: Date; end: Date } => {
    if (state.mode === "move") {
      const duration = state.originEnd.getTime() - state.originStart.getTime();
      let startMs = state.originStart.getTime() + state.deltaMin * 60_000;
      startMs = Math.max(dayStart.getTime(), Math.min(startMs, dayEnd.getTime() - duration));
      return { start: new Date(startMs), end: new Date(startMs + duration) };
    }
    const duration = snapDuration(state.originStart, addMinutes(state.originEnd, state.deltaMin), snap);
    const endMs = Math.min(
      dayEnd.getTime(),
      state.originStart.getTime() + Math.max(MIN_BLOCK_MINUTES, duration) * 60_000,
    );
    return { start: state.originStart, end: new Date(Math.max(endMs, state.originStart.getTime() + MIN_BLOCK_MINUTES * 60_000)) };
  };

  // --- Клавиатурная навигация по шкале -------------------------------------

  const handleKeyDown = (event: KeyboardEvent<HTMLDivElement>): void => {
    const stepMin = event.shiftKey ? snap : 30;
    switch (event.key) {
      case "ArrowUp":
        setCursorMin((min) => Math.max(0, min - stepMin));
        event.preventDefault();
        break;
      case "ArrowDown":
        setCursorMin((min) => Math.min(24 * 60 - stepMin, min + stepMin));
        event.preventDefault();
        break;
      case "PageUp":
        setCursorMin((min) => Math.max(0, min - 120));
        event.preventDefault();
        break;
      case "PageDown":
        setCursorMin((min) => Math.min(24 * 60 - 60, min + 120));
        event.preventDefault();
        break;
      case "Home":
        setCursorMin(9 * 60);
        event.preventDefault();
        break;
      case "End":
        setCursorMin(17 * 60);
        event.preventDefault();
        break;
      case "Enter":
        openDraft(cursorMin, cursorMin + 60);
        event.preventDefault();
        break;
      case "Escape":
        setDraft(null);
        break;
      default:
        break;
    }
  };

  const handleDrop = (event: DragEvent<HTMLDivElement>): void => {
    event.preventDefault();
    setDropGhost(null);
    const raw = event.dataTransfer.getData(TASK_DRAG_MIME);
    if (!raw) return;
    let payload: TaskDragPayload;
    try {
      payload = JSON.parse(raw) as TaskDragPayload;
    } catch {
      return;
    }
    // Та же математика, что и у призрака в onDragOver — куда призрак, туда и блок.
    const { startMin, endMin } = blockDropPlacement(minuteFromEvent(event.clientY), payload.durationMinutes, snap);
    onCreateBlock({
      title: payload.title,
      start: dateAtMinutes(day, startMin),
      end: dateAtMinutes(day, endMin),
      taskId: payload.taskId,
    });
  };

  const freeMinutes = freeGaps.reduce(
    (total, gap) => total + Math.round((gap.end.getTime() - gap.start.getTime()) / 60_000),
    0,
  );
  const busyMinutes = unionMinutes(spans);

  return (
    <section className="cal-day" aria-label={t("calendar.scheduleOf", { day: formatDayTitle(day) })}>
      <div className="cal-day-strip">
        <span className="cal-strip-chip">{t("calendar.freeStat", { time: formatDuration(freeMinutes) })}</span>
        <span className="cal-strip-chip">{t("calendar.busyStat", { time: formatDuration(busyMinutes) })}</span>
        {conflicts.length > 0 ? (
          <span className="cal-strip-chip cal-strip-chip--danger">{tPlural("calendar.stripConflicts", conflicts.length)}</span>
        ) : (
          <span className="cal-strip-chip">{t("calendar.stripNoConflicts")}</span>
        )}
        <button
          type="button"
          className="cal-strip-chip cal-strip-chip--toggle"
          aria-expanded={showDetails}
          aria-controls="cal-day-details"
          onClick={() => setShowDetails((open) => !open)}
        >
          {t("calendar.attendeeLoad")}
        </button>
      </div>

      {showDetails && (
        <div className="cal-day-panels" id="cal-day-details">
          <div className="cal-panel">
            <h4>{t("calendar.attendeeLoad")}</h4>
            {attendees.length === 0 ? (
              <p className="cal-empty">{t("calendar.noAttendees")}</p>
            ) : (
              <div className="cal-busy">
                {attendees.slice(0, 6).map((person) => (
                  <div key={person} className="cal-busy-row">
                    <span className="cal-busy-person" title={person}>{person}</span>
                    <div className="cal-busy-track">
                      {(busyByPerson.filter((interval) => interval.person_id === person)).map((interval) => (
                        <span
                          key={`${interval.start}-${interval.end}`}
                          className="cal-busy-segment"
                          style={{
                            left: `${(minutesOfDay(new Date(interval.start)) / (24 * 60)) * 100}%`,
                            width: `${(Math.max(15, (new Date(interval.end).getTime() - new Date(interval.start).getTime()) / 60_000) / (24 * 60)) * 100}%`,
                          }}
                          title={formatTimeRange(new Date(interval.start), new Date(interval.end))}
                        />
                      ))}
                    </div>
                  </div>
                ))}
              </div>
            )}
          </div>
        </div>
      )}

      {allDayEvents.length > 0 && (
        <div className="cal-allday">
          <span className="cal-allday-label">{t("calendar.allDay")}</span>
          <div className="cal-allday-items">
            {allDayEvents.map((event) => (
              <span key={event.id} className="cal-chip cal-chip--event cal-chip--allday" style={{ borderLeftColor: sourceColor(event.calendar_id) }}>
                {event.title}
              </span>
            ))}
          </div>
        </div>
      )}

      <div className="cal-scroll" ref={scrollRef}>
        <div className="cal-gutter" aria-hidden="true">
          {Array.from({ length: 24 }, (_, hour) => (
            <span key={hour} className="cal-gutter-label" style={{ top: hour * PX_PER_HOUR }}>
              {String(hour).padStart(2, "0")}:00
            </span>
          ))}
        </div>
        <div
          className="cal-grid"
          ref={gridRef}
          role="grid"
          aria-label={t("calendar.dayTimeline")}
          tabIndex={0}
          onKeyDown={handleKeyDown}
          onDoubleClick={(event) => {
            const min = snapMinutes(minuteFromEvent(event.clientY), snap);
            openDraft(min, min + 60);
          }}
          onDragOver={(event) => {
            event.preventDefault();
            event.dataTransfer.dropEffect = "copy";
            // Призрак виден только для задач лотка: перенос блоков в Day View
            // идёт мышью (pointer events), мимо HTML5 dragover.
            if (!event.dataTransfer.types.includes(TASK_DRAG_MIME)) {
              setDropGhost((current) => (current === null ? current : null));
              return;
            }
            const { startMin, endMin } = blockDropPlacement(
              minuteFromEvent(event.clientY),
              draggingTaskDuration() ?? DEFAULT_BLOCK_MINUTES,
              snap,
            );
            setDropGhost({ startMin, endMin });
          }}
          onDragLeave={(event) => {
            // leave всплывает от детей сетки — чистим только при уходе за её пределы.
            if (!event.currentTarget.contains(event.relatedTarget as Node | null)) setDropGhost(null);
          }}
          onDrop={handleDrop}
        >
          {Array.from({ length: 24 }, (_, hour) => (
            <div key={hour} className="cal-hour-line" style={{ top: hour * PX_PER_HOUR }} />
          ))}

          {/* Пустые слоты: «+» по наведению, клик — быстрое создание блока. */}
          {Array.from({ length: 24 }, (_, hour) => (
            <div
              key={`slot-${hour}`}
              className="cal-slot"
              style={{ top: hour * PX_PER_HOUR, height: PX_PER_HOUR }}
              title={t("calendar.slotCreate")}
              aria-hidden="true"
              onClick={(event) => {
                const min = snapMinutes(minuteFromEvent(event.clientY), snap);
                openDraft(min, min + 60);
              }}
            >
              <span className="cal-slot-plus">+</span>
            </div>
          ))}

          {isToday && (
            <div className="cal-now-line" style={{ top: minutesOfDay(now) * PX_PER_MIN }}>
              <span className="cal-now-label">{formatTime(now)}</span>
            </div>
          )}

          <div
            className="cal-cursor"
            style={{ top: cursorMin * PX_PER_MIN, height: 30 * PX_PER_MIN }}
            aria-hidden="true"
          />

          {dropGhost && (
            <div
              className="cal-drop-ghost"
              style={{
                top: dropGhost.startMin * PX_PER_MIN,
                height: Math.max(14, (dropGhost.endMin - dropGhost.startMin) * PX_PER_MIN),
              }}
              aria-hidden="true"
            />
          )}

          {placed.map(({ item: span, column, columns }) => {
            const active = drag?.id === span.item.id ? drag : null;
            const bounds = active ? draggedBounds(active) : { start: span.item.start, end: span.item.end };
            const top = Math.max(0, (bounds.start.getTime() - dayStart.getTime()) / 60_000) * PX_PER_MIN;
            const height = Math.max(
              14,
              ((Math.min(bounds.end.getTime(), dayEnd.getTime()) - bounds.start.getTime()) / 60_000) * PX_PER_MIN,
            );
            const style = {
              top,
              height,
              left: `${columnLeft(column, columns)}%`,
              width: `${columnWidth(columns)}%`,
            };
            // Строки текста по доступной высоте: обрезки не должны слепаться в кашу.
            const textLines = height >= 68 ? 4 : height >= 50 ? 3 : height >= 34 ? 2 : 1;
            const showTime = textLines >= 2;
            const showMeta = textLines >= 3 && columns <= 2;
            const showMetaExtra = textLines >= 4 && columns <= 2;
            const conflictTitle = conflictNotes.get(span.item.id)?.join("\n");
            if (span.item.kind === "event") {
              const { event } = span.item;
              return (
                <div
                  key={span.item.id}
                  className={["cal-chip", "cal-chip--event", conflictTitle ? "cal-chip--conflict" : ""].filter(Boolean).join(" ")}
                  style={{ ...style, borderLeftColor: sourceColor(event.calendar_id) }}
                  title={`${event.title} (${formatTimeRange(new Date(event.start), new Date(event.end))})`}
                  onDoubleClick={(clickEvent) => clickEvent.stopPropagation()}
                >
                  <span className="cal-chip-title">{event.title}</span>
                  {showTime && (
                    <span className="cal-chip-time">{formatTimeRange(new Date(event.start), new Date(event.end))}</span>
                  )}
                  {showMeta && (event.attendees ?? []).length > 0 && (
                    <span className="cal-chip-meta" title={(event.attendees ?? []).join(", ")}>
                      {t("common.attendeesShort", { count: (event.attendees ?? []).length })}
                    </span>
                  )}
                  {showMeta && (event.attendees ?? []).length === 0 && event.location && (
                    <span className="cal-chip-meta">{event.location}</span>
                  )}
                  {showMetaExtra && (event.attendees ?? []).length > 0 && event.location && (
                    <span className="cal-chip-meta">{event.location}</span>
                  )}
                  {conflictTitle && <span className="cal-chip-conflict" title={conflictTitle} />}
                </div>
              );
            }
            const { block } = span.item;
            const unsynced = isUnsynced(baseBlockId(block.id));
            const selected = selectedId === span.item.id;
            return (
              <div
                key={span.item.id}
                className={[
                  "cal-chip",
                  "cal-chip--block",
                  block.focus ? "cal-chip--focus" : "",
                  block.recurrence ? "cal-chip--recurring" : "",
                  unsynced ? "cal-chip--unsynced" : "",
                  conflictTitle ? "cal-chip--conflict" : "",
                  active ? "cal-chip--dragging" : "",
                  selected ? "cal-chip--selected" : "",
                ]
                  .filter(Boolean)
                  .join(" ")}
                style={style}
                title={`${block.title} (${formatTimeRange(new Date(block.start), new Date(block.end))})`}
                onDoubleClick={(clickEvent) => clickEvent.stopPropagation()}
                onClick={(clickEvent) => {
                  // Клик после перетаскивания без смещения — выделение.
                  clickEvent.stopPropagation();
                  onSelect?.(selected ? null : span.item.id);
                }}
                onPointerDown={(event) => beginDrag(event, span, "move")}
                onPointerMove={handleDragMove}
                onPointerUp={endDrag}
                onPointerCancel={endDrag}
              >
                <span className="cal-chip-title">
                  {block.focus && <span className="cal-chip-focus-mark" title={t("calendar.sugg.focusTime")}>★</span>}
                  {block.recurrence && <span title={t("calendar.recurringBlock")}>↻ </span>}
                  {block.title}
                </span>
                {showTime && (
                  <span className="cal-chip-time">
                    {formatTimeRange(new Date(block.start), new Date(block.end))}
                    {unsynced ? ` · ${t("calendar.draftTag")}` : ""}
                  </span>
                )}
                {showMeta && block.task_id && <span className="cal-chip-meta">{t("calendar.taskTag")}</span>}
                {conflictTitle && <span className="cal-chip-conflict" title={conflictTitle} />}
                {selected && (
                  <button
                    type="button"
                    className="cal-block-delete"
                    aria-label={t("calendar.deleteBlock")}
                    title={t("calendar.deleteBlock")}
                    onPointerDown={(event) => event.stopPropagation()}
                    onClick={(event) => {
                      event.stopPropagation();
                      onDeleteOccurrence?.(block);
                      onSelect?.(null);
                    }}
                  >
                    ×
                  </button>
                )}
                <div
                  className="cal-resize"
                  role="separator"
                  aria-label={t("calendar.resize")}
                  onPointerDown={(event) => beginDrag(event, span, "resize")}
                  onPointerMove={handleDragMove}
                  onPointerUp={endDrag}
                  onPointerCancel={endDrag}
                />
              </div>
            );
          })}
        </div>
      </div>

      {draft && (
        <div className="cal-draft" role="dialog" aria-label={t("calendar.newBlockModal")}>
          <h4>{t("calendar.newBlockModal")}</h4>
          <p className="cal-hint">
            {t("calendar.newBlockDesc")}
          </p>
          <div className="cal-draft-form">
            <label>
              {t("calendar.titleLabel")}
              <input
                type="text"
                value={draft.title}
                autoFocus
                placeholder={t("calendar.titlePlaceholder")}
                onChange={(event) => setDraft({ ...draft, title: event.target.value })}
                onKeyDown={(event) => {
                  if (event.key === "Enter") submitDraft();
                  if (event.key === "Escape") setDraft(null);
                }}
              />
            </label>
            <label>
              {t("calendar.startTime")}
              <input
                type="time"
                step={snap * 60}
                value={minutesToInput(draft.startMin)}
                onChange={(event) => setDraft({ ...draft, startMin: inputToMinutes(event.target.value) })}
              />
            </label>
            <label>
              {t("calendar.endTime")}
              <input
                type="time"
                step={snap * 60}
                value={minutesToInput(draft.endMin)}
                onChange={(event) => setDraft({ ...draft, endMin: inputToMinutes(event.target.value) })}
              />
            </label>
            <label className="cal-draft-check">
              <input
                type="checkbox"
                checked={draft.focus}
                onChange={(event) => setDraft({ ...draft, focus: event.target.checked })}
              />
              {t("calendar.sugg.focusTime")}
            </label>
            <label>
              {t("calendar.repeat")}
              <select
                className="select"
                value={draft.repeat}
                onChange={(event) => setDraft({ ...draft, repeat: event.target.value as Draft["repeat"] })}
              >
                <option value="none">{t("calendar.repeatNone")}</option>
                <option value="daily">{t("calendar.repeatDaily")}</option>
                <option value="weekly">{t("calendar.repeatWeekly")}</option>
              </select>
            </label>
            <label>
              {t("calendar.taskOptional")}
              <select className="select" value={draft.taskId} onChange={(event) => setDraft({ ...draft, taskId: event.target.value })}>
                <option value="">{t("calendar.noTask")}</option>
                {tasks.map((task) => (
                  <option key={task.id} value={task.id}>
                    {task.title}
                    {task.delegated_agent_id ? ` (${t("calendar.agentTag")})` : ""}
                  </option>
                ))}
              </select>
            </label>
          </div>
          <div className="cal-draft-actions">
            <button type="button" className="cal-btn cal-btn--primary" onClick={submitDraft}>
              {t("common.create")}
            </button>
            <button type="button" className="cal-btn" onClick={() => setDraft(null)}>
              {t("common.cancel")}
            </button>
          </div>
        </div>
      )}
    </section>
  );
}

function dayKey(date: Date): string {
  return `${date.getFullYear()}-${date.getMonth()}-${date.getDate()}`;
}
