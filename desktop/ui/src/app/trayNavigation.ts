/**
 * Контракт трей-меню: оболочка (Rust, `src-tauri/src/tray.rs`) шлёт события,
 * AppShell их слушает и переводит в состояние окна. Ломается он незаметно —
 * кнопка в трее просто молчит, — поэтому имена событий и значения полезных
 * закрепить тестом.
 */

import type { RailArea } from "./SessionRail";

/** Открыть область рейки или настройки поверх рабочего места. */
export const TRAY_NAVIGATE_EVENT = "shell://navigate";

/** Создать сессию и вернуться в рабочее место. */
export const TRAY_NEW_SESSION_EVENT = "shell://new-session";

/** Куда ведёт пункт меню: область рейки или настройки. */
export type TrayNavigateTarget = RailArea | "settings";

/**
 * Разбор полезной нагрузки `shell://navigate`. Чужое значение — не ошибка,
 * а повод ничего не делать: трей может прислать цель, которой у этого
 * клиента ещё нет (обратная совместимость старого установленного приложения).
 */
export function trayNavigateTarget(payload: unknown): TrayNavigateTarget | null {
  if (payload === "attention" || payload === "runs") return payload;
  if (payload === "settings") return "settings";
  return null;
}
