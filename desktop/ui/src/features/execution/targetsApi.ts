/**
 * Шлюз «Среды исполнения» (§13.2) к Rust Core: реестр сред (§3.1),
 * рабочие области (§2.2), доступность (§3.5) и активные мандаты (§13.4).
 *
 * Команды доходят до HTTP-роутов agent-kernel (`/v1/desktop/execution-targets`,
 * `/v1/desktop/mandates`); см. desktop/src-tauri/src/commands/targets.rs.
 * Секреты через этот шлюз не передаются и не запрашиваются (§3.4).
 */

import { getDesktopClient } from "../../api/client";
import type {
  CreateExecutionTargetCommand,
  CreateExecutionWorkspaceCommand,
  DesktopMandate,
  ExecutionTarget,
  ExecutionTargetDetail,
  ExecutionWorkspace,
  UpdateExecutionTargetCommand,
} from "../../api/types";

/** Идентификаторы аргументов шлюзуются в обеих формах — как принято в ui/api. */
function withId(name: string, id: string): Record<string, unknown> {
  return { [name]: id, [name.replace(/_([a-z])/g, (_, c: string) => c.toUpperCase())]: id };
}

export async function listTargets(): Promise<ExecutionTarget[]> {
  const rows = await getDesktopClient().invoke<ExecutionTarget[] | null>("list_execution_targets");
  return rows ?? [];
}

export async function getTargetDetail(targetId: string): Promise<ExecutionTargetDetail> {
  return getDesktopClient().invoke<ExecutionTargetDetail>("get_execution_target", withId("target_id", targetId));
}

export async function createTarget(cmd: CreateExecutionTargetCommand): Promise<ExecutionTarget> {
  return getDesktopClient().invoke<ExecutionTarget>("create_execution_target", { cmd });
}

export async function updateTarget(cmd: UpdateExecutionTargetCommand): Promise<ExecutionTarget> {
  return getDesktopClient().invoke<ExecutionTarget>("update_execution_target", { cmd });
}

export async function revokeTarget(targetId: string): Promise<ExecutionTarget> {
  return getDesktopClient().invoke<ExecutionTarget>("revoke_execution_target", withId("target_id", targetId));
}

/** Безвозвратное удаление отозванной среды (только для отозванных, §3.5). */
export async function deleteTarget(targetId: string): Promise<void> {
  await getDesktopClient().invoke<void>("delete_execution_target", withId("target_id", targetId));
}

/** Возврат своей машины в строй (§3.5): снимает отзыв узла и восстанавливает среду. */
export async function reinstateWorkstation(): Promise<void> {
  await getDesktopClient().invoke<void>("reinstate_workstation", {});
}

/** Отпечаток host key SSH-сервера (§15.1): проба без аутентификации. */
export async function probeSshHostKey(host: string, port: number): Promise<string> {
  return getDesktopClient().invoke<string>("probe_ssh_host_key", { host, port });
}

export async function createWorkspace(cmd: CreateExecutionWorkspaceCommand): Promise<ExecutionWorkspace> {
  return getDesktopClient().invoke<ExecutionWorkspace>("create_execution_workspace", { cmd });
}

export async function deleteWorkspace(workspaceId: string): Promise<ExecutionWorkspace> {
  return getDesktopClient().invoke<ExecutionWorkspace>("delete_execution_workspace", withId("workspace_id", workspaceId));
}

export async function listMandates(): Promise<DesktopMandate[]> {
  const rows = await getDesktopClient().invoke<DesktopMandate[] | null>("list_execution_mandates");
  return rows ?? [];
}

export async function revokeMandate(mandateId: string): Promise<DesktopMandate> {
  return getDesktopClient().invoke<DesktopMandate>("revoke_execution_mandate", withId("mandate_id", mandateId));
}
