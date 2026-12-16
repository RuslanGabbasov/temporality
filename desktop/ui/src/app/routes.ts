/** Реестр маршрутов приложения (§19 ТЗ: основная навигация и дополнительные поверхности). */

import type { MessageKey } from "../i18n";

export type RouteId =
  | "myday"
  | "calendar"
  | "inbox"
  | "workspaces"
  | "agents"
  | "waiting"
  | "artifacts"
  | "controlRoom"
  | "cockpit"
  | "execution"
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
  // Артефакты — собственный раздел (§6): изучение и согласование результатов
  // агентов, а не подраздел Agent Workspace.
  { id: "artifacts", titleKey: "nav.artifacts", kind: "main", shortcut: "⌘7" },
  // Control Room (§8 Execution Control Plane): оперативный обзор исполнений
  // и вмешательство (Live View — внутри раздела, §10).
  { id: "controlRoom", titleKey: "nav.controlRoom", kind: "main", shortcut: "⌘8" },
  { id: "cockpit", titleKey: "nav.cockpit", kind: "secondary" },
  // Среды исполнения (§13.2): реестр сред и управление доступностью (§3.5).
  { id: "execution", titleKey: "nav.executionEnvs", kind: "secondary" },
  { id: "settings", titleKey: "nav.settings", kind: "secondary" },
];
