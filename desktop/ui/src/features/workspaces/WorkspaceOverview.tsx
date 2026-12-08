/**
 * My Workspaces и карточка Workspace (§4–§13): цель, ожидаемый результат,
 * участники, задачи, этапы (создание/reorder/переходы/архив), цели, бюджеты,
 * затраты, обсуждения (сообщения/close/reopen), артефакты, агентные активности,
 * показатели прогресса (серверные проценты) и история решений.
 */

import { useState } from "react";

import type { AgentTask, Goal, Task } from "../../api/types";
import {
  Badge,
  Button,
  Card,
  EmptyState,
  Input,
  cx,
  formatDue,
  formatPercentValue,
} from "../../design";
import { TaskRow } from "../../shared";
import {
  GOAL_TONES,
  STAGE_TONES,
  roleInWorkspace,
  stagesProgress,
  summarizeWorkspace,
  workspaceProgressPercent,
} from "./selectors";
import { STAGE_TRANSITIONS } from "./types";
import type { DiscussionMessage, WorkspaceBundle } from "./types";
import { useLocale } from "../../i18n";
import type { MessageKey } from "../../i18n";

const ROLE_TITLES: Record<string, MessageKey> = {
  owner: "workspaces.role.owner",
  member: "workspaces.role.member",
  observer: "workspaces.role.observer",
  agent: "workspaces.role.agent",
};

const STAGE_TITLES: Record<string, MessageKey> = {
  planned: "workspaces.stageStatus.planned",
  active: "workspaces.stageStatus.active",
  completed: "workspaces.stageStatus.completed",
  skipped: "workspaces.stageStatus.skipped",
};

/** Хендлеры мутаций Team OS для карточки workspace (§8, §9, §12). */
export interface TeamMutationHandlers {
  onCreateStage?: (workspaceId: string, title: string) => void;
  onReorderStages?: (workspaceId: string, stageIds: string[]) => void;
  onTransitionStage?: (stageId: string, status: string) => void;
  onArchiveStage?: (stageId: string) => void;
  onCreateDiscussion?: (workspaceId: string, title: string) => void;
  onLoadMessages?: (discussionId: string) => Promise<DiscussionMessage[]>;
  onPostMessage?: (discussionId: string, body: string) => void;
  onCloseDiscussion?: (discussionId: string) => void;
  onReopenDiscussion?: (discussionId: string) => void;
  onCreateBudget?: (workspaceId: string, limitUsd: number) => void;
  onArchiveBudget?: (budgetId: string) => void;
}

export interface MyWorkspacesProps {
  bundles: WorkspaceBundle[];
  tasks: Task[];
  goals: Goal[];
  currentUserId: string;
  selectedId?: string;
  onSelect: (id: string) => void;
  /** Создание цели проекта (Goal ↔ Saga). */
  onCreateGoal?: (workspaceId: string, title: string) => void;
  /** Мутации этапов/обсуждений/бюджетов — прокидываются в карточку. */
  handlers?: TeamMutationHandlers;
}

export function MyWorkspaces({
  bundles,
  tasks,
  goals,
  currentUserId,
  selectedId,
  onSelect,
  onCreateGoal,
  handlers,
}: MyWorkspacesProps) {
  const { t } = useLocale();
  return (
    <div className="workspace-split">
      <aside className="workspace-list">
        {bundles.map((bundle) => {
          const workspaceTasks = tasks.filter((t) => (t.workspace_ids ?? []).includes(bundle.workspace.id));
          // Прогресс считает сервер (§14.4); absent — «не вычислим».
          const progress = workspaceProgressPercent(bundle.workspace);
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
              <progress value={(progress ?? 0) / 100} max={1} />
              <span className="muted"> {formatPercentValue(progress)}</span>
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
        {...handlers}
      />
    </div>
  );
}

export interface WorkspaceDetailProps extends TeamMutationHandlers {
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
  onCreateStage,
  onReorderStages,
  onTransitionStage,
  onArchiveStage,
  onCreateDiscussion,
  onLoadMessages,
  onPostMessage,
  onCloseDiscussion,
  onReopenDiscussion,
  onCreateBudget,
  onArchiveBudget,
}: WorkspaceDetailProps) {
  const { t } = useLocale();
  const [goalDraft, setGoalDraft] = useState("");
  const [stageDraft, setStageDraft] = useState("");
  const [discussionDraft, setDiscussionDraft] = useState("");
  const [budgetDraft, setBudgetDraft] = useState("");
  const [expandedDiscussion, setExpandedDiscussion] = useState<string | null>(null);
  const [messages, setMessages] = useState<Record<string, DiscussionMessage[]>>({});
  const [messageDraft, setMessageDraft] = useState("");
  if (!bundle) {
    return <EmptyState title={t("workspaces.notSelected")} description={t("workspaces.notSelectedDesc")} />;
  }
  const workspace = bundle.workspace;
  const workspaceTasks = tasks.filter((t) => (t.workspace_ids ?? []).includes(workspace.id));
  const workspaceGoals = goals.filter((g) => g.workspace_id === workspace.id);
  const workspaceAgentTasks = agentTasks.filter((t) => t.workspace_id === workspace.id);
  const summary = summarizeWorkspace(bundle, workspaceTasks, workspaceGoals);
  const stages = bundle.stages.filter((stage) => !stage.archived);
  const budgets = (bundle.budgets ?? []).filter((budget) => !budget.archived);
  const cost = bundle.cost;
  const budgetRatio =
    bundle.budget?.limit_usd && (bundle.budget.used_usd ?? 0) > 0
      ? Math.min(1, bundle.budget.used_usd! / bundle.budget.limit_usd!)
      : undefined;

  const openDiscussion = (discussionId: string) => {
    if (expandedDiscussion === discussionId) {
      setExpandedDiscussion(null);
      return;
    }
    setExpandedDiscussion(discussionId);
    if (messages[discussionId] === undefined && onLoadMessages !== undefined) {
      onLoadMessages(discussionId)
        .then((loaded) => setMessages((prev) => ({ ...prev, [discussionId]: loaded })))
        .catch(() => setMessages((prev) => ({ ...prev, [discussionId]: [] })));
    }
  };

  return (
    <section className="workspace-detail">
      <header>
        <h2>{workspace.name}</h2>
        <div className="chip-row">
          <Badge tone="accent">{t(ROLE_TITLES[roleInWorkspace(workspace, currentUserId) ?? "member"])}</Badge>
          {workspace.status && <Badge tone="neutral">{t(`workspaceStatus.${workspace.status}`)}</Badge>}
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
            <span className="metric__value">{formatPercentValue(summary.progress)}</span>
            <span className="metric__label">{t("workspaces.metricTasksProgress")}</span>
            <progress value={(summary.progress ?? 0) / 100} max={1} />
          </div>
          <div className="metric">
            <span className="metric__value">{Math.round(stagesProgress(stages) * 100)}%</span>
            <span className="metric__label">{t("workspaces.metricStagesDone")}</span>
            <progress value={stagesProgress(stages)} max={1} />
          </div>
          <div className="metric">
            <span className="metric__value">{summary.goalsAtRisk}</span>
            <span className="metric__label">{t("workspaces.metricGoalsAtRisk")}</span>
          </div>
          <div className="metric">
            <span className="metric__value">
              {budgetRatio === undefined ? "—" : `${Math.round(budgetRatio * 100)}%`}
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
        {stages.length === 0 ? (
          <EmptyState compact title={t("workspaces.noStages")} />
        ) : (
          <ul className="plain-list stage-list">
            {stages.map((stage, index) => (
              <li key={stage.id} className="task-row">
                <Badge tone={STAGE_TONES[stage.status]}>{t(STAGE_TITLES[stage.status] ?? stage.status)}</Badge>
                <span>{stage.title}</span>
                {stage.ends_at && <span className="muted"> · {t("workspaces.dueLabel", { date: formatDue(stage.ends_at) })}</span>}
                {(onTransitionStage !== undefined || onArchiveStage !== undefined || onReorderStages !== undefined) && (
                  <span className="chip-row">
                    {onTransitionStage !== undefined &&
                      (STAGE_TRANSITIONS[stage.status] ?? []).map((next) => (
                        <Button key={next} size="sm" variant="secondary" onClick={() => onTransitionStage(stage.id, next)}>
                          {t(STAGE_TITLES[next] ?? next)}
                        </Button>
                      ))}
                    {onReorderStages !== undefined && (
                      <>
                        <Button
                          size="sm"
                          variant="secondary"
                          disabled={index === 0}
                          onClick={() => {
                            const ids = stages.map((s) => s.id);
                            [ids[index - 1], ids[index]] = [ids[index], ids[index - 1]];
                            onReorderStages(workspace.id, ids);
                          }}
                        >
                          ↑
                        </Button>
                        <Button
                          size="sm"
                          variant="secondary"
                          disabled={index === stages.length - 1}
                          onClick={() => {
                            const ids = stages.map((s) => s.id);
                            [ids[index], ids[index + 1]] = [ids[index + 1], ids[index]];
                            onReorderStages(workspace.id, ids);
                          }}
                        >
                          ↓
                        </Button>
                      </>
                    )}
                    {onArchiveStage !== undefined && (
                      <Button size="sm" variant="secondary" onClick={() => onArchiveStage(stage.id)}>
                        {t("workspaces.stageArchive")}
                      </Button>
                    )}
                  </span>
                )}
              </li>
            ))}
          </ul>
        )}
        {onCreateStage !== undefined && (
          <div className="goal-add">
            <Input
              value={stageDraft}
              onValueChange={setStageDraft}
              placeholder={t("workspaces.stageTitleLabel")}
              onKeyDown={(event) => {
                if (event.key === "Enter" && stageDraft.trim() !== "") {
                  onCreateStage(workspace.id, stageDraft.trim());
                  setStageDraft("");
                }
              }}
            />
            <Button
              size="sm"
              variant="secondary"
              disabled={stageDraft.trim() === ""}
              onClick={() => {
                onCreateStage(workspace.id, stageDraft.trim());
                setStageDraft("");
              }}
            >
              {t("workspaces.newStage")}
            </Button>
          </div>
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
                {/* Прогресс считает сервер (§5.2); absent — «—». */}
                <span className="muted">· {t("workspaces.progressLabel", { value: formatPercentValue(goal.progress) })}</span>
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

      <Card title={t("workspaces.budgets")}>
        {budgets.length === 0 && cost === undefined ? (
          <EmptyState compact title={t("workspaces.noBudgets")} />
        ) : (
          <>
            <ul className="plain-list">
              {budgets.map((budget) => (
                <li key={budget.id} className="task-row">
                  <Badge tone="info">{budget.period_kind ?? "total"}</Badge>
                  <span>
                    {budget.limit_usd !== undefined
                      ? `$${budget.limit_usd}`
                      : budget.limit_tokens !== undefined
                        ? t("workspaces.budgetTokens", { count: budget.limit_tokens })
                        : "—"}
                  </span>
                  <span className="muted">
                    · {t("workspaces.budgetWarn", { value: budget.warn_threshold_pct ?? 80 })} ·{" "}
                    {t("workspaces.budgetOnExceed", { value: budget.on_exceed ?? "warn" })}
                  </span>
                  {onArchiveBudget !== undefined && (
                    <Button size="sm" variant="secondary" onClick={() => onArchiveBudget(budget.id)}>
                      {t("workspaces.budgetArchive")}
                    </Button>
                  )}
                </li>
              ))}
            </ul>
            {cost !== undefined && (
              <div className="muted">
                <div>
                  {t("workspaces.costUsd", { value: cost.spend.total_cost_usd })} ·{" "}
                  {t("workspaces.costTokens", { count: cost.spend.total_tokens })}
                  {cost.spend.run_count !== undefined && ` · ${t("workspaces.costRuns", { count: cost.spend.run_count })}`}
                </div>
                {cost.complete ? (
                  <span>{t("workspaces.costComplete")}</span>
                ) : (
                  <span>
                    {t("workspaces.costIncomplete")}
                    {cost.note !== undefined && cost.note !== "" && ` · ${t("workspaces.costNote", { note: cost.note })}`}
                  </span>
                )}
              </div>
            )}
          </>
        )}
        {onCreateBudget !== undefined && (
          <div className="goal-add">
            <Input
              value={budgetDraft}
              onValueChange={setBudgetDraft}
              placeholder={t("workspaces.budgetLimitLabel")}
              inputMode="decimal"
              onKeyDown={(event) => {
                const limit = Number(budgetDraft);
                if (event.key === "Enter" && budgetDraft.trim() !== "" && Number.isFinite(limit) && limit > 0) {
                  onCreateBudget(workspace.id, limit);
                  setBudgetDraft("");
                }
              }}
            />
            <Button
              size="sm"
              variant="secondary"
              disabled={!(Number.isFinite(Number(budgetDraft)) && Number(budgetDraft) > 0)}
              onClick={() => {
                onCreateBudget(workspace.id, Number(budgetDraft));
                setBudgetDraft("");
              }}
            >
              {t("workspaces.newBudget")}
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
              <li key={task.id}>
                <TaskRow
                  task={task}
                  showStatus
                  extra={
                    task.delegated_agent_id ? (
                      <span className="muted">
                        · {t("workspaces.agentLabel", { id: task.delegated_agent_id })}
                      </span>
                    ) : undefined
                  }
                />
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
            {bundle.discussions.map((discussion) => {
              const expanded = expandedDiscussion === discussion.id;
              const items = messages[discussion.id] ?? [];
              return (
                <li key={discussion.id}>
                  <button
                    type="button"
                    className="task-row"
                    style={{ background: "none", border: "none", cursor: "pointer", padding: 0, textAlign: "left", width: "100%" }}
                    onClick={() => openDiscussion(discussion.id)}
                  >
                    <Badge tone={discussion.state === "open" ? "accent" : "neutral"}>
                      {t(`discussionState.${discussion.state}`)}
                    </Badge>
                    <span>{discussion.title}</span>
                    <span className="muted">
                      · {t("workspaces.discussionMessages", { count: discussion.message_count ?? items.length })}
                      {discussion.created_at !== undefined && ` · ${formatDue(discussion.created_at)}`}
                    </span>
                  </button>
                  {expanded && (
                    <div className="discussion-thread">
                      {items.length === 0 ? (
                        <span className="muted">—</span>
                      ) : (
                        <ul className="plain-list">
                          {items.map((message) => (
                            <li key={message.id} className="feed-row">
                              <Badge tone={message.author_kind === "agent" ? "info" : "neutral"}>
                                {message.author_id ?? message.author_kind ?? "—"}
                              </Badge>
                              <span>{message.body}</span>
                            </li>
                          ))}
                        </ul>
                      )}
                      <div className="chip-row">
                        {discussion.state === "open" ? (
                          onPostMessage !== undefined && (
                            <>
                              <Input
                                value={messageDraft}
                                onValueChange={setMessageDraft}
                                placeholder={t("workspaces.messageLabel")}
                                onKeyDown={(event) => {
                                  if (event.key === "Enter" && messageDraft.trim() !== "") {
                                    onPostMessage(discussion.id, messageDraft.trim());
                                    setMessageDraft("");
                                  }
                                }}
                              />
                              <Button
                                size="sm"
                                variant="secondary"
                                disabled={messageDraft.trim() === ""}
                                onClick={() => {
                                  onPostMessage(discussion.id, messageDraft.trim());
                                  setMessageDraft("");
                                }}
                              >
                                {t("workspaces.send")}
                              </Button>
                            </>
                          )
                        ) : (
                          <span className="muted">{t("workspaces.discussionClosedNote")}</span>
                        )}
                        {onCloseDiscussion !== undefined && discussion.state === "open" && (
                          <Button size="sm" variant="secondary" onClick={() => onCloseDiscussion(discussion.id)}>
                            {t("workspaces.discussionClose")}
                          </Button>
                        )}
                        {onReopenDiscussion !== undefined && discussion.state === "closed" && (
                          <Button size="sm" variant="secondary" onClick={() => onReopenDiscussion(discussion.id)}>
                            {t("workspaces.discussionReopen")}
                          </Button>
                        )}
                      </div>
                    </div>
                  )}
                </li>
              );
            })}
          </ul>
        )}
        {onCreateDiscussion !== undefined && (
          <div className="goal-add">
            <Input
              value={discussionDraft}
              onValueChange={setDiscussionDraft}
              placeholder={t("workspaces.discussionTitleLabel")}
              onKeyDown={(event) => {
                if (event.key === "Enter" && discussionDraft.trim() !== "") {
                  onCreateDiscussion(workspace.id, discussionDraft.trim());
                  setDiscussionDraft("");
                }
              }}
            />
            <Button
              size="sm"
              variant="secondary"
              disabled={discussionDraft.trim() === ""}
              onClick={() => {
                onCreateDiscussion(workspace.id, discussionDraft.trim());
                setDiscussionDraft("");
              }}
            >
              {t("workspaces.newDiscussion")}
            </Button>
          </div>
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
