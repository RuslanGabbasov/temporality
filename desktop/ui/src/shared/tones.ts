/**
 * Семантические тона и подписи статусов — скин десктопа над общей базой:
 * тона приходят из @temporality/ui-core (общая семантика клиентов),
 * подписи — из i18n десктопа.
 */

import type { Priority, Task } from "../api/types";
import type { MessageKey } from "../i18n";

export {
  AGENT_STATUS_TONE,
  GOAL_STATUS_TONE,
  PRIORITY_TONE,
  REVIEW_STATE_TONE,
  TASK_STATUS_TONE,
} from "@temporality/ui-core";

export const PRIORITY_LABEL: Record<Priority, MessageKey> = {
  critical: "priority.critical",
  high: "priority.high",
  normal: "priority.normal",
  low: "priority.low",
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
