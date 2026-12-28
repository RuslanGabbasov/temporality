/**
 * Среды исполнения в разговоре (§7.3 ТЗ next-ux-refactoring2).
 *
 * «Чтобы я прямо в чате мог сказать: вот эту задачу выполни в своей песочнице
 * на сервере, а эту иди на стенд такой-то, а если не указано — на моём
 * локальном ноуте».
 *
 * Выбор не выдумывается и не применяется силой интерфейса: упоминание
 * `@env:<имя>` попадает в сообщение, ядро превращает его в указание агенту, а
 * доступ и полномочия по-прежнему решает мандатный контур ядра (§7.4 «не
 * ослабляй существующие ограничения безопасности»). Здесь только список того,
 * что можно назвать: своя машина, серверная песочница и цели из реестра.
 */

import type { ExecutionTarget } from "../../api/types";
import { listTargets } from "../environment/targetsApi";

export interface SurfaceOption {
  /** Что подставится в текст после `@env:`. */
  value: string;
  label: string;
  sub: string;
  /** Своя машина и песочница предлагаются всегда, цели — из реестра. */
  kind: "local" | "sandbox" | "target";
  online?: boolean;
}

/** Своя машина — то, что человек имеет в виду по умолчанию. */
export const LOCAL_SURFACE = "local";
/** Серверная песочница ядра. */
export const SANDBOX_SURFACE = "sandbox";

/**
 * Что можно назвать в `@env:`. Локальная машина и серверная песочница идут
 * первыми: это два случая, которые человек называет чаще всего, и оба не
 * требуют настройки.
 */
export function baseSurfaces(labels: { local: string; localHint: string; sandbox: string; sandboxHint: string }): SurfaceOption[] {
  return [
    { value: LOCAL_SURFACE, label: labels.local, sub: labels.localHint, kind: "local", online: true },
    { value: SANDBOX_SURFACE, label: labels.sandbox, sub: labels.sandboxHint, kind: "sandbox", online: true },
  ];
}

/** Цели из реестра: стенды, серверы, контейнеры — то, что человек завёл сам. */
export function targetSurfaces(targets: ExecutionTarget[]): SurfaceOption[] {
  return targets
    .filter((target) => target.enabled && target.revoked_at === undefined)
    .map((target) => ({
      value: target.id,
      label: target.name,
      sub: target.connection_state,
      kind: "target" as const,
      online: target.connection_state === "online",
    }));
}

/** Доступные сейчас среды. Реестр недоступен — остаются свои две. */
export async function loadSurfaces(labels: {
  local: string;
  localHint: string;
  sandbox: string;
  sandboxHint: string;
}): Promise<SurfaceOption[]> {
  const base = baseSurfaces(labels);
  try {
    return [...base, ...targetSurfaces(await listTargets())];
  } catch {
    return base;
  }
}

/** Имя среды в тексте сообщения, если человек его уже назвал. */
export function surfaceMentioned(text: string): string | undefined {
  const match = /@env:([A-Za-z0-9][A-Za-z0-9._-]*)/i.exec(text);
  return match?.[1];
}
