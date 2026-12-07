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
 * Прогресс 0..1: доля завершённых задач; при отсутствии задач — прогресс целей,
 * затем заявленный прогресс workspace.
 */
export function computeWorkspaceProgress(
  workspace: Workspace,
  tasks: Task[],
  goals: Goal[] = [],
): number {
  if (tasks.length > 0) {
    return tasks.filter(isDone).length / tasks.length;
  }
  const withProgress = goals.filter((g) => g.progress !== undefined);
  if (withProgress.length > 0) {
    const sum = withProgress.reduce((acc, g) => acc + (g.progress ?? 0), 0);
    return Math.min(1, Math.max(0, sum / withProgress.length));
  }
  return Math.min(1, Math.max(0, workspace.progress ?? 0));
}

/** Роль пользователя в workspace (§5.2: один человек — несколько workspace). */
export function roleInWorkspace(workspace: Workspace, personId: string): WorkspaceRole | undefined {
  return (workspace.members ?? []).find((m) => m.person_id === personId)?.role;
}

export interface WorkspaceSummary {
  tasksTotal: number;
  tasksDone: number;
  goalsAtRisk: number;
  progress: number;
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
    progress: computeWorkspaceProgress(bundle.workspace, tasks, goals),
    membersCount: (bundle.workspace.members ?? []).length,
    agentsCount: bundle.workspace.agent_ids.length,
  };
}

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

// --- Этапы (§5.2) -----------------------------------------------------------

/** Прогресс этапов: завершено / всего. */
export function stagesProgress(stages: WorkspaceStage[]): number {
  if (stages.length === 0) return 0;
  return stages.filter((s) => s.status === "done").length / stages.length;
}
