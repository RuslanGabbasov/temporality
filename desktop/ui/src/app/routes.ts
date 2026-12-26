/**
 * Реестр маршрутов приложения (§19 ТЗ; §20 — репозитории, эпики и тикеты;
 * §21 — рабочие сессии как основная единица работы, docs/worksession-improvments.md).
 *
 * Разработчик за своей машиной мыслит репозиториями, эпиками (сагами) и
 * тикетами, а основная единица его работы — долговременная сессия. Поэтому
 * главная навигация начинается с сессий, а репозитории (§11.2 ТЗ переработки)
 * и личный тайм-трекер менеджера («Мой день», «Календарь») — вторичные
 * поверхности: они доступны, но не задают тон приложению.
 */

import type { MessageKey } from "../i18n";

export type RouteId =
  | "sessions"
  | "activity"
  | "repos"
  | "workspaces"
  | "agents"
  | "artifacts"
  | "inbox"
  | "myday"
  | "calendar"
  | "controlRoom"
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
  // Рабочие сессии — главная страница после запуска (§3.1): рабочие контексты,
  // к которым человек быстро возвращается, а не каталог репозиториев.
  { id: "sessions", titleKey: "nav.sessions", kind: "main", shortcut: "⌘1" },
  // Центр активности (§3.2): глобальная точка управления работой всех
  // агентов и сессий — не вложен в конкретную сессию и доступен отовсюду.
  { id: "activity", titleKey: "nav.activity", kind: "main", shortcut: "⌘2" },
  { id: "agents", titleKey: "nav.agents", kind: "main", shortcut: "⌘3" },
  // Артефакты — собственный раздел (§6): изучение и согласование результатов
  // агентов, а не подраздел Agent Workspace.
  { id: "artifacts", titleKey: "nav.artifacts", kind: "main", shortcut: "⌘4" },
  { id: "inbox", titleKey: "nav.inbox", kind: "main", shortcut: "⌘5" },
  // «Ждут меня» как отдельный раздел убран: это была та же агрегация, что и в
  // центре активности, только с другой группировкой (§13 ТЗ — не дублировать
  // одно состояние в разных местах). Единственный экран очереди — activity.
  // Вторичные поверхности: каталоги и личный тайм-трекер. Репозитории с §11.2
  // переработки — часть контекста работы, а не основная единица навигации.
  { id: "repos", titleKey: "nav.repos", kind: "secondary" },
  // Эпики и тикеты (Team OS): цели проекта ↔ саги и канбан тикетов.
  { id: "workspaces", titleKey: "nav.workspaces", kind: "secondary" },
  { id: "myday", titleKey: "nav.myday", kind: "secondary" },
  { id: "calendar", titleKey: "nav.calendar", kind: "secondary" },
  // Control Room (§8 Execution Control Plane): оперативный обзор исполнений
  // и вмешательство (Live View — внутри раздела, §10).
  { id: "controlRoom", titleKey: "nav.controlRoom", kind: "secondary" },
  // «Дашборд» (Personal Cockpit, §12 старого ТЗ) убран: это была панель
  // мониторинга из всех остальных экранов сразу — 26 виджетов, среди которых
  // «Ожидают тебя» и «Ожидают согласования» показывали один и тот же список
  // запросов. ТЗ переработки §9.1 прямо запрещает строить интерфейс из панелей
  // мониторинга, а §13 — дублировать одно состояние в разных местах.
  // Вторичные поверхности: каталоги и личный тайм-трекер. Репозитории с §11.2
  // Среды исполнения (§13.2): реестр сред и управление доступностью (§3.5).
  { id: "execution", titleKey: "nav.executionEnvs", kind: "secondary" },
  { id: "settings", titleKey: "nav.settings", kind: "secondary" },
];

/** Раздел, который открывается при запуске: человек возвращается к сессиям. */
export const DEFAULT_ROUTE: RouteId = "sessions";
