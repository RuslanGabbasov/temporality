/**
 * Agenda View (§4.3): линейный список обязательств видимого диапазона
 * с маркерами источников, фокус-времени и конфликтов.
 */

import { useMemo } from "react";

import type { CalendarConflict, CalendarEvent, TimeBlock } from "../../api/types";

import { conflictIdSet } from "./conflicts";
import type { TimedItem } from "./model";
import {
  addDays,
  formatDayTitle,
  formatTimeRange,
  isSameDay,
  startOfDay,
  viewRange,
} from "./time";
import { sourceColor } from "./sources";
import { useLocale } from "../../i18n";

export interface AgendaViewProps {
  anchor: Date;
  events: CalendarEvent[];
  occurrences: TimeBlock[];
  conflicts: CalendarConflict[];
  conflictsForDay: (day: Date) => CalendarConflict[];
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
  onOpenDay,
}: AgendaViewProps) {
  const { t } = useLocale();
  const conflicted = useMemo(() => conflictIdSet(conflicts), [conflicts]);

  const days = useMemo<AgendaDay[]>(() => {
    const { from, to } = viewRange("agenda", anchor);
    const result: AgendaDay[] = [];
    for (let day = startOfDay(from); day.getTime() < to.getTime(); day = addDays(day, 1)) {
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
      if (items.length === 0 && isSameDay(day, anchor)) {
        result.push({ day, items, conflicts: conflictsForDay(day).length });
        continue;
      }
      if (items.length > 0) {
        items.sort((a, b) => a.start.getTime() - b.start.getTime());
        result.push({ day, items, conflicts: conflictsForDay(day).length });
      }
    }
    return result;
  }, [anchor, events, occurrences, conflicts, conflictsForDay]);

  return (
    <section className="cal-agenda" aria-label={t("calendar.view.agenda")}>
      {days.length === 0 ? (
        <p className="cal-empty">{t("calendar.agenda.empty")}</p>
      ) : (
        days.map(({ day, items, conflicts: conflictCount }) => (
          <div key={day.toISOString()} className="cal-agenda-day">
            <button type="button" className="cal-agenda-day-title" onClick={() => onOpenDay(day)}>
              {formatDayTitle(day)}
              {isSameDay(day, new Date()) && <span className="cal-badge">{t("calendar.agenda.today")}</span>}
              {conflictCount > 0 && <span className="cal-badge cal-badge--danger">{t("calendar.agenda.conflicts", { count: conflictCount })}</span>}
            </button>
            {items.length === 0 ? (
              <p className="cal-empty">{t("calendar.agenda.freeDay")}</p>
            ) : (
              <ul className="cal-agenda-list">
                {items.map((item) => (
                  <li key={item.id} className={`cal-agenda-item cal-agenda-item--${item.kind}`}>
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
                      {item.kind === "block" && item.block.recurrence && <span title={t("calendar.recurringBlock")}>↻ </span>}
                      {item.title}
                    </span>
                    {item.kind === "event" && (item.event.attendees ?? []).length > 0 && (
                      <span className="cal-agenda-meta">{t("common.attendeesShort", { count: (item.event.attendees ?? []).length })}</span>
                    )}
                    {item.kind === "block" && item.block.task_id && (
                      <span className="cal-agenda-meta">{t("calendar.forTask")}</span>
                    )}
                    {conflicted.has(item.id) && <span className="cal-chip-conflict" title={t("calendar.conflictTitle")} />}
                  </li>
                ))}
              </ul>
            )}
          </div>
        ))
      )}
    </section>
  );
}
