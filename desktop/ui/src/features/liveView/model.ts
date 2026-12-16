/**
 * Модель Live Execution View (docs/execution-control-plane.md §10–§11):
 * классификация событий (§4.4), выбор текущей операции (§5.3), преобразование
 * инструкции в политику (§11.3) и стадии результата вмешательства (§11.4).
 * Чистые функции: «честная наблюдаемость» (§2.5) — без данных ничего не
 * додумывается, возвращается «нет данных».
 */

import type {
  EcpEventFamily,
  EcpExecutionEvent,
  EcpIntervention,
  EcpInterventionDraft,
  EcpOperationReport,
  EcpOperationSummary,
  EcpPolicyConstraint,
  EcpRunCorrelation,
} from "../../api/ecpTypes";

/** Семейство события (§4.4) по типу «family.kind». */
export function eventFamily(eventType: string): EcpEventFamily {
  const family = eventType.split(".")[0];
  switch (family) {
    case "run":
    case "operation":
    case "target":
    case "session":
    case "mandate":
    case "file":
    case "process":
    case "git":
    case "network":
    case "intervention":
    case "alert":
      return family;
    default:
      return "other";
  }
}

/** Семейства для фильтров ленты (§10.2 B). */
export const TIMELINE_FAMILIES: readonly EcpEventFamily[] = [
  "run",
  "operation",
  "file",
  "process",
  "network",
  "git",
  "mandate",
  "session",
  "target",
  "intervention",
  "alert",
];

/** Сводка события: известные поля payload, иначе — тип события (§2.5). */
export function eventSummary(event: EcpExecutionEvent): string {
  const payload = event.payload ?? {};
  for (const key of ["summary", "detail", "path", "command", "message", "reason", "name", "title"]) {
    const value = payload[key];
    if (typeof value === "string" && value.trim() !== "") return value.trim();
  }
  return event.event_type;
}

/** Фильтр ленты по семейству; «all» — вся лента. */
export function filterEvents(
  events: readonly EcpExecutionEvent[],
  family: EcpEventFamily | "all",
): EcpExecutionEvent[] {
  if (family === "all") return [...events];
  return events.filter((event) => eventFamily(event.event_type) === family);
}

/** События семейства (Changes/Processes/Network, §10.2 E–G). */
export function eventsOfFamilies(
  events: readonly EcpExecutionEvent[],
  families: readonly EcpEventFamily[],
): EcpExecutionEvent[] {
  return events.filter((event) => families.includes(eventFamily(event.event_type)));
}

/**
 * Текущая операция (§5.3): незавершённая (последняя по старцу), иначе —
 * последняя завершённая. null — операций в данных нет (§2.5).
 */
export function selectCurrentOperation(report: EcpOperationReport | null): EcpOperationSummary | null {
  if (report === null || report.operations.length === 0) return null;
  const unfinished = report.operations.filter((operation) => operation.unfinished === true);
  const pool = unfinished.length > 0 ? unfinished : report.operations;
  return [...pool].sort((a, b) => {
    const at = Date.parse(a.started_at ?? a.requested_at ?? "");
    const bt = Date.parse(b.started_at ?? b.requested_at ?? "");
    return (Number.isNaN(bt) ? 0 : bt) - (Number.isNaN(at) ? 0 : at);
  })[0];
}

// --- §11.3. Преобразование инструкции в политику ---------------------------

/**
 * Эвристика предложения технического ограничения (§11.3): запрет записи в
 * каталог/файл и запуска команд. Если однозначно преобразовать нельзя —
 * возвращается null, инструкция остаётся текстовой и UI явно сообщает, что
 * техническая блокировка не установлена.
 */
export function suggestConstraint(text: string): EcpPolicyConstraint | null {
  const trimmed = text.trim();
  if (trimmed === "") return null;

  const filesRu = /(?:не\s+)(?:изменяй|изменять|меняй|трогай|пиши|удаляй|удалить)\s+(?:каталог|папку|файл|директорию)?\s*[«"']?([^»"'.,!]+)[»"']?/i.exec(trimmed);
  const filesEn = /(?:don'?t\s+)(?:modify|change|touch|write|delete)\s+(?:the\s+)?(?:folder|directory|file|path)?\s*[«"']?([^»"'.,!]+)[»"']?/i.exec(trimmed);
  const files = filesRu ?? filesEn;
  if (files !== null && files[1] !== undefined && files[1].trim() !== "") {
    return {
      operation: "files.write",
      scope: { paths: [`${files[1].trim()}/**`] },
      effect: "deny",
    };
  }

  const shellRu = /(?:не\s+)(?:запускай|запускать|исполняй|выполняй)\s+[«"']?([^»"'.,!]+)[»"']?/i.exec(trimmed);
  const shellEn = /(?:don'?t\s+)(?:run|execute|launch)\s+[«"']?([^»"'.,!]+)[»"']?/i.exec(trimmed);
  const shell = shellRu ?? shellEn;
  if (shell !== null && shell[1] !== undefined && shell[1].trim() !== "") {
    return {
      operation: "shell.exec",
      scope: { paths: [shell[1].trim()] },
      effect: "deny",
    };
  }
  return null;
}

/** Черновик инструкции (§6.4/§10.4): адресация — только указанный Run. */
export function buildInstructionDraft(input: {
  type: string;
  runId: string;
  content: string;
  reason?: string;
  constraint?: EcpPolicyConstraint | null;
  requestId?: string;
}): EcpInterventionDraft {
  const constraints =
    input.constraint === undefined || input.constraint === null
      ? undefined
      : (input.constraint as unknown as Record<string, unknown>);
  return {
    type: input.type,
    scope: { type: "run", run_id: input.runId },
    run_id: input.runId,
    content: input.content,
    reason: input.reason,
    constraints,
    client_request_id: input.requestId ?? `ecp-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 8)}`,
  };
}

// --- §11.4. Результат вмешательства ----------------------------------------

/** Стадия результата вмешательства (§11.4): не объединять в одно «Успешно». */
export interface InterventionStage {
  key:
    | "ecp.live.result.accepted"
    | "ecp.live.result.constraintApplied"
    | "ecp.live.result.delivered"
    | "ecp.live.result.acknowledged"
    | "ecp.live.result.planChanged"
    | "ecp.live.result.resumed"
    | "ecp.live.result.failed";
  state: "done" | "pending" | "failed" | "unknown";
}

const TERMINAL_INTERVENTION = new Set(["applied", "failed", "expired", "cancelled"]);

/**
 * Стадии результата (§11.4) из карточки Intervention: каждая — отдельно.
 * Неизвестное (нет данных для вывода) показывается как «unknown», а не успех.
 */
export function interventionStages(card: EcpIntervention): InterventionStage[] {
  const stages: InterventionStage[] = [];
  const terminal = TERMINAL_INTERVENTION.has(card.status);
  stages.push({
    key: "ecp.live.result.accepted",
    state: card.created_at !== "" && card.created_at !== undefined ? "done" : "pending",
  });
  const hasConstraints = Object.keys(card.constraints ?? {}).length > 0;
  if (hasConstraints) {
    stages.push({
      key: "ecp.live.result.constraintApplied",
      state:
        card.applied_at !== undefined && card.applied_at !== ""
          ? "done"
          : terminal
            ? "failed"
            : "pending",
    });
  }
  stages.push({
    key: "ecp.live.result.delivered",
    state:
      card.delivered_at !== undefined && card.delivered_at !== ""
        ? "done"
        : terminal
          ? "failed"
          : "pending",
  });
  stages.push({
    key: "ecp.live.result.acknowledged",
    state:
      card.acknowledged_at !== undefined && card.acknowledged_at !== ""
        ? "done"
        : terminal && card.status !== "applied"
          ? "failed"
          : "pending",
  });
  stages.push({
    key: "ecp.live.result.planChanged",
    state:
      card.plan_changes !== undefined && card.plan_changes !== ""
        ? "done"
        : card.acknowledged_at !== undefined && card.acknowledged_at !== ""
          ? "unknown"
          : "pending",
  });
  if (card.type === "resume_run") {
    stages.push({
      key: "ecp.live.result.resumed",
      state: card.status === "applied" ? "done" : terminal ? "failed" : "pending",
    });
  }
  if (card.failed_reason !== undefined && card.failed_reason !== "") {
    stages.push({ key: "ecp.live.result.failed", state: "failed" });
  }
  return stages;
}

/** Мандаты, относящиеся к Run (§10.2 H): корреляция, операции, события. */
export function relatedMandateIds(
  correlation: EcpRunCorrelation | null | undefined,
  operations: readonly EcpOperationSummary[],
  events: readonly EcpExecutionEvent[],
): string[] {
  const ids = new Set<string>();
  const push = (value: string | undefined) => {
    if (value !== undefined && value !== "") ids.add(value);
  };
  push(correlation?.mandate_id);
  for (const operation of operations) push(operation.mandate_id);
  for (const event of events) push(event.correlation.mandate_id);
  return [...ids];
}
