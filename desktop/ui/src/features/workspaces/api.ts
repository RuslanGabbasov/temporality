/**
 * Шлюз Team OS к Rust Core (§11.3). Источник истины — сервер (§2.2 ТЗ):
 * списки и мутации идут через Tauri-команды `team_*` (REST agent-kernel,
 * §4–§13). Демо-фикстуры существуют исключительно для разработки UI в
 * браузере (mock-режим).
 */

import { getDesktopClient, isMockMode } from "../../api/client";
import type { ActivityEntry, AgentTask, CreateGoalCommand, Goal, Task, Workspace } from "../../api/types";
import {
  CURRENT_USER_ID,
  demoActivity,
  demoAgentTasks,
  demoBundles,
  demoGoals,
  demoTasks,
} from "./fixtures";
import type {
  ActivityPage,
  CostSummary,
  DiscussionMessage,
  TeamBudget,
  TeamData,
  WorkspaceBudget,
  WorkspaceBundle,
  WorkspaceDiscussion,
  WorkspaceStage,
} from "./types";

function mergeById<T extends { id: string }>(demo: T[], live: T[]): T[] {
  const liveIds = new Set(live.map((item) => item.id));
  return [...demo.filter((item) => !liveIds.has(item.id)), ...live];
}

/** Создание цели (Goal ↔ Saga): сервер создаёт сагу проекта. */
export async function createGoal(cmd: CreateGoalCommand): Promise<Goal | null> {
  try {
    return (await getDesktopClient().invoke<Goal>("create_goal", { cmd })) ?? null;
  } catch {
    return null;
  }
}

/** Счётчик бюджета для карточки: лимит первого бюджета + затраты журнала. */
function budgetCounter(cost: CostSummary | undefined, budgets: TeamBudget[]): WorkspaceBudget | undefined {
  if (budgets.length === 0 && cost === undefined) return undefined;
  const first = budgets.find((budget) => !budget.archived);
  return {
    limit_usd: first?.limit_usd,
    used_usd: cost?.spend.total_cost_usd,
    limit_tokens: first?.limit_tokens,
    used_tokens: cost?.spend.total_tokens,
  };
}

/** Данные одного workspace для карточки: этапы, обсуждения, бюджеты, затраты. */
async function loadBundle(workspace: Workspace): Promise<WorkspaceBundle> {
  const client = getDesktopClient();
  const id = workspace.id;
  const [stages, discussions, budgets, cost] = await Promise.all([
    client
      .invoke<WorkspaceStage[]>("team_list_stages", { workspace_id: id })
      .catch(() => [] as WorkspaceStage[]),
    client
      .invoke<WorkspaceDiscussion[]>("team_list_discussions", { workspace_id: id })
      .catch(() => [] as WorkspaceDiscussion[]),
    client
      .invoke<TeamBudget[]>("team_list_budgets", { scope_kind: "workspace", scope_id: id })
      .catch(() => [] as TeamBudget[]),
    client
      .invoke<CostSummary | null>("team_cost_summary", { scope: "workspace", scope_id: id })
      .catch(() => null),
  ]);
  return {
    workspace,
    stages,
    discussions,
    budgets,
    cost: cost ?? undefined,
    budget: budgetCounter(cost ?? undefined, budgets),
    decisions: [],
    dependencies: [],
  };
}

/** Страница ленты активности workspace (§10): курсор — назад по ленте. */
export async function loadActivityPage(workspaceId: string, cursor?: string): Promise<ActivityPage> {
  const page = await getDesktopClient().invoke<{
    items: Array<{
      id: number | string;
      kind?: string;
      actor?: string;
      workspace_id?: string;
      summary?: string;
      occurred_at: string;
    }>;
    next_cursor?: string;
    has_more?: boolean;
  }>("team_activity", { workspace_id: workspaceId, cursor, limit: 20 });
  const items: ActivityEntry[] = (page.items ?? []).map((item) => ({
    id: String(item.id),
    workspace_id: item.workspace_id,
    occurred_at: item.occurred_at,
    actor: item.actor ?? "",
    event_type: item.kind ?? "",
    summary: item.summary ?? "",
  }));
  return { items, next_cursor: page.next_cursor, has_more: page.has_more ?? false };
}

/** Полные данные Team OS для экрана. */
export async function loadTeamData(): Promise<TeamData> {
  const client = getDesktopClient();
  const [liveTasks, liveAgentTasks, liveWorkspaces, liveGoals] = await Promise.all([
    client.invoke<Task[]>("list_tasks").catch(() => [] as Task[]),
    client.invoke<AgentTask[]>("list_agent_tasks").catch(() => [] as AgentTask[]),
    // REST-список Team OS; при offline деградируем к снимку State Sync.
    client
      .invoke<Workspace[]>("team_list_workspaces")
      .catch(() => client.invoke<Workspace[]>("list_workspaces"))
      .catch(() => [] as Workspace[]),
    client
      .invoke<Goal[]>("team_list_goals", {})
      .catch(() => client.invoke<Goal[]>("list_goals"))
      .catch(() => [] as Goal[]),
  ]);

  if (isMockMode()) {
    // Демо-данные — только браузерная разработка без сервера.
    return {
      bundles: demoBundles(),
      goals: demoGoals(),
      activity: demoActivity(),
      tasks: mergeById(demoTasks(), liveTasks),
      agentTasks: mergeById(demoAgentTasks(), liveAgentTasks),
      currentUser: CURRENT_USER_ID,
    };
  }

  const bundles = await Promise.all(liveWorkspaces.map(loadBundle));
  const auth = await client
    .invoke<{ user_id?: string }>("get_server_auth")
    .catch(() => null);
  return {
    bundles,
    goals: liveGoals,
    activity: [] as ActivityEntry[],
    tasks: liveTasks,
    agentTasks: liveAgentTasks,
    currentUser: auth?.user_id ?? "",
  };
}

// --- Мутации Team OS (ошибки отдаются вызывающему коду) ----------------------

/** Создание workspace (§4): {workspace_id, name}. */
export async function createTeamWorkspace(name: string, description?: string): Promise<{ workspace_id: string }> {
  return getDesktopClient().invoke("team_create_workspace", { name, description });
}

/** PATCH workspace — name/description/archived. */
export async function updateTeamWorkspace(
  workspaceId: string,
  body: Record<string, unknown>,
): Promise<void> {
  await getDesktopClient().invoke("team_update_workspace", { workspace_id: workspaceId, body });
}

/** Создание этапа (§8): сервер ставит его последним по порядку. */
export async function createStage(workspaceId: string, title: string): Promise<WorkspaceStage> {
  return getDesktopClient().invoke("team_create_stage", {
    workspace_id: workspaceId,
    body: { title },
  });
}

/** Reorder этапов: полный порядок id. */
export async function reorderStages(workspaceId: string, stageIds: string[]): Promise<void> {
  await getDesktopClient().invoke("team_reorder_stages", { workspace_id: workspaceId, stage_ids: stageIds });
}

/** Переход этапа по машине §8.2; невалидный переход — 422. */
export async function transitionStage(stageId: string, status: string): Promise<WorkspaceStage> {
  return getDesktopClient().invoke("team_transition_stage", { stage_id: stageId, status });
}

/** Архивирование этапа. */
export async function archiveStage(stageId: string): Promise<void> {
  await getDesktopClient().invoke("team_archive_stage", { stage_id: stageId });
}

/** Смена статуса цели по машине §5.3; невалидный переход — 422. */
export async function setGoalStatus(goalId: string, status: string): Promise<Goal | null> {
  try {
    return (await getDesktopClient().invoke<Goal>("team_set_goal_status", { goal_id: goalId, status })) ?? null;
  } catch {
    return null;
  }
}

/** Архивирование цели (DELETE): исчезает из списка по умолчанию. */
export async function archiveGoal(goalId: string): Promise<boolean> {
  try {
    await getDesktopClient().invoke("team_archive_goal", { goal_id: goalId });
    return true;
  } catch {
    return false;
  }
}

/** Создание обсуждения (§9). */
export async function createDiscussion(
  workspaceId: string,
  title: string,
  body?: string,
): Promise<WorkspaceDiscussion> {
  return getDesktopClient().invoke("team_create_discussion", {
    workspace_id: workspaceId,
    title,
    body,
  });
}

/** Сообщения обсуждения. */
export async function loadDiscussionMessages(discussionId: string): Promise<DiscussionMessage[]> {
  return getDesktopClient().invoke("team_discussion_messages", { discussion_id: discussionId });
}

/** Сообщение от человека; в закрытое обсуждение сервер вернёт 409. */
export async function postDiscussionMessage(discussionId: string, body: string): Promise<DiscussionMessage> {
  return getDesktopClient().invoke("team_post_discussion_message", {
    discussion_id: discussionId,
    body,
    author_kind: "human",
  });
}

export async function closeDiscussion(discussionId: string): Promise<WorkspaceDiscussion> {
  return getDesktopClient().invoke("team_close_discussion", { discussion_id: discussionId });
}

export async function reopenDiscussion(discussionId: string): Promise<WorkspaceDiscussion> {
  return getDesktopClient().invoke("team_reopen_discussion", { discussion_id: discussionId });
}

/** Создание бюджета-лимита (§12.3); без лимита сервер вернёт 422. */
export async function createBudget(
  scopeKind: "workspace" | "goal" | "task",
  scopeId: string,
  body: { limit_usd?: number; limit_tokens?: number; warn_threshold_pct?: number; on_exceed?: string },
): Promise<TeamBudget> {
  return getDesktopClient().invoke("team_create_budget", {
    body: { scope_kind: scopeKind, scope_id: scopeId, ...body },
  });
}

/** Архивирование бюджета. */
export async function archiveBudget(budgetId: string): Promise<void> {
  await getDesktopClient().invoke("team_archive_budget", { budget_id: budgetId });
}

/** Workspace пользователя с его ролью (§5.2). */
export function myWorkspaces(bundles: WorkspaceBundle[], me: string): WorkspaceBundle[] {
  if (!me) {
    // Неизвестный пользователь (нет данных авторизации) — показываем все.
    return bundles;
  }
  return bundles.filter((bundle) =>
    bundle.workspace.members.some(
      (member) => member.person_id === me && member.role !== "observer",
    ),
  );
}

export type { TeamData, WorkspaceBundle };
