/**
 * Модель представлений Team OS (§5). Расширения поверх серверных сущностей:
 * бюджет, этапы, обсуждения и история решений workspace.
 */

import type {
  ActivityEntry,
  AgentTask,
  Goal,
  Task,
  Workspace,
} from "../../api/types";

export interface WorkspaceBudget {
  limit_usd?: number;
  used_usd?: number;
  limit_tokens?: number;
  used_tokens?: number;
}

export interface WorkspaceStage {
  id: string;
  title: string;
  status: "done" | "active" | "upcoming";
  due_at?: string;
}

export interface WorkspaceDecision {
  id: string;
  decided_at: string;
  actor: string;
  decision: string;
  summary: string;
}

export interface WorkspaceDiscussion {
  id: string;
  author: string;
  summary: string;
  occurred_at: string;
}

/** Связь между сущностями (§5.3 Dependencies). */
export interface Dependency {
  id: string;
  from: string;
  to: string;
  kind: "blocked_by" | "handoff" | "related" | "external";
  note?: string;
}

export const DEPENDENCY_KIND_TITLES: Record<Dependency["kind"], string> = {
  blocked_by: "Заблокировано",
  handoff: "Передача результата",
  related: "Связано",
  external: "Внешняя система",
};

/** Workspace со всеми данными для карточки (§5.2). */
export interface WorkspaceBundle {
  workspace: Workspace;
  budget?: WorkspaceBudget;
  stages: WorkspaceStage[];
  decisions: WorkspaceDecision[];
  discussions: WorkspaceDiscussion[];
  dependencies: Dependency[];
}

/** Полный набор данных Team OS для экрана. */
export interface TeamData {
  bundles: WorkspaceBundle[];
  goals: Goal[];
  activity: ActivityEntry[];
  tasks: Task[];
  agentTasks: AgentTask[];
  /** Текущий пользователь (реальный id с сервера; в mock-режиме — демо-id). */
  currentUser: string;
}
