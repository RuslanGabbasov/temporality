/**
 * Дерево делегирования рана (P-03/P-04): события delegation.* и plan.task.*
 * журнала (Unified Activity Protocol, те же данные, что видит web) складываются
 * в узлы-дочерние раны с переходом к каждому и возвратом.
 *
 * Источник — серверные события (`get_agent_run_activity`); никакой локальной
 * трактовки состояний (§5.4): статус узла отражает серверные события.
 */

export interface RunEventLike {
  /** Тип события (Activity Protocol использует поле `type`). */
  event_type?: string;
  type?: string;
  data?: unknown;
}

export interface DelegationNode {
  /** Дочерний Run — цель перехода (P-04). */
  childRunId: string;
  agentId: string;
  taskId?: string;
  status: "running" | "completed" | "failed" | "incomplete";
  turns?: number;
  error?: string;
  ordinal: number;
  round?: number;
  verdict?: string;
}

/** Терминальные статусы «остановлен лимитом политики» — не «выполнено». */
const RUN_LIMIT_STATUSES = new Set(["turn_limit", "time_limit", "token_limit", "budget_limit"]);

function record(data: unknown): Record<string, unknown> {
  return (data ?? {}) as Record<string, unknown>;
}

function str(data: Record<string, unknown>, key: string): string {
  const value = data[key];
  return typeof value === "string" ? value : "";
}

/**
 * Свёртка событий делегирования в узлы. Рабочие события (rework) привязаны к
 * дочернему Run через task_id; порядок — первый порядок появления.
 */
export function foldDelegationNodes(events: readonly RunEventLike[]): DelegationNode[] {
  const nodes = new Map<string, DelegationNode>();
  const order: string[] = [];
  const taskToChild = new Map<string, string>();
  for (const event of events) {
    const type = event.event_type ?? event.type ?? "";
    const isDelegation =
      type === "delegation.started" || type === "delegation.completed" || type === "delegation.failed";
    const isPlanTask =
      type === "plan.task.started" ||
      type === "plan.task.completed" ||
      type === "plan.task.failed" ||
      type === "plan.task.incomplete";
    const isPlanRework =
      type === "plan.task.rejected" || type === "plan.task.reopened" || type === "plan.task.invalidated";
    if (!isDelegation && !isPlanTask && !isPlanRework) continue;
    const data = record(event.data);
    const taskId = str(data, "task_id");
    const child = str(data, "child_run_id") || (taskId !== "" ? (taskToChild.get(taskId) ?? "") : "");
    if (child === "") continue;
    let node = nodes.get(child);
    if (node === undefined) {
      node = {
        childRunId: child,
        agentId: str(data, "agent_id"),
        ordinal: order.length + 1,
        status: "running",
      };
      nodes.set(child, node);
      order.push(child);
    }
    if (taskId !== "") {
      node.taskId = taskId;
      taskToChild.set(taskId, child);
    }
    if (type === "delegation.started") {
      node.agentId = str(data, "agent_id") || node.agentId;
    } else if (type === "plan.task.started") {
      node.agentId = str(data, "agent_id") || node.agentId;
      node.status = "running";
      if (data["round"] !== undefined) node.round = Number(data["round"]);
    } else if (type === "delegation.completed" || type === "plan.task.completed") {
      const childStatus = str(data, "child_status");
      node.status = RUN_LIMIT_STATUSES.has(childStatus) ? "incomplete" : "completed";
      if (typeof data["turns"] === "number") node.turns = Number(data["turns"]);
      if (typeof data["round"] === "number") node.round = Number(data["round"]);
      node.verdict = str(data, "verdict") || node.verdict;
    } else if (type === "delegation.failed" || type === "plan.task.failed") {
      node.status = "failed";
      node.error = str(data, "error") || node.error;
    } else if (type === "plan.task.incomplete") {
      node.status = "incomplete";
      if (typeof data["turns"] === "number") node.turns = Number(data["turns"]);
      if (typeof data["round"] === "number") node.round = Number(data["round"]);
    } else if (type === "plan.task.reopened" || type === "plan.task.invalidated") {
      node.status = "running";
    }
  }
  return order.map((id) => nodes.get(id)!);
}
