/**
 * Модель Execution Panel (§19.7): состояние наблюдения за локальным исполнением.
 *
 * Детали операции приходят потоком `execution_stream` (ServerMessage): stdout/stderr —
 * живой вывод, status — структурированные JSON-сообщения от Local Runtime
 * (kind: lifecycle | policy | human | observation | result | journal | error).
 */

import type {
  ExecutionNode,
  ExecutionSession,
  ExecutionStreamChunk,
  RedactionReport,
  ServerMessage,
  ToolRequest,
  ToolRequestStatus,
  ToolResult,
} from "../../api/types";

/** TS-зеркало `protocol::execution::RuntimeObservation` (§7.2). */
export interface RuntimeObservation {
  processes?: string[];
  child_processes?: string[];
  file_operations?: string[];
  network_connections?: string[];
  violations?: string[];
  peak_memory_bytes?: number;
  cpu_seconds?: number;
}

/** TS-зеркало `supervision::inspect::InjectionFlag`. */
export interface InjectionFlag {
  rule: string;
  summary: string;
}

/** Сводка Result Inspection (§17.3) — результат проверки в панели. */
export interface InspectionSummary {
  redactions: RedactionReport[];
  injection_flags: InjectionFlag[];
  schema_ok: boolean | null;
  output_truncated: boolean;
}

/** Итог локальной политики (deny-by-default, независима от серверных решений). */
export interface PolicySummary {
  allowed: boolean;
  require_human: boolean;
  reasons: { code: string; detail: string }[];
}

export type StreamLineKind = "stdout" | "stderr" | "status";

export interface StreamLine {
  kind: StreamLineKind;
  text: string;
  seq: number;
}

export type Handoff = "pending" | "inspected" | "delivered";

export interface ExecutionEntry {
  session: ExecutionSession;
  request?: ToolRequest;
  policy?: PolicySummary;
  human_required: boolean;
  human_decision?: string;
  lines: StreamLine[];
  observation?: RuntimeObservation;
  result?: ToolResult;
  inspection?: InspectionSummary;
  handoff: Handoff;
  journal: string[];
  error?: string;
}

export interface ExecutionState {
  nodes: ExecutionNode[];
  entries: Record<string, ExecutionEntry>;
  order: string[];
}

export function initialExecutionState(): ExecutionState {
  return { nodes: [], entries: {}, order: [] };
}

function emptySession(requestId: string, sessionId?: string): ExecutionSession {
  return {
    id: sessionId ?? "",
    request_id: requestId,
    node_id: "",
    started_at: new Date(0).toISOString(),
    status: "pending",
  };
}

function ensureEntry(state: ExecutionState, requestId: string, sessionId?: string): ExecutionState {
  if (state.entries[requestId]) {
    return state;
  }
  return {
    ...state,
    entries: {
      ...state.entries,
      [requestId]: {
        session: emptySession(requestId, sessionId),
        human_required: false,
        lines: [],
        handoff: "pending",
        journal: [],
      },
    },
    order: [...state.order, requestId],
  };
}

function updateEntry(
  state: ExecutionState,
  requestId: string,
  update: (entry: ExecutionEntry) => ExecutionEntry,
): ExecutionState {
  const ensured = ensureEntry(state, requestId);
  const entry = ensured.entries[requestId];
  return {
    ...ensured,
    entries: { ...ensured.entries, [requestId]: update(entry) },
  };
}

function pushLine(entry: ExecutionEntry, kind: StreamLineKind, text: string, seq: number): ExecutionEntry {
  return { ...entry, lines: [...entry.lines, { kind, text, seq }] };
}

type StatusPayload =
  | { kind: "lifecycle"; status: ToolRequestStatus; detail?: string }
  | { kind: "policy"; allowed: boolean; require_human: boolean; reasons: { code: string; detail: string }[] }
  | { kind: "human"; required: boolean }
  | { kind: "observation"; observation: RuntimeObservation }
  | {
      kind: "result";
      result: ToolResult;
      inspection: InspectionSummary;
      handoff: Handoff;
    }
  | { kind: "journal"; entries: string[] }
  | { kind: "error"; message: string };

function applyStatusPayload(entry: ExecutionEntry, payload: StatusPayload): ExecutionEntry {
  switch (payload.kind) {
    case "lifecycle":
      return {
        ...entry,
        session: { ...entry.session, status: payload.status },
      };
    case "policy":
      return {
        ...entry,
        policy: {
          allowed: payload.allowed,
          require_human: payload.require_human,
          reasons: payload.reasons ?? [],
        },
      };
    case "human":
      return { ...entry, human_required: payload.required };
    case "observation":
      return { ...entry, observation: payload.observation };
    case "result":
      return {
        ...entry,
        session: { ...entry.session, status: payload.result.status },
        result: payload.result,
        inspection: payload.inspection,
        handoff: payload.handoff ?? "delivered",
      };
    case "journal":
      return { ...entry, journal: payload.entries ?? [] };
    case "error":
      return { ...entry, error: payload.message };
    default:
      return entry;
  }
}

/** Обработка одного чанка потока исполнения. */
export function applyStreamChunk(state: ExecutionState, chunk: ExecutionStreamChunk): ExecutionState {
  const seq = chunk.seq ?? state.entries[chunk.tool_request_id]?.lines.length ?? 0;
  return updateEntry(state, chunk.tool_request_id, (entry) => {
    const withSession: ExecutionEntry = chunk.session_id
      ? { ...entry, session: { ...entry.session, id: chunk.session_id ?? entry.session.id } }
      : entry;
    if (chunk.stream === "stdout" || chunk.stream === "stderr") {
      return pushLine(withSession, chunk.stream, chunk.chunk, seq);
    }
    let payload: StatusPayload | null = null;
    try {
      payload = JSON.parse(chunk.chunk) as StatusPayload;
    } catch {
      payload = null;
    }
    const updated = payload ? applyStatusPayload(withSession, payload) : withSession;
    return pushLine(updated, "status", chunk.chunk, seq);
  });
}

/** Обработка серверного сообщения: интересуют только чанки исполнения. */
export function applyServerMessage(state: ExecutionState, message: ServerMessage): ExecutionState {
  if (message.type !== "execution_stream") {
    return state;
  }
  return applyStreamChunk(state, message.payload);
}

/** Слияние списка сессий (команда `list_execution_sessions`).
 * Завершённый статус из живого потока не откатывается устаревшими данными списка. */
const TERMINAL_STATUSES = new Set(["completed", "failed", "denied", "cancelled"]);

export function upsertSessions(state: ExecutionState, sessions: ExecutionSession[]): ExecutionState {
  let next = state;
  for (const session of sessions) {
    next = updateEntry(next, session.request_id, (entry) => ({
      ...entry,
      session: {
        ...session,
        status: TERMINAL_STATUSES.has(entry.session.status) ? entry.session.status : session.status,
      },
    }));
  }
  return next;
}

export function upsertNodes(state: ExecutionState, nodes: ExecutionNode[]): ExecutionState {
  return { ...state, nodes };
}

/** Сессии в порядке появления (для списка панели). */
export function orderedEntries(state: ExecutionState): ExecutionEntry[] {
  return state.order.map((id) => state.entries[id]).filter(Boolean);
}

export function formatTime(iso: string | undefined): string {
  if (!iso) {
    return "—";
  }
  const date = new Date(iso);
  return Number.isNaN(date.getTime()) ? iso : date.toLocaleTimeString();
}
