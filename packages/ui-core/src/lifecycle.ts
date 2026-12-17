/**
 * Единый словарь жизненного цикла (docs/web-desktop-parity.md §4.2 R-02,
 * §6.1 «форматирование статусов», «модели Run и Operation», §9 P0 «Единая
 * семантика Run Lifecycle») — ОДИН источник статусов Run, Tool Operation и
 * HITL для web и desktop. Значения согласованы с серверными состояниями:
 *
 *  - Run:            workspace.Run.Status (workspace_run.status):
 *                    started | running | completed | succeeded | failed |
 *                    cancelled | turn_limit | time_limit | token_limit |
 *                    budget_limit (принудительные финалы лимитов —
 *                    kernel/agent/workflow.go forcedFinaleReason);
 *  - Tool Operation: protocol::execution::ToolRequestStatus
 *                    (cmd/agent-kernel/desktop_execution.go):
 *                    authorized | awaiting_human | running | completed |
 *                    failed | denied | cancelled;
 *  - HITL:           workspace.HumanStatus* (human_request.status):
 *                    pending | delivered | answered | expired | cancelled |
 *                    rejected; состояние протокола desktopHitlState
 *                    (cmd/agent-kernel/desktop_hitl.go) — pending | decided |
 *                    expired | cancelled.
 *
 * Терминология UI не должна расходиться с серверными состояниями: клиенты
 * показывают лейблы отсюда и не изобретают собственные статусы. Подписи
 * фиксированы в обоих языках (как в ./activity/model.ts), а не в i18n
 * приложений — это и есть «один источник».
 */

import type { Tone } from "./status";

type Locale = "ru" | "en";

export type LocalizedLabel = { ru: string; en: string };

function pick(entry: LocalizedLabel, locale: string): string {
  return entry[(locale === "ru" ? "ru" : "en") as Locale];
}

function lookup(table: Record<string, LocalizedLabel>, status: string, locale: string): string {
  const entry = table[status];
  return entry ? pick(entry, locale) : status;
}

// ── Run (workspace.Run.Status) ─────────────────────────────────────────────

export type RunStatus =
  | "started"
  | "running"
  | "completed"
  | "succeeded"
  | "failed"
  | "cancelled"
  | "turn_limit"
  | "time_limit"
  | "token_limit"
  | "budget_limit";

/** Статусы Run, при которых он ещё в полёте. */
export const RUN_ACTIVE_STATUSES: ReadonlySet<string> = new Set(["started", "running"]);

/**
 * Терминальные статусы Run: включая «succeeded» (легаси-написание) и
 * принудительные финалы лимитов — они тоже завершают Run.
 */
export const RUN_TERMINAL_STATUSES: ReadonlySet<string> = new Set([
  "completed",
  "succeeded",
  "failed",
  "cancelled",
  "turn_limit",
  "time_limit",
  "token_limit",
  "budget_limit",
]);

/** Успешные терминальные статусы (workspace.runSucceeded). */
export const RUN_SUCCESS_STATUSES: ReadonlySet<string> = new Set(["completed", "succeeded"]);

export const RUN_STATUS_LABELS: Record<string, LocalizedLabel> = {
  started: { ru: "Запускается", en: "Starting" },
  running: { ru: "Выполняется", en: "Running" },
  completed: { ru: "Завершён", en: "Completed" },
  succeeded: { ru: "Успешно", en: "Succeeded" },
  failed: { ru: "Ошибка", en: "Failed" },
  cancelled: { ru: "Отменён", en: "Cancelled" },
  turn_limit: { ru: "Лимит ходов", en: "Turn limit" },
  time_limit: { ru: "Лимит времени", en: "Time limit" },
  token_limit: { ru: "Лимит токенов", en: "Token limit" },
  budget_limit: { ru: "Лимит бюджета", en: "Budget limit" },
};

export const RUN_STATUS_TONE: Record<string, Tone> = {
  started: "accent",
  running: "accent",
  completed: "success",
  succeeded: "success",
  failed: "danger",
  cancelled: "neutral",
  turn_limit: "warning",
  time_limit: "warning",
  token_limit: "warning",
  budget_limit: "warning",
};

/**
 * Нормализация статуса Run из транспорта: американское «canceled» (Temporal)
 * приводится к британскому «cancelled», на котором держится весь UI и
 * серверные списки. Неизвестные значения проходят как есть.
 */
export function normalizeRunStatus(status: unknown): string {
  const value = typeof status === "string" ? status : "";
  return value === "canceled" ? "cancelled" : value;
}

export function isRunActive(status: unknown): boolean {
  return RUN_ACTIVE_STATUSES.has(normalizeRunStatus(status));
}

export function isRunTerminal(status: unknown): boolean {
  return RUN_TERMINAL_STATUSES.has(normalizeRunStatus(status));
}

export function runStatusLabel(status: unknown, locale: string): string {
  return lookup(RUN_STATUS_LABELS, normalizeRunStatus(status), locale);
}

export function runStatusTone(status: unknown): Tone {
  return RUN_STATUS_TONE[normalizeRunStatus(status)] ?? "neutral";
}

// ── Tool Operation (protocol::execution::ToolRequestStatus) ────────────────

export type ToolOperationStatus =
  | "authorized"
  | "awaiting_human"
  | "running"
  | "completed"
  | "failed"
  | "denied"
  | "cancelled";

/** Терминальные статусы операции (workspace.desktopTerminalStatusesSQL). */
export const TOOL_OPERATION_TERMINAL_STATUSES: ReadonlySet<string> = new Set([
  "completed",
  "failed",
  "denied",
  "cancelled",
]);

export const TOOL_OPERATION_LABELS: Record<string, LocalizedLabel> = {
  authorized: { ru: "Разрешено", en: "Authorized" },
  awaiting_human: { ru: "Ждёт человека", en: "Waiting for human" },
  running: { ru: "Выполняется", en: "Running" },
  completed: { ru: "Завершено", en: "Completed" },
  failed: { ru: "Ошибка", en: "Failed" },
  denied: { ru: "Запрещено", en: "Denied" },
  cancelled: { ru: "Отменено", en: "Cancelled" },
};

export function isToolOperationTerminal(status: unknown): boolean {
  return TOOL_OPERATION_TERMINAL_STATUSES.has(typeof status === "string" ? status : "");
}

export function toolOperationStatusLabel(status: unknown, locale: string): string {
  return lookup(TOOL_OPERATION_LABELS, typeof status === "string" ? status : "", locale);
}

// ── HITL (workspace.HumanStatus* → состояние протокола) ───────────────────

/** Статусы human_request на сервере (workspace.HumanStatus*). */
export type HitlRequestStatus =
  | "pending"
  | "delivered"
  | "answered"
  | "expired"
  | "cancelled"
  | "rejected";

/**
 * Состояние HITL-запроса в протоколе клиентов (desktopHitlState): закрытые
 * «отклонённые системой» строки (rejected: идентичность не может адресовать
 * пользователя) показываются как cancelled — решению они не подлежат.
 */
export type HitlProtocolState = "pending" | "decided" | "expired" | "cancelled";

/** Статусы human_request, ещё принимающие решения (desktopHitlOpenStatuses). */
export const HITL_OPEN_STATUSES: ReadonlySet<string> = new Set(["pending", "delivered"]);

export function hitlAcceptsDecision(status: unknown): boolean {
  return HITL_OPEN_STATUSES.has(typeof status === "string" ? status : "");
}

/**
 * Состояние карточки вопроса (chat/timeline.ts QuestionState) из статуса
 * human_request: единственный маппинг для обоих клиентов (§6.1 «правила
 * отображения HITL»).
 */
export type HitlQuestionState = "pending" | "answered" | "cancelled" | "timed_out" | "rejected";

export function hitlQuestionState(status: unknown): HitlQuestionState {
  switch (typeof status === "string" ? status : "") {
    case "answered":
      return "answered";
    case "expired":
      return "timed_out";
    case "cancelled":
      return "cancelled";
    case "rejected":
      return "rejected";
    default:
      return "pending";
  }
}

/** Статус human_request → состояние протокола (зеркало desktopHitlState). */
export function hitlProtocolState(status: unknown): HitlProtocolState {
  switch (typeof status === "string" ? status : "") {
    case "answered":
      return "decided";
    case "expired":
      return "expired";
    case "cancelled":
    case "rejected":
      return "cancelled";
    default:
      return "pending";
  }
}

export const HITL_STATE_LABELS: Record<string, LocalizedLabel> = {
  pending: { ru: "Ожидает решения", en: "Pending" },
  decided: { ru: "Решено", en: "Decided" },
  expired: { ru: "Срок истёк", en: "Expired" },
  cancelled: { ru: "Отменено", en: "Cancelled" },
};

export function hitlStateLabel(state: unknown, locale: string): string {
  return lookup(HITL_STATE_LABELS, typeof state === "string" ? state : "", locale);
}

/**
 * Состояния карточки вопроса (chat/timeline.ts QuestionState) — то же
 * семейство HITL, но с различением «срок истёк» (timed_out) и «отклонён
 * системой» (rejected). Клиенты показывают их подписи отсюда.
 */
export const HITL_QUESTION_STATE_LABELS: Record<string, LocalizedLabel> = {
  pending: { ru: "Ожидает ответа", en: "Awaiting answer" },
  answered: { ru: "Отвечено", en: "Answered" },
  cancelled: { ru: "Отменено", en: "Cancelled" },
  timed_out: { ru: "Срок истёк", en: "Timed out" },
  rejected: { ru: "Отклонено", en: "Rejected" },
};

export function hitlQuestionStateLabel(state: unknown, locale: string): string {
  return lookup(HITL_QUESTION_STATE_LABELS, typeof state === "string" ? state : "", locale);
}

/**
 * Решения HITL (desktopHitlDecisionKinds, cmd/agent-kernel/desktop_hitl.go):
 * narrow — «Изменить ограничения» (суженный мандат), grant/revoke_scoped_
 * permission — полномочия, defer — отложить без разрешения (§8.5).
 */
export const HITL_DECISIONS: readonly string[] = [
  "approve",
  "reject",
  "narrow",
  "request_changes",
  "ask_agent",
  "grant_scoped_permission",
  "revoke_permission",
  "defer",
] as const;

export const HITL_DECISION_LABELS: Record<string, LocalizedLabel> = {
  approve: { ru: "Согласовать", en: "Approve" },
  reject: { ru: "Отклонить", en: "Reject" },
  narrow: { ru: "Изменить ограничения", en: "Narrow permissions" },
  request_changes: { ru: "Запросить изменения", en: "Request changes" },
  ask_agent: { ru: "Спросить агента", en: "Ask agent" },
  grant_scoped_permission: { ru: "Выдать полномочие", en: "Grant scoped permission" },
  revoke_permission: { ru: "Отозвать полномочие", en: "Revoke permission" },
  defer: { ru: "Отложить", en: "Defer" },
};

export function hitlDecisionLabel(decision: unknown, locale: string): string {
  return lookup(HITL_DECISION_LABELS, typeof decision === "string" ? decision : "", locale);
}
