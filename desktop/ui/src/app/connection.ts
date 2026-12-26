/**
 * Состояние подключения Desktop ↔ Server (§16.3): индикатор offline,
 * счётчики offline-очереди и кэша для Settings и Sidebar.
 */

import { useCallback, useEffect, useRef, useState } from "react";

import type { DiagnosticsSnapshot } from "../api/types";
import { t } from "../i18n";
import { getDesktopClient } from "../api/client";

export interface ConnectionStatus extends DiagnosticsSnapshot {
  /** Сущностей в локальном кэше (доп. поле Core; может отсутствовать). */
  cached_entities?: number;
}

export type ConnectionPhase = "connecting" | "connected" | "offline" | "degraded";

export interface ConnectionView {
  phase: ConnectionPhase;
  label: string;
  tone: "success" | "warning" | "danger" | "neutral";
  queuedMutations: number;
  reconnectAttempts: number;
  lastEventAt?: string;
  protocolVersion: string;
  cachedEntities?: number;
  /** Изменения, которые сервер отверг: повтор не поможет, их надо показать. */
  rejectedMutations: number;
  /** Причина последнего отказа от сервера. */
  syncError?: string;
}

export function deriveConnectionView(
  status: ConnectionStatus | null,
  unreachable: boolean,
): ConnectionView {
  const base: ConnectionView = {
    phase: "connecting",
    label: t("connection.connecting"),
    tone: "neutral",
    queuedMutations: 0,
    reconnectAttempts: 0,
    protocolVersion: "temporality.desktop/1",
    rejectedMutations: 0,
  };

  if (unreachable) {
    return { ...base, phase: "offline", label: t("connection.offline"), tone: "danger" };
  }
  if (!status) return base;

  const state = status.connection_state;
  let phase: ConnectionPhase;
  let label: string;
  let tone: ConnectionView["tone"];

  if (state === "connected") {
    // Отвергнутые сервером изменения важнее очереди: их повтор не исправит,
    // и молчать о них нельзя — правка пользователя иначе просто исчезла.
    if ((status.rejected_mutations ?? 0) > 0) {
      phase = "degraded";
      label = t("connection.syncRejected", { count: status.rejected_mutations ?? 0 });
      tone = "danger";
    } else if (status.queued_mutations > 0) {
      phase = "degraded";
      label = t("connection.syncPending", { count: status.queued_mutations });
      tone = "warning";
    } else {
      phase = "connected";
      label = t("connection.connected");
      tone = "success";
    }
  } else if (state === "connecting" || state === "reconnecting" || state === "starting") {
    phase = "connecting";
    label = state === "reconnecting" ? t("connection.reconnecting") : t("connection.connecting");
    tone = "neutral";
  } else {
    phase = "offline";
    label = t("connection.offline");
    tone = "danger";
  }

  return {
    phase,
    label,
    tone,
    queuedMutations: status.queued_mutations,
    reconnectAttempts: status.reconnect_attempts,
    lastEventAt: status.last_event_at,
    protocolVersion: status.protocol_version,
    cachedEntities: status.cached_entities,
    rejectedMutations: status.rejected_mutations ?? 0,
    syncError: status.sync_error,
  };
}

export interface UseConnectionStatusResult {
  status: ConnectionStatus | null;
  unreachable: boolean;
  view: ConnectionView;
  refresh: () => Promise<void>;
}

/** Пока состояние не подтверждено «connected» — перепроверяем часто (§16.3). */
const RETRY_MS = 3_000;

/** Опрос состояния подключения + обновление при событиях протокола. */
export function useConnectionStatus(pollMs = 15_000): UseConnectionStatusResult {
  const [status, setStatus] = useState<ConnectionStatus | null>(null);
  const [unreachable, setUnreachable] = useState(false);
  const degraded = unreachable || (status !== null && status.connection_state !== "connected");
  const degradedRef = useRef(degraded);
  degradedRef.current = degraded;

  const refresh = useCallback(async () => {
    try {
      const next = await getDesktopClient().invoke<ConnectionStatus>("get_connection_status");
      setStatus(next);
      setUnreachable(false);
    } catch {
      setUnreachable(true);
    }
  }, []);

  useEffect(() => {
    void refresh();
    let timer: number | undefined;
    const schedule = (): void => {
      timer = globalThis.setTimeout(() => {
        void refresh().finally(schedule);
      }, degradedRef.current ? RETRY_MS : pollMs);
    };
    schedule();
    const unsubscribe = getDesktopClient().subscribe((msg) => {
      if (msg.type === "error" || msg.type === "pong" || msg.type === "hello_ack") void refresh();
    });
    return () => {
      if (timer !== undefined) globalThis.clearTimeout(timer);
      unsubscribe();
    };
  }, [pollMs, refresh]);

  return {
    status,
    unreachable,
    view: deriveConnectionView(status, unreachable),
    refresh,
  };
}
