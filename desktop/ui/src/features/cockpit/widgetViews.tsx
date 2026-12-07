/**
 * Рендеры тел виджетов Cockpit (§12.2): Personal, Team, Agents, Runtime и
 * виджеты-расширения (ExtensionEngine: config → computed state, §11.4).
 */

import type { ReactNode } from "react";

import type { NotificationPriority, WidgetSpec } from "../../api/types";
import { Badge, EmptyState, formatMinutes, formatPercent, formatTime, isSameDay, startOfDay } from "../../design";
import { PRIORITY_TONE as TASK_PRIORITY_TONE } from "../../shared";
import type { CockpitData } from "./widgetData";
import { t } from "../../i18n";
import {
  evaluateExtensionConfig,
  ExtensionScriptError,
  type ExtensionWidgetConfig,
  type JsonValue,
} from "./extensionEngine";

interface Row {
  key: string;
  title: string;
  meta?: ReactNode;
}

function Stat({ label, value, tone }: { label: string; value: ReactNode; tone?: "danger" | "warning" | "success" }) {
  return (
    <div className="cockpit-stat">
      <span className="cockpit-stat-value" data-tone={tone}>
        {value}
      </span>
      <span className="cockpit-stat-label">{label}</span>
    </div>
  );
}

function StatGrid({ children }: { children: ReactNode }) {
  return <div className="cockpit-stats">{children}</div>;
}

function RowList({ rows, empty }: { rows: Row[]; empty: string }) {
  if (rows.length === 0) {
    return <EmptyState compact title={empty} />;
  }
  return (
    <ul className="cockpit-rows">
      {rows.map((row) => (
        <li key={row.key} className="cockpit-row">
          <span className="cockpit-row-title">{row.title}</span>
          {row.meta !== undefined && <span className="cockpit-row-meta">{row.meta}</span>}
        </li>
      ))}
    </ul>
  );
}

const PRIORITY_TONE: Record<NotificationPriority, "danger" | "warning" | "neutral"> = {
  urgent: "danger",
  high: "warning",
  normal: "neutral",
};

function todayRange(now: Date): { from: Date; to: Date } {
  const from = startOfDay(now);
  const to = new Date(from.getTime() + 24 * 3600_000);
  return { from, to };
}

function isToday(iso: string | undefined, now: Date): boolean {
  return iso !== undefined && isSameDay(new Date(iso), now);
}

function extensionInput(data: CockpitData): JsonValue {
  return {
    tasks: data.tasks as unknown as JsonValue,
    agent_tasks: data.agentTasks as unknown as JsonValue,
    events: data.events as unknown as JsonValue,
    inbox: data.inbox as unknown as JsonValue,
    notifications: data.notifications as unknown as JsonValue,
  };
}

function ExtensionBody({
  widget,
  data,
  onToggle,
}: {
  widget: WidgetSpec;
  data: CockpitData;
  onToggle?: (enabled: boolean) => void;
}) {
  const config = widget.config as unknown as ExtensionWidgetConfig;
  const manifest = config.manifest;
  const enabled = manifest?.enabled !== false;

  let state: ReactNode;
  try {
    const computed = evaluateExtensionConfig(config, extensionInput(data));
    if (computed !== null && typeof computed === "object" && !Array.isArray(computed)) {
      state = (
        <ul className="cockpit-rows">
          {Object.entries(computed as Record<string, JsonValue>).map(([key, value]) => (
            <li key={key} className="cockpit-row">
              <span className="cockpit-row-title">{key}</span>
              <span className="cockpit-row-meta">{formatJsonValue(value)}</span>
            </li>
          ))}
        </ul>
      );
    } else {
      state = <div className="cockpit-extension-scalar">{formatJsonValue(computed)}</div>;
    }
  } catch (error) {
    state = (
      <div className="cockpit-extension-error">
        {error instanceof ExtensionScriptError ? error.message : String(error)}
      </div>
    );
  }

  return (
    <div className="cockpit-extension">
      {state}
      <div className="cockpit-extension-meta">
        {manifest?.requested_permissions?.map((permission) => (
          <Badge key={permission} tone={(widget.granted_capabilities ?? []).includes(permission) ? "accent" : "neutral"}>
            {permission}
          </Badge>
        ))}
        {manifest?.resource_limits !== undefined && (
          <Badge tone="neutral" title={t("cockpit.sandboxLimits")}>
            {t("cockpit.ms", { value: manifest.resource_limits.max_cpu_time_ms })} ·{" "}
            {Math.round(manifest.resource_limits.max_memory_bytes / 1024)} KiB
          </Badge>
        )}
        <Badge tone="neutral">{manifest?.version}</Badge>
      </div>
      {onToggle !== undefined && (
        <label className="cockpit-extension-toggle">
          <input
            type="checkbox"
            role="switch"
            checked={enabled}
            onChange={(event) => onToggle(event.target.checked)}
          />
          {enabled ? t("cockpit.enabled") : t("cockpit.disabled")}
        </label>
      )}
    </div>
  );
}

function formatJsonValue(value: JsonValue): string {
  if (value === null) return "—";
  if (typeof value === "number") return Number.isInteger(value) ? String(value) : value.toFixed(2);
  if (typeof value === "object") return JSON.stringify(value);
  return String(value);
}

export function renderWidgetBody(
  widget: WidgetSpec,
  data: CockpitData,
  now: Date,
  onToggleExtension?: (enabled: boolean) => void,
): ReactNode {
  if (widget.category === "extension") {
    return <ExtensionBody widget={widget} data={data} onToggle={onToggleExtension} />;
  }

  const { from: todayStart, to: todayEnd } = todayRange(now);
  const todayTasks = data.tasks.filter(
    (task) =>
      task.status !== "completed" &&
      task.status !== "cancelled" &&
      ((task.due_at !== undefined && isToday(task.due_at, now)) ||
        (task.scheduled_at !== undefined && isToday(task.scheduled_at, now))),
  );
  const todayEvents = data.events.filter((event) => {
    const start = new Date(event.start);
    return start >= todayStart && start < todayEnd;
  });
  const upcoming = [...data.events]
    .filter((event) => new Date(event.start) >= now)
    .sort((a, b) => a.start.localeCompare(b.start));
  const pendingHitl = data.hitl.filter((entry) => entry.state === "pending" || entry.state === "deferred");
  const openInbox = data.inbox.filter((item) => item.state === "new" || item.state === "triaging");
  const overdue = data.tasks.filter((task) => task.status !== "completed" && task.due_at !== undefined && new Date(task.due_at) < now);

  switch (widget.kind) {
    case "my_day_summary":
      return (
        <StatGrid>
          <Stat label={t("cockpit.statTodayTasks")} value={todayTasks.length} />
          <Stat label={t("cockpit.statMeetings")} value={todayEvents.length} />
          <Stat label={t("cockpit.statOverdue")} value={overdue.length} tone={overdue.length > 0 ? "danger" : undefined} />
          <Stat label={t("cockpit.statInbox")} value={openInbox.length} />
        </StatGrid>
      );
    case "upcoming_meetings":
      return (
        <RowList
          empty={t("cockpit.emptyUpcoming")}
          rows={upcoming.slice(0, 5).map((event) => ({
            key: event.id,
            title: event.title,
            meta: `${formatTime(new Date(event.start))} · ${t("common.attendeesShort", { count: (event.attendees ?? []).length })}`,
          }))}
        />
      );
    case "today_tasks":
      return (
        <RowList
          empty={t("cockpit.emptyTodayTasks")}
          rows={todayTasks.slice(0, 6).map((task) => ({
            key: task.id,
            title: task.title,
            meta: (
              <>
                {task.priority !== "normal" && (
                  <Badge tone={TASK_PRIORITY_TONE[task.priority]}>
                    {t(`priority.${task.priority}`)}
                  </Badge>
                )}
                {task.due_at !== undefined && <Badge tone="neutral">{formatTime(new Date(task.due_at))}</Badge>}
              </>
            ),
          }))}
        />
      );
    case "calendar_overload": {
      const minutes = todayEvents.reduce((total, event) => {
        return total + (new Date(event.end).getTime() - new Date(event.start).getTime()) / 60000;
      }, 0);
      const overloaded = todayEvents.length >= 6 || minutes >= 300;
      return (
        <StatGrid>
          <Stat label={t("cockpit.statMeetingsToday")} value={todayEvents.length} tone={overloaded ? "warning" : undefined} />
          <Stat label={t("cockpit.statBusy")} value={formatMinutes(Math.round(minutes))} tone={overloaded ? "warning" : undefined} />
          <Stat label={t("cockpit.statOverload")} value={overloaded ? t("common.yes") : t("common.no")} tone={overloaded ? "danger" : "success"} />
        </StatGrid>
      );
    }
    case "reminders": {
      const reminders = data.notifications
        .filter((notification) => !notification.read && (notification.priority === "high" || notification.priority === "urgent"))
        .concat(data.notifications.filter((notification) => !notification.read));
      const unique = [...new Map(reminders.map((notification) => [notification.id, notification])).values()];
      return (
        <RowList
          empty={t("cockpit.emptyReminders")}
          rows={unique.slice(0, 5).map((notification) => ({
            key: notification.id,
            title: notification.title,
            meta: <Badge tone={PRIORITY_TONE[notification.priority]}>{t(`priority.${notification.priority}`)}</Badge>,
          }))}
        />
      );
    }
    case "inbox":
      return (
        <RowList
          empty={t("cockpit.emptyInbox")}
          rows={openInbox.slice(0, 5).map((item) => ({
            key: item.id,
            title: item.title,
            meta: <Badge tone="neutral">{t(`inboxState.${item.state}`)}</Badge>,
          }))}
        />
      );
    case "active_workspaces":
      return (
        <RowList
          empty={t("cockpit.emptyWorkspaces")}
          rows={[...data.workspaces]
            .sort((a, b) => b.updated_at.localeCompare(a.updated_at))
            .slice(0, 5)
            .map((workspace) => ({
              key: workspace.id,
              title: workspace.name,
              meta: workspace.progress !== undefined ? formatPercent(workspace.progress) : t("common.attendeesShort", { count: (workspace.members ?? []).length }),
            }))}
        />
      );
    case "team_goals":
      return (
        <RowList
          empty={t("cockpit.emptyGoals")}
          rows={data.goals
            .filter((goal) => goal.status === "active" || goal.status === "at_risk")
            .slice(0, 5)
            .map((goal) => ({
              key: goal.id,
              title: goal.title,
              meta: (
                <>
                  <Badge tone={goal.status === "at_risk" ? "warning" : "accent"}>{t(`goalStatus.${goal.status}`)}</Badge>
                  {goal.progress !== undefined && <Badge tone="neutral">{formatPercent(goal.progress)}</Badge>}
                </>
              ),
            }))}
        />
      );
    case "blockers": {
      const rows: Row[] = [
        ...data.tasks
          .filter((task) => task.status === "blocked")
          .map((task) => ({ key: `t/${task.id}`, title: task.title, meta: <Badge tone="warning">{t("calendar.taskTag")}</Badge> })),
        ...data.agentTasks
          .filter((task) => task.status === "blocked" || task.blocked_reason !== undefined)
          .map((task) => ({
            key: `a/${task.id}`,
            title: task.title,
            meta: <Badge tone="warning">{task.blocked_reason ?? t("taskStatus.blocked")}</Badge>,
          })),
      ];
      return <RowList empty={t("cockpit.emptyBlockers")} rows={rows.slice(0, 6)} />;
    }
    case "waiting_on_user": {
      const rows: Row[] = [
        ...pendingHitl.map((entry) => ({
          key: `h/${entry.request.id}`,
          title: entry.request.effect_summary,
          meta: <Badge tone="danger">{t("cockpit.badgeApproval")}</Badge>,
        })),
        ...data.agentTasks
          .filter((task) => task.status === "waiting")
          .map((task) => ({ key: `a/${task.id}`, title: task.title, meta: <Badge tone="warning">{t("cockpit.badgeAgent")}</Badge> })),
      ];
      return <RowList empty={t("cockpit.emptyWaiting")} rows={rows.slice(0, 6)} />;
    }
    case "important_events": {
      const soon = new Date(now.getTime() + 7 * 24 * 3600_000);
      return (
        <RowList
          empty={t("cockpit.emptyEvents")}
          rows={[...data.events]
            .filter((event) => new Date(event.start) >= now && new Date(event.start) <= soon)
            .sort((a, b) => a.start.localeCompare(b.start))
            .slice(0, 5)
            .map((event) => ({
              key: event.id,
              title: event.title,
              meta: `${formatTime(new Date(event.start))} · ${t("common.attendeesShort", { count: (event.attendees ?? []).length })}`,
            }))}
        />
      );
    }
    case "active_agents":
      return (
        <RowList
          empty={t("cockpit.emptyAgents")}
          rows={data.agents
            .filter((agent) => agent.status === undefined || agent.status !== "idle")
            .slice(0, 5)
            .map((agent) => ({
              key: agent.id,
              title: agent.name,
              meta: <Badge tone={agent.status === "failed" ? "danger" : agent.status === "waiting" ? "warning" : "accent"}>{agent.status !== undefined ? t(`agentStatus.${agent.status}`) : t("cockpit.unknown")}</Badge>,
            }))}
        />
      );
    case "agent_tasks":
      return (
        <RowList
          empty={t("cockpit.emptyAgentTasks")}
          rows={data.agentTasks
            .filter((task) => task.status !== "completed" && task.status !== "failed")
            .slice(0, 6)
            .map((task) => ({
              key: task.id,
              title: task.title,
              meta: (
                <>
                  <Badge tone={task.status === "blocked" ? "warning" : "accent"}>{t(`agentStatus.${task.status}`)}</Badge>
                  {task.progress !== undefined && <Badge tone="neutral">{formatPercent(task.progress)}</Badge>}
                </>
              ),
            }))}
        />
      );
    case "awaiting_approvals":
      return (
        <RowList
          empty={t("cockpit.emptyApprovals")}
          rows={pendingHitl.slice(0, 5).map((entry) => ({
            key: entry.request.id,
            title: entry.request.effect_summary,
            meta: <Badge tone={entry.request.critical ? "danger" : "warning"}>{entry.request.risk}</Badge>,
          }))}
        />
      );
    case "agent_errors": {
      const rows = data.agentTasks
        .filter((task) => task.status === "failed" || task.status === "blocked")
        .slice(0, 5)
        .map((task) => ({
          key: task.id,
          title: task.title,
          meta: <Badge tone="danger">{task.blocked_reason ?? t(`agentStatus.${task.status}`)}</Badge>,
        }));
      return <RowList empty={t("cockpit.emptyErrors")} rows={rows} />;
    }
    case "agent_budget": {
      const rows = data.agentTasks
        .filter((task) => task.budget_used !== undefined && Object.keys(task.budget_used).length > 0)
        .flatMap((task) =>
          Object.entries(task.budget_used ?? {}).map(([key, value]) => ({
            key: `${task.id}/${key}`,
            title: `${task.title} · ${key}`,
            meta: String(value),
          })),
        );
      return <RowList empty={t("cockpit.emptyBudget")} rows={rows.slice(0, 6)} />;
    }
    case "agent_consumption": {
      const running = data.agentTasks.filter((task) => task.status === "running");
      const average =
        running.length === 0
          ? 0
          : running.reduce((total, task) => total + (task.progress ?? 0), 0) / running.length;
      return (
        <StatGrid>
          <Stat label={t("cockpit.statRunning")} value={running.length} />
          <Stat label={t("cockpit.statAvgProgress")} value={formatPercent(average)} />
          <Stat label={t("cockpit.statTotalTasks")} value={data.agentTasks.length} />
        </StatGrid>
      );
    }
    case "agent_recent_results": {
      const rows = data.agentTasks
        .filter((task) => task.status === "completed")
        .sort((a, b) => (b.completed_at ?? b.updated_at).localeCompare(a.completed_at ?? a.updated_at))
        .slice(0, 5)
        .map((task) => ({
          key: task.id,
          title: task.title,
          meta: <Badge tone="success">{t("taskStatus.completed")}</Badge>,
        }));
      return <RowList empty={t("cockpit.emptyCompleted")} rows={rows} />;
    }
    case "execution_nodes":
      return (
        <RowList
          empty={t("cockpit.emptyNodes")}
          rows={data.nodes.slice(0, 5).map((node) => ({
            key: node.id,
            title: `${node.owner} · ${node.os}`,
            meta: (
              <>
                <Badge tone={node.connection_state === "connected" ? "success" : "warning"}>{node.connection_state}</Badge>
                <Badge tone={node.security_status === "ok" ? "neutral" : "danger"}>{node.security_status}</Badge>
              </>
            ),
          }))}
        />
      );
    case "running_operations": {
      const rows = data.sessions
        .filter((session) => session.status === "running" || session.status === "pending" || session.status === "authorized")
        .slice(0, 5)
        .map((session) => ({
          key: session.id,
          title: `${session.node_id}`,
          meta: <Badge tone="accent">{session.status}</Badge>,
        }));
      return <RowList empty={t("cockpit.emptyOperations")} rows={rows} />;
    }
    case "docker_containers":
      return <EmptyState compact title={t("cockpit.emptyContainers")} description={t("cockpit.emptyContainersDesc")} />;
    case "local_resources":
      return (
        <StatGrid>
          <Stat label={t("cockpit.statNodes")} value={data.nodes.length} />
          <Stat label={t("cockpit.statSessions")} value={data.sessions.length} />
          <Stat label={t("cockpit.statConnection")} value={data.connection?.connection_state ?? t("cockpit.na")} />
        </StatGrid>
      );
    case "execution_history": {
      const rows = [...data.sessions]
        .sort((a, b) => b.started_at.localeCompare(a.started_at))
        .slice(0, 5)
        .map((session) => ({
          key: session.id,
          title: formatTime(new Date(session.started_at)),
          meta: <Badge tone={session.status === "failed" ? "danger" : session.status === "completed" ? "success" : "neutral"}>{session.status}</Badge>,
        }));
      return <RowList empty={t("cockpit.emptyHistory")} rows={rows} />;
    }
    case "network_state": {
      const connection = data.connection;
      return (
        <StatGrid>
          <Stat
            label={t("cockpit.statState")}
            value={connection?.connection_state ?? t("cockpit.na")}
            tone={connection?.connection_state === "connected" ? "success" : "warning"}
          />
          <Stat label={t("cockpit.statQueued")} value={connection?.queued_mutations ?? 0} />
          <Stat label={t("cockpit.statCached")} value={connection?.cached_entities ?? 0} />
        </StatGrid>
      );
    }
    default:
      return <EmptyState compact title={widget.title} description={t("cockpit.awaitingData")} />;
  }
}
