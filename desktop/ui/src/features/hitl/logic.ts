/**
 * Логика Waiting for Me / HITL (§6.5, §8.3–8.5): состояния, группировки, сроки,
 * расчёт отложенных решений. Чистые функции — покрыты vitest.
 *
 * Ключевое правило §8.5: истечение срока ожидания НЕ разрешает запрос
 * автоматически — он становится `expired` и продолжает требовать решения.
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
import { t } from "../../i18n";
import type { MessageKey } from "../../i18n";

/** Запрос с локальной метой отложенного решения (§8.5). */
export type HitlItem = HITLRequestWithContext & { deferred_until?: string };

export type DeadlineStatus = "none" | "ok" | "due_soon" | "overdue";

export type UrgencyGroup =
  | "critical"
  | "overdue"
  | "due_soon"
  | "deferred"
  | "upcoming"
  | "no_deadline";

export const RISK_ORDER: Record<RiskLevel, number> = { R0: 0, R1: 1, R2: 2, R3: 3, R4: 4 };

/** Порог «срок скоро» — 24 часа. */
export const DUE_SOON_MS = 24 * 60 * 60 * 1000;

/** Порог «критичность»: явный флаг либо риск R3+ (§7.4: R3 требует HITL). */
export function isCritical(item: { request: HITLRequest }): boolean {
  return item.request.critical || RISK_ORDER[item.request.risk] >= 3;
}

export function deadlineStatus(
  deadline: string | undefined,
  now: Date,
  soonMs: number = DUE_SOON_MS,
): DeadlineStatus {
  if (!deadline) return "none";
  const at = new Date(deadline).getTime();
  const diff = at - now.getTime();
  if (diff <= 0) return "overdue";
  if (diff <= soonMs) return "due_soon";
  return "ok";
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

/** Требует ли состояние решения пользователя (не считая отложенных). */
export function needsDecision(state: HITLRequestState): boolean {
  return state === "pending" || state === "expired";
}

/** Число запросов, ожидающих решения пользователя (для счётчика sidebar). */
export function countPendingDecisions(items: HitlItem[], now: Date): number {
  return items.filter((item) => needsDecision(resolveState(item, now))).length;
}

/** Группа срочности: сначала критичность, затем сроки (§6.5). */
export function urgencyGroup(item: HitlItem, now: Date): UrgencyGroup {
  const state = resolveState(item, now);
  if (state === "deferred") return "deferred";
  if (isCritical(item)) return "critical";
  switch (deadlineStatus(item.request.deadline, now)) {
    case "overdue":
      return "overdue";
    case "due_soon":
      return "due_soon";
    case "ok":
      return "upcoming";
    default:
      return "no_deadline";
  }
}

export const GROUP_TITLES: Record<UrgencyGroup, MessageKey> = {
  critical: "hitl.group.critical",
  overdue: "hitl.group.overdue",
  due_soon: "hitl.group.due_soon",
  deferred: "hitl.group.deferred",
  upcoming: "hitl.group.upcoming",
  no_deadline: "hitl.group.no_deadline",
};

export const GROUP_ORDER: UrgencyGroup[] = [
  "critical",
  "overdue",
  "due_soon",
  "deferred",
  "upcoming",
  "no_deadline",
];

export interface HitlGroup {
  key: UrgencyGroup;
  title: string;
  items: HitlItem[];
}

/** Группировка по критичности и срокам; порядок групп — по важности. */
export function groupByUrgency(items: HitlItem[], now: Date): HitlGroup[] {
  const groups = new Map<UrgencyGroup, HitlItem[]>();
  for (const item of items) {
    const key = urgencyGroup(item, now);
    const bucket = groups.get(key);
    if (bucket) bucket.push(item);
    else groups.set(key, [item]);
  }
  return GROUP_ORDER.filter((key) => (groups.get(key)?.length ?? 0) > 0).map((key) => ({
    key,
    title: t(GROUP_TITLES[key]),
    items: groups.get(key)!,
  }));
}

/** Фильтры списка Waiting for Me. */
export interface WaitingFilter {
  /** Показывать только критичные. */
  onlyCritical?: boolean;
  /** Показывать уже решённые и отменённые. */
  showResolved?: boolean;
  /** Минимальный уровень риска (включительно). */
  minRisk?: RiskLevel;
}

export function filterItems(items: HitlItem[], filter: WaitingFilter, now: Date): HitlItem[] {
  return items.filter((item) => {
    const state = resolveState(item, now);
    if (!filter.showResolved && (state === "decided" || state === "cancelled")) return false;
    if (filter.onlyCritical && !isCritical(item)) return false;
    if (filter.minRisk && RISK_ORDER[item.request.risk] < RISK_ORDER[filter.minRisk]) return false;
    return true;
  });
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
    granted_mandate_id: draft.granted_mandate_id,
    requested_changes: draft.requested_changes,
  };
}

/** Кнопки решений доступны, пока запрос не решён и не отменён (§8.4). */
export function canDecide(state: HITLRequestState): boolean {
  return state !== "decided" && state !== "cancelled";
}
