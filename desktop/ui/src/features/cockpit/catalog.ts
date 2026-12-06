/**
 * Каталог базовых виджетов Cockpit (§12.2) и шаблоны виджетов-расширений (§11.4).
 */

import type { WidgetCategory, WidgetPosition } from "../../api/types";
import type { ExtensionWidgetConfig } from "./extensionEngine";

export interface WidgetCatalogEntry {
  kind: string;
  category: WidgetCategory;
  title: string;
  description: string;
  size: Pick<WidgetPosition, "w" | "h">;
  refreshSeconds: number;
  /** Шаблон расширения (для category === "extension"). */
  extension?: ExtensionWidgetConfig;
}

const PERSONAL: WidgetCatalogEntry[] = [
  {
    kind: "my_day_summary",
    category: "personal",
    title: "My Day",
    description: "Сводка дня: обязательства, встречи, нагрузка",
    size: { w: 4, h: 2 },
    refreshSeconds: 60,
  },
  {
    kind: "upcoming_meetings",
    category: "personal",
    title: "Ближайшие встречи",
    description: "Расписание встреч на ближайшие дни",
    size: { w: 4, h: 2 },
    refreshSeconds: 120,
  },
  {
    kind: "today_tasks",
    category: "personal",
    title: "Задачи на сегодня",
    description: "Задачи с дедлайном и расписанием на сегодня",
    size: { w: 4, h: 3 },
    refreshSeconds: 60,
  },
  {
    kind: "calendar_overload",
    category: "personal",
    title: "Перегрузка календаря",
    description: "Плотность встреч и риск перегрузки дня",
    size: { w: 3, h: 2 },
    refreshSeconds: 300,
  },
  {
    kind: "reminders",
    category: "personal",
    title: "Напоминания",
    description: "Непрочитанные уведомления высокого приоритета",
    size: { w: 3, h: 2 },
    refreshSeconds: 60,
  },
  {
    kind: "inbox",
    category: "personal",
    title: "Inbox",
    description: "Новые входящие элементы",
    size: { w: 3, h: 2 },
    refreshSeconds: 120,
  },
];

const TEAM: WidgetCatalogEntry[] = [
  {
    kind: "active_workspaces",
    category: "team",
    title: "Активные workspace",
    description: "Рабочие пространства с недавней активностью",
    size: { w: 4, h: 2 },
    refreshSeconds: 300,
  },
  {
    kind: "team_goals",
    category: "team",
    title: "Командные цели",
    description: "Цели workspace и их прогресс",
    size: { w: 4, h: 2 },
    refreshSeconds: 300,
  },
  {
    kind: "blockers",
    category: "team",
    title: "Блокировки",
    description: "Задачи и агенты, заблокированные внешними причинами",
    size: { w: 3, h: 2 },
    refreshSeconds: 120,
  },
  {
    kind: "waiting_on_user",
    category: "team",
    title: "Ожидают тебя",
    description: "Задачи и решения, требующие участия пользователя",
    size: { w: 3, h: 2 },
    refreshSeconds: 60,
  },
  {
    kind: "important_events",
    category: "team",
    title: "Важные командные события",
    description: "Ключевые события календаря на ближайшую неделю",
    size: { w: 4, h: 2 },
    refreshSeconds: 300,
  },
];

const AGENTS: WidgetCatalogEntry[] = [
  {
    kind: "active_agents",
    category: "agents",
    title: "Активные агенты",
    description: "Агенты в работе и их статусы",
    size: { w: 3, h: 2 },
    refreshSeconds: 30,
  },
  {
    kind: "agent_tasks",
    category: "agents",
    title: "Задачи агентов",
    description: "Выполняемые задачи агентов с прогрессом",
    size: { w: 4, h: 3 },
    refreshSeconds: 30,
  },
  {
    kind: "awaiting_approvals",
    category: "agents",
    title: "Ожидают согласования",
    description: "Запросы HITL, ожидающие решения",
    size: { w: 3, h: 2 },
    refreshSeconds: 30,
  },
  {
    kind: "agent_errors",
    category: "agents",
    title: "Ошибки агентов",
    description: "Сорванные и заблокированные задачи агентов",
    size: { w: 3, h: 2 },
    refreshSeconds: 60,
  },
  {
    kind: "agent_budget",
    category: "agents",
    title: "Бюджет",
    description: "Использование бюджета агентами",
    size: { w: 3, h: 2 },
    refreshSeconds: 300,
  },
  {
    kind: "agent_consumption",
    category: "agents",
    title: "Потребление ресурсов",
    description: "Совокупное потребление ресурсов агентами",
    size: { w: 3, h: 2 },
    refreshSeconds: 300,
  },
  {
    kind: "agent_recent_results",
    category: "agents",
    title: "Последние результаты",
    description: "Завершённые задачи агентов",
    size: { w: 4, h: 2 },
    refreshSeconds: 60,
  },
];

const RUNTIME: WidgetCatalogEntry[] = [
  {
    kind: "execution_nodes",
    category: "runtime",
    title: "Local Execution Nodes",
    description: "Состояние подключённых узлов исполнения",
    size: { w: 4, h: 2 },
    refreshSeconds: 30,
  },
  {
    kind: "running_operations",
    category: "runtime",
    title: "Запущенные операции",
    description: "Активные сессии исполнения",
    size: { w: 4, h: 2 },
    refreshSeconds: 30,
  },
  {
    kind: "docker_containers",
    category: "runtime",
    title: "Docker-контейнеры",
    description: "Локальные контейнеры среды исполнения",
    size: { w: 3, h: 2 },
    refreshSeconds: 60,
  },
  {
    kind: "local_resources",
    category: "runtime",
    title: "Локальные ресурсы",
    description: "Ресурсы локального узла",
    size: { w: 3, h: 2 },
    refreshSeconds: 60,
  },
  {
    kind: "execution_history",
    category: "runtime",
    title: "История исполнений",
    description: "Последние завершённые сессии",
    size: { w: 4, h: 2 },
    refreshSeconds: 300,
  },
  {
    kind: "network_state",
    category: "runtime",
    title: "Сетевое состояние",
    description: "Соединение с сервером и очередь синхронизации",
    size: { w: 3, h: 2 },
    refreshSeconds: 30,
  },
];

const EXTENSIONS: WidgetCatalogEntry[] = [
  {
    kind: "ext_workload_pulse",
    category: "extension",
    title: "Workload Pulse (расширение)",
    description: "Виджет-расширение: нагрузка дня по задачам (выражения)",
    size: { w: 3, h: 2 },
    refreshSeconds: 60,
    extension: {
      manifest: {
        id: "widgets.workload-pulse",
        version: "1.0.0",
        description: "Сводка нагрузки по задачам",
        requested_permissions: [],
        resource_limits: { max_memory_bytes: 65536, max_cpu_time_ms: 50 },
        enabled: true,
      },
      engine: "expr",
      script: `{
        "open": count(where(tasks, 'status', '!=', 'completed')),
        "estimate_hours": sum(tasks, 'estimate') / 60,
        "label": open > 5 ? 'overloaded' : 'ok'
      }`,
    },
  },
  {
    kind: "ext_team_load",
    category: "extension",
    title: "Team Load (расширение)",
    description: "Виджет-расширение: нагрузка команды, запрашивает metrics:compute",
    size: { w: 3, h: 2 },
    refreshSeconds: 120,
    extension: {
      manifest: {
        id: "widgets.team-load",
        version: "1.0.0",
        description: "Агрегированная нагрузка команды",
        requested_permissions: ["metrics:compute"],
        resource_limits: { max_memory_bytes: 65536, max_cpu_time_ms: 50 },
        enabled: true,
      },
      engine: "expr",
      script: `{
        "active": count(where(agent_tasks, 'status', '==', 'running')),
        "waiting": count(where(agent_tasks, 'status', '==', 'waiting')),
        "load": count(agent_tasks)
      }`,
    },
  },
];

export const WIDGET_CATALOG: WidgetCatalogEntry[] = [
  ...PERSONAL,
  ...TEAM,
  ...AGENTS,
  ...RUNTIME,
  ...EXTENSIONS,
];

export function catalogEntry(kind: string): WidgetCatalogEntry | undefined {
  return WIDGET_CATALOG.find((entry) => entry.kind === kind);
}

/** Стабильный локальный идентификатор виджета по типу. */
export function widgetIdFor(kind: string): string {
  return `widget/${kind}`;
}

export const CATEGORY_LABELS: Record<WidgetCategory, string> = {
  personal: "Personal",
  team: "Team",
  agents: "Agents",
  runtime: "Runtime",
  extension: "Расширения",
};
