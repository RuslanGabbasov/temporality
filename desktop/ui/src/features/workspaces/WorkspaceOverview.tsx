/**
 * My Workspaces и карточка Workspace (§5.2–5.3): цель, ожидаемый результат,
 * участники, задачи, этапы, артефакты, обсуждения, агентные активности,
 * показатели прогресса, бюджет и история решений.
 */

import { useState } from "react";

import type { AgentTask, Goal, Task } from "../../api/types";
import { Badge, Button, Card, EmptyState, Input, cx, formatDue, formatPercent } from "../../design";
import {
  computeWorkspaceProgress,
  roleInWorkspace,
  stagesProgress,
  summarizeWorkspace,
} from "./selectors";
import type { WorkspaceBundle } from "./types";
import { useLocale } from "../../i18n";
import type { MessageKey } from "../../i18n";

const ROLE_TITLES: Record<string, MessageKey> = {
  owner: "workspaces.role.owner",
  member: "workspaces.role.member",
  observer: "workspaces.role.observer",
  agent: "workspaces.role.agent",
};

const GOAL_TONES: Record<Goal["status"], "neutral" | "accent" | "success" | "warning" | "danger"> = {
  proposed: "neutral",
  active: "accent",
  achieved: "success",
  at_risk: "warning",
  missed: "danger",
  cancelled: "neutral",
};

export interface MyWorkspacesProps {
  bundles: WorkspaceBundle[];
  tasks: Task[];
  goals: Goal[];
  currentUserId: string;
  selectedId?: string;
  onSelect: (id: string) => void;
  /** Создание цели проекта (Goal ↔ Saga). */
  onCreateGoal?: (workspaceId: string, title: string) => void;
}

export function MyWorkspaces({
  bundles,
  tasks,
  goals,
  currentUserId,
  selectedId,
  onSelect,
  onCreateGoal,
}: MyWorkspacesProps) {
  const { t } = useLocale();
  return (
    <div className="workspace-split">
      <aside className="workspace-list">
        {bundles.map((bundle) => {
          const workspaceTasks = tasks.filter((t) => (t.workspace_ids ?? []).includes(bundle.workspace.id));
          const workspaceGoals = goals.filter((g) => g.workspace_id === bundle.workspace.id);
          const progress = computeWorkspaceProgress(bundle.workspace, workspaceTasks, workspaceGoals);
          const role = roleInWorkspace(bundle.workspace, currentUserId);
          return (
            <Card
              key={bundle.workspace.id}
              className={cx("workspace-card", bundle.workspace.id === selectedId && "workspace-card--selected")}
              onClick={() => onSelect(bundle.workspace.id)}
              selected={bundle.workspace.id === selectedId}
              title={bundle.workspace.name}
              subtitle={
                <span className="chip-row">
                  {role && <Badge tone="accent">{ROLE_TITLES[role] !== undefined ? t(ROLE_TITLES[role]) : role}</Badge>}
                  <Badge tone="neutral">
                    {t("workspaces.tasksBadge", { done: workspaceTasks.filter((task) => task.status === "completed").length, total: workspaceTasks.length })}
                  </Badge>
                </span>
              }
            >
              <p className="muted">{bundle.workspace.purpose}</p>
              <progress value={progress} max={1} />
              <span className="muted"> {formatPercent(progress)}</span>
            </Card>
          );
        })}
      </aside>
      <WorkspaceDetail
        bundle={bundles.find((b) => b.workspace.id === selectedId) ?? bundles[0]}
        tasks={tasks}
        goals={goals}
        currentUserId={currentUserId}
        onCreateGoal={onCreateGoal}
      />
    </div>
  );
}

export interface WorkspaceDetailProps {
  bundle?: WorkspaceBundle;
  tasks: Task[];
  goals: Goal[];
  agentTasks?: AgentTask[];
  currentUserId: string;
  onCreateGoal?: (workspaceId: string, title: string) => void;
}

export function WorkspaceDetail({
  bundle,
  tasks,
  goals,
  agentTasks = [],
  currentUserId,
  onCreateGoal,
}: WorkspaceDetailProps) {
  const { t } = useLocale();
  const [goalDraft, setGoalDraft] = useState("");
  if (!bundle) {
    return <EmptyState title={t("workspaces.notSelected")} description={t("workspaces.notSelectedDesc")} />;
  }
  const workspace = bundle.workspace;
  const workspaceTasks = tasks.filter((t) => (t.workspace_ids ?? []).includes(workspace.id));
  const workspaceGoals = goals.filter((g) => g.workspace_id === workspace.id);
  const workspaceAgentTasks = agentTasks.filter((t) => t.workspace_id === workspace.id);
  const summary = summarizeWorkspace(bundle, workspaceTasks, workspaceGoals);
  const budgetRatio =
    bundle.budget?.limit_usd && bundle.budget.used_usd !== undefined
      ? bundle.budget.used_usd / bundle.budget.limit_usd
      : undefined;

  return (
    <section className="workspace-detail">
      <header>
        <h2>{workspace.name}</h2>
        <div className="chip-row">
          <Badge tone="accent">{t(ROLE_TITLES[roleInWorkspace(workspace, currentUserId) ?? "member"])}</Badge>
          <Badge tone="neutral">{t("workspaces.membersBadge", { count: (workspace.members ?? []).length })}</Badge>
          <Badge tone="neutral">{t("workspaces.agentsBadge", { count: workspace.agent_ids.length })}</Badge>
        </div>
      </header>

      <Card title={t("workspaces.goalOutcome")}>
        <p>{workspace.purpose ?? "—"}</p>
        <p className="muted">{t("workspaces.expectedOutcome", { value: workspace.expected_outcome ?? "—" })}</p>
      </Card>

      <Card title={t("workspaces.progressMetrics")} subtitle={t("workspaces.progressToOutcome")}>
        <div className="metric-row">
          <div className="metric">
            <span className="metric__value">{formatPercent(summary.progress)}</span>
            <span className="metric__label">{t("workspaces.metricTasksProgress")}</span>
            <progress value={summary.progress} max={1} />
          </div>
          <div className="metric">
            <span className="metric__value">{formatPercent(stagesProgress(bundle.stages))}</span>
            <span className="metric__label">{t("workspaces.metricStagesDone")}</span>
            <progress value={stagesProgress(bundle.stages)} max={1} />
          </div>
          <div className="metric">
            <span className="metric__value">{summary.goalsAtRisk}</span>
            <span className="metric__label">{t("workspaces.metricGoalsAtRisk")}</span>
          </div>
          <div className="metric">
            <span className="metric__value">
              {budgetRatio === undefined ? "—" : formatPercent(budgetRatio)}
            </span>
            <span className="metric__label">{t("workspaces.metricBudget")}</span>
            {budgetRatio !== undefined && <progress value={budgetRatio} max={1} />}
          </div>
        </div>
        {budgetRatio !== undefined && budgetRatio >= 0.9 && (
          <p className="danger-text">{t("workspaces.budgetWarning")}</p>
        )}
      </Card>

      <Card title={t("workspaces.members")}>
        <div className="chip-row">
          {(workspace.members ?? []).map((member) => (
            <span key={member.person_id} className="chip">
              {member.display_name ?? member.person_id} · {ROLE_TITLES[member.role] !== undefined ? t(ROLE_TITLES[member.role]) : member.role}
            </span>
          ))}
        </div>
      </Card>

      <Card title={t("workspaces.stages")}>
        {bundle.stages.length === 0 ? (
          <EmptyState compact title={t("workspaces.noStages")} />
        ) : (
          <ul className="plain-list stage-list">
            {bundle.stages.map((stage) => (
              <li key={stage.id}>
                <Badge
                  tone={stage.status === "done" ? "success" : stage.status === "active" ? "accent" : "neutral"}
                >
                  {stage.status === "done" ? t("workspaces.stageDone") : stage.status === "active" ? t("workspaces.stageActive") : t("workspaces.stageUpcoming")}
                </Badge>
                <span>{stage.title}</span>
                {stage.due_at && <span className="muted"> · {t("workspaces.dueLabel", { date: formatDue(stage.due_at) })}</span>}
              </li>
            ))}
          </ul>
        )}
      </Card>

      <Card title={t("workspaces.goals")}>
        {workspaceGoals.length === 0 ? (
          <EmptyState compact title={t("workspaces.goalsEmpty")} />
        ) : (
          <ul className="plain-list">
            {workspaceGoals.map((goal) => (
              <li key={goal.id} className="task-row">
                <Badge tone={GOAL_TONES[goal.status]}>{t(`goalStatus.${goal.status}`)}</Badge>
                <span>{goal.title}</span>
                {goal.due_at && <span className="muted">· {t("workspaces.dueLabel", { date: formatDue(goal.due_at) })}</span>}
                {goal.progress !== undefined && (
                  <span className="muted">· {t("workspaces.progressLabel", { value: formatPercent(goal.progress) })}</span>
                )}
              </li>
            ))}
          </ul>
        )}
        {onCreateGoal !== undefined && (
          <div className="goal-add">
            <Input
              value={goalDraft}
              onValueChange={setGoalDraft}
              placeholder={t("workspaces.goalTitleLabel")}
              onKeyDown={(event) => {
                if (event.key === "Enter" && goalDraft.trim() !== "") {
                  onCreateGoal(workspace.id, goalDraft.trim());
                  setGoalDraft("");
                }
              }}
            />
            <Button
              size="sm"
              variant="secondary"
              disabled={goalDraft.trim() === ""}
              onClick={() => {
                onCreateGoal(workspace.id, goalDraft.trim());
                setGoalDraft("");
              }}
            >
              {t("workspaces.newGoal")}
            </Button>
          </div>
        )}
      </Card>

      <Card title={t("workspaces.tasks")}>
        {workspaceTasks.length === 0 ? (
          <EmptyState compact title={t("workspaces.noTasks")} />
        ) : (
          <ul className="plain-list">
            {workspaceTasks.map((task) => (
              <li key={task.id} className="task-row">
                <Badge
                  tone={
                    task.status === "completed"
                      ? "success"
                      : task.status === "blocked"
                        ? "danger"
                        : task.status === "delegated"
                          ? "info"
                          : "neutral"
                  }
                >
                  {t(`taskStatus.${task.status}`)}
                </Badge>
                <span>{task.title}</span>
                {task.due_at && (
                  <span className="muted">
                    · {t("workspaces.dueLabel", { date: formatDue(task.due_at) })}
                  </span>
                )}
                {task.delegated_agent_id && (
                  <span className="muted">· {t("workspaces.agentLabel", { id: task.delegated_agent_id })}</span>
                )}
              </li>
            ))}
          </ul>
        )}
      </Card>

      <Card title={t("workspaces.agentActivity")}>
        {workspaceAgentTasks.length === 0 ? (
          <EmptyState compact title={t("workspaces.noAgentTasks")} />
        ) : (
          <ul className="plain-list">
            {workspaceAgentTasks.map((task) => (
              <li key={task.id} className="task-row">
                <Badge tone={task.status === "blocked" ? "danger" : "accent"}>{t(`agentStatus.${task.status}`)}</Badge>
                <span>{task.title}</span>
                <span className="muted">
                  · {t("workspaces.stageLabel", { value: task.stage ?? "—" })} · {t("workspaces.expectedResultLabel", { value: task.expected_result ?? "—" })}
                </span>
              </li>
            ))}
          </ul>
        )}
      </Card>

      <Card title={t("workspaces.artifacts")}>
        <div className="chip-row">
          {(workspace.artifact_ids ?? []).length === 0 ? (
            <span className="muted">—</span>
          ) : (
            (workspace.artifact_ids ?? []).map((id) => (
              <span key={id} className="chip">
                {id}
              </span>
            ))
          )}
        </div>
      </Card>

      <Card title={t("workspaces.discussions")}>
        {bundle.discussions.length === 0 ? (
          <EmptyState compact title={t("workspaces.noDiscussions")} />
        ) : (
          <ul className="plain-list">
            {bundle.discussions.map((item) => (
              <li key={item.id}>
                <strong>{item.author}</strong>
                <span className="muted"> · {formatDue(item.occurred_at)}</span>
                <div>{item.summary}</div>
              </li>
            ))}
          </ul>
        )}
      </Card>

      <Card title={t("workspaces.decisions")}>
        {bundle.decisions.length === 0 ? (
          <EmptyState compact title={t("workspaces.noDecisions")} />
        ) : (
          <ul className="plain-list">
            {bundle.decisions.map((decision) => (
              <li key={decision.id}>
                <Badge tone="info">{decision.decision}</Badge>
                <span> {decision.summary}</span>
                <div className="muted">
                  {decision.actor} · {formatDue(decision.decided_at)}
                </div>
              </li>
            ))}
          </ul>
        )}
      </Card>
    </section>
  );
}
