/**
 * Шлюз Team OS к Rust Core (§11.3). Задачи и задачи агентов берутся из штатных
 * команд транспорта; workspace/цели/активность — из демо-данных, пока State Sync
 * (S1) не предоставит серверные команды (источник истины — сервер, §2.2 ТЗ).
 */

import { getDesktopClient } from "../../api/client";
import type { ActivityEntry, AgentTask, Goal, Task } from "../../api/types";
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

/** Полные данные Team OS для экрана. */
export async function loadTeamData(): Promise<TeamData> {
  const client = getDesktopClient();
  const [liveTasks, liveAgentTasks] = await Promise.all([
    client.invoke<Task[]>("list_tasks").catch(() => [] as Task[]),
    client.invoke<AgentTask[]>("list_agent_tasks").catch(() => [] as AgentTask[]),
  ]);

  const bundles: WorkspaceBundle[] = demoBundles();
  const goals: Goal[] = demoGoals();
  const activity: ActivityEntry[] = demoActivity();
  const tasks: Task[] = mergeById(demoTasks(), liveTasks);
  const agentTasks: AgentTask[] = mergeById(demoAgentTasks(), liveAgentTasks);

  return { bundles, goals, activity, tasks, agentTasks };
}

/** Workspace пользователя с его ролью (§5.2). */
export function myWorkspaces(bundles: WorkspaceBundle[]): WorkspaceBundle[] {
  return bundles.filter((bundle) =>
    bundle.workspace.members.some(
      (member) => member.person_id === CURRENT_USER_ID && member.role !== "observer",
    ),
  );
}

export type { TeamData, WorkspaceBundle };
