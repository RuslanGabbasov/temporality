/**
 * Фильтрация шума Agent Activity (§6.3): интерфейс не должен перегружаться
 * внутренними техническими событиями. Чистые функции — покрыты vitest.
 */

import type { AgentActivity, AgentTask } from "../../api/types";
import { t } from "../../i18n";

/** Технические типы событий, не несущие пользовательской ценности. */
const NOISE_KINDS = new Set([
  "tool_call",
  "tool_result",
  "context_update",
  "heartbeat",
  "token_usage",
  "retry",
  "prompt",
  "internal",
]);

/** Сигнатуры технического шума в описании события. */
const NOISE_PATTERN =
  /(heartbeat|tool_call|prompt|token|context window|retry|internal|trace|debug|llm|embedding|retrying)/i;

/** События, которые всегда значимы для пользователя. */
const SIGNIFICANT_KINDS = new Set([
  "started",
  "stage",
  "blocked",
  "help_requested",
  "artifact",
  "artifact_review",
  "completed",
  "failed",
]);

/** Значимо ли событие для Agent Activity (§6.3). */
export function isSignificantActivity(event: AgentActivity): boolean {
  if (SIGNIFICANT_KINDS.has(event.kind)) return true;
  if (NOISE_KINDS.has(event.kind)) return false;
  return !NOISE_PATTERN.test(`${event.summary} ${event.detail ?? ""}`);
}

/** Оставить только значимые события, сохранив порядок (новые сверху). */
export function filterSignificant(events: AgentActivity[]): AgentActivity[] {
  return events.filter(isSignificantActivity);
}

export interface AttentionItem {
  /** `blocked` | `help_requested` | `failed`. */
  kind: "blocked" | "help_requested" | "failed";
  agent_task_id?: string;
  agent_id: string;
  summary: string;
  occurred_at: string;
}

/**
 * Требующие внимания сигналы: заблокированные задачи, запросы помощи и сбои
 * (§6.3: блокировки и запросы на помощь).
 */
export function collectAttention(
  tasks: AgentTask[],
  events: AgentActivity[],
): AttentionItem[] {
  const items: AttentionItem[] = [];
  for (const task of tasks) {
    if (task.status === "blocked" && task.blocked_reason) {
      items.push({
        kind: "blocked",
        agent_task_id: task.id,
        agent_id: task.agent_id,
        summary: t("agents.attentionBlocked", { title: task.title, reason: task.blocked_reason }),
        occurred_at: task.updated_at,
      });
    }
    if (task.status === "failed") {
      items.push({
        kind: "failed",
        agent_task_id: task.id,
        agent_id: task.agent_id,
        summary: t("agents.attentionFailed", { title: task.title }),
        occurred_at: task.updated_at,
      });
    }
  }
  for (const event of events) {
    if (event.kind === "help_requested") {
      items.push({
        kind: "help_requested",
        agent_task_id: event.agent_task_id,
        agent_id: event.agent_id,
        summary: event.summary,
        occurred_at: event.occurred_at,
      });
    }
  }
  return items.sort((a, b) => b.occurred_at.localeCompare(a.occurred_at));
}

/** Последние значимые события (новые сверху), с ограничением по количеству. */
export function latestSignificant(events: AgentActivity[], limit: number): AgentActivity[] {
  return filterSignificant([...events].sort((a, b) => b.occurred_at.localeCompare(a.occurred_at)))
    .slice(0, Math.max(limit, 0));
}
