/**
 * Роль окна (многооконность рабочего места, ТЗ multi-window.md): главное
 * приложение, согласование артефакта, браузер хранилища, трасса Agent Run,
 * рабочее место сессии или окно наблюдения — все живут одним фронтендом, а
 * свою роль окно узнаёт по Tauri-label (`review-<артефакт>`, `run-<ран>`,
 * `session-<сессия>`, `storage`, `monitor`).
 *
 * Параметры роли (какая сущность, какой таб) приходят payload-ом из Rust
 * (`get_window_payload`): label окна ограничен по символам и путь файла в нём
 * не передать. Вне Tauri (тесты, vite-дев без оболочки) роль всегда «главное
 * приложение».
 */

import type { WorkspaceTab } from "../features/workspace/model";

export type WindowRoute =
  | { kind: "main" }
  | ({ kind: "review"; artifactId: string } & Partial<Pick<WindowPayload, "title">>)
  | ({ kind: "storage" } & Partial<StorageRouteParams>)
  | { kind: "run"; runId: string; title?: string }
  | { kind: "session"; sessionId: string; tab?: WorkspaceTab; dialogId?: string }
  | { kind: "monitor" };

/** Payload окна (Rust → get_window_payload, commands/windows.rs). */
export interface WindowPayload {
  kind: "review" | "storage" | "run" | "session" | "monitor";
  artifactId?: string;
  entityId?: string;
  title?: string | null;
  tab?: string | null;
  dialogId?: string | null;
  project?: string | null;
  area?: string | null;
  path?: string | null;
}

export interface StorageRouteParams {
  project?: string;
  area?: "workspace" | "cache";
  path?: string;
}

/** Метка текущего окна; вне Tauri — «main». */
export function currentWindowLabel(): string {
  try {
    // @tauri-apps/api/window тянет за собой internals — импорт динамический,
    // чтобы vite-дев без оболочки не падал на отсутствии __TAURI_INTERNALS__.
    const internals = (globalThis as { __TAURI_INTERNALS__?: { metadata?: { currentWindow?: { label?: string } } } })
      .__TAURI_INTERNALS__;
    return internals?.metadata?.currentWindow?.label ?? "main";
  } catch {
    return "main";
  }
}

/**
 * Роль окна по метке и payload. Метка — источник истины о роли: payload
 * обновляется при каждом открытии окна, метка живёт столько же, сколько окно.
 * Для намеренных дублей (`force_new`, §4.6 ТЗ) метка получает суффикс `-2`,
 * поэтому сущность читается из payload, а из метки — только как фолбэк.
 */
export function parseWindowRoute(label: string, payload: WindowPayload | null): WindowRoute {
  if (label === "storage") {
    return {
      kind: "storage",
      project: payload?.project ?? undefined,
      area: normalizeArea(payload?.area),
      path: payload?.path ?? undefined,
    };
  }
  if (label === "monitor") {
    return { kind: "monitor" };
  }
  if (label.startsWith("review-")) {
    const artifactId = payload?.artifactId ?? label.slice("review-".length);
    return { kind: "review", artifactId, title: payload?.title ?? undefined };
  }
  if (label.startsWith("run-")) {
    const runId = payload?.kind === "run" && payload.entityId ? payload.entityId : label.slice("run-".length);
    return { kind: "run", runId, title: payload?.title ?? undefined };
  }
  if (label.startsWith("session-")) {
    const sessionId =
      payload?.kind === "session" && payload.entityId ? payload.entityId : label.slice("session-".length);
    return {
      kind: "session",
      sessionId,
      tab: parseWorkspaceTab(payload?.tab),
      dialogId: payload?.dialogId ?? undefined,
    };
  }
  return { kind: "main" };
}

function parseWorkspaceTab(tab: string | null | undefined): WorkspaceTab | undefined {
  return tab === "overview" || tab === "dialog" || tab === "changes" || tab === "terminals" ? tab : undefined;
}

function normalizeArea(area: string | null | undefined): "workspace" | "cache" | undefined {
  return area === "workspace" || area === "cache" ? area : undefined;
}

/** Итоговая роль этого окна: label из Tauri + payload из ядра. */
export async function resolveWindowRoute(): Promise<WindowRoute> {
  const label = currentWindowLabel();
  if (label === "main") return { kind: "main" };
  try {
    const { getDesktopClient } = await import("../api/client");
    const payload = await getDesktopClient().invoke<WindowPayload | null>("get_window_payload", { label });
    return parseWindowRoute(label, payload ?? null);
  } catch {
    // Payload мог не доехать (ранний запуск, mock-режим) — роль известна
    // уже по метке, параметры подставит сам экран.
    return parseWindowRoute(label, null);
  }
}
