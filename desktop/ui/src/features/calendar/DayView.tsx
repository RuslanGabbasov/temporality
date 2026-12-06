/**
 * Day View (§4.3): основное представление дня — встречи, временные блоки,
 * свободные интервалы, занятость участников, конфликты и личные задачи.
 *
 * Time blocking (§4.4): drag&drop задач на шкалу, перетаскивание и изменение
 * длительности блоков мышью с snap 5/15 минут, двойной клик по слоту — быстрое
 * создание, клавиатурная навигация по шкале.
 */

import { useEffect, useMemo, useRef, useState } from "react";
import type { DragEvent, KeyboardEvent, PointerEvent } from "react";

import type {
  CalendarConflict,
  CalendarEvent,
  Task,
  TimeBlock,
} from "../../api/types";

import { conflictIdSet } from "./conflicts";
import { computeAttendeeBusy, computeFreeGaps, dayAttendees } from "./freebusy";
import { layoutItems, columnLeft, columnWidth, type LayoutSpan } from "./layout";
import type { CreateBlockInput, TimedItem } from "./model";
import { baseBlockId, recurrenceFor } from "./store";
import { TASK_DRAG_MIME, type TaskDragPayload } from "./TaskTray";
import {
  MIN_BLOCK_MINUTES,
  type SnapStep,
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

export const PX_PER_HOUR = 52;
const PX_PER_MIN = PX_PER_HOUR / 60;

const CONFLICT_LABELS: Record<CalendarConflict["kind"], string> = {
  event_overlap: "Пересечение",
  overload: "Перегрузка",
  deadline_risk: "Риск срока",
  attendee_busy: "Занятость участника",
};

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
}: DayViewProps) {
  const gridRef = useRef<HTMLDivElement | null>(null);
  const scrollRef = useRef<HTMLDivElement | null>(null);
  const dragRef = useRef<DragState | null>(null);
  const [drag, setDrag] = useState<DragState | null>(null);
  const [cursorMin, setCursorMin] = useState(() => Math.round(minutesOfDay(new Date()) / 30) * 30);
  const [draft, setDraft] = useState<Draft | null>(null);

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
  const conflictedIds = useMemo(() => conflictIdSet(conflicts), [conflicts]);

  const dayTasks = useMemo(
    () =>
      tasks.filter((task) => {
        if (task.status === "completed" || task.status === "cancelled") return false;
        return (
          (task.due_at && isSameDay(new Date(task.due_at), day)) ||
          (task.scheduled_at && isSameDay(new Date(task.scheduled_at), day))
        );
      }),
    [tasks, dayKey(day)],
  );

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
      title: draft.title.trim() || (draft.taskId ? "Время под задачу" : "Новый блок"),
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
    const raw = event.dataTransfer.getData(TASK_DRAG_MIME);
    if (!raw) return;
    let payload: TaskDragPayload;
    try {
      payload = JSON.parse(raw) as TaskDragPayload;
    } catch {
      return;
    }
    const startMin = snapMinutes(minuteFromEvent(event.clientY), snap);
    const endMin = startMin + Math.max(MIN_BLOCK_MINUTES, payload.durationMinutes);
    onCreateBlock({
      title: payload.title,
      start: dateAtMinutes(day, startMin),
      end: dateAtMinutes(day, Math.min(24 * 60, endMin)),
      taskId: payload.taskId,
    });
  };

  const freeMinutes = freeGaps.reduce(
    (total, gap) => total + Math.round((gap.end.getTime() - gap.start.getTime()) / 60_000),
    0,
  );
  const busyMinutes = unionMinutes(spans);

  return (
    <section className="cal-day" aria-label={`Расписание: ${formatDayTitle(day)}`}>
      <header className="cal-day-header">
        <h2>{formatDayTitle(day)}</h2>
        <div className="cal-day-stats">
          <span className="cal-stat">занято {formatDuration(busyMinutes)}</span>
          <span className="cal-stat">свободно в рабочем времени {formatDuration(freeMinutes)}</span>
          {conflicts.length > 0 && (
            <span className="cal-stat cal-stat--danger">конфликтов: {conflicts.length}</span>
          )}
        </div>
      </header>

      <div className="cal-day-panels">
        <div className="cal-panel">
          <h4>Свободные интервалы</h4>
          {freeGaps.length === 0 ? (
            <p className="cal-empty">Свободных окон в рабочем времени нет.</p>
          ) : (
            <div className="cal-chip-row">
              {freeGaps.map((gap) => (
                <button
                  key={gap.start.toISOString()}
                  type="button"
                  className="cal-chip-button"
                  onClick={() =>
                    openDraft(
                      minutesOfDay(gap.start),
                      Math.min(minutesOfDay(gap.start) + 60, minutesOfDay(gap.end)),
                    )
                  }
                >
                  {formatTimeRange(gap.start, gap.end)} · {formatDuration(Math.round((gap.end.getTime() - gap.start.getTime()) / 60_000))}
                </button>
              ))}
            </div>
          )}
        </div>

        <div className="cal-panel">
          <h4>Занятость участников</h4>
          {attendees.length === 0 ? (
            <p className="cal-empty">Участников в событиях дня нет.</p>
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

        <div className="cal-panel">
          <h4>Личные задачи дня</h4>
          {dayTasks.length === 0 ? (
            <p className="cal-empty">Задач со сроком на этот день нет.</p>
          ) : (
            <ul className="cal-day-tasks">
              {dayTasks.map((task) => (
                <li key={task.id} className={conflictedIds.has(task.id) ? "cal-day-task cal-day-task--risk" : "cal-day-task"}>
                  <span>{task.title}</span>
                  <small>
                    {task.due_at ? `срок ${formatTime(new Date(task.due_at))}` : "без срока"}
                    {task.estimate_minutes ? ` · ${formatDuration(task.estimate_minutes)}` : ""}
                  </small>
                </li>
              ))}
            </ul>
          )}
        </div>

        <div className="cal-panel">
          <h4>Конфликты</h4>
          {conflicts.length === 0 ? (
            <p className="cal-empty">Конфликтов не обнаружено.</p>
          ) : (
            <ul className="cal-conflict-list">
              {conflicts.map((conflict, index) => (
                <li key={`${conflict.kind}-${index}`} className="cal-conflict cal-conflict--small">
                  <span className={`cal-badge cal-badge--${conflict.kind}`}>{CONFLICT_LABELS[conflict.kind]}</span>
                  <span className="cal-conflict-message">{conflict.message}</span>
                </li>
              ))}
            </ul>
          )}
        </div>
      </div>

      {allDayEvents.length > 0 && (
        <div className="cal-allday">
          <span className="cal-allday-label">весь день</span>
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
          aria-label="Временная шкала дня"
          tabIndex={0}
          onKeyDown={handleKeyDown}
          onDoubleClick={(event) => {
            const min = snapMinutes(minuteFromEvent(event.clientY), snap);
            openDraft(min, min + 60);
          }}
          onDragOver={(event) => {
            event.preventDefault();
            event.dataTransfer.dropEffect = "copy";
          }}
          onDrop={handleDrop}
        >
          {Array.from({ length: 24 }, (_, hour) => (
            <div key={hour} className="cal-hour-line" style={{ top: hour * PX_PER_HOUR }} />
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
            if (span.item.kind === "event") {
              const { event } = span.item;
              return (
                <div
                  key={span.item.id}
                  className="cal-chip cal-chip--event"
                  style={{ ...style, borderLeftColor: sourceColor(event.calendar_id) }}
                  title={`${event.title} (${formatTimeRange(new Date(event.start), new Date(event.end))})`}
                  onDoubleClick={(clickEvent) => clickEvent.stopPropagation()}
                >
                  <span className="cal-chip-title">{event.title}</span>
                  <span className="cal-chip-time">{formatTimeRange(new Date(event.start), new Date(event.end))}</span>
                  {event.attendees.length > 0 && (
                    <span className="cal-chip-meta" title={event.attendees.join(", ")}>
                      {event.attendees.length} уч.
                    </span>
                  )}
                  {event.location && <span className="cal-chip-meta">{event.location}</span>}
                  {conflictedIds.has(event.id) && <span className="cal-chip-conflict" title="Конфликт" />}
                </div>
              );
            }
            const { block } = span.item;
            const unsynced = isUnsynced(baseBlockId(block.id));
            return (
              <div
                key={span.item.id}
                className={[
                  "cal-chip",
                  "cal-chip--block",
                  block.focus ? "cal-chip--focus" : "",
                  block.recurrence ? "cal-chip--recurring" : "",
                  unsynced ? "cal-chip--unsynced" : "",
                  active ? "cal-chip--dragging" : "",
                ]
                  .filter(Boolean)
                  .join(" ")}
                style={style}
                title={`${block.title} (${formatTimeRange(new Date(block.start), new Date(block.end))})`}
                onDoubleClick={(clickEvent) => clickEvent.stopPropagation()}
                onPointerDown={(event) => beginDrag(event, span, "move")}
                onPointerMove={handleDragMove}
                onPointerUp={endDrag}
                onPointerCancel={endDrag}
              >
                <span className="cal-chip-title">
                  {block.focus && <span className="cal-chip-focus-mark" title="Фокус-время">★</span>}
                  {block.recurrence && <span title="Повторяющийся блок">↻ </span>}
                  {block.title}
                </span>
                <span className="cal-chip-time">
                  {formatTimeRange(new Date(block.start), new Date(block.end))}
                  {unsynced ? " · черновик" : ""}
                </span>
                {block.task_id && <span className="cal-chip-meta">задача</span>}
                {conflictedIds.has(block.id) && <span className="cal-chip-conflict" title="Конфликт" />}
                <div
                  className="cal-resize"
                  role="separator"
                  aria-label="Изменить длительность"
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
        <div className="cal-draft" role="dialog" aria-label="Новый временной блок">
          <h4>Новый временной блок</h4>
          <p className="cal-hint">
            Блок — выделение времени под обязательство; задача из него не создаётся (§4.4).
          </p>
          <div className="cal-draft-form">
            <label>
              Название
              <input
                type="text"
                value={draft.title}
                autoFocus
                placeholder="Например, фокус-время"
                onChange={(event) => setDraft({ ...draft, title: event.target.value })}
                onKeyDown={(event) => {
                  if (event.key === "Enter") submitDraft();
                  if (event.key === "Escape") setDraft(null);
                }}
              />
            </label>
            <label>
              Начало
              <input
                type="time"
                step={snap * 60}
                value={minutesToInput(draft.startMin)}
                onChange={(event) => setDraft({ ...draft, startMin: inputToMinutes(event.target.value) })}
              />
            </label>
            <label>
              Конец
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
              Фокус-время
            </label>
            <label>
              Повтор
              <select
                value={draft.repeat}
                onChange={(event) => setDraft({ ...draft, repeat: event.target.value as Draft["repeat"] })}
              >
                <option value="none">не повторять</option>
                <option value="daily">ежедневно</option>
                <option value="weekly">еженедельно</option>
              </select>
            </label>
            <label>
              Задача (необязательно)
              <select value={draft.taskId} onChange={(event) => setDraft({ ...draft, taskId: event.target.value })}>
                <option value="">без задачи</option>
                {tasks.map((task) => (
                  <option key={task.id} value={task.id}>
                    {task.title}
                    {task.delegated_agent_id ? " (агент)" : ""}
                  </option>
                ))}
              </select>
            </label>
          </div>
          <div className="cal-draft-actions">
            <button type="button" className="cal-btn cal-btn--primary" onClick={submitDraft}>
              Создать
            </button>
            <button type="button" className="cal-btn" onClick={() => setDraft(null)}>
              Отмена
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
