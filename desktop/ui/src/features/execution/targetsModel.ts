/**
 * Модель экрана «Среды исполнения» (§13.2): отображение состояний реестра,
 * поиск своей workstation-среды (§13.1) и работа с активными мандатами (§13.4).
 * Только чистая логика — без транспорта и React.
 */

import type { BadgeTone } from "../../design";
import type { MessageKey } from "../../i18n";
import type {
  CreateExecutionTargetCommand,
  DesktopMandate,
  ExecutionTarget,
  ExecutionTargetDetail,
  ExecutionTargetType,
  ExecutionWorkspace,
  MandateScopeRef,
  TargetConnectionState,
  TargetTrustLevel,
  UpdateExecutionTargetCommand,
} from "../../api/types";

/** Тон бейджа состояния доступности (§3.3). Состояние ≠ авторизация. */
export function connectionTone(state: TargetConnectionState): BadgeTone {
  switch (state) {
    case "online":
      return "success";
    case "unavailable":
      return "warning";
    case "revoked":
      return "danger";
    case "offline":
    case "disabled":
    default:
      return "neutral";
  }
}

export function connectionLabelKey(state: TargetConnectionState): MessageKey {
  return `execenv.state.${state}` as MessageKey;
}

export function typeLabelKey(type: ExecutionTargetType): MessageKey {
  return `execenv.type.${type}` as MessageKey;
}

export function trustTone(trust: TargetTrustLevel): BadgeTone {
  switch (trust) {
    case "trusted":
      return "success";
    case "untrusted":
      return "danger";
    default:
      return "neutral";
  }
}

export function trustLabelKey(trust: TargetTrustLevel): MessageKey {
  return `execenv.trust.${trust}` as MessageKey;
}

export function workspaceKindKey(kind: ExecutionWorkspace["kind"]): MessageKey {
  return `execenv.workspaceKind.${kind}` as MessageKey;
}

/** Известные области действия мандата (§2.3) → ключ локализации. */
const SCOPE_KEYS: Record<string, MessageKey> = {
  agent: "execenv.scope.agent",
  task: "execenv.scope.task",
  saga: "execenv.scope.saga",
  workspace: "execenv.scope.workspace",
  node: "execenv.scope.node",
  tool_request: "execenv.scope.tool_request",
  human_request: "execenv.scope.human_request",
};

export function scopeKindKey(kind: string): MessageKey | null {
  return SCOPE_KEYS[kind] ?? null;
}

/** Идентификатор области действия ({kind, task_id?, node_id?, ...}). */
export function scopeRefId(scope: MandateScopeRef): string {
  return (
    scope.agent_id ??
    scope.task_id ??
    scope.saga_id ??
    scope.workspace_id ??
    scope.node_id ??
    ""
  );
}

/**
 * Своя workstation-среда (§13.1): строка реестра типа workstation с привязкой
 * к desktop-узлу (id вида `ws-<nodeID>`).
 */
export function findWorkstationTarget(targets: ExecutionTarget[]): ExecutionTarget | undefined {
  return targets.find((target) => target.type === "workstation" && target.node_id !== undefined && target.node_id !== "");
}

/** Регистрация отозвана (§3.5): карточка показывается disabled. */
export function isRevoked(target: ExecutionTarget): boolean {
  return target.revoked_at !== undefined && target.revoked_at !== "";
}

/** Команда доступности (§3.5): paused|enabled — тот же флаг, что enabled. */
export function availabilityUpdate(target: ExecutionTarget, enable: boolean): UpdateExecutionTargetCommand {
  return { target_id: target.id, availability: enable ? "enabled" : "paused" };
}

/**
 * Мандат относится к среде, если его область ссылается на её узел или одну из
 * её рабочих областей. Иная привязка API не раскрывается (§13.4).
 */
export function mandateRelatedToTarget(
  mandate: DesktopMandate,
  target: ExecutionTarget,
  workspaces: ExecutionWorkspace[],
): boolean {
  const scope = mandate.scope ?? { kind: "" };
  if (scope.node_id !== undefined && scope.node_id !== "" && scope.node_id === target.node_id) {
    return true;
  }
  if (scope.workspace_id !== undefined && scope.workspace_id !== "") {
    return workspaces.some((workspace) => workspace.id === scope.workspace_id);
  }
  return false;
}

/** Краткая сводка ограничений мандата: ключи и размеры списков. */
export function limitsSummary(limits: Record<string, unknown>): string {
  const parts: string[] = [];
  for (const [key, value] of Object.entries(limits ?? {})) {
    if (Array.isArray(value)) {
      parts.push(`${key} (${value.length})`);
    } else if (value !== null && typeof value === "object") {
      parts.push(`${key} (…)`);
    } else {
      parts.push(`${key}: ${String(value)}`);
    }
  }
  return parts.join(" · ");
}

/** Короткий вид идентификатора для таблицы (полный — в title). */
export function shortId(id: string): string {
  return id.length <= 16 ? id : `${id.slice(0, 12)}…`;
}

/** Время последней активности (§3.4); пустое значение — прочерк. */
export function formatLastSeen(iso: string | undefined | null): string {
  if (iso === undefined || iso === null || iso === "") {
    return "—";
  }
  const date = new Date(iso);
  return Number.isNaN(date.getTime()) ? iso : date.toLocaleString();
}

/** SSH-параметры подключения для Settings рабочей области (§3.4). Секретов нет. */
export interface SshConnectionDraft {
  host: string;
  port: string;
  user: string;
  credential_ref: string;
  host_key_fingerprint: string;
}

export const emptySshDraft: SshConnectionDraft = {
  host: "",
  port: "",
  user: "",
  credential_ref: "",
  host_key_fingerprint: "",
};

/** Сборка Settings из ssh-черновика: пустые значения не передаются. */
export function sshSettings(draft: SshConnectionDraft): Record<string, unknown> | undefined {
  const settings: Record<string, unknown> = {};
  for (const [key, value] of Object.entries(draft)) {
    const text = value.trim();
    if (text !== "") {
      settings[key] = text;
    }
  }
  return Object.keys(settings).length > 0 ? settings : undefined;
}

/** Черновик формы регистрации среды (§3.1). */
export interface TargetCreateDraft {
  name: string;
  type: ExecutionTargetType;
  adapter: string;
  trust: TargetTrustLevel;
  ssh: SshConnectionDraft;
}

/** Команда регистрации из черновика; пустое имя — null (§3.1). */
export function buildCreateTargetCommand(draft: TargetCreateDraft): CreateExecutionTargetCommand | null {
  const name = draft.name.trim();
  if (name === "") {
    return null;
  }
  const settings = draft.adapter === "ssh" ? sshSettings(draft.ssh) : undefined;
  return {
    name,
    type: draft.type,
    adapter: draft.adapter,
    trust_level: draft.trust,
    ...(settings !== undefined ? { settings } : {}),
  };
}

/** Карточка среды в списке (§13.2) — данные для рендера без транспорта. */
export function targetSubtitle(detail: ExecutionTargetDetail): string {
  const parts = [detail.target.adapter];
  if (detail.target.node_id) {
    parts.push(detail.target.node_id);
  }
  return parts.join(" · ");
}
