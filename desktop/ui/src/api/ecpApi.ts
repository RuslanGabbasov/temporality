/**
 * Шлюз Execution Control Plane (docs/execution-control-plane.md §5–§13) к
 * Rust Core: Control Room (§8), Runtime Control (§7), вмешательства (§6),
 * события исполнения (§4), операции (§5.3), аналитика (§5.2), Alerts (§12),
 * Watch (§13) и консоль операции (§5.5).
 *
 * Команды идут в agent-kernel (`/v1/desktop/control-room`, `/v1/desktop/runs/*`,
 * `/v1/desktop/interventions`, `/v1/desktop/execution-events`,
 * `/v1/desktop/alerts*`, `/v1/desktop/watches*`,
 * `/v1/desktop/execution/analytics/runs/{id}/*`, `/v1/agent/console/*`);
 * см. desktop/src-tauri/src/commands/ecp.rs.
 *
 * Управляющие действия без `confirm` могут вернуть `confirmation` —
 * 409 `confirmation_required` (§16.3): действие НЕ выполнено, UI показывает
 * анонс затрагиваемых объектов (§9.5) и повторяет запрос с `confirm: true`.
 */

import { getDesktopClient } from "./client";
import type {
  EcpActionResult,
  EcpAlert,
  EcpAlertReaction,
  EcpConsoleTail,
  EcpControlRoom,
  EcpDeviationReport,
  EcpEventsPage,
  EcpIntentMap,
  EcpIntervention,
  EcpInterventionDraft,
  EcpOperationReport,
  EcpSession,
  EcpTargetPauseResult,
  EcpWatch,
  EcpWatchDeletion,
  EcpWatchDraft,
} from "./ecpTypes";

/** Идентификаторы шлюзуются в обеих формах — как принято в ui/api. */
function withId(name: string, id: string): Record<string, unknown> {
  return { [name]: id, [name.replace(/_([a-z])/g, (_, c: string) => c.toUpperCase())]: id };
}

/** Общие опции управляющего действия (§16.3: reason + confirm; restrict — limits §7.6). */
export interface EcpActionOptions {
  reason?: string;
  confirm?: boolean;
  /** Сужаемые ограничения мандата (§7.6, restrict). */
  limits?: Record<string, unknown>;
}

function actionArgs(options: EcpActionOptions = {}): Record<string, unknown> {
  return {
    reason: options.reason,
    confirm: options.confirm,
    limits: options.limits,
  };
}

/** Ошибка команды → текст для UI (сообщения сервера сохраняются как есть). */
export function ecpErrorMessage(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

/** true — действие требует подтверждения (§16.3), ничего не выполнено. */
export function isConfirmationRequired(result: EcpActionResult | null): boolean {
  return result?.confirmation != null;
}

// --- Control Room (§8) ------------------------------------------------------

/** `GET /v1/desktop/control-room` (§8.2). */
export async function fetchControlRoom(): Promise<EcpControlRoom> {
  return getDesktopClient().invoke<EcpControlRoom>("ecp_control_room");
}

// --- Runtime Control (§7) ---------------------------------------------------

/** `POST /v1/desktop/runs/{id}/pause|resume|stop` (§7.1–7.4). */
export async function runControlAction(
  runId: string,
  action: "pause" | "resume" | "stop",
  options?: EcpActionOptions,
): Promise<EcpActionResult> {
  return getDesktopClient().invoke<EcpActionResult>("ecp_run_action", {
    ...withId("run_id", runId),
    action,
    ...actionArgs(options),
  });
}

/** `POST /v1/desktop/operations/{id}/stop` — Stop Operation (§7.3). */
export async function stopOperation(
  operationId: string,
  options?: EcpActionOptions,
): Promise<EcpActionResult> {
  return getDesktopClient().invoke<EcpActionResult>("ecp_stop_operation", {
    ...withId("operation_id", operationId),
    ...actionArgs(options),
  });
}

/** `POST /v1/desktop/targets/{id}/emergency-stop` — Emergency Stop (§7.8). */
export async function emergencyStopTarget(
  targetId: string,
  options?: EcpActionOptions,
): Promise<EcpActionResult> {
  return getDesktopClient().invoke<EcpActionResult>("ecp_emergency_stop_target", {
    ...withId("target_id", targetId),
    ...actionArgs(options),
  });
}

/**
 * `POST /v1/desktop/targets/{id}/pause` — составное управление (§7.9):
 * сервер приостанавливает все активные Run среды и возвращает результат
 * по каждому Run (§22.5). Действие не деструктивно — без `confirm`.
 */
export async function pauseTargetRuns(
  targetId: string,
  options: EcpActionOptions & { clientRequestId?: string } = {},
): Promise<EcpTargetPauseResult> {
  return getDesktopClient().invoke<EcpTargetPauseResult>("ecp_pause_target", {
    ...withId("target_id", targetId),
    reason: options.reason,
    client_request_id: options.clientRequestId,
  });
}

// --- Sessions (§3.5/§15.3) --------------------------------------------------

/** Фильтр списка сессий (§15.3). */
export interface EcpSessionsQuery {
  target_id?: string;
  mandate_id?: string;
  run_id?: string;
  limit?: number;
}

/** `GET /v1/desktop/sessions?...` — сессии адаптеров (§3.5). */
export async function listSessions(query: EcpSessionsQuery = {}): Promise<EcpSession[]> {
  const rows = await getDesktopClient().invoke<EcpSession[] | null>("ecp_list_sessions", {
    ...query,
  });
  return rows ?? [];
}

/**
 * Управление мандатом (§7.5–7.7): suspend | resume | restrict | revoke.
 * Restrict сужает `limits` (§7.6); revoke идёт через Intervention
 * `revoke_mandate` — с подтверждением (§16.3).
 */
export async function mandateAction(
  mandateId: string,
  action: "suspend" | "resume" | "restrict" | "revoke",
  options?: EcpActionOptions,
): Promise<EcpActionResult> {
  return getDesktopClient().invoke<EcpActionResult>("ecp_mandate_action", {
    ...withId("mandate_id", mandateId),
    action,
    ...actionArgs(options),
  });
}

// --- Intervention Management (§6) ------------------------------------------

/** `POST /v1/desktop/interventions` — инструкция/смешанное (§6.4/§11.2). */
export async function createIntervention(draft: EcpInterventionDraft): Promise<EcpActionResult> {
  return getDesktopClient().invoke<EcpActionResult>("ecp_create_intervention", { draft });
}

/** Фильтр списка вмешательств (§6.2). */
export interface EcpInterventionFilter {
  run_id?: string;
  target_id?: string;
  operation_id?: string;
  session_id?: string;
  mandate_id?: string;
  status?: string;
  limit?: number;
}

/** `GET /v1/desktop/interventions?...` (§6.2). */
export async function listInterventions(
  filter: EcpInterventionFilter = {},
): Promise<EcpIntervention[]> {
  const rows = await getDesktopClient().invoke<EcpIntervention[] | null>("ecp_list_interventions", {
    ...filter,
  });
  return rows ?? [];
}

/** `GET /v1/desktop/interventions/{id}` — карточка с обоснованием (§7.3). */
export async function getIntervention(interventionId: string): Promise<EcpActionResult> {
  return getDesktopClient().invoke<EcpActionResult>("ecp_get_intervention", withId("intervention_id", interventionId));
}

/** `POST /v1/desktop/interventions/{id}/acknowledge` (§6.7). */
export async function acknowledgeIntervention(
  interventionId: string,
  body: { understanding?: string; plan_changes?: string; applied?: boolean },
): Promise<EcpActionResult> {
  return getDesktopClient().invoke<EcpActionResult>("ecp_acknowledge_intervention", {
    ...withId("intervention_id", interventionId),
    understanding: body.understanding,
    plan_changes: body.plan_changes,
    applied: body.applied,
  });
}

/** `POST /v1/desktop/interventions/{id}/cancel` (§6.5). */
export async function cancelIntervention(
  interventionId: string,
  reason?: string,
): Promise<EcpActionResult> {
  return getDesktopClient().invoke<EcpActionResult>("ecp_cancel_intervention", {
    ...withId("intervention_id", interventionId),
    reason,
  });
}

// --- Execution Events (§4) --------------------------------------------------

/** Фильтр ленты событий (§15.3). */
export interface EcpEventsQuery {
  run_id?: string;
  target_id?: string;
  event_type?: string;
  since?: string;
  limit?: number;
  cursor?: string;
}

/** `GET /v1/desktop/execution-events?...` (§15.3). */
export async function fetchExecutionEvents(query: EcpEventsQuery = {}): Promise<EcpEventsPage> {
  const page = await getDesktopClient().invoke<EcpEventsPage | null>("ecp_execution_events", {
    ...query,
  });
  return page ?? { events: [] };
}

// --- Operation Details (§5.3) ----------------------------------------------

/** `GET /v1/desktop/execution/analytics/runs/{id}/operations` (§5.3). */
export async function fetchRunOperations(runId: string): Promise<EcpOperationReport> {
  return getDesktopClient().invoke<EcpOperationReport>("ecp_run_operations", withId("run_id", runId));
}

// --- Аналитика (§5.2) ------------------------------------------------------

/** `GET /v1/desktop/execution/analytics/runs/{id}/intent-map` (§5.2). */
export async function fetchRunIntentMap(runId: string): Promise<EcpIntentMap> {
  return getDesktopClient().invoke<EcpIntentMap>("ecp_run_intent_map", withId("run_id", runId));
}

/** `GET /v1/desktop/execution/analytics/runs/{id}/deviations` (§5.2/§12.4). */
export async function fetchRunDeviations(runId: string): Promise<EcpDeviationReport> {
  return getDesktopClient().invoke<EcpDeviationReport>("ecp_run_deviations", withId("run_id", runId));
}

// --- Alerts (§12) ----------------------------------------------------------

/** Фильтр списка алертов (§15.3). */
export interface EcpAlertFilter {
  status?: string;
  severity?: string;
  run_id?: string;
  target_id?: string;
  mandate_id?: string;
  limit?: number;
}

/** `GET /v1/desktop/alerts?...` — карточки алертов с фильтрами (§15.3). */
export async function listAlerts(filter: EcpAlertFilter = {}): Promise<EcpAlert[]> {
  const rows = await getDesktopClient().invoke<EcpAlert[] | null>("ecp_list_alerts", { ...filter });
  return rows ?? [];
}

/** `GET /v1/desktop/alerts/{id}` — карточка с обоснованием (§12.4). */
export async function getAlert(alertId: string): Promise<EcpAlert> {
  return getDesktopClient().invoke<EcpAlert>("ecp_get_alert", withId("alert_id", alertId));
}

/** `POST /v1/desktop/alerts/{id}/acknowledge` (§12.6); повтор идемпотентен. */
export async function acknowledgeAlert(alertId: string, reason?: string): Promise<EcpAlert> {
  return getDesktopClient().invoke<EcpAlert>("ecp_acknowledge_alert", {
    ...withId("alert_id", alertId),
    reason,
  });
}

/** `POST /v1/desktop/alerts/{id}/resolve` (§12.6). */
export async function resolveAlert(alertId: string, reason?: string): Promise<EcpAlert> {
  return getDesktopClient().invoke<EcpAlert>("ecp_resolve_alert", {
    ...withId("alert_id", alertId),
    reason,
  });
}

/**
 * `POST /v1/desktop/alerts/{id}/react` — реакция на алерт (§12.6).
 * Деструктивные реакции (`block_operation`, `suspend_mandate`,
 * `require_confirmation`) без `confirm` возвращают `confirmation` (§16.3) —
 * реакция НЕ применена; статус применения несётся в `application`/`result`.
 */
export async function reactAlert(
  alertId: string,
  reaction: EcpAlertReaction,
  options: EcpActionOptions = {},
): Promise<EcpActionResult> {
  const result = await getDesktopClient().invoke<EcpActionResult>("ecp_react_alert", {
    ...withId("alert_id", alertId),
    action: reaction,
    reason: options.reason,
    confirm: options.confirm,
  });
  // Статус применения реакции (§22.2) — в `application`, чтобы общий контур
  // действий показал итог; сырой результат остаётся в `result`.
  if (result.result != null && result.application == null) {
    result.application = {
      status: result.result.status,
      applied: result.result.applied,
      details: result.result.details,
      errors: result.result.errors,
    };
  }
  return result;
}

// --- Watch (§13) ------------------------------------------------------------

/** `GET /v1/desktop/watches` — подписки пользователя (self-scope §13.1). */
export async function listWatches(): Promise<EcpWatch[]> {
  const rows = await getDesktopClient().invoke<EcpWatch[] | null>("ecp_list_watches");
  return rows ?? [];
}

/** `POST /v1/desktop/watches` — создание подписки (§13.2). */
export async function createWatch(draft: EcpWatchDraft): Promise<EcpWatch> {
  return getDesktopClient().invoke<EcpWatch>("ecp_create_watch", { draft });
}

/** `PATCH /v1/desktop/watches/{id}` — частичное обновление (§13.2). */
export async function updateWatch(watchId: string, draft: EcpWatchDraft): Promise<EcpWatch> {
  return getDesktopClient().invoke<EcpWatch>("ecp_update_watch", {
    ...withId("watch_id", watchId),
    draft,
  });
}

/** `DELETE /v1/desktop/watches/{id}` (§13.2). */
export async function deleteWatch(watchId: string): Promise<EcpWatchDeletion> {
  return getDesktopClient().invoke<EcpWatchDeletion>("ecp_delete_watch", withId("watch_id", watchId));
}

// --- Terminal Output (§5.5) -------------------------------------------------

/** `GET /v1/agent/console/{operationID}?project=` — снапшот вывода операции.
 *  null — консоли нет в ядре: честное «нет данных» (§5.5). */
export async function fetchConsoleTail(
  operationId: string,
  project?: string,
): Promise<EcpConsoleTail | null> {
  return getDesktopClient().invoke<EcpConsoleTail | null>("ecp_console_tail", {
    ...withId("operation_id", operationId),
    project,
  });
}
