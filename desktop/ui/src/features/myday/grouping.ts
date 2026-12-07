/**
 * Группировка и сортировка задач для экрана My Day (§3.2).
 * Чистые функции — тестируются без DOM.
 */

import type { AgentTask, Priority, Task } from "../../api/types";
import { isSameDay, startOfDay } from "../../design/format";

export interface DayGroups {
  /** Просроченные (срок уже прошёл). */
  overdue: Task[];
  /** Со сроком сегодня (ещё не просрочены). */
  dueToday: Task[];
  /** Запланированы на сегодня временным блоком/расписанием. */
  scheduledToday: Task[];
  /** Без срока и расписания. */
  unscheduled: Task[];
  /** Со сроком позже сегодняшнего дня. */
  upcoming: Task[];
  /** Делегированы агентам. */
  delegated: Task[];
  /** Выполненные (остаются в истории, §3.2). */
  completed: Task[];
}

const PRIORITY_RANK: Record<Priority, number> = {
  critical: 0,
  high: 1,
  normal: 2,
  low: 3,
};

export function priorityRank(priority: Priority): number {
  return PRIORITY_RANK[priority] ?? 2;
}

/** Сортировка: приоритет ↓, срок ↑ (без срока — в конце), дата создания ↑. */
export function sortTasks(tasks: Task[]): Task[] {
  return [...tasks].sort((a, b) => {
    const byPriority = priorityRank(a.priority) - priorityRank(b.priority);
    if (byPriority !== 0) return byPriority;
    const aDue = a.due_at ? new Date(a.due_at).getTime() : Number.POSITIVE_INFINITY;
    const bDue = b.due_at ? new Date(b.due_at).getTime() : Number.POSITIVE_INFINITY;
    if (aDue !== bDue) return aDue - bDue;
    return a.created_at.localeCompare(b.created_at);
  });
}

function dueDate(task: Task): Date | null {
  return task.due_at ? new Date(task.due_at) : null;
}

function scheduledDate(task: Task): Date | null {
  return task.scheduled_at ? new Date(task.scheduled_at) : null;
}

/** Выполнена в последние дни (для секции «Выполнено» — история не исчезает, §3.2). */
export function isRecentCompletion(task: Task, now: Date, windowDays = 7): boolean {
  if (task.status !== "completed") return false;
  const at = new Date(task.completed_at ?? task.updated_at);
  const from = startOfDay(now);
  from.setDate(from.getDate() - Math.max(0, windowDays - 1));
  return at.getTime() >= from.getTime() && at.getTime() <= now.getTime();
}

export function groupTasksForDay(tasks: Task[], now: Date = new Date()): DayGroups {
  const groups: DayGroups = {
    overdue: [],
    dueToday: [],
    scheduledToday: [],
    unscheduled: [],
    upcoming: [],
    delegated: [],
    completed: [],
  };

  for (const task of tasks) {
    if (task.status === "cancelled") continue;

    if (task.status === "completed") {
      if (isRecentCompletion(task, now)) groups.completed.push(task);
      continue;
    }

    if (task.status === "delegated" || task.delegated_agent_id !== undefined) {
      groups.delegated.push(task);
      continue;
    }

    const due = dueDate(task);
    const scheduled = scheduledDate(task);
    const todayEnd = startOfDay(now).getTime() + 24 * 60 * 60 * 1000;

    if (due !== null && due.getTime() < now.getTime()) {
      groups.overdue.push(task);
    } else if (due !== null && due.getTime() < todayEnd) {
      groups.dueToday.push(task);
    } else if (scheduled !== null && isSameDay(scheduled, now)) {
      groups.scheduledToday.push(task);
    } else if (due === null && scheduled === null) {
      groups.unscheduled.push(task);
    } else {
      groups.upcoming.push(task);
    }
  }

  for (const key of Object.keys(groups) as Array<keyof DayGroups>) {
    if (key === "completed") {
      groups.completed.sort((a, b) =>
        (b.completed_at ?? b.updated_at).localeCompare(a.completed_at ?? a.updated_at),
      );
    } else {
      groups[key] = sortTasks(groups[key]);
    }
  }

  return groups;
}

/** Счётчик «обязательств на сегодня» для заголовка секции. */
export function todayLoadMinutes(groups: DayGroups): number {
  const all = [...groups.overdue, ...groups.dueToday, ...groups.scheduledToday];
  return all.reduce((sum, t) => sum + (t.estimate_minutes ?? 0), 0);
}

/**
 * Поручения агентам для My Day: шум старых записей не показывается —
 * живые (не завершены) — за неделю, завершённые — за сутки; полная история
 * остаётся во вкладке Agents.
 */
export function splitDelegated(
  tasks: readonly AgentTask[],
  now: Date,
): { attention: AgentTask[]; recent: AgentTask[] } {
  const weekAgo = now.getTime() - 7 * 24 * 60 * 60 * 1000;
  const dayAgo = now.getTime() - 24 * 60 * 60 * 1000;
  const attention: AgentTask[] = [];
  const recent: AgentTask[] = [];
  for (const task of tasks) {
    if (task.status === "completed") {
      if (new Date(task.completed_at ?? task.updated_at).getTime() >= dayAgo) {
        recent.push(task);
      }
    } else if (new Date(task.updated_at).getTime() >= weekAgo) {
      attention.push(task);
    }
  }
  return { attention, recent };
}
