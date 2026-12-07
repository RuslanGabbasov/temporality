/** Календарная шкала дня: встречи, временные блоки, линия «сейчас» (§19.1). */

import type { CalendarEvent, TimeBlock } from "../../api/types";
import { EmptyState, formatTime } from "../../design";
import { useLocale } from "../../i18n";
import { buildTimelineLayout } from "./timeline";
import type { TimelineEntry } from "./timeline";

export interface DayTimelineProps {
  events: CalendarEvent[];
  blocks: TimeBlock[];
  day: Date;
  now: Date;
  dayStartHour?: number;
  dayEndHour?: number;
}

export function DayTimeline({
  events,
  blocks,
  day,
  now,
  dayStartHour = 7,
  dayEndHour = 22,
}: DayTimelineProps) {
  const { t } = useLocale();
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

  return (
    <div className="timeline">
      <div className="timeline-hours" aria-hidden="true">
        {layout.hours.map((h) => (
          <div key={h} className="timeline-hour">
            <span className="timeline-hour-label">{String(h).padStart(2, "0")}:00</span>
          </div>
        ))}
      </div>

      <div className="timeline-track">
        {layout.entries.length === 0 && (
          <EmptyState
            compact
            title={t("myday.nothingScheduled")}
            description={t("myday.nothingScheduledDesc")}
          />
        )}
        {layout.entries.map((entry) => (
          <div
            key={entry.id}
            className={[
              "timeline-entry",
              `timeline-entry--${entry.kind}`,
              entry.focus ? "timeline-entry--focus" : "",
            ]
                .filter(Boolean)
                .join(" ")}
            style={{
              top: `${entry.top * 100}%`,
              height: `${entry.height * 100}%`,
              left: `calc(${(entry.column / Math.max(1, entry.columns)) * 100}% + 2px)`,
              width: `calc(${(1 / Math.max(1, entry.columns)) * 100}% - 6px)`,
            }}
            title={`${entry.title} · ${formatTime(entry.start)}–${formatTime(entry.end)}`}
          >
            <div className="timeline-entry-title">{entry.title}</div>
            <div className="timeline-entry-time">
              {formatTime(entry.start)}–{formatTime(entry.end)}
            </div>
          </div>
        ))}

        {layout.now !== null && (
          <div className="timeline-now" style={{ top: `${layout.now * 100}%` }} aria-hidden="true">
            <span className="timeline-now-label">{formatTime(now)}</span>
          </div>
        )}
      </div>
    </div>
  );
}
