/** Реестр маршрутов приложения (§19 ТЗ: основная навигация и дополнительные поверхности). */

import type { MessageKey } from "../i18n";

export type RouteId =
  | "myday"
  | "calendar"
  | "inbox"
  | "workspaces"
  | "agents"
  | "waiting"
  | "cockpit"
  | "execution"
  | "settings";

export interface RouteDef {
  id: RouteId;
  /** Ключ локализации заголовка раздела (nav.*); рендерится через t(). */
  titleKey: MessageKey;
  /** Основная навигация (sidebar) или дополнительная поверхность. */
  kind: "main" | "secondary";
  /** Маршрут открывается в боковой панели (Execution Panel). */
  panel?: boolean;
  /** Подсказка горячей клавиши (§18.4). */
  shortcut?: string;
}

export const ROUTES: RouteDef[] = [
  { id: "myday", titleKey: "nav.myday", kind: "main", shortcut: "⌘1" },
  { id: "calendar", titleKey: "nav.calendar", kind: "main", shortcut: "⌘2" },
  { id: "inbox", titleKey: "nav.inbox", kind: "main", shortcut: "⌘3" },
  { id: "workspaces", titleKey: "nav.workspaces", kind: "main", shortcut: "⌘4" },
  { id: "agents", titleKey: "nav.agents", kind: "main", shortcut: "⌘5" },
  { id: "waiting", titleKey: "nav.waiting", kind: "secondary" },
  { id: "cockpit", titleKey: "nav.cockpit", kind: "secondary" },
  { id: "execution", titleKey: "nav.execution", kind: "secondary", panel: true },
  { id: "settings", titleKey: "nav.settings", kind: "secondary" },
];
