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

// --- §6. Structured Observability: Changes / Processes / Network -------------
// Фактические события среды (docs/uee-execution-control-fixes.md §6): честное
// отображение — «нет данных» и «наблюдение недоступно» не смешиваются (§6.6).

/** Provenance события (§6.6): кто наблюдал и насколько подтверждено. */
export interface EventProvenance {
  /** dispatcher | adapter | desktop_connector | runtime | agent | model | external | unknown. */
  source: string;
  /** confirmed | reported | inferred | unknown. */
  confidence: string;
}

/** Происхождение информации события (§6.6) из полей потока §4.2. */
export function eventProvenance(event: EcpExecutionEvent): EventProvenance {
  const source = event.observation?.method ?? "unknown";
  const confidence = event.observation?.confidence ?? "unknown";
  return { source, confidence };
}

/** Тип изменения в Changes View (§5.4/§6.2). */
export type ChangeKind = "created" | "changed" | "deleted" | "renamed" | "read" | "denied" | "git";

/**
 * Авторство изменения (§5.4): действие в рамках операции агента (исполнитель
 * подтвердил), обнаруженное внешним наблюдением или неизвестное. Временное
 * соседство не приписывает изменение агенту.
 */
export type ChangeAuthor = "agent" | "observed" | "unknown";

/** Ссылка на diff (§6.2): содержимое может быть не сохранено. */
export interface DiffInfo {
  /** operation://… | event://…; пусто — ссылки нет. */
  ref: string;
  /** false → содержимое diff не сохранено (diff-store отсутствует). */
  stored: boolean;
  hashBefore?: string;
  hashAfter?: string;
}

/** Запись Changes View: файловое или git-событие с метаданными (§6.2, §6.4). */
export interface ChangeEntry {
  event: EcpExecutionEvent;
  kind: ChangeKind;
  /** Путь файла или репозиторий для git-событий. */
  path: string;
  area?: string;
  size?: number;
  sizeBefore?: number;
  renamedFrom?: string;
  reason?: string;
  diff: DiffInfo;
  author: ChangeAuthor;
  git?: { command?: string; branch?: string; commit?: string; result?: string };
  at: string;
}

const CHANGE_KIND_BY_TYPE: Record<string, ChangeKind> = {
  "file.created": "created",
  "file.modified": "changed",
  "file.changed": "changed",
  "file.deleted": "deleted",
  "file.renamed": "renamed",
  "file.read": "read",
  "file.access_denied": "denied",
};

function payloadString(payload: Record<string, unknown>, key: string): string | undefined {
  const value = payload[key];
  return typeof value === "string" && value.trim() !== "" ? value.trim() : undefined;
}

function payloadNumber(payload: Record<string, unknown>, key: string): number | undefined {
  const value = payload[key];
  return typeof value === "number" ? value : undefined;
}

/** Происхождение изменения (§5.4): исполнитель подтвердил vs обнаружено. */
export function changeAuthorOf(event: EcpExecutionEvent): ChangeAuthor {
  const { source } = eventProvenance(event);
  switch (source) {
    case "runtime":
    case "adapter":
    case "desktop_connector":
    case "dispatcher":
      return "agent";
    case "external":
    case "detector":
      return "observed";
    default:
      return "unknown";
  }
}

/** Записи Changes View из событий семейств file и git (§6.2, §6.4). */
export function changeEntries(events: readonly EcpExecutionEvent[]): ChangeEntry[] {
  const entries: ChangeEntry[] = [];
  for (const event of events) {
    const family = eventFamily(event.event_type);
    const payload = event.payload ?? {};
    if (family === "file") {
      const kind = CHANGE_KIND_BY_TYPE[event.event_type] ?? "changed";
      entries.push({
        event,
        kind,
        path: payloadString(payload, "path") ?? event.event_type,
        area: payloadString(payload, "area"),
        size: payloadNumber(payload, "size"),
        sizeBefore: payloadNumber(payload, "size_before"),
        renamedFrom: payloadString(payload, "renamed_from"),
        reason: payloadString(payload, "reason"),
        diff: {
          ref: payloadString(payload, "diff_ref") ?? "",
          stored: payload["diff_stored"] === true,
          hashBefore: payloadString(payload, "hash_before"),
          hashAfter: payloadString(payload, "hash_after"),
        },
        author: changeAuthorOf(event),
        at: event.timestamp,
      });
      continue;
    }
    if (family === "git") {
      entries.push({
        event,
        kind: "git",
        path: payloadString(payload, "repository") ?? "",
        reason: payloadString(payload, "reason"),
        diff: {
          ref: payloadString(payload, "diff_ref") ?? "",
          stored: payload["diff_stored"] === true,
        },
        author: changeAuthorOf(event),
        git: {
          command: payloadString(payload, "git_command"),
          branch: payloadString(payload, "branch"),
          commit: payloadString(payload, "commit_sha"),
          result: payloadString(payload, "result"),
        },
        at: event.timestamp,
      });
    }
  }
  return entries.sort((a, b) => Date.parse(b.at) - Date.parse(a.at));
}

/** Группировка изменений (§5.4): по пути, типу изменения или времени. */
export type ChangeGrouping = "path" | "kind" | "time";

export interface ChangeGroup {
  key: string;
  entries: ChangeEntry[];
}

export function groupChanges(entries: readonly ChangeEntry[], grouping: ChangeGrouping): ChangeGroup[] {
  const groups = new Map<string, ChangeEntry[]>();
  for (const entry of entries) {
    const key =
      grouping === "path" ? entry.path : grouping === "kind" ? entry.kind : entry.at.slice(0, 13);
    const list = groups.get(key);
    if (list === undefined) groups.set(key, [entry]);
    else list.push(entry);
  }
  return [...groups.entries()].map(([key, list]) => ({ key, entries: list }));
}

/** Фильтр изменений по типу (§5.4). */
export function filterChanges(entries: readonly ChangeEntry[], kind: ChangeKind | "all"): ChangeEntry[] {
  if (kind === "all") return [...entries];
  return entries.filter((entry) => entry.kind === kind);
}

/** Запись Processes (§6.3): процессный факт с маскированными аргументами. */
export interface ProcessRow {
  event: EcpExecutionEvent;
  executable: string;
  command: string;
  workingDirectory?: string;
  pid?: number;
  exitCode?: number;
  durationMs?: number;
  /** Охват наблюдения (§6.4): адаптер видит только свои процессы. */
  scope?: string;
  status: string;
  at: string;
}

export function processRows(events: readonly EcpExecutionEvent[]): ProcessRow[] {
  const rows: ProcessRow[] = [];
  for (const event of events) {
    if (eventFamily(event.event_type) !== "process") continue;
    const payload = event.payload ?? {};
    rows.push({
      event,
      executable: payloadString(payload, "executable") ?? "",
      command: payloadString(payload, "command") ?? event.event_type,
      workingDirectory: payloadString(payload, "working_directory"),
      pid: payloadNumber(payload, "pid"),
      exitCode: payloadNumber(payload, "exit_code"),
      durationMs: payloadNumber(payload, "duration_ms"),
      scope: payloadString(payload, "observation_scope"),
      status: event.event_type.slice("process.".length),
      at: event.timestamp,
    });
  }
  return rows.sort((a, b) => Date.parse(b.at) - Date.parse(a.at));
}

/** Запись Network (§6.5): направление/адрес/решение политики/результат. */
export interface NetworkRow {
  event: EcpExecutionEvent;
  host: string;
  port?: number;
  protocol?: string;
  direction?: string;
  decision?: string;
  policy?: string;
  result?: string;
  statusCode?: number;
  initiator?: string;
  tunnelId?: string;
  reason?: string;
  at: string;
}

export function networkRows(events: readonly EcpExecutionEvent[]): NetworkRow[] {
  const rows: NetworkRow[] = [];
  for (const event of events) {
    if (eventFamily(event.event_type) !== "network") continue;
    const payload = event.payload ?? {};
    rows.push({
      event,
      host: payloadString(payload, "host") ?? payloadString(payload, "remote_addr") ?? event.event_type,
      port: payloadNumber(payload, "port"),
      protocol: payloadString(payload, "protocol"),
      direction: payloadString(payload, "direction"),
      decision: payloadString(payload, "decision"),
      policy: payloadString(payload, "policy"),
      result: payloadString(payload, "result"),
      statusCode: payloadNumber(payload, "status_code"),
      initiator: payloadString(payload, "initiator"),
      tunnelId: payloadString(payload, "tunnel_id"),
      reason: payloadString(payload, "reason"),
      at: event.timestamp,
    });
  }
  return rows.sort((a, b) => Date.parse(b.at) - Date.parse(a.at));
}

/**
 * Доступность наблюдения (§6.5, §6.6): адаптер либо видит активность (пусть
 * частично), либо не видит вовсе — «нет данных» и «наблюдение недоступно»
 * показываются по-разному.
 */
export type ObservationCoverage = "full" | "partial" | "none";

export interface AdapterObservability {
  files: boolean;
  processes: boolean;
  network: ObservationCoverage;
}

/** Охват наблюдения адаптером (§6.4/§6.5): только фактические границы. */
export function adapterObservability(adapter: string | undefined): AdapterObservability {
  switch ((adapter ?? "").toLowerCase()) {
    case "ssh":
      // SSH-адаптер видит свои exec/файлы, туннели и сессии; произвольные
      // соединения команд не видит (§6.5 — не заявляем полный охват).
      return { files: true, processes: true, network: "partial" };
    case "desktop_connector":
      // Мост узла видит операции local_*: файлы/процессы и http-инструменты.
      return { files: true, processes: true, network: "partial" };
    case "native":
      // Sandbox runtime: файлы/процессы своей границы; сеть — egress-прокси.
      return { files: true, processes: true, network: "partial" };
    case "windows":
      return { files: true, processes: true, network: "none" };
    default:
      // Неизвестная среда — охват не заявляется (§6.6).
      return { files: false, processes: false, network: "none" };
  }
}

/** Состояние секции Network: данные / честное «нет данных» / «недоступно». */
export type SectionState = "data" | "nodata" | "unavailable";

export function sectionState(rows: number, coverage: ObservationCoverage): SectionState {
  if (rows > 0) return "data";
  return coverage === "none" ? "unavailable" : "nodata";
}
