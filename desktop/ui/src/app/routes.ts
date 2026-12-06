/** Реестр маршрутов приложения (§19 ТЗ: основная навигация и дополнительные поверхности). */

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
  title: string;
  /** Основная навигация (sidebar) или дополнительная поверхность. */
  kind: "main" | "secondary";
  /** Маршрут открывается в боковой панели (Execution Panel). */
  panel?: boolean;
  /** Подсказка горячей клавиши (§18.4). */
  shortcut?: string;
}

export const ROUTES: RouteDef[] = [
  { id: "myday", title: "My Day", kind: "main", shortcut: "⌘1" },
  { id: "calendar", title: "Calendar", kind: "main", shortcut: "⌘2" },
  { id: "inbox", title: "Inbox", kind: "main", shortcut: "⌘3" },
  { id: "workspaces", title: "Workspaces", kind: "main", shortcut: "⌘4" },
  { id: "agents", title: "Agents", kind: "main", shortcut: "⌘5" },
  { id: "waiting", title: "Waiting for Me", kind: "secondary" },
  { id: "cockpit", title: "Cockpit", kind: "secondary" },
  { id: "execution", title: "Execution", kind: "secondary", panel: true },
  { id: "settings", title: "Settings", kind: "secondary" },
];
