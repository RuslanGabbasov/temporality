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
  | "settings";

export interface RouteDef {
  id: RouteId;
  /** Ключ локализации заголовка раздела (nav.*); рендерится через t(). */
  titleKey: MessageKey;
  /** Основная навигация (sidebar) или дополнительная поверхность. */
  kind: "main" | "secondary";
  /** Подсказка горячей клавиши (§18.4). */
  shortcut?: string;
}

export const ROUTES: RouteDef[] = [
  { id: "myday", titleKey: "nav.myday", kind: "main", shortcut: "⌘1" },
  { id: "calendar", titleKey: "nav.calendar", kind: "main", shortcut: "⌘2" },
  { id: "inbox", titleKey: "nav.inbox", kind: "main", shortcut: "⌘3" },
  { id: "workspaces", titleKey: "nav.workspaces", kind: "main", shortcut: "⌘4" },
  { id: "agents", titleKey: "nav.agents", kind: "main", shortcut: "⌘5" },
  // Waiting for Me — основной раздел (§3.1): решения пользователя — часть
  // ежедневного рабочего контекста, а не вторичная поверхность.
  { id: "waiting", titleKey: "nav.waiting", kind: "main", shortcut: "⌘6" },
  { id: "cockpit", titleKey: "nav.cockpit", kind: "secondary" },
  { id: "settings", titleKey: "nav.settings", kind: "secondary" },
];
