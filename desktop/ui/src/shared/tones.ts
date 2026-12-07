/**
 * Семантические тона и подписи статусов — единая база для всех экранов
 * (общая компонентная база: логика и поведение общие, визуализация — через
 * дизайн-токены и примитивы ui-kit).
 */

import type {
  AgentTask,
  ArtifactReviewState,
  GoalStatus,
  Priority,
  Task,
} from "../api/types";
import type { BadgeTone } from "../design";
import type { MessageKey } from "../i18n";

export const PRIORITY_TONE: Record<Priority, BadgeTone> = {
  critical: "danger",
  high: "warning",
  normal: "neutral",
  low: "info",
};

export const PRIORITY_LABEL: Record<Priority, MessageKey> = {
  critical: "priority.critical",
  high: "priority.high",
  normal: "priority.normal",
  low: "priority.low",
};

export const TASK_STATUS_TONE: Record<Task["status"], BadgeTone> = {
  inbox: "neutral",
  planned: "neutral",
  in_progress: "accent",
  blocked: "danger",
  delegated: "info",
  completed: "success",
  cancelled: "neutral",
};

export const TASK_STATUS_LABEL: Record<Task["status"], MessageKey> = {
  inbox: "taskStatus.inbox",
  planned: "taskStatus.planned",
  in_progress: "taskStatus.in_progress",
  blocked: "taskStatus.blocked",
  delegated: "taskStatus.delegated",
  completed: "taskStatus.completed",
  cancelled: "taskStatus.cancelled",
};

export const AGENT_STATUS_TONE: Record<AgentTask["status"], BadgeTone> = {
  idle: "neutral",
  running: "accent",
  waiting: "warning",
  blocked: "danger",
  failed: "danger",
  completed: "success",
};

export const GOAL_STATUS_TONE: Record<GoalStatus, BadgeTone> = {
  proposed: "neutral",
  active: "accent",
  achieved: "success",
  at_risk: "warning",
  missed: "danger",
  cancelled: "neutral",
};

export const REVIEW_STATE_TONE: Record<ArtifactReviewState, BadgeTone> = {
  pending: "warning",
  approved: "success",
  rejected: "danger",
  changes_requested: "info",
};
