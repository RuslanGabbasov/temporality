/**
 * My Workspaces и карточка Workspace (§5.2–5.3): цель, ожидаемый результат,
 * участники, задачи, этапы, артефакты, обсуждения, агентные активности,
 * показатели прогресса, бюджет и история решений.
 */

import type { AgentTask, Goal, Task } from "../../api/types";
import { Badge, Card, EmptyState, cx, formatDue, formatPercent } from "../../design";
import {
  computeWorkspaceProgress,
  roleInWorkspace,
  stagesProgress,
  summarizeWorkspace,
} from "./selectors";
import type { WorkspaceBundle } from "./types";

const ROLE_TITLES: Record<string, string> = {
  owner: "Владелец",
  member: "Участник",
  observer: "Наблюдатель",
  agent: "Агент",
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
}

export function MyWorkspaces({
  bundles,
  tasks,
  goals,
  currentUserId,
  selectedId,
  onSelect,
}: MyWorkspacesProps) {
  return (
    <div className="workspace-split">
      <aside className="workspace-list">
        {bundles.map((bundle) => {
          const workspaceTasks = tasks.filter((t) => t.workspace_ids.includes(bundle.workspace.id));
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
                  {role && <Badge tone="accent">{ROLE_TITLES[role] ?? role}</Badge>}
                  <Badge tone="neutral">
                    задач: {workspaceTasks.filter((t) => t.status === "completed").length}/
                    {workspaceTasks.length}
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
}

export function WorkspaceDetail({
  bundle,
  tasks,
  goals,
  agentTasks = [],
  currentUserId,
}: WorkspaceDetailProps) {
  if (!bundle) {
    return <EmptyState title="Workspace не выбран" description="Выберите workspace слева." />;
  }
  const workspace = bundle.workspace;
  const workspaceTasks = tasks.filter((t) => t.workspace_ids.includes(workspace.id));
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
          <Badge tone="accent">{ROLE_TITLES[roleInWorkspace(workspace, currentUserId) ?? "member"]}</Badge>
          <Badge tone="neutral">участников: {workspace.members.length}</Badge>
          <Badge tone="neutral">агентов: {workspace.agent_ids.length}</Badge>
        </div>
      </header>

      <Card title="Цель и ожидаемый результат">
        <p>{workspace.purpose ?? "—"}</p>
        <p className="muted">Ожидаемый результат: {workspace.expected_outcome ?? "—"}</p>
      </Card>

      <Card title="Показатели прогресса" subtitle="Движение к результату">
        <div className="metric-row">
          <div className="metric">
            <span className="metric__value">{formatPercent(summary.progress)}</span>
            <span className="metric__label">задач выполнено</span>
            <progress value={summary.progress} max={1} />
          </div>
          <div className="metric">
            <span className="metric__value">{formatPercent(stagesProgress(bundle.stages))}</span>
            <span className="metric__label">этапы завершены</span>
            <progress value={stagesProgress(bundle.stages)} max={1} />
          </div>
          <div className="metric">
            <span className="metric__value">{summary.goalsAtRisk}</span>
            <span className="metric__label">целей под угрозой</span>
          </div>
          <div className="metric">
            <span className="metric__value">
              {budgetRatio === undefined ? "—" : formatPercent(budgetRatio)}
            </span>
            <span className="metric__label">бюджет использован</span>
            {budgetRatio !== undefined && <progress value={budgetRatio} max={1} />}
          </div>
        </div>
        {budgetRatio !== undefined && budgetRatio >= 0.9 && (
          <p className="danger-text">Бюджет близок к исчерпанию — требуется решение владельца.</p>
        )}
      </Card>

      <Card title="Участники">
        <div className="chip-row">
          {workspace.members.map((member) => (
            <span key={member.person_id} className="chip">
              {member.display_name ?? member.person_id} · {ROLE_TITLES[member.role] ?? member.role}
            </span>
          ))}
        </div>
      </Card>

      <Card title="Этапы">
        {bundle.stages.length === 0 ? (
          <EmptyState compact title="Этапы не заданы" />
        ) : (
          <ul className="plain-list stage-list">
            {bundle.stages.map((stage) => (
              <li key={stage.id}>
                <Badge
                  tone={stage.status === "done" ? "success" : stage.status === "active" ? "accent" : "neutral"}
                >
                  {stage.status === "done" ? "готово" : stage.status === "active" ? "в работе" : "впереди"}
                </Badge>
                <span>{stage.title}</span>
                {stage.due_at && <span className="muted"> · срок: {formatDue(stage.due_at)}</span>}
              </li>
            ))}
          </ul>
        )}
      </Card>

      <Card title="Цели">
        {workspaceGoals.length === 0 ? (
          <EmptyState compact title="Цели не заданы" />
        ) : (
          <ul className="plain-list">
            {workspaceGoals.map((goal) => (
              <li key={goal.id} className="task-row">
                <Badge tone={GOAL_TONES[goal.status]}>{goal.status}</Badge>
                <span>{goal.title}</span>
                {goal.due_at && <span className="muted">· срок: {formatDue(goal.due_at)}</span>}
                {goal.progress !== undefined && (
                  <span className="muted">· прогресс: {formatPercent(goal.progress)}</span>
                )}
              </li>
            ))}
          </ul>
        )}
      </Card>

      <Card title="Задачи">
        {workspaceTasks.length === 0 ? (
          <EmptyState compact title="Задач нет" />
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
                  {task.status}
                </Badge>
                <span>{task.title}</span>
                {task.due_at && (
                  <span className="muted">
                    · срок: {formatDue(task.due_at)}
                  </span>
                )}
                {task.delegated_agent_id && (
                  <span className="muted">· агент: {task.delegated_agent_id}</span>
                )}
              </li>
            ))}
          </ul>
        )}
      </Card>

      <Card title="Агентные активности">
        {workspaceAgentTasks.length === 0 ? (
          <EmptyState compact title="Агенты не привлечены" />
        ) : (
          <ul className="plain-list">
            {workspaceAgentTasks.map((task) => (
              <li key={task.id} className="task-row">
                <Badge tone={task.status === "blocked" ? "danger" : "accent"}>{task.status}</Badge>
                <span>{task.title}</span>
                <span className="muted">
                  · этап: {task.stage ?? "—"} · ожидаемый результат: {task.expected_result ?? "—"}
                </span>
              </li>
            ))}
          </ul>
        )}
      </Card>

      <Card title="Артефакты">
        <div className="chip-row">
          {workspace.artifact_ids.length === 0 ? (
            <span className="muted">—</span>
          ) : (
            workspace.artifact_ids.map((id) => (
              <span key={id} className="chip">
                {id}
              </span>
            ))
          )}
        </div>
      </Card>

      <Card title="Обсуждения">
        {bundle.discussions.length === 0 ? (
          <EmptyState compact title="Обсуждений нет" />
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

      <Card title="История решений">
        {bundle.decisions.length === 0 ? (
          <EmptyState compact title="Решений пока нет" />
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
