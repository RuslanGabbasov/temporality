/**
 * &#1069;&#1082;&#1088;&#1072;&#1085; «Calendar» (§4, §19.2): Day / Week / Month / Agenda, multi-calendar,
 * time blocking, &#1082;&#1086;&#1085;&#1092;&#1083;&#1080;&#1082;&#1090;&#1099; &#1080; &#1087;&#1088;&#1077;&#1076;&#1083;&#1086;&#1078;&#1077;&#1085;&#1080;&#1103; Supervisor.
 */

import { useCallback, useEffect, useMemo, useState } from "react";

import type { PlanningSuggestion, Task, TimeBlock } from "../../api/types";

import { AgendaView } from "./AgendaView";
import { CalendarSourcesList } from "./CalendarSources";
import { DayView } from "./DayView";
import { MonthView } from "./MonthView";
import { SuggestionPanel } from "./SuggestionPanel";
import { TaskTray } from "./TaskTray";
import { WeekView } from "./WeekView";
import { computeFreeGaps } from "./freebusy";
import type { CalendarViewId, CreateBlockInput, TimeGap } from "./model";
import { CALENDAR_VIEWS, VIEW_TITLES, workingMinutes } from "./model";
import { baseBlockId, markSuggestionApplied } from "./store";
import { planSuggestionAction } from "./suggestions";
import { collectSources, filterBySources } from "./sources";
import type { SnapStep } from "./snap";
import {
  addDays,
  addMonths,
  endOfDay,
  formatDayTitle,
  formatDuration,
  formatMonthTitle,
  formatShortDate,
  minutesOfDay,
  startOfDay,
  startOfWeek,
} from "./time";
import { useCalendarData } from "./useCalendarData";

import "./calendar.css";

const VIEW_KEYS: Record<string, CalendarViewId> = {
  d: "day",
  w: "week",
  m: "month",
  a: "agenda",
};

export function CalendarScreen() {
  const [view, setView] = useState<CalendarViewId>("day");
  const [anchor, setAnchor] = useState(() => new Date());
  const [snap, setSnap] = useState<SnapStep>(15);
  const [visibleSources, setVisibleSources] = useState<Set<string> | null>(null);
  const [trayDuration, setTrayDuration] = useState(60);
  const [note, setNote] = useState<{ id: string; note: string } | null>(null);

  const data = useCalendarData(view, anchor);

  const sources = useMemo(() => collectSources(data.events, data.blocks), [data.events, data.blocks]);
  const events = useMemo(() => filterBySources(data.events, visibleSources), [data.events, visibleSources]);
  const occurrences = useMemo(
    () => filterBySources(data.occurrences, visibleSources),
    [data.occurrences, visibleSources],
  );

  const dayStart = startOfDay(anchor);
  const dayEvents = useMemo(
    () =>
      events.filter((event) => {
        const start = new Date(event.start).getTime();
        const end = new Date(event.end).getTime();
        return start < endOfDay(anchor).getTime() && end > dayStart.getTime();
      }),
    [events, anchor.getTime()],
  );
  const dayOccurrences = useMemo(
    () =>
      occurrences.filter((block) => {
        const start = new Date(block.start).getTime();
        const end = new Date(block.end).getTime();
        return start < endOfDay(anchor).getTime() && end > dayStart.getTime();
      }),
    [occurrences, anchor.getTime()],
  );

  const shift = useCallback(
    (direction: number) => {
      setAnchor((current) => {
        switch (view) {
          case "day":
            return addDays(current, direction);
          case "week":
            return addDays(current, direction * 7);
          case "month":
          case "agenda":
            return addMonths(current, direction);
        }
      });
    },
    [view],
  );

  // &#1041;&#1099;&#1089;&#1090;&#1088;&#1099;&#1077; &#1082;&#1083;&#1072;&#1074;&#1080;&#1096;&#1080;: D/W/M/A — &#1087;&#1088;&#1077;&#1076;&#1089;&#1090;&#1072;&#1074;&#1083;&#1077;&#1085;&#1080;&#1103;, T — &#1089;&#1077;&#1075;&#1086;&#1076;&#1085;&#1103;, &#8592;/&#8594; — &#1087;&#1077;&#1088;&#1080;&#1086;&#1076; (§18.4).
  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent): void => {
      if (event.defaultPrevented) return;
      const target = event.target as HTMLElement | null;
      const tag = target?.tagName.toLowerCase();
      if (tag === "input" || tag === "textarea" || tag === "select" || target?.isContentEditable) return;
      if (event.metaKey || event.ctrlKey || event.altKey) return;
      const viewId = VIEW_KEYS[event.key.toLowerCase()];
      if (viewId) {
        setView(viewId);
        return;
      }
      switch (event.key) {
        case "t":
        case "T":
          setAnchor(new Date());
          break;
        case "ArrowLeft":
          shift(-1);
          break;
        case "ArrowRight":
          shift(1);
          break;
        default:
          break;
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [shift]);

  const createBlock = useCallback(
    (input: CreateBlockInput) => {
      void data.createBlock(input);
    },
    [data],
  );

  /** &#1055;&#1077;&#1088;&#1077;&#1084;&#1077;&#1097;&#1077;&#1085;&#1080;&#1077; &#1074;&#1093;&#1086;&#1078;&#1076;&#1077;&#1085;&#1080;&#1103; &#1089;&#1077;&#1088;&#1080;&#1080; &#1089;&#1076;&#1074;&#1080;&#1075;&#1072;&#1077;&#1090; &#1073;&#1072;&#1079;&#1086;&#1074;&#1099;&#1081; &#1073;&#1083;&#1086;&#1082; (&#1089;&#1077;&#1088;&#1080;&#1103; &#1094;&#1077;&#1083;&#1080;&#1082;&#1086;&#1084;). */
  const moveOccurrence = useCallback(
    (occurrence: TimeBlock, start: Date, end: Date) => {
      const base = data.blocks.find((block) => block.id === baseBlockId(occurrence.id));
      if (!base) return;
      const shiftMs = start.getTime() - new Date(occurrence.start).getTime();
      const durationChangeMs =
        end.getTime() - start.getTime() - (new Date(occurrence.end).getTime() - new Date(occurrence.start).getTime());
      const baseStart = new Date(new Date(base.start).getTime() + shiftMs);
      const baseEnd = new Date(new Date(base.end).getTime() + shiftMs + durationChangeMs);
      void data.moveBlock(base, baseStart, baseEnd);
    },
    [data],
  );

  const planTask = useCallback(
    (task: Task, durationMinutes: number) => {
      const items = [
        ...dayEvents.map((event) => ({ start: new Date(event.start), end: new Date(event.end) })),
        ...dayOccurrences.map((block) => ({ start: new Date(block.start), end: new Date(block.end) })),
      ];
      const gaps: TimeGap[] = computeFreeGaps(dayStart, items);
      const gap = gaps.find((g) => g.end.getTime() - g.start.getTime() >= durationMinutes * 60_000) ?? gaps[0];
      const startMin = gap ? minutesOfDay(gap.start) : 9 * 60;
      createBlock({
        title: task.title,
        start: new Date(dayStart.getTime() + startMin * 60_000),
        end: new Date(dayStart.getTime() + (startMin + durationMinutes) * 60_000),
        taskId: task.id,
      });
    },
    [dayEvents, dayOccurrences, dayStart, createBlock],
  );

  const applySuggestion = useCallback(
    (suggestion: PlanningSuggestion) => {
      const action = planSuggestionAction(suggestion, {
        day: dayStart,
        events: dayEvents,
        blocks: dayOccurrences,
        tasks: data.tasks,
      });
      if (action.kind === "create_block") createBlock(action.input);
      markSuggestionApplied(suggestion.id);
      setNote({ id: suggestion.id, note: action.note });
    },
    [dayStart, dayEvents, dayOccurrences, data.tasks, createBlock],
  );

  const dismissSuggestion = useCallback((suggestion: PlanningSuggestion) => {
    markSuggestionApplied(suggestion.id);
    setNote({ id: suggestion.id, note: "&#1055;&#1088;&#1077;&#1076;&#1083;&#1086;&#1078;&#1077;&#1085;&#1080;&#1077; &#1087;&#1088;&#1086;&#1087;&#1091;&#1097;&#1077;&#1085;&#1086;." });
  }, []);

  const periodTitle = (() => {
    switch (view) {
      case "day":
        return formatDayTitle(anchor);
      case "week":
        return `${formatShortDate(startOfWeek(anchor))} – ${formatShortDate(addDays(startOfWeek(anchor), 6))}`;
      case "month":
      case "agenda":
        return formatMonthTitle(anchor);
    }
  })();

  return (
    <div className="screen cal-screen">
      <header className="cal-toolbar">
        <div className="cal-views" role="tablist" aria-label="&#1055;&#1088;&#1077;&#1076;&#1089;&#1090;&#1072;&#1074;&#1083;&#1077;&#1085;&#1080;&#1103; &#1082;&#1072;&#1083;&#1077;&#1085;&#1076;&#1072;&#1088;&#1103;">
          {CALENDAR_VIEWS.map((id) => (
            <button
              key={id}
              type="button"
              role="tab"
              aria-selected={view === id}
              className={view === id ? "cal-view-btn cal-view-btn--active" : "cal-view-btn"}
              onClick={() => setView(id)}
            >
              {VIEW_TITLES[id]}
            </button>
          ))}
        </div>
        <div className="cal-nav">
          <button type="button" className="cal-btn" onClick={() => shift(-1)} aria-label="&#1055;&#1088;&#1077;&#1076;&#1099;&#1076;&#1091;&#1097;&#1080;&#1081; &#1087;&#1077;&#1088;&#1080;&#1086;&#1076;">
            &#8592;
          </button>
          <button type="button" className="cal-btn" onClick={() => setAnchor(new Date())}>
            &#1057;&#1077;&#1075;&#1086;&#1076;&#1085;&#1103;
          </button>
          <button type="button" className="cal-btn" onClick={() => shift(1)} aria-label="&#1057;&#1083;&#1077;&#1076;&#1091;&#1102;&#1097;&#1080;&#1081; &#1087;&#1077;&#1088;&#1080;&#1086;&#1076;">
            &#8594;
          </button>
          <strong className="cal-period-title">{periodTitle}</strong>
        </div>
        <div className="cal-toolbar-right">
          <label className="cal-snap">
            &#1096;&#1072;&#1075; &#1089;&#1077;&#1090;&#1082;&#1080;
            <select value={snap} onChange={(event) => setSnap(Number(event.target.value) as SnapStep)}>
              <option value={5}>5 &#1084;&#1080;&#1085;</option>
              <option value={15}>15 &#1084;&#1080;&#1085;</option>
            </select>
          </label>
          <button type="button" className="cal-btn" onClick={data.refresh}>
            &#1054;&#1073;&#1085;&#1086;&#1074;&#1080;&#1090;&#1100;
          </button>
          {data.loading && <span className="cal-hint">&#1079;&#1072;&#1075;&#1088;&#1091;&#1079;&#1082;&#1072;…</span>}
        </div>
      </header>

      {data.error && (
        <p className="cal-error" role="alert">
          &#1053;&#1077; &#1091;&#1076;&#1072;&#1083;&#1086;&#1089;&#1100; &#1079;&#1072;&#1075;&#1088;&#1091;&#1079;&#1080;&#1090;&#1100; &#1076;&#1072;&#1085;&#1085;&#1099;&#1077; &#1082;&#1072;&#1083;&#1077;&#1085;&#1076;&#1072;&#1088;&#1103;: {data.error}
        </p>
      )}

      <div className="cal-body">
        <aside className="cal-left">
          <CalendarSourcesList sources={sources} visible={visibleSources} onChange={setVisibleSources} />
          <section className="cal-panel cal-legend">
            <h3>&#1054;&#1073;&#1086;&#1079;&#1085;&#1072;&#1095;&#1077;&#1085;&#1080;&#1103;</h3>
            <ul className="cal-legend-list">
              <li><span className="cal-legend-swatch cal-legend-swatch--event" /> &#1074;&#1089;&#1090;&#1088;&#1077;&#1095;&#1072; &#1080;&#1079; &#1074;&#1085;&#1077;&#1096;&#1085;&#1077;&#1075;&#1086; &#1082;&#1072;&#1083;&#1077;&#1085;&#1076;&#1072;&#1088;&#1103;</li>
              <li><span className="cal-legend-swatch cal-legend-swatch--block" /> &#1074;&#1088;&#1077;&#1084;&#1077;&#1085;&#1085;&#1086;&#1081; &#1073;&#1083;&#1086;&#1082;</li>
              <li><span className="cal-legend-swatch cal-legend-swatch--focus" /> &#1092;&#1086;&#1082;&#1091;&#1089;-&#1074;&#1088;&#1077;&#1084;&#1103;</li>
              <li><span className="cal-legend-swatch cal-legend-swatch--conflict" /> &#1082;&#1086;&#1085;&#1092;&#1083;&#1080;&#1082;&#1090;</li>
            </ul>
            <p className="cal-hint">
              &#1056;&#1072;&#1073;&#1086;&#1095;&#1077;&#1077; &#1074;&#1088;&#1077;&#1084;&#1103;: {formatDuration(workingMinutes())}. &#1055;&#1077;&#1088;&#1077;&#1090;&#1072;&#1097;&#1080;&#1090;&#1077; &#1073;&#1083;&#1086;&#1082; &#1084;&#1099;&#1096;&#1100;&#1102; &#1076;&#1083;&#1103; &#1087;&#1077;&#1088;&#1077;&#1084;&#1077;&#1097;&#1077;&#1085;&#1080;&#1103;,
              &#1087;&#1086;&#1090;&#1103;&#1085;&#1080;&#1090;&#1077; &#1085;&#1080;&#1078;&#1085;&#1080;&#1081; &#1082;&#1088;&#1072;&#1081; — &#1095;&#1090;&#1086;&#1073;&#1099; &#1080;&#1079;&#1084;&#1077;&#1085;&#1080;&#1090;&#1100; &#1076;&#1083;&#1080;&#1090;&#1077;&#1083;&#1100;&#1085;&#1086;&#1089;&#1090;&#1100; (&#1096;&#1072;&#1075; {snap} &#1084;&#1080;&#1085;).
            </p>
          </section>
        </aside>

        <div className="cal-main">
          {view === "day" && (
            <DayView
              day={anchor}
              events={dayEvents}
              occurrences={dayOccurrences}
              tasks={data.tasks}
              conflicts={data.conflicts}
              snap={snap}
              isUnsynced={data.isUnsynced}
              onCreateBlock={createBlock}
              onMoveOccurrence={moveOccurrence}
            />
          )}
          {view === "week" && (
            <WeekView
              anchor={anchor}
              events={events}
              occurrences={occurrences}
              conflictsForDay={data.conflictsForDay}
              onCreateBlock={createBlock}
              onOpenDay={(day) => {
                setAnchor(day);
                setView("day");
              }}
            />
          )}
          {view === "month" && (
            <MonthView
              anchor={anchor}
              events={events}
              occurrences={occurrences}
              conflictsForDay={data.conflictsForDay}
              onCreateBlock={createBlock}
              onOpenDay={(day) => {
                setAnchor(day);
                setView("day");
              }}
            />
          )}
          {view === "agenda" && (
            <AgendaView
              anchor={anchor}
              events={events}
              occurrences={occurrences}
              conflicts={data.conflicts}
              conflictsForDay={data.conflictsForDay}
              onOpenDay={(day) => {
                setAnchor(day);
                setView("day");
              }}
            />
          )}
        </div>

        <aside className="cal-right">
          <TaskTray
            tasks={data.tasks}
            durationMinutes={trayDuration}
            onDurationChange={setTrayDuration}
            onPlanTask={planTask}
          />
          <SuggestionPanel
            suggestions={data.suggestions}
            note={note}
            onApply={applySuggestion}
            onDismiss={dismissSuggestion}
          />
        </aside>
      </div>
    </div>
  );
}
