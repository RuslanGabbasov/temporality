/**
 * Командные представления (§5.3): Team Overview, Goals, Dependencies,
 * Activity Feed и Waiting for Me командного уровня.
 */

import type { ActivityEntry, AgentTask, Artifact, Goal, Task } from "../../api/types";
import {
  Badge,
  Card,
  EmptyState,
  cx,
  dayKey,
  formatDayLabel,
  formatDue,
  formatPercent,
} from "../../design";
import { summarizeWorkspace } from "./selectors";
import { buildTeamWaiting, groupTeamWaiting, type TeamWaitingItem } from "./teamWaiting";
import type { WorkspaceBundle } from "./types";
import { DEPENDENCY_KIND_TITLES } from "./types";
import { useLocale } from "../../i18n";

const GOAL_TONES: Record<Goal["status"], "neutral" | "accent" | "success" | "warning" | "danger"> = {
  proposed: "neutral",
  active: "accent",
  achieved: "success",
  at_risk: "warning",
  missed: "danger",
  cancelled: "neutral",
};

export interface TeamOverviewProps {
  bundles: WorkspaceBundle[];
  tasks: Task[];
  goals: Goal[];
  agentTasks: AgentTask[];
}

export function TeamOverview({ bundles, tasks, goals, agentTasks }: TeamOverviewProps) {
  const { t } = useLocale();
  const openTasks = tasks.filter((t) => t.status !== "completed" && t.status !== "cancelled");
  return (
    <div className="team-overview">
      <Card title={t("workspaces.teamSummary")} subtitle={t("workspaces.teamSummarySub")}>
        <div className="metric-row">
          <div className="metric">
            <span className="metric__value">{bundles.length}</span>
            <span className="metric__label">{t("workspaces.metricWorkspaces")}</span>
          </div>
          <div className="metric">
            <span className="metric__value">{openTasks.length}</span>
            <span className="metric__label">{t("workspaces.metricOpenTasks")}</span>
          </div>
          <div className="metric">
            <span className="metric__value">
              {goals.filter((g) => g.status === "at_risk" || g.status === "missed").length}
            </span>
            <span className="metric__label">{t("workspaces.metricGoalsAtRisk")}</span>
          </div>
          <div className="metric">
            <span className="metric__value">
              {agentTasks.filter((t) => t.status === "running" || t.status === "waiting").length}
            </span>
            <span className="metric__label">{t("workspaces.metricActiveAgents")}</span>
          </div>
        </div>
      </Card>
      {bundles.map((bundle) => {
        const workspaceTasks = tasks.filter((t) => (t.workspace_ids ?? []).includes(bundle.workspace.id));
        const workspaceGoals = goals.filter((g) => g.workspace_id === bundle.workspace.id);
        const summary = summarizeWorkspace(bundle, workspaceTasks, workspaceGoals);
        return (
          <Card key={bundle.workspace.id} title={bundle.workspace.name}>
            <p className="muted">{bundle.workspace.purpose}</p>
            <div className="metric-row">
              <div className="metric">
                <span className="metric__value">{formatPercent(summary.progress)}</span>
                <span className="metric__label">{t("workspaces.metricProgress")}</span>
                <progress value={summary.progress} max={1} />
              </div>
              <div className="metric">
                <span className="metric__value">
                  {summary.tasksDone}/{summary.tasksTotal}
                </span>
                <span className="metric__label">{t("workspaces.metricTasksDone")}</span>
              </div>
              <div className="metric">
                <span className="metric__value">{summary.membersCount}</span>
                <span className="metric__label">{t("workspaces.metricMembers")}</span>
              </div>
              <div className="metric">
                <span className="metric__value">{summary.goalsAtRisk}</span>
                <span className="metric__label">{t("workspaces.metricGoalsAtRisk")}</span>
              </div>
            </div>
          </Card>
        );
      })}
    </div>
  );
}

export interface GoalsViewProps {
  goals: Goal[];
  bundles: WorkspaceBundle[];
}

export function GoalsView({ goals, bundles }: GoalsViewProps) {
  const { t } = useLocale();
  if (goals.length === 0) {
    return <EmptyState title={t("workspaces.noGoals")} />;
  }
  return (
    <div className="goals-view">
      {goals.map((goal) => (
        <Card
          key={goal.id}
          title={goal.title}
          subtitle={
            <span className="chip-row">
              <Badge tone={GOAL_TONES[goal.status]}>{goal.status}</Badge>
              <Badge tone="neutral">
                {bundles.find((b) => b.workspace.id === goal.workspace_id)?.workspace.name ?? goal.workspace_id}
              </Badge>
              {goal.due_at && <Badge tone="neutral">срок: {formatDue(goal.due_at)}</Badge>}
            </span>
          }
        >
          {goal.description && <p className="muted">{goal.description}</p>}
          {goal.progress !== undefined && (
            <>
              <progress value={goal.progress} max={1} />
              <span className="muted"> {formatPercent(goal.progress)}</span>
            </>
          )}
        </Card>
      ))}
    </div>
  );
}

export interface DependenciesViewProps {
  bundles: WorkspaceBundle[];
}

export function DependenciesView({ bundles }: DependenciesViewProps) {
  const { t } = useLocale();
  const total = bundles.reduce((acc, bundle) => acc + bundle.dependencies.length, 0);
  if (total === 0) {
    return <EmptyState title={t("workspaces.noDeps")} description={t("workspaces.noDepsDesc")} />;
  }
  return (
    <div className="deps-view">
      {bundles.map((bundle) =>
        bundle.dependencies.length === 0 ? null : (
          <Card key={bundle.workspace.id} title={bundle.workspace.name}>
            <ul className="plain-list">
              {bundle.dependencies.map((dependency) => (
                <li key={dependency.id} className="dep-row">
                  <Badge tone={dependency.kind === "blocked_by" ? "danger" : dependency.kind === "external" ? "warning" : "info"}>
                    {t(DEPENDENCY_KIND_TITLES[dependency.kind])}
                  </Badge>
                  <span>
                    <strong>{dependency.from}</strong> → <strong>{dependency.to}</strong>
                  </span>
                  {dependency.note && <div className="muted">{dependency.note}</div>}
                </li>
              ))}
            </ul>
          </Card>
        ),
      )}
    </div>
  );
}

export interface ActivityFeedProps {
  activity: ActivityEntry[];
  bundles: WorkspaceBundle[];
}

export function ActivityFeed({ activity, bundles }: ActivityFeedProps) {
  const { t } = useLocale();
  if (activity.length === 0) {
    return <EmptyState title={t("workspaces.noActivity")} />;
  }
  const sorted = [...activity].sort((a, b) => b.occurred_at.localeCompare(a.occurred_at));
  const days = new Map<string, ActivityEntry[]>();
  for (const entry of sorted) {
    const key = dayKey(new Date(entry.occurred_at));
    days.set(key, [...(days.get(key) ?? []), entry]);
  }
  return (
    <div className="activity-feed">
      {[...days.entries()].map(([key, entries]) => (
        <section key={key}>
          <h3>{formatDayLabel(new Date(entries[0].occurred_at))}</h3>
          <Card>
            <ul className="plain-list">
              {entries.map((entry) => (
                <li key={entry.id} className="feed-row">
                  <Badge tone="neutral">
                    {bundles.find((b) => b.workspace.id === entry.workspace_id)?.workspace.name ?? entry.workspace_id}
                  </Badge>
                  <Badge tone="info">{entry.event_type}</Badge>
                  <span>{entry.summary}</span>
                  <span className="muted">· {entry.actor}</span>
                </li>
              ))}
            </ul>
          </Card>
        </section>
      ))}
    </div>
  );
}

const URGENCY_TONES: Record<TeamWaitingItem["urgency"], "danger" | "warning" | "info" | "neutral"> = {
  critical: "danger",
  overdue: "warning",
  due_soon: "info",
  normal: "neutral",
};

export interface TeamWaitingViewProps {
  bundles: WorkspaceBundle[];
  tasks: Task[];
  goals: Goal[];
  agentTasks: AgentTask[];
  artifacts: Artifact[];
}

export function TeamWaitingView({ bundles, tasks, goals, agentTasks, artifacts }: TeamWaitingViewProps) {
  const { t } = useLocale();
  const items = buildTeamWaiting(
    { bundles, goals, tasks, agentTasks, artifacts },
    new Date(),
  );
  const groups = groupTeamWaiting(items);
  if (items.length === 0) {
    return (
      <EmptyState
        title={t("workspaces.waitingEmpty")}
        description={t("workspaces.waitingEmptyDesc")}
      />
    );
  }
  return (
    <div className="team-waiting">
      {groups.map((group) => (
        <section key={group.urgency}>
          <h3>
            {group.title} <span className="muted">({group.items.length})</span>
          </h3>
          {group.items.map((item) => (
            <Card
              key={item.id}
              className={cx("team-waiting__item", item.urgency === "critical" && "team-waiting__item--critical")}
              title={item.title}
              subtitle={
                <span className="chip-row">
                  <Badge tone={URGENCY_TONES[item.urgency]}>{group.title}</Badge>
                  <Badge tone="neutral">{item.workspace_name}</Badge>
                  {item.due_at && <Badge tone="neutral">срок: {formatDue(item.due_at)}</Badge>}
                </span>
              }
            >
              {item.detail && <p className="muted">{item.detail}</p>}
            </Card>
          ))}
        </section>
      ))}
    </div>
  );
}
