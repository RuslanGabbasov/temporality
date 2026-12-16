/**
 * Шлюз Execution Control Plane (docs/execution-control-plane.md §6–§11) к
 * Rust Core: Control Room (§8), Runtime Control (§7), вмешательства (§6),
 * события исполнения (§4), операции (§5.3) и консоль операции (§5.5).
 *
 * Команды идут в agent-kernel (`/v1/desktop/control-room`, `/v1/desktop/runs/*`,
 * `/v1/desktop/interventions`, `/v1/desktop/execution-events`,
 * `/v1/agent/console/*`); см. desktop/src-tauri/src/commands/ecp.rs.
 *
 * Управляющие действия без `confirm` могут вернуть `confirmation` —
 * 409 `confirmation_required` (§16.3): действие НЕ выполнено, UI показывает
 * анонс затрагиваемых объектов (§9.5) и повторяет запрос с `confirm: true`.
 */

import { getDesktopClient } from "./client";
import type {
  EcpActionResult,
  EcpConsoleTail,
  EcpControlRoom,
  EcpEventsPage,
  EcpIntervention,
  EcpInterventionDraft,
  EcpOperationReport,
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
