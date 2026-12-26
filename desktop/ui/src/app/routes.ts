/**
 * Реестр маршрутов приложения (§19 ТЗ: основная навигация и дополнительные
 * поверхности; §20 — переупорядочивание под разработчика).
 *
 * Разработчик за своей машиной мыслит репозиториями, эпиками (сагами) и
 * тикетами, а не «проектами и задачами менеджера». Поэтому главная навигация
 * начинается с репозиториев и эпиков с тикетами, а «Мой день» и «Календарь»
 * (личный тайм-трекер менеджера) уходят во вторичные поверхности — они никуда
 * не делись, но больше не задают тон приложению.
 */

import type { MessageKey } from "../i18n";

export type RouteId =
  | "repos"
  | "workspaces"
  | "agents"
  | "artifacts"
  | "waiting"
  | "inbox"
  | "myday"
  | "calendar"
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
  // Репозитории — разводящая страница (§20): папки на машине разработчика,
  // связанные с проектами, и их эпики с тикетами.
  { id: "repos", titleKey: "nav.repos", kind: "main", shortcut: "⌘1" },
  // Эпики и тикеты (Team OS): цели проекта ↔ саги и канбан тикетов.
  { id: "workspaces", titleKey: "nav.workspaces", kind: "main", shortcut: "⌘2" },
  { id: "agents", titleKey: "nav.agents", kind: "main", shortcut: "⌘3" },
  // Артефакты — собственный раздел (§6): изучение и согласование результатов
  // агентов, а не подраздел Agent Workspace.
  { id: "artifacts", titleKey: "nav.artifacts", kind: "main", shortcut: "⌘4" },
  // Waiting for Me — решения пользователя часть ежедневного рабочего контекста.
  { id: "waiting", titleKey: "nav.waiting", kind: "main", shortcut: "⌘5" },
  { id: "inbox", titleKey: "nav.inbox", kind: "main", shortcut: "⌘6" },
  // Control Room (§8 Execution Control Plane): оперативный обзор исполнений
  // и вмешательство (Live View — внутри раздела, §10).
  { id: "controlRoom", titleKey: "nav.controlRoom", kind: "main", shortcut: "⌘7" },
  // Вторичные поверхности: личный тайм-трекер («Мой день», «Календарь») и
  // диагностика исполнения. Нужны под рукой, но не задают тон приложению.
  { id: "myday", titleKey: "nav.myday", kind: "secondary" },
  { id: "calendar", titleKey: "nav.calendar", kind: "secondary" },
  { id: "cockpit", titleKey: "nav.cockpit", kind: "secondary" },
  // Среды исполнения (§13.2): реестр сред и управление доступностью (§3.5).
  { id: "execution", titleKey: "nav.executionEnvs", kind: "secondary" },
  { id: "settings", titleKey: "nav.settings", kind: "secondary" },
];

/** Раздел, который открывается при запуске: разработчик начинает с репозиториев. */
export const DEFAULT_ROUTE: RouteId = "repos";
