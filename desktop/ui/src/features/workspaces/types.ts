/**
 * Модель представлений Team OS (§4–§13) — серверные формы desktop-view.
 * Прогресс везде — ПРОЦЕНТЫ 0..100, считает сервер; absent — «не вычислим».
 */

import type {
  ActivityEntry,
  AgentTask,
  Goal,
  Task,
  Workspace,
} from "../../api/types";
import type { MessageKey } from "../../i18n";

/** Счётчик бюджета (§12.3) — производное представление для карточки. */
export interface WorkspaceBudget {
  limit_usd?: number;
  used_usd?: number;
  limit_tokens?: number;
  used_tokens?: number;
}

/** Этап workspace (§8): planned|active|completed|skipped, машина переходов на сервере. */
export type StageStatus = "planned" | "active" | "completed" | "skipped";

export interface WorkspaceStage {
  id: string;
  workspace_id?: string;
  goal_id?: string;
  title: string;
  description?: string;
  position: number;
  status: StageStatus;
  starts_at?: string;
  ends_at?: string;
  created_by?: string;
  archived?: boolean;
}

/** Машина переходов этапа (§8.2) — зеркально серверу, для кнопок UI. */
export const STAGE_TRANSITIONS: Record<StageStatus, StageStatus[]> = {
  planned: ["active", "skipped"],
  active: ["completed", "skipped", "planned"],
  completed: ["active"],
  skipped: ["active", "planned"],
};

/** Бюджет-ЛИМИТ (§12.3): серверная сущность, отдельно от фактических затрат. */
export interface TeamBudget {
  id: string;
  scope_kind: "workspace" | "goal" | "task";
  scope_id: string;
  limit_usd?: number;
  limit_tokens?: number;
  period_kind?: "total" | "day" | "month";
  warn_threshold_pct?: number;
  on_exceed?: "warn" | "pause" | "ask";
  archived?: boolean;
}

/** Суммарные затраты журнала стоимости (§12.4). */
export interface CostSpend {
  total_cost_usd: number;
  total_tokens: number;
  prompt_tokens?: number;
  completion_tokens?: number;
  cached_tokens?: number;
  run_count?: number;
  model_calls?: number;
  elapsed_ms?: number;
  active_ms?: number;
  first_started_at?: string;
  last_ended_at?: string;
}

/** `GET /v1/desktop/cost/summary` — затраты и бюджеты scope. */
export interface CostSummary {
  scope: "workspace" | "goal" | "task";
  scope_id: string;
  workspace_id?: string;
  /** false — журнал стоимости неполон, `note` объясняет чего не хватает. */
  complete: boolean;
  note?: string;
  source?: string;
  spend: CostSpend;
  budgets: TeamBudget[];
}

/** Обсуждение (§9): open|closed; message_count приходит в списках. */
export type DiscussionState = "open" | "closed";

export interface WorkspaceDiscussion {
  id: string;
  workspace_id?: string;
  goal_id?: string;
  task_id?: string;
  artifact_id?: string;
  title: string;
  state: DiscussionState;
  created_by?: string;
  message_count?: number;
  created_at?: string;
  updated_at?: string;
}

export interface DiscussionMessage {
  id: number | string;
  discussion_id?: string;
  author_id?: string;
  author_kind?: "human" | "agent";
  body: string;
  created_at?: string;
}

export interface WorkspaceDecision {
  id: string;
  decided_at: string;
  actor: string;
  decision: string;
  summary: string;
}

/** Связь между сущностями (§5.3 Dependencies). */
export interface Dependency {
  id: string;
  from: string;
  to: string;
  kind: "blocked_by" | "handoff" | "related" | "external";
  note?: string;
}

export const DEPENDENCY_KIND_TITLES: Record<Dependency["kind"], MessageKey> = {
  blocked_by: "workspaces.dep.blocked_by",
  handoff: "workspaces.dep.handoff",
  related: "workspaces.dep.related",
  external: "workspaces.dep.external",
};

/** Workspace со всеми данными для карточки (§4–§13). */
export interface WorkspaceBundle {
  workspace: Workspace;
  /** Счётчик для карточки/waiting: лимит + фактические затраты (из budgets+cost). */
  budget?: WorkspaceBudget;
  /** Бюджеты-лимиты scope workspace (серверные сущности). */
  budgets?: TeamBudget[];
  /** Сводка затрат (complete/note/spend); absent — сводка не запрошена. */
  cost?: CostSummary;
  stages: WorkspaceStage[];
  decisions: WorkspaceDecision[];
  discussions: WorkspaceDiscussion[];
  dependencies: Dependency[];
}

/** Страница ленты активности: {items, next_cursor, has_more} (§10). */
export interface ActivityPage {
  items: ActivityEntry[];
  next_cursor?: string;
  has_more: boolean;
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
