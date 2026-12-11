/**
 * Редьюсер состояния задач My Day: загрузка и оптимистичные быстрые
 * действия (§3.2: быстрый ввод работает мгновенно).
 */

import type { Task } from "../../api/types";

export interface DayState {
  tasks: Task[];
  /** Временные id оптимистичных задач, ожидающих подтверждения сервера. */
  pendingIds: string[];
}

export type DayAction =
  | { type: "load"; tasks: Task[] }
  | { type: "add_optimistic"; task: Task }
  | { type: "confirm_add"; tempId: string; task: Task }
  | { type: "fail_add"; tempId: string }
  | { type: "update"; task: Task }
  | { type: "remove"; taskId: string }
  | { type: "toggle_complete"; taskId: string; completed: boolean; at: string };

export const initialDayState: DayState = { tasks: [], pendingIds: [] };

function upsert(tasks: Task[], task: Task): Task[] {
  const index = tasks.findIndex((t) => t.id === task.id);
  if (index === -1) return [task, ...tasks];
  const next = [...tasks];
  next[index] = task;
  return next;
}

export function dayReducer(state: DayState, action: DayAction): DayState {
  switch (action.type) {
    case "load": {
      // Оптимистичные задачи сохраняются до подтверждения, чтобы список не «мигал».
      const pending = state.tasks.filter((t) => state.pendingIds.includes(t.id));
      const merged = [...pending];
      for (const task of action.tasks) {
        if (!merged.some((t) => t.id === task.id)) merged.push(task);
      }
      return { ...state, tasks: merged };
    }
    case "add_optimistic":
      return {
        tasks: [action.task, ...state.tasks.filter((t) => t.id !== action.task.id)],
        pendingIds: [...state.pendingIds, action.task.id],
      };
    case "confirm_add": {
      const withoutTemp = state.tasks.filter((t) => t.id !== action.tempId);
      return {
        tasks: upsert(withoutTemp, action.task),
        pendingIds: state.pendingIds.filter((id) => id !== action.tempId),
      };
    }
    case "fail_add":
      return {
        tasks: state.tasks.filter((t) => t.id !== action.tempId),
        pendingIds: state.pendingIds.filter((id) => id !== action.tempId),
      };
    case "update":
      return { ...state, tasks: upsert(state.tasks, action.task) };
    case "remove":
      return { ...state, tasks: state.tasks.filter((task) => task.id !== action.taskId) };
    case "toggle_complete":
      return {
        ...state,
        tasks: state.tasks.map((t) => {
          if (t.id !== action.taskId) return t;
          return action.completed
            ? { ...t, status: "completed", completed_at: action.at, updated_at: action.at }
            : { ...t, status: "planned", completed_at: undefined, updated_at: action.at };
        }),
      };
    default:
      return state;
  }
}
