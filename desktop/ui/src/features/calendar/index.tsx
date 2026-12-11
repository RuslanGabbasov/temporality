/**
 * Экран «Calendar» (§4, §19.2): Day / Week / Month / Agenda, multi-calendar,
 * time blocking, конфликты и предложения Supervisor.
 */

import { useCallback, useEffect, useMemo, useRef, useState } from "react";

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
import { loadWorkWeek, storeWorkWeek } from "./prefs";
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
import { useLocale } from "../../i18n";

import "./calendar.css";

const VIEW_KEYS: Record<string, CalendarViewId> = {
  d: "day",
  w: "week",
  m: "month",
  a: "agenda",
};

export function CalendarScreen() {
  const { t } = useLocale();
  const [view, setView] = useState<CalendarViewId>("day");
  const [anchor, setAnchor] = useState(() => new Date());
  const [snap, setSnap] = useState<SnapStep>(15);
  const [workWeek, setWorkWeek] = useState(loadWorkWeek);
  const [visibleSources, setVisibleSources] = useState<Set<string> | null>(null);
  const [trayDuration, setTrayDuration] = useState(60);
  const [note, setNote] = useState<{ id: string; note: string } | null>(null);
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [focusTaskId, setFocusTaskId] = useState<string | null>(null);
  /** Выделенный блок календаря (id вхождения): Delete удаляет, Escape снимает. */
  const [selectedBlockId, setSelectedBlockId] = useState<string | null>(null);
  const settingsRef = useRef<HTMLDivElement | null>(null);

  // Попап настроек вида: закрытие по клику вне и Escape.
  useEffect(() => {
    if (!settingsOpen) return;
    const onPointerDown = (event: MouseEvent): void => {
      if (settingsRef.current && !settingsRef.current.contains(event.target as Node)) setSettingsOpen(false);
    };
    const onKeyDown = (event: KeyboardEvent): void => {
      if (event.key === "Escape") setSettingsOpen(false);
    };
    document.addEventListener("mousedown", onPointerDown);
    document.addEventListener("keydown", onKeyDown);
    return () => {
      document.removeEventListener("mousedown", onPointerDown);
      document.removeEventListener("keydown", onKeyDown);
    };
  }, [settingsOpen]);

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

  // Быстрые клавиши: D/W/M/A — представления, T — сегодня, ←/→ — период (§18.4).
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

  /** Перемещение вхождения серии сдвигает базовый блок (серия целиком). */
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

  /** Удаление вхождения серии удаляет базовый блок (серия целиком). */
  const deleteOccurrence = useCallback(
    (occurrence: TimeBlock) => {
      const base = data.blocks.find((block) => block.id === baseBlockId(occurrence.id));
      if (!base) return;
      void data.deleteBlock(base);
    },
    [data],
  );

  const selectBlock = useCallback((id: string | null) => setSelectedBlockId(id), []);

  // Выделенный блок: Delete/Backspace удаляет, Escape снимает выделение
  // (§18.4; guard на поля ввода — в общем обработчике выше не нужен: свой).
  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent): void => {
      if (event.defaultPrevented) return;
      const target = event.target as HTMLElement | null;
      const tag = target?.tagName.toLowerCase();
      if (tag === "input" || tag === "textarea" || tag === "select" || target?.isContentEditable) return;
      if (event.key === "Escape") {
        setSelectedBlockId(null);
        return;
      }
      if (event.key !== "Delete" && event.key !== "Backspace") return;
      if (!selectedBlockId) return;
      const occurrence = occurrences.find((block) => block.id === selectedBlockId);
      if (occurrence) deleteOccurrence(occurrence);
      setSelectedBlockId(null);
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [selectedBlockId, occurrences, deleteOccurrence]);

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
    setNote({ id: suggestion.id, note: t("calendar.suggestionSkipped") });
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
        <div className="cal-views" role="tablist" aria-label={t("calendar.viewsAria")}>
          {CALENDAR_VIEWS.map((id) => (
            <button
              key={id}
              type="button"
              role="tab"
              aria-selected={view === id}
              className={view === id ? "cal-view-btn cal-view-btn--active" : "cal-view-btn"}
              onClick={() => setView(id)}
            >
              {t(VIEW_TITLES[id])}
            </button>
          ))}
        </div>
        <div className="cal-nav">
          <button type="button" className="cal-btn" onClick={() => shift(-1)} aria-label={t("calendar.prevPeriod")}>
            ←
          </button>
          <button type="button" className="cal-btn" onClick={() => setAnchor(new Date())}>
            {t("calendar.today")}
          </button>
          <button type="button" className="cal-btn" onClick={() => shift(1)} aria-label={t("calendar.nextPeriod")}>
            →
          </button>
          <strong className="cal-period-title">{periodTitle}</strong>
        </div>
        <div className="cal-toolbar-right">
          <div className="cal-settings" ref={settingsRef}>
            <button
              type="button"
              className={`cal-btn${settingsOpen ? " cal-btn--on" : ""}`}
              aria-expanded={settingsOpen}
              aria-label={t("calendar.viewSettings")}
              title={t("calendar.viewSettings")}
              onClick={() => setSettingsOpen((open) => !open)}
            >
              ⚙
            </button>
            {settingsOpen && (
              <div className="cal-settings-popup" role="dialog" aria-label={t("calendar.viewSettings")}>
                <p className="cal-settings-title">{t("calendar.viewSettings")}</p>
                <button
                  type="button"
                  className={`cal-btn${workWeek ? " cal-btn--on" : ""}`}
                  aria-pressed={workWeek}
                  title={t("calendar.workWeekHint")}
                  onClick={() => {
                    setWorkWeek(!workWeek);
                    storeWorkWeek(!workWeek);
                  }}
                >
                  {t("calendar.workWeek")}
                </button>
                <label className="cal-snap">
                  {t("calendar.gridStep")}
                  <select
                    className="select"
                    value={snap}
                    onChange={(event) => setSnap(Number(event.target.value) as SnapStep)}
                  >
                    <option value={5}>{t("date.minutesShort", { m: 5 })}</option>
                    <option value={15}>{t("date.minutesShort", { m: 15 })}</option>
                  </select>
                </label>
              </div>
            )}
          </div>
          <button type="button" className="cal-btn" onClick={data.refresh}>
            {t("common.refresh")}
          </button>
          {data.loading && <span className="cal-hint">{t("calendar.loading")}</span>}
        </div>
      </header>

      {data.error && (
        <p className="cal-error" role="alert">
          {t("calendar.loadError", { error: data.error })}
        </p>
      )}

      <div className="cal-body">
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
              onDeleteOccurrence={deleteOccurrence}
              selectedId={selectedBlockId}
              onSelect={selectBlock}
            />
          )}
          {view === "week" && (
            <WeekView
              anchor={anchor}
              events={events}
              occurrences={occurrences}
              conflictsForDay={data.conflictsForDay}
              onCreateBlock={createBlock}
              onMoveOccurrence={moveOccurrence}
              onDeleteOccurrence={deleteOccurrence}
              selectedId={selectedBlockId}
              onSelect={selectBlock}
              workWeek={workWeek}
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
              onMoveOccurrence={moveOccurrence}
              onDeleteOccurrence={deleteOccurrence}
              selectedId={selectedBlockId}
              onSelect={selectBlock}
              workWeek={workWeek}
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
              onCreateBlock={createBlock}
              onMoveOccurrence={moveOccurrence}
              onDeleteOccurrence={deleteOccurrence}
              selectedId={selectedBlockId}
              onSelect={selectBlock}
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
            day={anchor}
            conflicts={data.conflicts}
            durationMinutes={trayDuration}
            onDurationChange={setTrayDuration}
            onPlanTask={planTask}
            scheduledTaskIds={data.scheduledTaskIds}
            focusTaskId={focusTaskId}
          />
          <SuggestionPanel
            suggestions={data.suggestions}
            tasks={data.tasks}
            blocks={data.blocks}
            events={data.events}
            note={note}
            onApply={applySuggestion}
            onDismiss={dismissSuggestion}
            onOpenTask={setFocusTaskId}
          />
          <CalendarSourcesList sources={sources} visible={visibleSources} onChange={setVisibleSources} />
          <section className="cal-panel cal-legend">
            <h3>{t("calendar.legend")}</h3>
            <ul className="cal-legend-list">
              <li><span className="cal-legend-swatch cal-legend-swatch--event" /> {t("calendar.legendEvent")}</li>
              <li><span className="cal-legend-swatch cal-legend-swatch--block" /> {t("calendar.legendBlock")}</li>
              <li><span className="cal-legend-swatch cal-legend-swatch--focus" /> {t("calendar.legendFocus")}</li>
              <li><span className="cal-legend-swatch cal-legend-swatch--conflict" /> {t("calendar.legendConflict")}</li>
            </ul>
            <p className="cal-hint">
              {t("calendar.workTimeHint", { work: formatDuration(workingMinutes()), snap })}
            </p>
          </section>
        </aside>
      </div>
    </div>
  );
}
