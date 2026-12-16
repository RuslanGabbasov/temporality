/**
 * Модель Watch (docs/execution-control-plane.md §13.1–§13.2): черновик формы,
 * валидация и построение тела POST/PATCH. PATCH — частичный: `undefined` —
 * поле не меняется, `clear_expires_at` снимает срок действия. Чистые функции —
 * UI только рисует.
 */

import type { MessageKey } from "../../i18n";
import type { EcpWatch, EcpWatchDraft } from "../../api/ecpTypes";

/** Области подписки (§13.1). */
export const WATCH_SCOPE_TYPES = [
  "run",
  "target",
  "workspace",
  "mandate",
  "event_type",
  "risk",
] as const;

/** Каналы доставки (§13.4). */
export const WATCH_CHANNELS = ["in_app", "matrix", "desktop"] as const;

/** Режимы агрегации (§13.2). */
export const WATCH_AGGREGATIONS = ["immediate", "digest"] as const;

/** Минимальная важность (§12.2). */
export const WATCH_SEVERITIES = ["informational", "attention", "critical"] as const;

export const SCOPE_KEYS: Record<string, MessageKey> = {
  run: "ecp.watch.scope.run",
  target: "ecp.watch.scope.target",
  workspace: "ecp.watch.scope.workspace",
  mandate: "ecp.watch.scope.mandate",
  event_type: "ecp.watch.scope.event_type",
  risk: "ecp.watch.scope.risk",
};

export const CHANNEL_KEYS: Record<string, MessageKey> = {
  in_app: "ecp.watch.channel.in_app",
  matrix: "ecp.watch.channel.matrix",
  desktop: "ecp.watch.channel.desktop",
};

export const AGGREGATION_KEYS: Record<string, MessageKey> = {
  immediate: "ecp.watch.aggregation.immediate",
  digest: "ecp.watch.aggregation.digest",
};

export const SEVERITY_KEYS: Record<string, MessageKey> = {
  informational: "ecp.alerts.severity.informational",
  attention: "ecp.alerts.severity.attention",
  critical: "ecp.alerts.severity.critical",
};

/** Области, требующие идентификатора объекта (валидация ядра §13.2). */
const REF_REQUIRED_SCOPES = new Set(["run", "target", "mandate", "event_type"]);

/** Черновик формы подписки. */
export interface WatchDraft {
  name: string;
  scope_type: string;
  scope_ref: string;
  /** Типы событий одной строкой через запятую (пусто — все). */
  eventTypesText: string;
  min_severity: string;
  channels: string[];
  aggregation: string;
  /** `datetime-local`; пусто — бессрочная подписка. */
  expiresAt: string;
  enabled: boolean;
}

export function emptyWatchDraft(): WatchDraft {
  return {
    name: "",
    scope_type: "target",
    scope_ref: "",
    eventTypesText: "",
    min_severity: "attention",
    channels: ["in_app"],
    aggregation: "immediate",
    expiresAt: "",
    enabled: true,
  };
}

/** Список типов событий ↔ текст формы (§13.2: пусто — все типы). */
export function parseEventTypes(text: string): string[] {
  return text
    .split(",")
    .map((part) => part.trim())
    .filter((part) => part !== "");
}

export function formatEventTypes(types: readonly string[]): string {
  return types.join(", ");
}

/** RFC3339 → значение `datetime-local`; отсутствие срока — пустая строка. */
export function toDatetimeLocal(iso: string | undefined): string {
  if (iso === undefined || iso === "") return "";
  const at = new Date(iso);
  if (Number.isNaN(at.getTime())) return "";
  const pad = (value: number) => String(value).padStart(2, "0");
  return `${at.getFullYear()}-${pad(at.getMonth() + 1)}-${pad(at.getDate())}T${pad(at.getHours())}:${pad(at.getMinutes())}`;
}

/** Значение `datetime-local` → RFC3339; пусто — без срока действия. */
export function toRfc3339(local: string): string {
  if (local === "") return "";
  const at = new Date(local);
  return Number.isNaN(at.getTime()) ? "" : at.toISOString();
}

/** Карточка подписки → черновик формы. */
export function watchToDraft(watch: EcpWatch): WatchDraft {
  return {
    name: watch.name ?? "",
    scope_type: watch.scope_type ?? "target",
    scope_ref: watch.scope_ref ?? "",
    eventTypesText: formatEventTypes(watch.event_types ?? []),
    min_severity: watch.min_severity ?? "informational",
    channels: [...(watch.channels ?? [])],
    aggregation: watch.aggregation ?? "immediate",
    expiresAt: toDatetimeLocal(watch.expires_at),
    enabled: watch.enabled !== false,
  };
}

/** Валидация формы (§13.2): ключ сообщения об ошибке или `null`. */
export function validateWatchDraft(draft: WatchDraft): MessageKey | null {
  if (draft.name.trim() === "") return "ecp.watch.error.name";
  if (REF_REQUIRED_SCOPES.has(draft.scope_type) && draft.scope_ref.trim() === "") {
    return "ecp.watch.error.scopeRef";
  }
  if (draft.channels.length === 0) return "ecp.watch.error.channels";
  return null;
}

/** Тело POST (§13.2): все поля формы, срок — только если задан. */
export function buildCreateDraft(draft: WatchDraft): EcpWatchDraft {
  const created: EcpWatchDraft = {
    name: draft.name.trim(),
    scope_type: draft.scope_type,
    scope_ref: draft.scope_ref.trim(),
    event_types: parseEventTypes(draft.eventTypesText),
    min_severity: draft.min_severity,
    channels: [...draft.channels],
    aggregation: draft.aggregation,
    enabled: draft.enabled,
  };
  const expires = toRfc3339(draft.expiresAt);
  if (expires !== "") created.expires_at = expires;
  return created;
}

function sameInstant(left: string, right: string): boolean {
  const a = Date.parse(left);
  const b = Date.parse(right);
  return (Number.isNaN(a) && Number.isNaN(b)) || a === b;
}

/**
 * Тело PATCH (§13.2): только изменившиеся поля; снятый срок передаётся
 * `clear_expires_at`, неявные `null`-ы не отправляются.
 */
export function buildUpdateDraft(draft: WatchDraft, original: EcpWatch): EcpWatchDraft {
  const updated: EcpWatchDraft = {};
  const name = draft.name.trim();
  if (name !== (original.name ?? "")) updated.name = name;
  if (draft.scope_type !== (original.scope_type ?? "")) updated.scope_type = draft.scope_type;
  const scopeRef = draft.scope_ref.trim();
  if (scopeRef !== (original.scope_ref ?? "")) updated.scope_ref = scopeRef;

  const eventTypes = parseEventTypes(draft.eventTypesText);
  const originalTypes = original.event_types ?? [];
  if (eventTypes.join("\u0000") !== originalTypes.join("\u0000")) {
    updated.event_types = eventTypes;
  }
  if (draft.min_severity !== (original.min_severity ?? "")) {
    updated.min_severity = draft.min_severity;
  }
  const channels = [...draft.channels].sort();
  const originalChannels = [...(original.channels ?? [])].sort();
  if (channels.join("\u0000") !== originalChannels.join("\u0000")) {
    updated.channels = channels;
  }
  if (draft.aggregation !== (original.aggregation ?? "")) updated.aggregation = draft.aggregation;
  if (draft.enabled !== (original.enabled !== false)) updated.enabled = draft.enabled;

  const expires = toRfc3339(draft.expiresAt);
  const originalExpires = original.expires_at ?? "";
  if (expires === "" && originalExpires !== "") {
    updated.clear_expires_at = true;
  } else if (expires !== "" && !sameInstant(expires, originalExpires)) {
    updated.expires_at = expires;
  }
  return updated;
}

/** Срок истёк (§13.2) — подписка не доставляет уведомления. */
export function isExpired(watch: EcpWatch, nowMs: number = Date.now()): boolean {
  const at = Date.parse(watch.expires_at ?? "");
  return !Number.isNaN(at) && at <= nowMs;
}
