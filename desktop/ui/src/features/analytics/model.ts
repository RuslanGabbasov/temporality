/**
 * Модель аналитики исполнения (docs/execution-control-plane.md §5.2): словари
 * статусов и находок, сводка операций по состояниям §14.2 и тоны бейджей.
 * §12.4: находки с `model_assessment`/`unknown` — оценки, не факты. Чистые
 * функции — UI только рисует.
 */

import type { BadgeTone } from "../../design";
import type { MessageKey } from "../../i18n";
import type { EcpFinding, EcpOperationSummary } from "../../api/ecpTypes";

/** Текущий этап (§5.2): производные стадии рана. */
export const STAGE_KIND_KEYS: Record<string, MessageKey> = {
  executing_operation: "ecp.analytics.stageKind.executing_operation",
  awaiting_approval: "ecp.analytics.stageKind.awaiting_approval",
  plan_execution: "ecp.analytics.stageKind.plan_execution",
  model_turn: "ecp.analytics.stageKind.model_turn",
  idle: "ecp.analytics.stageKind.idle",
  completed: "ecp.analytics.stageKind.completed",
  failed: "ecp.analytics.stageKind.failed",
  cancelled: "ecp.analytics.stageKind.cancelled",
  unknown: "ecp.analytics.stageKind.unknown",
};

/** Стадии временной шкалы операции (§4.5). */
export const TIMELINE_STAGE_KEYS: Record<string, MessageKey> = {
  request: "ecp.live.stage.request",
  decision: "ecp.live.stage.decision",
  execution: "ecp.live.stage.execution",
  result: "ecp.live.stage.result",
  consequence: "ecp.live.stage.consequence",
};

/** Статусы заявленных действий плана (§5.2). */
export const DECLARED_STATUS_KEYS: Record<string, MessageKey> = {
  declared: "ecp.analytics.declaredStatus.declared",
  running: "ecp.analytics.declaredStatus.running",
  completed: "ecp.analytics.declaredStatus.completed",
  failed: "ecp.analytics.declaredStatus.failed",
  skipped: "ecp.analytics.declaredStatus.skipped",
  rework: "ecp.analytics.declaredStatus.rework",
  incomplete: "ecp.analytics.declaredStatus.incomplete",
  unknown: "ecp.analytics.declaredStatus.unknown",
};

/**
 * Состояния Operation (§14.2). `authorized`/`cancel_requested`/`terminating` —
 * переходы, видимые в таймлайне; словарь полон по §14.2.
 */
export const OP_STATUS_ORDER = [
  "requested",
  "authorized",
  "running",
  "cancel_requested",
  "terminating",
  "completed",
  "failed",
  "cancelled",
  "timed_out",
  "unknown",
] as const;

export const OP_STATUS_KEYS: Record<string, MessageKey> = {
  requested: "ecp.analytics.opStatus.requested",
  authorized: "ecp.analytics.opStatus.authorized",
  running: "ecp.analytics.opStatus.running",
  cancel_requested: "ecp.analytics.opStatus.cancel_requested",
  terminating: "ecp.analytics.opStatus.terminating",
  completed: "ecp.analytics.opStatus.completed",
  failed: "ecp.analytics.opStatus.failed",
  cancelled: "ecp.analytics.opStatus.cancelled",
  timed_out: "ecp.analytics.opStatus.timed_out",
  unknown: "ecp.analytics.opStatus.unknown",
};

/** Категории находок: отклонения план-факт и риски (§5.2, §5.1 «Уровень 6»). */
export const FINDING_KIND_KEYS: Record<string, MessageKey> = {
  plan_not_recorded: "ecp.analytics.deviationKind.plan_not_recorded",
  declared_not_started: "ecp.analytics.deviationKind.declared_not_started",
  declared_not_done: "ecp.analytics.deviationKind.declared_not_done",
  unexpected_action: "ecp.analytics.deviationKind.unexpected_action",
  denied_operation: "ecp.analytics.riskKind.denied_operation",
  mandate_restriction: "ecp.analytics.riskKind.mandate_restriction",
  network_operation: "ecp.analytics.riskKind.network_operation",
  tunnel_operation: "ecp.analytics.riskKind.tunnel_operation",
  sensitive_path: "ecp.analytics.riskKind.sensitive_path",
  behavior_flag: "ecp.analytics.riskKind.behavior_flag",
  unconfirmed_effect: "ecp.analytics.riskKind.unconfirmed_effect",
};

/** Степень достоверности находки (§12.4). */
export const CONFIDENCE_KEYS: Record<string, MessageKey> = {
  confirmed: "ecp.analytics.confidence.confirmed",
  reported: "ecp.analytics.confidence.reported",
  inferred: "ecp.analytics.confidence.inferred",
};

/** Ярлык стадии: неизвестное значение показывается как есть (без додумывания). */
export function stageKindKey(kind: string): MessageKey | null {
  return STAGE_KIND_KEYS[kind] ?? null;
}

export function declaredStatusKey(status: string): MessageKey | null {
  return DECLARED_STATUS_KEYS[status] ?? null;
}

export function opStatusKey(status: string): MessageKey | null {
  return OP_STATUS_KEYS[status] ?? null;
}

export function findingKindKey(kind: string): MessageKey | null {
  return FINDING_KIND_KEYS[kind] ?? null;
}

export function confidenceKey(confidence: string): MessageKey | null {
  return CONFIDENCE_KEYS[confidence] ?? null;
}

/** Тон статуса операции (§14.2). */
export function opStatusTone(status: string): BadgeTone {
  switch (status) {
    case "completed":
      return "success";
    case "failed":
      return "danger";
    case "cancelled":
    case "timed_out":
      return "warning";
    case "running":
    case "requested":
    case "authorized":
      return "info";
    default:
      return "neutral";
  }
}

/** Тон находки: категория риска, а не «уровень алерта». */
export function findingTone(finding: EcpFinding): BadgeTone {
  switch (finding.kind) {
    case "denied_operation":
    case "sensitive_path":
    case "tunnel_operation":
      return "danger";
    case "unexpected_action":
    case "unconfirmed_effect":
    case "mandate_restriction":
      return "warning";
    default:
      return "neutral";
  }
}

/** Строка сводки операций по состоянию (§14.2). */
export interface OpStatusCount {
  status: string;
  count: number;
}

/**
 * Сводка операций по состояниям §14.2: порядок словаря, неизвестные статусы —
 * честно в конце (не выбрасываются). Серверная сводка `by_status` и список
 * операций описывают один набор, поэтому по каждому статусу берётся максимум
 * (не завышаем итоги, §2.5).
 */
export function operationsByStatus(
  operations: readonly EcpOperationSummary[],
  byStatus?: Record<string, number>,
): OpStatusCount[] {
  const listCounts = new Map<string, number>();
  for (const operation of operations) {
    const status = operation.status || "unknown";
    listCounts.set(status, (listCounts.get(status) ?? 0) + 1);
  }
  const statuses = new Set<string>([...Object.keys(byStatus ?? {}), ...listCounts.keys()]);
  const rows = [...statuses].map((status) => ({
    status,
    count: Math.max(byStatus?.[status] ?? 0, listCounts.get(status) ?? 0),
  }));
  return rows.sort((a, b) => {
    const rankA = (OP_STATUS_ORDER as readonly string[]).indexOf(a.status);
    const rankB = (OP_STATUS_ORDER as readonly string[]).indexOf(b.status);
    return (rankA < 0 ? OP_STATUS_ORDER.length : rankA) - (rankB < 0 ? OP_STATUS_ORDER.length : rankB);
  });
}

/**
 * Статус заявленного действия (§5.2): ключ ярлыка; неизвестные значения —
 * сырыми (не додумываются).
 */
export function declaredStatusLabel(status: string): MessageKey | string {
  return DECLARED_STATUS_KEYS[status] ?? status;
}
