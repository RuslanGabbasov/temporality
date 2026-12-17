/**
 * Execution Control Plane: типы UI (docs/execution-control-plane.md §3, §4,
 * §5–§13). Зеркало протокольных сущностей `crates/protocol/src/entities/ecp.rs`
 * и HTTP-контрактов agent-kernel (`/v1/desktop/control-room`,
 * `/v1/desktop/interventions`, `/v1/desktop/execution-events`,
 * `/v1/desktop/alerts*`, `/v1/desktop/watches*`,
 * `/v1/desktop/execution/analytics/runs/{id}/intent-map|deviations|operations`,
 * `/v1/agent/console/*`).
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
 * Реакция на Alert (§12.6) приносит `alert` + `result` вместо `intervention`.
 */
export interface EcpActionResult {
  intervention?: EcpIntervention | null;
  application?: EcpApplication | null;
  idempotent?: boolean;
  confirmation?: EcpConfirmation | null;
  /** Карточка Alert после реакции (§12.6). */
  alert?: EcpAlert | null;
  /** Статус применения реакции (§12.6). */
  result?: EcpAlertReactionResult | null;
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

// --- Alerts (§12) -----------------------------------------------------------

/** Уровень важности Alert (§12.2). */
export type EcpAlertSeverity = "critical" | "attention" | "informational";

/** Тип основания Alert (§12.4). */
export type EcpAlertBasis =
  | "confirmed"
  | "policy_violation"
  | "analyzer_finding"
  | "model_assessment"
  | "unknown";

/** Статус Alert: open | acknowledged | resolved | expired (§3.10). */
export type EcpAlertStatus = "open" | "acknowledged" | "resolved" | "expired";

/**
 * Карточка Alert (§12.2–§12.5). §12.4: `model_assessment`/`analyzer_finding`/
 * `unknown` НЕЛЬЗЯ показывать как подтверждённое нарушение — только
 * `confirmed` и `policy_violation` дают `confirmed: true`.
 */
export interface EcpAlert {
  id: string;
  rule_id?: string;
  source?: string;
  /** critical | attention | informational (§12.2). */
  severity: string;
  title: string;
  detail?: string;
  run_id?: string;
  target_id?: string;
  workspace_id?: string;
  mandate_id?: string;
  operation_id?: string;
  session_id?: string;
  /** Подтверждающие события (event_id, §12.4) — раскрываемый список. */
  evidence_refs?: string[];
  /** confirmed | policy_violation | analyzer_finding | model_assessment | unknown. */
  basis: string;
  /** true только для confirmed|policy_violation (§12.4). */
  confirmed: boolean;
  confidence?: number;
  assessment?: string;
  impact?: string;
  recommended_action?: string;
  /** open | acknowledged | resolved | expired. */
  status: string;
  dedup_key?: string;
  /** Повторы события-триггера (дедупликация §12.5). */
  occurrences?: number;
  first_seen_at?: string;
  last_seen_at?: string;
  created_at?: string;
  updated_at?: string;
  resolved_at?: string;
}

/** Реакция на Alert (§12.6). */
export type EcpAlertReaction =
  | "notify"
  | "request_explanation"
  | "pause_run"
  | "block_operation"
  | "require_confirmation"
  | "suspend_mandate";

/** Результат реакции (§12.6): applied | partial | failed | already_applied. */
export interface EcpAlertReactionResult {
  action: string;
  status: string;
  applied: boolean;
  details?: Record<string, unknown>;
  errors?: string[];
}

// --- Watch и уведомления (§13) ----------------------------------------------

/** Область подписки (§13.1). */
export type EcpWatchScopeType =
  | "run"
  | "target"
  | "workspace"
  | "mandate"
  | "event_type"
  | "risk";

/** Канал доставки уведомлений (§13.4). */
export type EcpWatchChannel = "in_app" | "matrix" | "desktop";

/** Режим агрегации подписки (§13.2). */
export type EcpWatchAggregation = "immediate" | "digest";

/** Подписка Watch (§13.1–§13.2). */
export interface EcpWatch {
  id: string;
  owner_id?: string;
  name: string;
  /** run | target | workspace | mandate | event_type | risk. */
  scope_type: string;
  /** Идентификатор объекта или паттерн (суффиксный `*`). */
  scope_ref: string;
  /** Пусто — все типы событий (§13.2). */
  event_types: string[];
  /** informational | attention | critical (§12.2). */
  min_severity: string;
  /** in_app | matrix | desktop (§13.4). */
  channels: string[];
  /** RFC3339; отсутствует — бессрочная подписка. */
  expires_at?: string;
  /** immediate | digest. */
  aggregation: string;
  enabled: boolean;
  created_at?: string;
  updated_at?: string;
}

/**
 * Тело создания/обновления подписки (§13.2): `undefined` — поле не меняется
 * (PATCH); `clear_expires_at: true` снимает срок действия.
 */
export interface EcpWatchDraft {
  name?: string;
  scope_type?: string;
  scope_ref?: string;
  event_types?: string[];
  min_severity?: string;
  channels?: string[];
  expires_at?: string;
  clear_expires_at?: boolean;
  aggregation?: string;
  enabled?: boolean;
}

/** `DELETE /v1/desktop/watches/{id}` (§13.2). */
export interface EcpWatchDeletion {
  deleted: boolean;
  id: string;
}

// --- Аналитика исполнения: Intent Map (§5.2) ---------------------------------

/** Находка план-факт или риск (§5.2, §12.4). */
export interface EcpFinding {
  /** plan_not_recorded | declared_not_started | declared_not_done | unexpected_action | denied_operation | mandate_restriction | network_operation | tunnel_operation | sensitive_path | behavior_flag | unconfirmed_effect. */
  kind: string;
  /** analyzer_finding | model_assessment | unknown (§12.4). */
  basis: string;
  /** confirmed | reported | inferred. */
  confidence: string;
  evidence_refs: string[];
  description: string;
  suggested_action: string;
}

/** Цель Run (§5.2): только зафиксированные данные. */
export interface EcpRunGoal {
  text?: string;
  /** run.started.request | run.started.title | plan.started.goal | unknown. */
  source: string;
  event_id?: string;
  title?: string;
  known: boolean;
}

/** Последняя зафиксированная активность рана (§5.1). */
export interface EcpLastActivity {
  at?: string;
  event_type?: string;
  event_id?: string;
  detail?: string;
}

/** Текущий этап Run (§5.2). */
export interface EcpCurrentStage {
  /** executing_operation | awaiting_approval | plan_execution | model_turn | idle | completed | failed | cancelled | unknown. */
  kind: string;
  label: string;
  since?: string;
  event_id?: string;
  event_type?: string;
  /** running | completed | failed | cancelled | unknown (§14.1). */
  run_status: string;
  open_operations?: string[];
  active_tasks?: string[];
  last_activity?: EcpLastActivity;
}

/** Зафиксирован ли план в событиях (§5.2/§2.5). */
export interface EcpPlanInfo {
  /** false — план не зафиксирован: declared_actions пуст честно (§2.5). */
  recorded: boolean;
  event_id?: string;
  goal?: string;
  mode?: string;
  max_rework?: number;
  on_failure?: string;
  /** running | completed | aborted | stopped | unknown. */
  status?: string;
  calls?: number;
}

/** Заявленное действие плана (§5.2). */
export interface EcpDeclaredAction {
  plan_operation_id: string;
  task_id: string;
  agent_id?: string;
  depends_on: string[];
  review_of: string[];
  /** declared | running | completed | failed | skipped | rework | incomplete | unknown. */
  status: string;
  child_run_id?: string;
  detail?: string;
  last_event_type?: string;
  event_ids: string[];
}

/** Честные ограничения наблюдаемости дериватива (§2.5). */
export interface EcpObservability {
  events_total: number;
  truncated?: boolean;
  notes?: string[];
}

/** `GET /v1/desktop/execution/analytics/runs/{id}/intent-map` (§5.2). */
export interface EcpIntentMap {
  run_id: string;
  generated_at?: string;
  events_truncated?: boolean;
  goal?: EcpRunGoal;
  current_stage?: EcpCurrentStage;
  plan?: EcpPlanInfo;
  declared_actions?: EcpDeclaredAction[];
  actual_actions?: EcpOperationSummary[];
  deviations?: EcpFinding[];
  unfinished_operations?: EcpOperationSummary[];
  risks?: EcpFinding[];
  observability?: EcpObservability;
}

/** `GET /v1/desktop/execution/analytics/runs/{id}/deviations` (§5.2/§12.4). */
export interface EcpDeviationReport {
  run_id: string;
  generated_at?: string;
  events_truncated?: boolean;
  plan_recorded: boolean;
  findings: EcpFinding[];
}

// --- Составное управление средой (§7.9) и сессии (§3.5/§14.3) ----------------

/** Результат паузы одного Run в составной команде (§7.9/§22.5). */
export interface EcpTargetPauseRun {
  run_id: string;
  intervention_id?: string;
  /** applied | already_applied | failed | skipped (§22.2). */
  status: string;
  applied: boolean;
  detail?: string;
  errors?: string[];
}

/** `POST /v1/desktop/targets/{id}/pause` (§7.9): общий статус + per-run. */
export interface EcpTargetPauseResult {
  target_id: string;
  application?: EcpApplication | null;
  results: EcpTargetPauseRun[];
}

/** Сессия адаптера (`GET /v1/desktop/sessions`, §3.5/§15.3). */
export interface EcpSession {
  id: string;
  target_id: string;
  workspace_id?: string;
  mandate_id?: string;
  run_id?: string;
  adapter?: string;
  /** created | connecting | connected | degraded | disconnecting | disconnected | failed | revoked (§14.3). */
  state: string;
  opened_at?: string;
  last_active?: string;
  closed?: boolean;
  close_reason?: string;
  closed_at?: string;
}
