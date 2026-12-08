/**
 * Семантические тона статусов — общий словарь для всех клиентов и экранов:
 * приоритеты и статусы задач, агентов, целей, согласований. Подписи остаются
 * за приложениями (их i18n): здесь только визуальный тон.
 */

export type Tone = "neutral" | "accent" | "success" | "warning" | "danger" | "info";

export const PRIORITY_TONE: Record<string, Tone> = {
  critical: "danger",
  high: "warning",
  normal: "neutral",
  low: "info",
};

export const TASK_STATUS_TONE: Record<string, Tone> = {
  inbox: "neutral",
  planned: "neutral",
  in_progress: "accent",
  blocked: "danger",
  delegated: "info",
  completed: "success",
  cancelled: "neutral",
};

export const AGENT_STATUS_TONE: Record<string, Tone> = {
  idle: "neutral",
  running: "accent",
  waiting: "warning",
  blocked: "danger",
  failed: "danger",
  completed: "success",
};

export const GOAL_STATUS_TONE: Record<string, Tone> = {
  proposed: "neutral",
  active: "accent",
  achieved: "success",
  at_risk: "warning",
  missed: "danger",
  cancelled: "neutral",
};

export const REVIEW_STATE_TONE: Record<string, Tone> = {
  pending: "warning",
  approved: "success",
  rejected: "danger",
  changes_requested: "info",
};
