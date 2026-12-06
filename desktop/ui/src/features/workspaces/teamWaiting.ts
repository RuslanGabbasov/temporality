/**
 * Waiting for Me командного уровня (§5.3): что требует внимания в workspace —
 * цели под угрозой, обязательства без движения, заблокированные агенты,
 * согласования артефактов и перерасход бюджета. Чистые функции — покрыты vitest.
 */

import type { AgentTask, Artifact, Goal, Task } from "../../api/types";
import { isDone } from "./selectors";
import type { WorkspaceBundle } from "./types";

export type TeamWaitingKind =
  | "goal_risk"
  | "stalled_task"
  | "agent_blocked"
  | "artifact_review"
  | "budget_risk";

export type TeamUrgency = "critical" | "overdue" | "due_soon" | "normal";

export interface TeamWaitingItem {
  id: string;
  kind: TeamWaitingKind;
  workspace_id: string;
  workspace_name: string;
  title: string;
  detail?: string;
  urgency: TeamUrgency;
  due_at?: string;
}

export interface TeamWaitingInput {
  bundles: WorkspaceBundle[];
  goals: Goal[];
  tasks: Task[];
  agentTasks: AgentTask[];
  artifacts: Artifact[];
}

const STALL_MS = 72 * 60 * 60 * 1000;
const DAY_MS = 24 * 60 * 60 * 1000;

function urgencyByDue(dueAt: string | undefined, now: Date): TeamUrgency {
  if (!dueAt) return "normal";
  const diff = new Date(dueAt).getTime() - now.getTime();
  if (diff <= 0) return "overdue";
  if (diff <= DAY_MS) return "due_soon";
  return "normal";
}

function nameOf(bundles: WorkspaceBundle[], workspaceId: string | undefined): string {
  return bundles.find((b) => b.workspace.id === workspaceId)?.workspace.name ?? "Без workspace";
}

/** Собрать элементы командного Waiting for Me. */
export function buildTeamWaiting(input: TeamWaitingInput, now: Date): TeamWaitingItem[] {
  const items: TeamWaitingItem[] = [];
  const nowMs = now.getTime();

  for (const goal of input.goals) {
    if (goal.status !== "at_risk" && goal.status !== "missed") continue;
    items.push({
      id: `goal:${goal.id}`,
      kind: "goal_risk",
      workspace_id: goal.workspace_id,
      workspace_name: nameOf(input.bundles, goal.workspace_id),
      title: goal.title,
      detail:
        goal.status === "missed"
          ? "Цель провалена по сроку"
          : "Цель под угрозой — требуется решение команды",
      urgency: goal.status === "missed" ? "overdue" : urgencyByDue(goal.due_at, now),
      due_at: goal.due_at,
    });
  }

  for (const task of input.tasks) {
    if (isDone(task)) continue;
    const stalled = nowMs - new Date(task.updated_at).getTime() >= STALL_MS;
    const overdue = task.due_at !== undefined && new Date(task.due_at).getTime() < nowMs;
    if (!stalled && !overdue) continue;
    const workspaceId = task.workspace_ids[0];
    items.push({
      id: `task:${task.id}`,
      kind: "stalled_task",
      workspace_id: workspaceId ?? "",
      workspace_name: nameOf(input.bundles, workspaceId),
      title: task.title,
      detail: overdue ? "Срок истёк, задача не завершена" : "Нет движения более 72 часов",
      urgency: overdue && task.priority === "critical" ? "critical" : urgencyByDue(task.due_at, now),
      due_at: task.due_at,
    });
  }

  for (const agentTask of input.agentTasks) {
    if (agentTask.status !== "blocked" && agentTask.status !== "failed") continue;
    items.push({
      id: `agent:${agentTask.id}`,
      kind: "agent_blocked",
      workspace_id: agentTask.workspace_id ?? "",
      workspace_name: nameOf(input.bundles, agentTask.workspace_id),
      title: agentTask.title,
      detail:
        agentTask.status === "failed"
          ? "Задача агента завершилась ошибкой"
          : `Заблокирована: ${agentTask.blocked_reason ?? "причина не указана"}`,
      urgency: agentTask.status === "failed" ? "critical" : "due_soon",
    });
  }

  for (const artifact of input.artifacts) {
    if (artifact.review_state !== "pending") continue;
    items.push({
      id: `artifact:${artifact.id}`,
      kind: "artifact_review",
      workspace_id: artifact.workspace_id ?? "",
      workspace_name: nameOf(input.bundles, artifact.workspace_id),
      title: `Согласование: ${artifact.title}`,
      detail: "Артефакт ожидает решения участника",
      urgency: nowMs - new Date(artifact.created_at).getTime() >= 2 * DAY_MS ? "due_soon" : "normal",
    });
  }

  for (const bundle of input.bundles) {
    const budget = bundle.budget;
    if (!budget?.limit_usd || budget.used_usd === undefined) continue;
    const ratio = budget.used_usd / budget.limit_usd;
    if (ratio < 0.9) continue;
    items.push({
      id: `budget:${bundle.workspace.id}`,
      kind: "budget_risk",
      workspace_id: bundle.workspace.id,
      workspace_name: bundle.workspace.name,
      title: "Бюджет workspace близок к исчерпанию",
      detail: `Использовано ${Math.round(ratio * 100)}% лимита`,
      urgency: ratio >= 1 ? "critical" : "due_soon",
    });
  }

  return items.sort((a, b) => URGENCY_ORDER.indexOf(a.urgency) - URGENCY_ORDER.indexOf(b.urgency));
}

const URGENCY_ORDER: TeamUrgency[] = ["critical", "overdue", "due_soon", "normal"];

export interface TeamWaitingGroup {
  urgency: TeamUrgency;
  title: string;
  items: TeamWaitingItem[];
}

const URGENCY_TITLES: Record<TeamUrgency, string> = {
  critical: "Критичные",
  overdue: "Просрочены",
  due_soon: "Требуют внимания",
  normal: "На контроле",
};

/** Группировка командных элементов по срочности. */
export function groupTeamWaiting(items: TeamWaitingItem[]): TeamWaitingGroup[] {
  return URGENCY_ORDER.map((urgency) => ({
    urgency,
    title: URGENCY_TITLES[urgency],
    items: items.filter((item) => item.urgency === urgency),
  })).filter((group) => group.items.length > 0);
}

/** Число элементов, требующих внимания команды (для бейджа). */
export function teamWaitingCount(items: TeamWaitingItem[]): number {
  return items.length;
}
