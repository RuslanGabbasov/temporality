/** Лоток задач для time blocking: drag&drop задачи на шкалу (§4.4).
 * Единый список задач: «дня» — задачи со сроком/расписанием на выбранный день,
 * «все» — все открытые. Заменяет отдельную панель «Личные задачи дня».
 */

import { useEffect, useRef, useState } from "react";

import type { CalendarConflict, Task } from "../../api/types";

import { conflictIdSet } from "./conflicts";
import { formatDuration, formatTime, isSameDay } from "./time";
import { getLocaleTag, useLocale } from "../../i18n";

export const TASK_DRAG_MIME = "application/x-temporality-task";

export interface TaskDragPayload {
  taskId: string;
  title: string;
  durationMinutes: number;
}

/**
 * Длительность задачи, которую тащат из лотка прямо сейчас. `dataTransfer`
 * в dragover недоступен (protected mode) — призрак посадки в Week/Day берёт
 * длительность отсюда.
 */
let draggingTaskDurationMin: number | null = null;

export function setDraggingTaskDuration(minutes: number | null): void {
  draggingTaskDurationMin = minutes;
}

export function draggingTaskDuration(): number | null {
  return draggingTaskDurationMin;
}

interface TaskTrayProps {
  tasks: Task[];
  /** День, для которого работает фильтр «дня». */
  day: Date;
  /** Конфликты дня: задачи из зоны риска помечаются красной меткой. */
  conflicts: CalendarConflict[];
  durationMinutes: number;
  onDurationChange: (minutes: number) => void;
  /** Клавиатурная альтернатива drag&drop: запланировать задачу без мыши. */
  onPlanTask: (task: Task, durationMinutes: number) => void;
  /** Задачи, уже запланированные блоками календаря (скрываются из лотка). */
  scheduledTaskIds?: ReadonlySet<string>;
  /** Подсветить и показать задачу (переход из карточки Supervisor). */
  focusTaskId?: string | null;
}

const DURATION_OPTIONS = [15, 30, 45, 60, 90, 120];

type TrayFilter = "day" | "all";

export function TaskTray({ tasks, day, conflicts, durationMinutes, onDurationChange, onPlanTask, scheduledTaskIds, focusTaskId }: TaskTrayProps) {
  const { t } = useLocale();
  const [draggingId, setDraggingId] = useState<string | null>(null);
  const [filter, setFilter] = useState<TrayFilter>("day");
  const [durationOpen, setDurationOpen] = useState(false);
  const [flashId, setFlashId] = useState<string | null>(null);
  const durationRef = useRef<HTMLDivElement | null>(null);
  const listRef = useRef<HTMLUListElement | null>(null);

  // Комбобокс длительности: закрытие по клику вне и Escape.
  useEffect(() => {
    if (!durationOpen) return;
    const onPointerDown = (event: MouseEvent): void => {
      if (durationRef.current && !durationRef.current.contains(event.target as Node)) setDurationOpen(false);
    };
    const onKeyDown = (event: KeyboardEvent): void => {
      if (event.key === "Escape") setDurationOpen(false);
    };
    document.addEventListener("mousedown", onPointerDown);
    document.addEventListener("keydown", onKeyDown);
    return () => {
      document.removeEventListener("mousedown", onPointerDown);
      document.removeEventListener("keydown", onKeyDown);
    };
  }, [durationOpen]);

  // Переход к задаче из карточки Supervisor: показать все задачи и подсветить цель.
  useEffect(() => {
    if (!focusTaskId) return;
    setFilter("all");
    setFlashId(focusTaskId);
    const timer = window.setTimeout(() => setFlashId(null), 2400);
    return () => window.clearTimeout(timer);
  }, [focusTaskId]);

  const openTasks = tasks.filter(
    (task) =>
      task.status !== "completed" &&
      task.status !== "cancelled" &&
      !scheduledTaskIds?.has(task.id),
  );
  const dayTasks = openTasks.filter(
    (task) =>
      (task.due_at && isSameDay(new Date(task.due_at), day)) ||
      (task.scheduled_at && isSameDay(new Date(task.scheduled_at), day)),
  );
  const visibleTasks = filter === "day" ? dayTasks : openTasks;
  const riskIds = conflictIdSet(conflicts);

  useEffect(() => {
    if (!focusTaskId) return;
    const node = listRef.current?.querySelector(`[data-task-id="${focusTaskId}"]`);
    node?.scrollIntoView?.({ block: "nearest" });
  }, [focusTaskId, visibleTasks]);

  return (
    <section className="cal-tray" aria-label={t("calendar.trayAria")}>
      <header className="cal-panel-header">
        <h3>{t("calendar.trayTitle")}</h3>
        <div className="cal-tray-filter" role="tablist" aria-label={t("calendar.trayTitle")}>
          <button
            type="button"
            role="tab"
            aria-selected={filter === "day"}
            className={`cal-btn cal-btn--small${filter === "day" ? " cal-btn--on" : ""}`}
            onClick={() => setFilter("day")}
          >
            {t("calendar.trayFilterDay")}
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={filter === "all"}
            className={`cal-btn cal-btn--small${filter === "all" ? " cal-btn--on" : ""}`}
            onClick={() => setFilter("all")}
          >
            {t("calendar.trayFilterAll")}
          </button>
        </div>
        <div className="cal-tray-duration">
          <span>{t("calendar.durationShort")}</span>
          <div className="cal-combo" ref={durationRef}>
            <button
              type="button"
              className="cal-btn cal-btn--small cal-combo-btn"
              aria-haspopup="listbox"
              aria-expanded={durationOpen}
              aria-label={t("calendar.newBlockDuration")}
              onClick={() => setDurationOpen((open) => !open)}
            >
              <span>{formatDuration(durationMinutes)}</span>
              <span className="cal-combo-caret" aria-hidden="true">
                {durationOpen ? "▴" : "▾"}
              </span>
            </button>
            {durationOpen && (
              <ul className="cal-combo-popup" role="listbox" aria-label={t("calendar.newBlockDuration")}>
                {DURATION_OPTIONS.map((minutes) => (
                  <li key={minutes} role="option" aria-selected={minutes === durationMinutes}>
                    <button
                      type="button"
                      className={`cal-combo-option${minutes === durationMinutes ? " cal-combo-option--active" : ""}`}
                      onClick={() => {
                        onDurationChange(minutes);
                        setDurationOpen(false);
                      }}
                    >
                      {formatDuration(minutes)}
                    </button>
                  </li>
                ))}
              </ul>
            )}
          </div>
        </div>
      </header>
      <p className="cal-hint">{t("calendar.trayHint")}</p>
      {visibleTasks.length === 0 ? (
        <p className="cal-empty">{filter === "day" ? t("calendar.noDayTasks") : t("calendar.noOpenTasks")}</p>
      ) : (
        <ul className="cal-tray-list" ref={listRef}>
          {visibleTasks.map((task) => (
            <li
              key={task.id}
              data-task-id={task.id}
              className={[
                "cal-tray-item",
                draggingId === task.id ? "cal-tray-item--dragging" : "",
                riskIds.has(task.id) ? "cal-tray-item--risk" : "",
                flashId === task.id ? "cal-tray-item--focus" : "",
              ]
                .filter(Boolean)
                .join(" ")}
              draggable
              onDragStart={(event) => {
                const payload: TaskDragPayload = {
                  taskId: task.id,
                  title: task.title,
                  durationMinutes: task.estimate_minutes && task.estimate_minutes > 0 ? task.estimate_minutes : durationMinutes,
                };
                event.dataTransfer.setData(TASK_DRAG_MIME, JSON.stringify(payload));
                event.dataTransfer.effectAllowed = "copy";
                setDraggingTaskDuration(payload.durationMinutes);
                setDraggingId(task.id);
              }}
              onDragEnd={() => {
                setDraggingTaskDuration(null);
                setDraggingId(null);
              }}
            >
              <span className="cal-tray-title">{task.title}</span>
              <span className="cal-tray-meta">
                {task.estimate_minutes ? formatDuration(task.estimate_minutes) : "—"}
                {task.due_at
                  ? ` · ${
                      filter === "day"
                        ? t("calendar.dueAtTime", { time: formatTime(new Date(task.due_at)) })
                        : t("calendar.dueAt", { date: new Date(task.due_at).toLocaleDateString(getLocaleTag()) })
                    }`
                  : filter === "day"
                    ? ` · ${t("calendar.noDue")}`
                    : ""}
              </span>
              <button
                type="button"
                className="cal-btn cal-btn--small"
                onClick={() => onPlanTask(task, task.estimate_minutes && task.estimate_minutes > 0 ? task.estimate_minutes : durationMinutes)}
              >
                {t("calendar.planTask")}
              </button>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}
