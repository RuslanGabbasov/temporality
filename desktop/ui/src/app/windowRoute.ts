/**
 * Роль окна (многооконность рабочего места): главное приложение, согласование
 * артефакта или браузер хранилища — все живут одним фронтендом, а свою роль
 * окно узнаёт по Tauri-label (`review-<артефакт>`, `storage`).
 *
 * Параметры роли (какой артефакт, какое место хранилища) приходят payload-ом
 * из Rust (`get_window_payload`): label окна ограничен по символам и путь
 * файла в нём не передать. Вне Tauri (тесты, vite-дев без оболочки) роль
 * всегда «главное приложение».
 */

export type WindowRoute =
  | { kind: "main" }
  | ({ kind: "review"; artifactId: string } & Partial<Pick<WindowPayload, "title">>)
  | ({ kind: "storage" } & Partial<StorageRouteParams>);

/** Payload окна согласования (Rust → get_window_payload). */
export interface WindowPayload {
  kind: "review" | "storage";
  artifactId?: string;
  title?: string;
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
  if (label.startsWith("review-")) {
    const artifactId = payload?.artifactId ?? label.slice("review-".length);
    return { kind: "review", artifactId, title: payload?.title };
  }
  return { kind: "main" };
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
