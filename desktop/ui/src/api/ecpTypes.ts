/**
 * Execution Control Plane: типы UI (docs/execution-control-plane.md §3, §4,
 * §6–§11). Зеркало протокольных сущностей `crates/protocol/src/entities/ecp.rs`
 * и HTTP-контрактов agent-kernel (`/v1/desktop/control-room`,
 * `/v1/desktop/interventions`, `/v1/desktop/execution-events`,
 * `/v1/desktop/execution/analytics/runs/{id}/operations`, `/v1/agent/console/*`).
 *
 * Все поля, которые сервер может не прислать, опциональны: «честная
 * наблюдаемость» (§2.5) требует показывать «нет данных», а не додумывать.
 * Новые типы ECP живут здесь, а не в `api/types.ts` (параллельная работа).
 */

// --- Control Room (§8) ------------------------------------------------------

/** Уровень внимания Run (§8.6, §14.4). Unknown — «недостаточно наблюдения». */
export type EcpAttentionLevel = "normal" | "attention" | "critical" | "unknown";

/** Производный статус Run (§8.2/§14.1). */
export type EcpRunStatus = "running" | "completed" | "failed" | "cancelled" | "unknown";

/** Состояние управления Run (§8.2): пусто — без вмешательств. */
export type EcpControlState = "running" | "paused" | "stopped" | "";

/** Текущая операция Run (§5.3/§8.2). */
export interface EcpCurrentOperation {
  operation_id: string;
  name?: string;
  tool_id?: string;
  mandate_id?: string;
  target_id?: string;
  started_at?: string;
}

/** Корреляция Run (§4.3). */
export interface EcpRunCorrelation {
  target_id?: string;
  workspace_id?: string;
  mandate_id?: string;
  session_id?: string;
  operation_id?: string;
}

/** Последнее событие Run (§8.2 «последняя активность»). */
export interface EcpLastEvent {
  type: string;
  at?: string;
  summary?: string;
}

/** Строка Control Room (§8.2) — контракт `GET /v1/desktop/control-room`. */
export interface EcpRunRow {
  run_id: string;
  task_id?: string;
  title?: string;
  project?: string;
  agent_id?: string;
  status: string;
  control_state?: string;
  started_at?: string;
  completed_at?: string;
  last_activity_at?: string;
  error?: string;
  current_operation?: EcpCurrentOperation | null;
  correlation?: EcpRunCorrelation | null;
  last_event?: EcpLastEvent | null;
  /** normal | attention | critical | unknown (§8.6). */
  attention: string;
  /** rule_id или observability_lost (§8.6). */
  attention_reasons?: string[];
  open_alerts?: number;
  open_interventions?: number;
  needs_human?: boolean;
}

/** Счётчики уровней внимания (§8.6). */
export interface EcpAttentionCounts {
  normal: number;
  attention: number;
  critical: number;
  unknown: number;
}

/** `GET /v1/desktop/control-room` (§8). */
export interface EcpControlRoom {
  runs: EcpRunRow[];
  attention_counts: EcpAttentionCounts;
  generated_at?: string;
}

// --- Intervention (§6) ------------------------------------------------------

/** Уровень адресации вмешательства (§6.2). */
export interface EcpInterventionScope {
  type: string;
  run_id?: string;
  operation_id?: string;
  session_id?: string;
  mandate_id?: string;
  target_id?: string;
}

/** Статус Intervention (§6.5). */
export type EcpInterventionStatus =
  | "created"
  | "validating"
  | "accepted"
  | "executing"
  | "delivered"
  | "acknowledged"
  | "applied"
  | "failed"
  | "expired"
  | "cancelled"
  | string;

/** Карточка Intervention (§6.4): обоснование — §7.3/§11.4. */
export interface EcpIntervention {
  id: string;
  type: string;
  scope: EcpInterventionScope;
  run_id?: string;
  target_id?: string;
  operation_id?: string;
  session_id?: string;
  mandate_id?: string;
  created_by: string;
  reason?: string;
  content?: string;
  constraints?: Record<string, unknown>;
  client_request_id?: string;
  created_at: string;
  status: EcpInterventionStatus;
  delivered_at?: string;
  acknowledged_at?: string;
  applied_at?: string;
  failed_reason?: string;
  /** Как агент понял требование (§6.7/§11.4). */
  understanding?: string;
  /** Что меняется в плане (§6.7/§11.4). */
  plan_changes?: string;
  /** Подтверждённое применение (§11.4: confirmed | inferred). */
  applied_evidence?: string;
  result?: Record<string, unknown>;
}

/** Статус применения вмешательства (§22.2) — отдельный от статуса Intervention. */
export interface EcpApplication {
  status: string;
  applied: boolean;
  details?: Record<string, unknown>;
  errors?: string[];
  idempotent?: boolean;
}

/** Операция в анонсе подтверждения (§16.5: без аргументов и вывода). */
export interface EcpAffectedOperation {
  request_id?: string;
  operation_id?: string;
  tool_id?: string;
  status?: string;
  run_id?: string;
}

/** Затрагиваемые объекты подтверждения (§9.5/§16.3). */
export interface EcpAffected {
  run_id?: string;
  target_id?: string;
  mandate_id?: string;
  operations?: EcpAffectedOperation[];
  sessions?: number;
}

/** Требование подтверждения: 409 `{"code":"confirmation_required"}` (§16.3). */
export interface EcpConfirmation {
  code: string;
  message: string;
  affected: EcpAffected;
}

/**
 * Ответ управляющего действия: вмешательство + статус применения (§22.2).
 * `confirmation` заполняется шлюзом из 409 — действие НЕ выполнено.
 */
export interface EcpActionResult {
  intervention?: EcpIntervention | null;
  application?: EcpApplication | null;
  idempotent?: boolean;
  confirmation?: EcpConfirmation | null;
}

/** Структурированные ограничения инструкции (§11.3: operation/scope/effect). */
export interface EcpPolicyConstraint {
  operation: string;
  scope: {
    workspace?: string;
    paths?: string[];
  };
  effect: "deny" | "allow";
}

/** Черновик вмешательства (§6.4/§11.2) — тело `POST /v1/desktop/interventions`. */
export interface EcpInterventionDraft {
  type: string;
  scope: EcpInterventionScope;
  run_id?: string;
  target_id?: string;
  operation_id?: string;
  session_id?: string;
  mandate_id?: string;
  content?: string;
  reason?: string;
  constraints?: Record<string, unknown>;
  client_request_id?: string;
  confirm?: boolean;
  limits?: Record<string, unknown>;
}

// --- Execution Event Stream (§4) -------------------------------------------

/** Источник события (§4.2). */
export interface EcpEventSource {
  component: string;
  adapter?: string;
}

/** Инициатор события (§4.2): agent | user | system. */
export interface EcpEventActor {
  type?: string;
  id?: string;
}

/** Слой наблюдения (§2.5). */
export interface EcpObservation {
  method: string;
  confidence: string;
}

/** Ссылка на Evidence (§4.3). */
export interface EcpEvidenceRef {
  ref: string;
  type?: string;
}

/** Корреляция события (§4.3). */
export interface EcpEventCorrelation {
  run_id?: string;
  target_id?: string;
  workspace_id?: string;
  mandate_id?: string;
  session_id?: string;
  operation_id?: string;
}

/** Событие потока исполнения (§4.2): словарь типов §4.4, payload расширяем. */
export interface EcpExecutionEvent {
  event_id: string;
  event_type: string;
  timestamp: string;
  received_at?: string;
  source: EcpEventSource;
  correlation: EcpEventCorrelation;
  actor: EcpEventActor;
  payload?: Record<string, unknown>;
  severity: string;
  evidence_refs?: EcpEvidenceRef[];
  observation: EcpObservation;
}

/** Страница `GET /v1/desktop/execution-events` (§15.3). */
export interface EcpEventsPage {
  events: EcpExecutionEvent[];
  next_cursor?: string;
}

/** Семейства событий (§4.4) — для фильтров ленты. */
export type EcpEventFamily =
  | "run"
  | "operation"
  | "target"
  | "session"
  | "mandate"
  | "file"
  | "process"
  | "git"
  | "network"
  | "intervention"
  | "alert"
  | "other";

// --- Operation Details (§5.3) ----------------------------------------------

/** Запись временной шкалы операции (§5.3): stage §4.5. */
export interface EcpTimelineEntry {
  at: string;
  event_id: string;
  event_type: string;
  stage: string;
  detail?: string;
}

/** Операция рана (§5.3: только данные). */
export interface EcpOperationSummary {
  kind: string;
  operation_id: string;
  name?: string;
  title?: string;
  command?: string;
  /** requested | running | completed | failed | cancelled | timed_out | unknown. */
  status: string;
  /** Решение Policy Engine (§4.5): authorized | denied. */
  decision?: string;
  /** none | occurred | uncertain. */
  effect?: string;
  actor: EcpEventActor;
  target_id?: string;
  workspace_id?: string;
  mandate_id?: string;
  session_id?: string;
  requested_at?: string;
  started_at?: string;
  finished_at?: string;
  duration_ms?: number;
  output?: string;
  error?: string;
  reason?: string;
  exit_code?: number | null;
  /** Старт зафиксирован, терминального события нет (§5.2). */
  unfinished?: boolean;
  /** Состояние подтвердить нельзя (§14.2) — показывать явно. */
  unconfirmed?: boolean;
  timeline: EcpTimelineEntry[];
  event_ids: string[];
}

/** Сводка операций рана (§14.2). */
export interface EcpOperationStats {
  total: number;
  by_status: Record<string, number>;
  unfinished: number;
  denied: number;
}

/** `GET /v1/desktop/execution/analytics/runs/{id}/operations` (§5.3). */
export interface EcpOperationReport {
  run_id: string;
  generated_at?: string;
  events_truncated?: boolean;
  summary: EcpOperationStats;
  operations: EcpOperationSummary[];
}

// --- Terminal Output (§5.5) -------------------------------------------------

/** Снапшот `GET /v1/agent/console/{operationID}` (tail stdout/stderr). */
export interface EcpConsoleTail {
  operation_id?: string;
  console_uri?: string;
  stdout_tail?: string;
  stderr_tail?: string;
  bytes?: number;
  lines?: number;
  truncated?: boolean;
  done?: boolean;
  exit_code?: number | null;
}
