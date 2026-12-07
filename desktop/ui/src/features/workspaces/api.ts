/**
 * Шлюз Team OS к Rust Core (§11.3). Источник истины — сервер (§2.2 ТЗ):
 * в десктоп-приложении отдаются только реальные данные. Демо-фикстуры
 * существуют исключительно для разработки UI в браузере (mock-режим).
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
import type { TeamData, WorkspaceBundle } from "./types";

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

/** Полные данные Team OS для экрана. */
export async function loadTeamData(): Promise<TeamData> {
  const client = getDesktopClient();
  const [liveTasks, liveAgentTasks, liveWorkspaces, liveGoals] = await Promise.all([
    client.invoke<Task[]>("list_tasks").catch(() => [] as Task[]),
    client.invoke<AgentTask[]>("list_agent_tasks").catch(() => [] as AgentTask[]),
    client.invoke<Workspace[]>("list_workspaces").catch(() => [] as Workspace[]),
    client.invoke<Goal[]>("list_goals").catch(() => [] as Goal[]),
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

  const bundles: WorkspaceBundle[] = liveWorkspaces.map((workspace) => ({
    workspace,
    stages: [],
    decisions: [],
    discussions: [],
    dependencies: [],
  }));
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
