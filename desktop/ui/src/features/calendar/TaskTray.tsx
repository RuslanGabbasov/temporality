/** Лоток задач для time blocking: drag&drop задачи на шкалу (§4.4). */

import { useState } from "react";

import type { Task } from "../../api/types";

import { formatDuration } from "./time";

export const TASK_DRAG_MIME = "application/x-temporality-task";

export interface TaskDragPayload {
  taskId: string;
  title: string;
  durationMinutes: number;
}

interface TaskTrayProps {
  tasks: Task[];
  durationMinutes: number;
  onDurationChange: (minutes: number) => void;
  /** Клавиатурная альтернатива drag&drop: запланировать задачу без мыши. */
  onPlanTask: (task: Task, durationMinutes: number) => void;
}

const DURATION_OPTIONS = [15, 30, 45, 60, 90, 120];

export function TaskTray({ tasks, durationMinutes, onDurationChange, onPlanTask }: TaskTrayProps) {
  const [draggingId, setDraggingId] = useState<string | null>(null);

  const openTasks = tasks.filter((task) => task.status !== "completed" && task.status !== "cancelled");

  return (
    <section className="cal-tray" aria-label="Задачи для планирования">
      <header className="cal-panel-header">
        <h3>Задачи</h3>
        <label className="cal-tray-duration">
          <span>длит.</span>
          <select
            value={durationMinutes}
            onChange={(event) => onDurationChange(Number(event.target.value))}
            aria-label="Длительность нового блока"
          >
            {DURATION_OPTIONS.map((minutes) => (
              <option key={minutes} value={minutes}>
                {formatDuration(minutes)}
              </option>
            ))}
          </select>
        </label>
      </header>
      <p className="cal-hint">Перетащите задачу на шкалу — блок свяжется с задачей, но не станет новой задачей (§4.4).</p>
      {openTasks.length === 0 ? (
        <p className="cal-empty">Открытых задач нет.</p>
      ) : (
        <ul className="cal-tray-list">
          {openTasks.map((task) => (
            <li
              key={task.id}
              className={`cal-tray-item${draggingId === task.id ? " cal-tray-item--dragging" : ""}`}
              draggable
              onDragStart={(event) => {
                const payload: TaskDragPayload = {
                  taskId: task.id,
                  title: task.title,
                  durationMinutes: task.estimate_minutes && task.estimate_minutes > 0 ? task.estimate_minutes : durationMinutes,
                };
                event.dataTransfer.setData(TASK_DRAG_MIME, JSON.stringify(payload));
                event.dataTransfer.effectAllowed = "copy";
                setDraggingId(task.id);
              }}
              onDragEnd={() => setDraggingId(null)}
            >
              <span className="cal-tray-title">{task.title}</span>
              <span className="cal-tray-meta">
                {task.estimate_minutes ? formatDuration(task.estimate_minutes) : "—"}
                {task.due_at ? ` · срок ${new Date(task.due_at).toLocaleDateString("ru-RU")}` : ""}
              </span>
              <button
                type="button"
                className="cal-btn cal-btn--small"
                onClick={() => onPlanTask(task, task.estimate_minutes && task.estimate_minutes > 0 ? task.estimate_minutes : durationMinutes)}
              >
                Запланировать
              </button>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}
