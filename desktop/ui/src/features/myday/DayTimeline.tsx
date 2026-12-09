/**
 * Календарная шкала дня: встречи, временные блоки, линия «сейчас» (§19.1).
 * Блоки перетаскиваются мышью по сетке 15 минут (§4.4) — без библиотек,
 * pointer capture; встречи на шкале неподвижны (их двигает календарь).
 */

import { useRef, useState } from "react";
import type { PointerEvent as ReactPointerEvent } from "react";

import type { CalendarEvent, TimeBlock } from "../../api/types";
import { EmptyState, formatTime } from "../../design";
import { useLocale } from "../../i18n";
import { addMinutes, minutesOfDay } from "../calendar/time";
import { deltaToMinutes } from "../calendar/snap";
import { buildTimelineLayout, clampDragDelta } from "./timeline";
import type { PositionedEntry, TimelineEntry } from "./timeline";

export interface DayTimelineProps {
  events: CalendarEvent[];
  blocks: TimeBlock[];
  day: Date;
  now: Date;
  dayStartHour?: number;
  dayEndHour?: number;
  /** Перемещение блока мышью (move_time_block). */
  onMoveBlock?: (blockId: string, start: Date, end: Date) => void;
}

interface DragState {
  id: string;
  pointerId: number;
  startY: number;
  pxPerHour: number;
  deltaMinutes: number;
}

export function DayTimeline({
  events,
  blocks,
  day,
  now,
  dayStartHour = 7,
  dayEndHour = 22,
  onMoveBlock,
}: DayTimelineProps) {
  const { t } = useLocale();
  const trackRef = useRef<HTMLDivElement | null>(null);
  const dragRef = useRef<DragState | null>(null);
  const [drag, setDrag] = useState<DragState | null>(null);

  const entries: TimelineEntry[] = [
    ...events.map((e) => ({
      id: e.id,
      kind: "event" as const,
      title: e.title,
      start: new Date(e.start),
      end: new Date(e.end),
      meeting: e.meeting_url !== undefined || e.attendees.length > 0,
    })),
    ...blocks.map((b) => ({
      id: b.id,
      kind: "block" as const,
      title: b.title,
      start: new Date(b.start),
      end: new Date(b.end),
      focus: b.focus,
    })),
  ];

  const layout = buildTimelineLayout(entries, day, { now, dayStartHour, dayEndHour });

  const beginDrag = (event: ReactPointerEvent<HTMLDivElement>, entry: PositionedEntry) => {
    if (onMoveBlock === undefined || entry.kind !== "block" || event.button !== 0) return;
    const track = trackRef.current;
    if (track === null) return;
    event.preventDefault();
    event.currentTarget.setPointerCapture(event.pointerId);
    const pxPerHour = track.getBoundingClientRect().height / Math.max(1, dayEndHour - dayStartHour);
    const state: DragState = {
      id: entry.id,
      pointerId: event.pointerId,
      startY: event.clientY,
      pxPerHour,
      deltaMinutes: 0,
    };
    dragRef.current = state;
    setDrag(state);
  };

  const moveDrag = (event: ReactPointerEvent<HTMLDivElement>) => {
    const state = dragRef.current;
    const entry = state === null ? undefined : layout.entries.find((item) => item.id === state.id);
    if (state === null || entry === undefined || event.pointerId !== state.pointerId) return;
    const raw = deltaToMinutes(event.clientY - state.startY, state.pxPerHour, 15);
    const deltaMinutes = clampDragDelta(
      minutesOfDay(entry.start),
      minutesOfDay(entry.end),
      raw,
      dayStartHour * 60,
      dayEndHour * 60,
    );
    const next = { ...state, deltaMinutes };
    dragRef.current = next;
    setDrag(next);
  };

  const endDrag = (event: ReactPointerEvent<HTMLDivElement>) => {
    const state = dragRef.current;
    const entry = state === null ? undefined : layout.entries.find((item) => item.id === state.id);
    dragRef.current = null;
    setDrag(null);
    if (state === null || entry === undefined || event.pointerId !== state.pointerId) return;
    if (state.deltaMinutes === 0) return;
    onMoveBlock?.(
      state.id,
      addMinutes(entry.start, state.deltaMinutes),
      addMinutes(entry.end, state.deltaMinutes),
    );
  };

  return (
    <div
      className="timeline"
      style={{
        ["--timeline-intervals"]: Math.max(1, layout.dayEndHour - layout.dayStartHour),
      } as React.CSSProperties}
    >
      <div className="timeline-hours" aria-hidden="true">
        {layout.hours.map((h) => (
          <span
            key={h}
            className="timeline-hour-label"
            style={{
              top: `${((h - layout.dayStartHour) / Math.max(1, layout.dayEndHour - layout.dayStartHour)) * 100}%`,
            }}
          >
            {`${String(h).padStart(2, "0")}:00`}
          </span>
        ))}
      </div>

      <div className="timeline-track" ref={trackRef}>
        {layout.entries.length === 0 && (
          <EmptyState
            compact
            title={t("myday.nothingScheduled")}
            description={t("myday.nothingScheduledDesc")}
          />
        )}
        {layout.entries.map((entry) => {
          const dragging = drag !== null && drag.id === entry.id && drag.deltaMinutes !== 0;
          return (
            <div
              key={entry.id}
              className={[
                "timeline-entry",
                `timeline-entry--${entry.kind}`,
                entry.focus ? "timeline-entry--focus" : "",
                entry.kind === "block" && onMoveBlock !== undefined ? "timeline-entry--movable" : "",
                dragging ? "timeline-entry--dragging" : "",
              ]
                .filter(Boolean)
                .join(" ")}
              style={{
                top: `${entry.top * 100}%`,
                height: `${entry.height * 100}%`,
                left: `calc(${(entry.column / Math.max(1, entry.columns)) * 100}% + 2px)`,
                width: `calc(${(1 / Math.max(1, entry.columns)) * 100}% - 6px)`,
                ...(dragging ? { transform: `translateY(${(drag!.deltaMinutes / 60) * drag!.pxPerHour}px)` } : {}),
              }}
              title={`${entry.title} · ${formatTime(entry.start)}–${formatTime(entry.end)}`}
              tabIndex={entry.kind === "block" && onMoveBlock !== undefined ? 0 : undefined}
              onKeyDown={(event) => {
                if (onMoveBlock === undefined || entry.kind !== "block") return;
                if (event.key !== "ArrowUp" && event.key !== "ArrowDown") return;
                event.preventDefault();
                // Стрелки — шаг 15 минут, Shift — час (как drag по сетке).
                const step = event.shiftKey ? 60 : 15;
                const delta = clampDragDelta(
                  minutesOfDay(entry.start),
                  minutesOfDay(entry.end),
                  event.key === "ArrowUp" ? -step : step,
                  dayStartHour * 60,
                  dayEndHour * 60,
                );
                if (delta === 0) return;
                onMoveBlock(entry.id, addMinutes(entry.start, delta), addMinutes(entry.end, delta));
              }}
              onPointerDown={(event) => beginDrag(event, entry)}
              onPointerMove={moveDrag}
              onPointerUp={endDrag}
              onPointerCancel={endDrag}
            >
              <div className="timeline-entry-title">{entry.title}</div>
              <div className="timeline-entry-time">
                {formatTime(entry.start)}–{formatTime(entry.end)}
              </div>
            </div>
          );
        })}

        {layout.now !== null && (
          <div className="timeline-now" style={{ top: `${layout.now * 100}%` }} aria-hidden="true">
            <span className="timeline-now-label">{formatTime(now)}</span>
          </div>
        )}
      </div>
    </div>
  );
}
