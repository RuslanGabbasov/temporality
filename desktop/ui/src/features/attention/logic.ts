/**
 * Логика HITL (§6.5, §8.3–8.5): состояния запроса, сроки отложенных
 * решений и построение решения пользователя. Чистые функции — покрыты vitest.
 *
 * Ключевое правило §8.5: истечение срока ожидания НЕ разрешает запрос
 * автоматически — он становится `expired` и продолжает требовать решения.
 *
 * Группировки по критичности/срокам и фильтры старого экрана «Ждут меня»
 * убраны: очередь показывает центр активности, со своей группировкой.
 */

import type {
  HITLDecision,
  HITLDecisionKind,
  HITLRequest,
  HITLRequestState,
  HITLRequestWithContext,
  MandateId,
  RiskLevel,
} from "../../api/types";
import type { MessageKey } from "../../i18n";

/** Запрос с локальной метой отложенного решения (§8.5). */
export type HitlItem = HITLRequestWithContext & { deferred_until?: string };

export const RISK_ORDER: Record<RiskLevel, number> = { R0: 0, R1: 1, R2: 2, R3: 3, R4: 4 };

/** Порог «критичность»: явный флаг либо риск R3+ (§7.4: R3 требует HITL). */
export function isCritical(item: { request: HITLRequest }): boolean {
  return item.request.critical || RISK_ORDER[item.request.risk] >= 3;
}

/**
 * Эффективное состояние запроса с учётом сроков:
 * - просроченный deadline → `expired` (автоматического разрешения нет, §8.5);
 * - истёк срок отложения → запрос возвращается в работу (`pending`).
 */
export function resolveState(item: HitlItem, now: Date): HITLRequestState {
  const { state, request } = item;
  if (state === "decided" || state === "cancelled") return state;
  if (request.deadline && new Date(request.deadline).getTime() <= now.getTime()) return "expired";
  if (
    state === "deferred" &&
    item.deferred_until &&
    new Date(item.deferred_until).getTime() <= now.getTime()
  ) {
    return "pending";
  }
  return state;
}

// --- Отложенные решения (§8.5) ----------------------------------------------

export type DeferOption = "in_30m" | "in_1h" | "in_4h" | "next_morning" | "in_3d" | "in_1w";

export const DEFER_OPTIONS: { id: DeferOption; labelKey: MessageKey }[] = [
  { id: "in_30m", labelKey: "hitl.defer.in_30m" },
  { id: "in_1h", labelKey: "hitl.defer.in_1h" },
  { id: "in_4h", labelKey: "hitl.defer.in_4h" },
  { id: "next_morning", labelKey: "hitl.defer.next_morning" },
  { id: "in_3d", labelKey: "hitl.defer.in_3d" },
  { id: "in_1w", labelKey: "hitl.defer.in_1w" },
];

/** Ближайшее 09:00 локального времени. */
export function nextMorning(now: Date): Date {
  const result = new Date(now);
  result.setHours(9, 0, 0, 0);
  if (result.getTime() <= now.getTime()) result.setDate(result.getDate() + 1);
  return result;
}

/** Срок возврата отложенного решения в работу. */
export function computeDeferUntil(now: Date, option: DeferOption): Date {
  switch (option) {
    case "in_30m":
      return new Date(now.getTime() + 30 * 60 * 1000);
    case "in_1h":
      return new Date(now.getTime() + 60 * 60 * 1000);
    case "in_4h":
      return new Date(now.getTime() + 4 * 60 * 60 * 1000);
    case "next_morning":
      return nextMorning(now);
    case "in_3d":
      return new Date(now.getTime() + 3 * 24 * 60 * 60 * 1000);
    case "in_1w":
      return new Date(now.getTime() + 7 * 24 * 60 * 60 * 1000);
  }
}

// --- Решения пользователя (§8.4) --------------------------------------------

export type RequestKind = "approval" | "decision" | "permission";

/** Категория запроса для карточки: что это за действие пользователя. */
export function requestKind(request: HITLRequest): RequestKind {
  if (request.grants_permission) return "permission";
  if (request.tool_request_id || request.policy_decision_id) return "approval";
  return "decision";
}

export const REQUEST_KIND_TITLES: Record<RequestKind, MessageKey> = {
  approval: "hitl.kind.approval",
  decision: "hitl.kind.decision",
  permission: "hitl.kind.permission",
};

export interface DecisionDraft {
  comment?: string;
  requested_changes?: string;
  granted_mandate_id?: MandateId;
  /** Выбранный вариант ответа на вопрос агента (H-05): уходит в Response. */
  response?: string;
}

/** Построить решение пользователя для отправки командой `decide_hitl`. */
export function makeDecision(
  request: HITLRequest,
  kind: HITLDecisionKind,
  draft: DecisionDraft,
  decidedBy: string,
  decidedAt: Date,
): HITLDecision {
  return {
    request_id: request.id,
    decision: kind,
    decided_by: decidedBy,
    decided_at: decidedAt.toISOString(),
    comment: draft.comment,
    response: draft.response,
    granted_mandate_id: draft.granted_mandate_id,
    requested_changes: draft.requested_changes,
  };
}

/** Кнопки решений доступны, пока запрос не решён и не отменён (§8.4). */
export function canDecide(state: HITLRequestState): boolean {
  return state !== "decided" && state !== "cancelled";
}
