/**
 * Селекторы представлений Team OS (§5.3): прогресс, Kanban, Timeline, роли.
 * Чистые функции — покрыты vitest.
 */

import type { Goal, Task, Workspace, WorkspaceRole } from "../../api/types";
import type { WorkspaceBundle, WorkspaceStage } from "./types";
import { t } from "../../i18n";
import type { MessageKey } from "../../i18n";

/** Задача завершена. */
export function isDone(task: Task): boolean {
  return task.status === "completed" || task.status === "cancelled";
}

/**
 * Серверный прогресс workspace в ПРОЦЕНТАХ 0..100 (§14.4, считает сервер);
 * absent/нечисловой — не вычислим, UI показывает «—». Клиентский расчёт
 * процентов запрещён (§5.2).
 */
export function workspaceProgressPercent(workspace: Workspace): number | undefined {
  if (workspace.progress === undefined || !Number.isFinite(workspace.progress)) return undefined;
  return Math.min(100, Math.max(0, workspace.progress));
}

/** Роль пользователя в workspace (§5.2: один человек — несколько workspace). */
export function roleInWorkspace(workspace: Workspace, personId: string): WorkspaceRole | undefined {
  return (workspace.members ?? []).find((m) => m.person_id === personId)?.role;
}

export interface WorkspaceSummary {
  tasksTotal: number;
  tasksDone: number;
  goalsAtRisk: number;
  /** Серверный процент 0..100; undefined — не вычислим (показываем «—»). */
  progress: number | undefined;
  membersCount: number;
  agentsCount: number;
}

export function summarizeWorkspace(
  bundle: WorkspaceBundle,
  tasks: Task[],
  goals: Goal[],
): WorkspaceSummary {
  return {
    tasksTotal: tasks.length,
    tasksDone: tasks.filter(isDone).length,
    goalsAtRisk: goals.filter((g) => g.status === "at_risk" || g.status === "missed").length,
    progress: workspaceProgressPercent(bundle.workspace),
    membersCount: (bundle.workspace.members ?? []).length,
    agentsCount: bundle.workspace.agent_ids.length,
  };
}

/** Машина переходов цели (§5.3) — зеркально серверу, для кнопок UI. */
export const GOAL_TRANSITIONS: Record<Goal["status"], Goal["status"][]> = {
  draft: ["active", "cancelled"],
  active: ["paused", "achieved", "missed", "cancelled"],
  paused: ["active", "cancelled"],
  achieved: ["active"],
  missed: ["active"],
  cancelled: ["active"],
  // легаси-статусы прежнего desktop-view
  proposed: ["active", "cancelled"],
  at_risk: ["paused", "achieved", "missed", "cancelled"],
};

/** Тоны статусов целей: серверные §5.3 + легаси (ui-core не знает draft/paused). */
export const GOAL_TONES: Record<Goal["status"], "neutral" | "accent" | "success" | "warning" | "danger"> = {
  draft: "neutral",
  active: "accent",
  paused: "warning",
  achieved: "success",
  missed: "danger",
  cancelled: "neutral",
  proposed: "neutral",
  at_risk: "warning",
};

/** Тоны статусов этапов §8. */
export const STAGE_TONES: Record<WorkspaceStage["status"], "neutral" | "accent" | "success" | "warning"> = {
  planned: "neutral",
  active: "accent",
  completed: "success",
  skipped: "warning",
};

// --- Kanban (§5.3) -----------------------------------------------------------

export interface KanbanColumn {
  key: Task["status"];
  title: string;
  tasks: Task[];
}

export const KANBIN_COLUMN_ORDER: { key: Task["status"]; titleKey: MessageKey }[] = [
  { key: "inbox", titleKey: "workspaces.col.inbox" },
  { key: "planned", titleKey: "workspaces.col.planned" },
  { key: "in_progress", titleKey: "workspaces.col.in_progress" },
  { key: "delegated", titleKey: "workspaces.col.delegated" },
  { key: "blocked", titleKey: "workspaces.col.blocked" },
  { key: "completed", titleKey: "workspaces.col.completed" },
];

/** Простой Kanban: группировка задач по статусу, отменённые скрыты. */
export function kanbanColumns(tasks: Task[]): KanbanColumn[] {
  return KANBIN_COLUMN_ORDER.map((column) => ({
    key: column.key,
    title: t(column.titleKey),
    tasks: tasks.filter((t) => t.status === column.key),
  })).filter((column) => column.tasks.length > 0);
}

// --- Timeline (§5.3) --------------------------------------------------------

export type TimelineGranularity = "day" | "week";

export interface TimelineBucket {
  start: Date;
  end: Date;
  tasks: Task[];
}

function bucketStart(date: Date, granularity: TimelineGranularity): Date {
  const result = new Date(date);
  result.setHours(0, 0, 0, 0);
  if (granularity === "week") {
    const weekday = (result.getDay() + 6) % 7; // неделя с понедельника
    result.setDate(result.getDate() - weekday);
  }
  return result;
}

function nextBucket(date: Date, granularity: TimelineGranularity): Date {
  const result = new Date(date);
  if (granularity === "week") result.setDate(result.getDate() + 7);
  else result.setDate(result.getDate() + 1);
  return result;
}

/**
 * Timeline: задачи по временным корзинам (день/неделя). Точка привязки —
 * `scheduled_at` либо `due_at`; задачи без дат в корзины не попадают.
 */
export function timelineBuckets(
  tasks: Task[],
  from: Date,
  to: Date,
  granularity: TimelineGranularity = "day",
): TimelineBucket[] {
  const buckets: TimelineBucket[] = [];
  const point = (task: Task): string | undefined => task.scheduled_at ?? task.due_at;
  for (let start = bucketStart(from, granularity); start < to; start = nextBucket(start, granularity)) {
    const end = nextBucket(start, granularity);
    buckets.push({
      start: new Date(start),
      end,
      tasks: tasks.filter((task) => {
        const at = point(task);
        if (!at) return false;
        const time = new Date(at).getTime();
        return time >= start.getTime() && time < end.getTime();
      }),
    });
  }
  return buckets;
}

// --- Этапы (§8) -------------------------------------------------------------

/** Прогресс этапов: завершено / всего. */
export function stagesProgress(stages: WorkspaceStage[]): number {
  if (stages.length === 0) return 0;
  return stages.filter((s) => s.status === "completed").length / stages.length;
}
