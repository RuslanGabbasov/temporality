/**
 * План работы для контекстной панели (§9.2): собирается из событий плана
 * в ленте диалога (plan.started/task.*) — этапы, подзадачи, делегированные
 * агенты и прогресс. Источник — журнал, план не дублирует переписку.
 */

/** Событие с типом и данными — лента диалога и события Activity Protocol. */
export interface PlanEventLike {
  event?: string;
  /** Activity Protocol несёт тип в поле `type`. */
  type?: string;
  data?: unknown;
}

export type PlanTaskState = "pending" | "running" | "done" | "failed" | "rework" | "skipped";

export interface PlanTaskView {
  id: string;
  agentId?: string;
  state: PlanTaskState;
}

export interface PlanView {
  goal: string;
  tasks: PlanTaskView[];
  done: number;
  total: number;
}

const TASK_STATE_BY_EVENT: Record<string, PlanTaskState> = {
  "plan.task.started": "running",
  "plan.task.completed": "done",
  "plan.task.failed": "failed",
  "plan.task.skipped": "skipped",
  "plan.task.rejected": "rework",
  "plan.task.reopened": "rework",
  "plan.task.invalidated": "rework",
  "plan.task.incomplete": "pending",
};

function str(data: Record<string, unknown>, key: string): string {
  const value = data[key];
  return value === undefined || value === null ? "" : String(value);
}

/** План диалога или null, если агент плана не вёл. Источник — события
 * plan.*: лента диалога (DialogMessage) или события Activity рана. */
export function buildPlanView(messages: readonly PlanEventLike[]): PlanView | null {
  const tasks = new Map<string, PlanTaskView>();
  let goal = "";
  let seen = false;
  for (const message of messages) {
    const event = message.event ?? message.type ?? "";
    if (!event.startsWith("plan.")) continue;
    const data = (message.data ?? {}) as Record<string, unknown>;
    if (event === "plan.started") {
      seen = true;
      goal = str(data, "goal") || goal;
      const entries = Array.isArray(data["tasks"]) ? data["tasks"] : [];
      for (const raw of entries) {
        const entry = (raw ?? {}) as Record<string, unknown>;
        const id = str(entry, "id");
        if (id === "") continue;
        const agentId = str(entry, "agent_id");
        tasks.set(id, { id, agentId: agentId === "" ? undefined : agentId, state: "pending" });
      }
      continue;
    }
    const taskId = str(data, "task_id");
    if (taskId === "") continue;
    seen = true;
    const state = TASK_STATE_BY_EVENT[event];
    const current = tasks.get(taskId) ?? { id: taskId, state: "pending" as PlanTaskState };
    if (state !== undefined) current.state = state;
    tasks.set(taskId, current);
  }
  if (!seen) return null;
  const list = [...tasks.values()];
  return {
    goal,
    tasks: list,
    total: list.length,
    done: list.filter((task) => task.state === "done").length,
  };
}
