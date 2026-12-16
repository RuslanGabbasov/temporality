/**
 * Модель Alerts (docs/execution-control-plane.md §12): фильтрация и группировка
 * карточек, маппинг уровней важности §12.2 и оснований §12.4 на бейджи.
 *
 * Принцип §12.4: `model_assessment`/`analyzer_finding`/`unknown` — это оценки,
 * а не подтверждённые нарушения; только `confirmed` и `policy_violation`
 * считаются подтверждёнными (`confirmed` карточки). Чистые функции — UI рисует.
 */

import type { BadgeTone } from "../../design";
import type { MessageKey } from "../../i18n";
import type { EcpAlert, EcpAlertReaction } from "../../api/ecpTypes";

/** Уровни важности §12.2 — порядок сортировки (критичный выше). */
export const ALERT_SEVERITIES = ["critical", "attention", "informational"] as const;

/** Статусы Alert (§3.10). */
export const ALERT_STATUSES = ["open", "acknowledged", "resolved", "expired"] as const;

/** Реакции §12.6 — порядок меню действий. */
export const ALERT_REACTIONS: readonly EcpAlertReaction[] = [
  "notify",
  "request_explanation",
  "pause_run",
  "block_operation",
  "require_confirmation",
  "suspend_mandate",
] as const;

/**
 * Деструктивные реакции (§12.6/§16.3): останавливают или ограничивают
 * работу — только с явным подтверждением пользователя.
 */
export function isDestructiveReaction(reaction: EcpAlertReaction): boolean {
  return (
    reaction === "block_operation" ||
    reaction === "require_confirmation" ||
    reaction === "suspend_mandate"
  );
}

export const SEVERITY_KEYS: Record<string, MessageKey> = {
  critical: "ecp.alerts.severity.critical",
  attention: "ecp.alerts.severity.attention",
  informational: "ecp.alerts.severity.informational",
};

export const STATUS_KEYS: Record<string, MessageKey> = {
  open: "ecp.alerts.status.open",
  acknowledged: "ecp.alerts.status.acknowledged",
  resolved: "ecp.alerts.status.resolved",
  expired: "ecp.alerts.status.expired",
};

/**
 * Основания §12.4 → ярлыки бейджей. Неизвестные значения не додумываются —
 * показывается «Недостаточно данных».
 */
export const BASIS_KEYS: Record<string, MessageKey> = {
  confirmed: "ecp.alerts.basis.confirmed",
  policy_violation: "ecp.alerts.basis.policy_violation",
  analyzer_finding: "ecp.alerts.basis.analyzer_finding",
  model_assessment: "ecp.alerts.basis.model_assessment",
  unknown: "ecp.alerts.basis.unknown",
};

export const REACTION_KEYS: Record<EcpAlertReaction, MessageKey> = {
  notify: "ecp.alerts.react.notify",
  request_explanation: "ecp.alerts.react.request_explanation",
  pause_run: "ecp.alerts.react.pause_run",
  block_operation: "ecp.alerts.react.block_operation",
  require_confirmation: "ecp.alerts.react.require_confirmation",
  suspend_mandate: "ecp.alerts.react.suspend_mandate",
};

/** Уровень важности Alert (§12.2): неизвестные значения → честный `unknown`. */
export function alertSeverity(alert: EcpAlert): string {
  const severity = (alert.severity ?? "").trim().toLowerCase();
  return (ALERT_SEVERITIES as readonly string[]).includes(severity) ? severity : "unknown";
}

export function severityKey(severity: string): MessageKey {
  return SEVERITY_KEYS[severity] ?? "ecp.alerts.severity.unknown";
}

export function severityTone(severity: string): BadgeTone {
  switch (severity) {
    case "critical":
      return "danger";
    case "attention":
      return "warning";
    case "informational":
      return "info";
    default:
      return "neutral";
  }
}

/** Основание Alert (§12.4): неизвестные значения → `unknown`. */
export function alertBasis(alert: EcpAlert): string {
  const basis = (alert.basis ?? "").trim().toLowerCase();
  return basis in BASIS_KEYS ? basis : "unknown";
}

export function basisKey(basis: string): MessageKey {
  return BASIS_KEYS[basis] ?? "ecp.alerts.basis.unknown";
}

/**
 * Тон бейджа основания (§12.4). «Оценка модели» и «Находка анализатора» —
 * не подтверждённые нарушения, поэтому без «тревожных» тонов.
 */
export function basisTone(basis: string): BadgeTone {
  switch (basis) {
    case "confirmed":
      return "success";
    case "policy_violation":
      return "danger";
    case "analyzer_finding":
      return "info";
    default:
      return "neutral";
  }
}

/**
 * Подтверждённое нарушение (§12.4): только `confirmed` и `policy_violation`.
 * Оценки (`model_assessment`, `analyzer_finding`, `unknown`) таковыми не
 * являются и не показываются как факт.
 */
export function isConfirmedBasis(alert: EcpAlert): boolean {
  const basis = alertBasis(alert);
  return alert.confirmed === true || basis === "confirmed" || basis === "policy_violation";
}

/** Статус Alert: неизвестные значения показываются как есть (без додумывания). */
export function alertStatus(alert: EcpAlert): string {
  return (alert.status ?? "").trim().toLowerCase();
}

/** Закрытый алерт (§3.10): действия acknowledge/resolve/реакции недоступны. */
export function isClosedAlert(alert: EcpAlert): boolean {
  const status = alertStatus(alert);
  return status === "resolved" || status === "expired";
}

/** Повторы события-триггера (дедупликация §12.5); минимум один. */
export function occurrenceCount(alert: EcpAlert): number {
  return Math.max(1, alert.occurrences ?? 1);
}

/** Возраст алерта с первого зафиксированного появления, мс; null — нет метки. */
export function alertAgeMs(alert: EcpAlert, nowMs: number = Date.now()): number | null {
  const at = Date.parse(alert.first_seen_at ?? "");
  return Number.isNaN(at) ? null : Math.max(0, nowMs - at);
}

// --- Фильтрация и группировка (§12.1) ----------------------------------------

/** Фильтры списка алертов: «all» — без ограничения. */
export interface AlertFilterState {
  severity: string;
  status: string;
}

export const EMPTY_ALERT_FILTERS: AlertFilterState = { severity: "all", status: "all" };

/** Фильтрация §12.1 по уровню важности и статусу («all» — пропустить). */
export function filterAlerts(
  alerts: readonly EcpAlert[],
  filters: AlertFilterState,
): EcpAlert[] {
  return alerts.filter((alert) => {
    if (filters.severity !== "all" && alertSeverity(alert) !== filters.severity) return false;
    if (filters.status !== "all" && alertStatus(alert) !== filters.status) return false;
    return true;
  });
}

const SEVERITY_RANK: Record<string, number> = {
  critical: 0,
  attention: 1,
  informational: 2,
  unknown: 3,
};
const CLOSED_STATUSES = new Set(["resolved", "expired"]);

function lastSeenTime(alert: EcpAlert): number {
  const at = Date.parse(alert.last_seen_at ?? alert.first_seen_at ?? "");
  return Number.isNaN(at) ? 0 : at;
}

/**
 * Сортировка: открытые (по убыванию срочности) → принятые → закрытые;
 * внутри ступени — сначала свежие повторы (§12.5).
 */
export function sortAlerts(alerts: readonly EcpAlert[]): EcpAlert[] {
  return [...alerts].sort((a, b) => {
    const closedA = CLOSED_STATUSES.has(alertStatus(a)) ? 1 : 0;
    const closedB = CLOSED_STATUSES.has(alertStatus(b)) ? 1 : 0;
    if (closedA !== closedB) return closedA - closedB;
    const bySeverity =
      (SEVERITY_RANK[alertSeverity(a)] ?? 3) - (SEVERITY_RANK[alertSeverity(b)] ?? 3);
    if (bySeverity !== 0) return bySeverity;
    return lastSeenTime(b) - lastSeenTime(a);
  });
}

/** Режимы группировки списка алертов. */
export type AlertGroupMode = "none" | "severity" | "status" | "run" | "target" | "mandate";

export const ALERT_GROUP_MODES: readonly AlertGroupMode[] = [
  "none",
  "severity",
  "status",
  "run",
  "target",
  "mandate",
];

/** Группа алертов: `key` — уровень/статус/идентификатор; пустой — «без привязки». */
export interface AlertGroup {
  key: string;
  alerts: EcpAlert[];
}

function groupKey(alert: EcpAlert, mode: AlertGroupMode): string {
  switch (mode) {
    case "severity":
      return alertSeverity(alert);
    case "status":
      return alertStatus(alert);
    case "run":
      return alert.run_id ?? "";
    case "target":
      return alert.target_id ?? "";
    case "mandate":
      return alert.mandate_id ?? "";
    default:
      return "all";
  }
}

/**
 * Группировка алертов по выбранному измерению. Пустые привязки собираются в
 * честную группу «без привязки» (key: "") — сортировка карточек сохраняется.
 */
export function groupAlerts(
  alerts: readonly EcpAlert[],
  mode: AlertGroupMode,
): AlertGroup[] {
  const sorted = sortAlerts(alerts);
  const byKey = new Map<string, AlertGroup>();
  for (const alert of sorted) {
    const key = groupKey(alert, mode);
    const group = byKey.get(key) ?? { key, alerts: [] };
    group.alerts.push(alert);
    byKey.set(key, group);
  }
  return [...byKey.values()];
}
