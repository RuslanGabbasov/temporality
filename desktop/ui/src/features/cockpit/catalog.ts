/**
 * Каталог базовых виджетов Cockpit (§12.2) и шаблоны виджетов-расширений (§11.4).
 */

import type { WidgetCategory, WidgetPosition } from "../../api/types";
import type { ExtensionWidgetConfig } from "./extensionEngine";
import type { MessageKey } from "../../i18n";

export interface WidgetCatalogEntry {
  kind: string;
  category: WidgetCategory;
  titleKey: MessageKey;
  descriptionKey: MessageKey;
  size: Pick<WidgetPosition, "w" | "h">;
  refreshSeconds: number;
  /** Шаблон расширения (для category === "extension"). */
  extension?: ExtensionWidgetConfig;
}

const PERSONAL: WidgetCatalogEntry[] = [
  {
    kind: "my_day_summary",
    category: "personal",
    titleKey: "cockpit.widget.myDay.title",
    descriptionKey: "cockpit.widget.myDay.desc",
    size: { w: 4, h: 2 },
    refreshSeconds: 60,
  },
  {
    kind: "upcoming_meetings",
    category: "personal",
    titleKey: "cockpit.widget.upcomingMeetings.title",
    descriptionKey: "cockpit.widget.upcomingMeetings.desc",
    size: { w: 4, h: 2 },
    refreshSeconds: 120,
  },
  {
    kind: "today_tasks",
    category: "personal",
    titleKey: "cockpit.widget.todayTasks.title",
    descriptionKey: "cockpit.widget.todayTasks.desc",
    size: { w: 4, h: 3 },
    refreshSeconds: 60,
  },
  {
    kind: "calendar_overload",
    category: "personal",
    titleKey: "cockpit.widget.calendarOverload.title",
    descriptionKey: "cockpit.widget.calendarOverload.desc",
    size: { w: 3, h: 2 },
    refreshSeconds: 300,
  },
  {
    kind: "reminders",
    category: "personal",
    titleKey: "cockpit.widget.reminders.title",
    descriptionKey: "cockpit.widget.reminders.desc",
    size: { w: 3, h: 2 },
    refreshSeconds: 60,
  },
  {
    kind: "inbox",
    category: "personal",
    titleKey: "cockpit.widget.inbox.title",
    descriptionKey: "cockpit.widget.inbox.desc",
    size: { w: 3, h: 2 },
    refreshSeconds: 120,
  },
];

const TEAM: WidgetCatalogEntry[] = [
  {
    kind: "active_workspaces",
    category: "team",
    titleKey: "cockpit.widget.activeWorkspaces.title",
    descriptionKey: "cockpit.widget.activeWorkspaces.desc",
    size: { w: 4, h: 2 },
    refreshSeconds: 300,
  },
  {
    kind: "team_goals",
    category: "team",
    titleKey: "cockpit.widget.teamGoals.title",
    descriptionKey: "cockpit.widget.teamGoals.desc",
    size: { w: 4, h: 2 },
    refreshSeconds: 300,
  },
  {
    kind: "blockers",
    category: "team",
    titleKey: "cockpit.widget.blockers.title",
    descriptionKey: "cockpit.widget.blockers.desc",
    size: { w: 3, h: 2 },
    refreshSeconds: 120,
  },
  {
    kind: "waiting_on_user",
    category: "team",
    titleKey: "cockpit.widget.waitingOnUser.title",
    descriptionKey: "cockpit.widget.waitingOnUser.desc",
    size: { w: 3, h: 2 },
    refreshSeconds: 60,
  },
  {
    kind: "important_events",
    category: "team",
    titleKey: "cockpit.widget.importantEvents.title",
    descriptionKey: "cockpit.widget.importantEvents.desc",
    size: { w: 4, h: 2 },
    refreshSeconds: 300,
  },
];

const AGENTS: WidgetCatalogEntry[] = [
  {
    kind: "active_agents",
    category: "agents",
    titleKey: "cockpit.widget.activeAgents.title",
    descriptionKey: "cockpit.widget.activeAgents.desc",
    size: { w: 3, h: 2 },
    refreshSeconds: 30,
  },
  {
    kind: "agent_tasks",
    category: "agents",
    titleKey: "cockpit.widget.agentTasks.title",
    descriptionKey: "cockpit.widget.agentTasks.desc",
    size: { w: 4, h: 3 },
    refreshSeconds: 30,
  },
  {
    kind: "awaiting_approvals",
    category: "agents",
    titleKey: "cockpit.widget.awaitingApprovals.title",
    descriptionKey: "cockpit.widget.awaitingApprovals.desc",
    size: { w: 3, h: 2 },
    refreshSeconds: 30,
  },
  {
    kind: "agent_errors",
    category: "agents",
    titleKey: "cockpit.widget.agentErrors.title",
    descriptionKey: "cockpit.widget.agentErrors.desc",
    size: { w: 3, h: 2 },
    refreshSeconds: 60,
  },
  {
    kind: "agent_budget",
    category: "agents",
    titleKey: "cockpit.widget.agentBudget.title",
    descriptionKey: "cockpit.widget.agentBudget.desc",
    size: { w: 3, h: 2 },
    refreshSeconds: 300,
  },
  {
    kind: "agent_consumption",
    category: "agents",
    titleKey: "cockpit.widget.agentConsumption.title",
    descriptionKey: "cockpit.widget.agentConsumption.desc",
    size: { w: 3, h: 2 },
    refreshSeconds: 300,
  },
  {
    kind: "agent_recent_results",
    category: "agents",
    titleKey: "cockpit.widget.agentRecentResults.title",
    descriptionKey: "cockpit.widget.agentRecentResults.desc",
    size: { w: 4, h: 2 },
    refreshSeconds: 60,
  },
];

const RUNTIME: WidgetCatalogEntry[] = [
  {
    kind: "execution_nodes",
    category: "runtime",
    titleKey: "cockpit.widget.executionNodes.title",
    descriptionKey: "cockpit.widget.executionNodes.desc",
    size: { w: 4, h: 2 },
    refreshSeconds: 30,
  },
  {
    kind: "running_operations",
    category: "runtime",
    titleKey: "cockpit.widget.runningOperations.title",
    descriptionKey: "cockpit.widget.runningOperations.desc",
    size: { w: 4, h: 2 },
    refreshSeconds: 30,
  },
  {
    kind: "docker_containers",
    category: "runtime",
    titleKey: "cockpit.widget.dockerContainers.title",
    descriptionKey: "cockpit.widget.dockerContainers.desc",
    size: { w: 3, h: 2 },
    refreshSeconds: 60,
  },
  {
    kind: "local_resources",
    category: "runtime",
    titleKey: "cockpit.widget.localResources.title",
    descriptionKey: "cockpit.widget.localResources.desc",
    size: { w: 3, h: 2 },
    refreshSeconds: 60,
  },
  {
    kind: "execution_history",
    category: "runtime",
    titleKey: "cockpit.widget.executionHistory.title",
    descriptionKey: "cockpit.widget.executionHistory.desc",
    size: { w: 4, h: 2 },
    refreshSeconds: 300,
  },
  {
    kind: "network_state",
    category: "runtime",
    titleKey: "cockpit.widget.networkState.title",
    descriptionKey: "cockpit.widget.networkState.desc",
    size: { w: 3, h: 2 },
    refreshSeconds: 30,
  },
];

const EXTENSIONS: WidgetCatalogEntry[] = [
  {
    kind: "ext_workload_pulse",
    category: "extension",
    titleKey: "cockpit.widget.extWorkloadPulse.title",
    descriptionKey: "cockpit.widget.extWorkloadPulse.desc",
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
    titleKey: "cockpit.widget.extTeamLoad.title",
    descriptionKey: "cockpit.widget.extTeamLoad.desc",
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

export const CATEGORY_LABELS: Record<WidgetCategory, MessageKey> = {
  personal: "cockpit.cat.personal",
  team: "cockpit.cat.team",
  agents: "cockpit.cat.agents",
  runtime: "cockpit.cat.runtime",
  extension: "cockpit.cat.extension",
};
