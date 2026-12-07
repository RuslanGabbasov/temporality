/**
 * My Day — основной экран ежедневной работы (§3.2, §19.1):
 * календарная шкала дня, обязательства, делегированные агентам задачи,
 * ожидающие согласования, рекомендации Supervisor, быстрый ввод задач,
 * секция «Выполнено» (задачи не исчезают из истории).
 */

import { useCallback, useEffect, useMemo, useReducer, useState } from "react";

import type {
  Agent,
  AgentTask,
  CalendarConflict,
  CalendarEvent,
  HITLRequestWithContext,
  Person,
  PlanningSuggestion,
  Project,
  RecurrenceRule,
  Task,
  TimeBlock,
  UpdateTaskCommand,
} from "../../api/types";
import { getDesktopClient } from "../../api/client";
import {
  Badge,
  Button,
  Card,
  EmptyState,
  Skeleton,
  VirtualList,
  formatDayLabel,
  formatDue,
  formatMinutes,
  formatPercent,
  isOverdue,
} from "../../design";
import { addDays, dayKey, startOfDay } from "../../design/format";
import { tPlural, useLocale } from "../../i18n";
import { AutonomyToggle } from "./AutonomyToggle";
import type { AutonomyLevel } from "./autonomy";
import { dayReducer, initialDayState } from "./dayReducer";
import { groupTasksForDay, splitDelegated, todayLoadMinutes } from "./grouping";
import {
  analyzeCommitments,
  cardFromSuggestion,
  dayLoad,
  delegationCandidates,
  deriveSupervisorCards,
  mergeCards,
  stalledTasks,
} from "./personal";
import type { SupervisorCard } from "./personal";
import { suggestionFingerprint, suggestionsReducer, initialSuggestionsState } from "./suggestions";
import { QuickAdd } from "./QuickAdd";
import { DayTimeline } from "./DayTimeline";
import { Recommendations } from "./Recommendations";
import { TaskEditModal } from "./TaskEditModal";
import { CONFLICT_KIND_LABELS, detectConflicts, planOverlapRestack } from "../calendar/conflicts";
import "./myday.css";

export interface MyDayScreenProps {
  /** Открыть Waiting for Me (счётчик согласований). */
  onOpenWaiting?: () => void;
  /** Инкремент — форсирует перезагрузку данных (например, после быстрого ввода). */
  refreshKey?: number;
}

const PRIORITY_TONE: Record<Task["priority"], "danger" | "warning" | "neutral" | "info"> = {
  critical: "danger",
  high: "warning",
  normal: "neutral",
  low: "info",
};

const TASK_ROW_HEIGHT = 64;
const TASK_LIST_HEIGHT = 420;

function TaskRow({
  task,
  projects,
  onToggle,
}: {
  task: Task;
  projects: Project[];
  onToggle: (task: Task) => void;
}) {
  const { t } = useLocale();
  const project = projects.find((p) => p.id === task.project_id);
  const completed = task.status === "completed";
  return (
    <div className="task-row">
      <button
        type="button"
        className={`task-check${completed ? " task-check--on" : ""}`}
        aria-label={completed ? t("myday.markActive") : t("myday.markComplete")}
        onClick={(event) => {
          event.stopPropagation();
          onToggle(task);
        }}
      >
        {completed ? "✓" : ""}
      </button>
      <div className="task-main">
        <div className={`task-title${completed ? " task-title--done" : ""}`} title={task.title}>
          {task.title}
        </div>
        <div className="task-meta">
          {task.priority !== "normal" && (
            <Badge tone={PRIORITY_TONE[task.priority]}>{t(`priority.${task.priority}`)}</Badge>
          )}
          {task.delegated_agent_id !== undefined && (
            <Badge tone="info">{t("taskStatus.delegated")}</Badge>
          )}
          {task.due_at !== undefined && (
            <Badge tone={isOverdue(task.due_at) && !completed ? "danger" : "neutral"}>
              {formatDue(task.due_at)}
            </Badge>
          )}
          {task.estimate_minutes !== undefined && (
            <Badge tone="neutral">{formatMinutes(task.estimate_minutes)}</Badge>
          )}
          {project !== undefined && <Badge tone="info">{project.name}</Badge>}
          {task.status === "inbox" && <Badge tone="neutral">{t("taskStatus.inbox")}</Badge>}
        </div>
      </div>
    </div>
  );
}

function DelegatedRow({ task, agents }: { task: AgentTask; agents: Agent[] }) {
  const { t } = useLocale();
  const agent = agents.find((a) => a.id === task.agent_id);
  const tone = task.status === "failed" ? "danger" : task.status === "completed" ? "success" : "info";
  return (
    <div className="agent-task-row">
      <div className="agent-task-main">
        <div className="task-title">{task.title}</div>
        <div className="task-meta">
          <Badge tone={tone}>{t(`agentStatus.${task.status}`)}</Badge>
          <Badge tone="neutral">{agent ? agent.name : task.agent_id}</Badge>
          {task.stage !== undefined && <Badge tone="neutral">{task.stage}</Badge>}
          {task.progress !== undefined && <Badge tone="accent">{formatPercent(task.progress)}</Badge>}
        </div>
        {task.blocked_reason !== undefined && (
          <div className="agent-task-blocked">{task.blocked_reason}</div>
        )}
      </div>
      {task.progress !== undefined && (
        <div className="progress" aria-hidden="true">
          <div className="progress-bar" style={{ width: `${Math.round(task.progress * 100)}%` }} />
        </div>
      )}
    </div>
  );
}

export function MyDayScreen({ onOpenWaiting, refreshKey }: MyDayScreenProps) {
  const { locale, t } = useLocale();
  const [dayState, dayDispatch] = useReducer(dayReducer, initialDayState);
  const [suggestionsState, suggestionsDispatch] = useReducer(
    suggestionsReducer,
    initialSuggestionsState,
  );
  const [autonomy, setAutonomy] = useState<AutonomyLevel>("advisory");
  const [delegatedIds, setDelegatedIds] = useState<Set<string>>(() => new Set());
  const [agentChoices, setAgentChoices] = useState<Record<string, string>>({});
  const [actionStatus, setActionStatus] = useState<string | null>(null);
  const [editing, setEditing] = useState<Task | null>(null);
  const [users, setUsers] = useState<Person[]>([]);
  const [now, setNow] = useState(() => new Date());

  useEffect(() => {
    const timer = globalThis.setInterval(() => setNow(new Date()), 60_000);
    return () => globalThis.clearInterval(timer);
  }, []);

  const client = getDesktopClient();
  const today = useMemo(() => startOfDay(now), [now]);

  // Люди для передачи задачи человеку (делегирование, —3.2).
  useEffect(() => {
    let cancelled = false;
    void client
      .invoke<Person[]>("list_users")
      .then((loaded) => {
        if (!cancelled) setUsers(loaded);
      })
      .catch(() => {
        if (!cancelled) setUsers([]);
      });
    return () => {
      cancelled = true;
    };
  }, [client]);

  const dataState = useDayData(refreshKey);
  useEffect(() => {
    if (dataState.data) dayDispatch({ type: "load", tasks: dataState.data.tasks });
  }, [dataState.data]);

  const personalInput = useMemo(
    () => ({
      now,
      tasks: dayState.tasks,
      events: dataState.data?.events ?? [],
      blocks: dataState.data?.blocks ?? [],
      agentTasks: dataState.data?.agentTasks ?? [],
      approvals: dataState.data?.hitl ?? [],
    }),
    [dataState.data, now, dayState.tasks],
  );
  const localCards = useMemo(() => deriveSupervisorCards(personalInput), [personalInput, locale]);
  // Сквозной вызов Personal Supervisor в Core; при недоступной команде — зеркало.
  const [analysedCards, setAnalysedCards] = useState<SupervisorCard[] | null>(null);
  useEffect(() => {
    let cancelled = false;
    void analyzeCommitments(personalInput).then((cards) => {
      if (!cancelled) setAnalysedCards(cards);
    });
    return () => {
      cancelled = true;
    };
  }, [personalInput]);
  const cards = useMemo(
    () => mergeCards(dataState.data?.suggestions ?? [], analysedCards ?? localCards),
    [analysedCards, dataState.data, localCards, locale],
  );

  useEffect(() => {
    suggestionsDispatch({
      type: "load",
      suggestions: cards.map((card) => card.suggestion),
      at: now.toISOString(),
    });
  }, [cards, now]);

  const cardsById = useMemo(
    () => new Map(cards.map((card) => [card.suggestion.id, card])),
    [cards],
  );
  const activeCards = suggestionsState.active
    .map((suggestion) => cardsById.get(suggestion.id) ?? cardFromSuggestion(suggestion));

  const load = useMemo(
    () =>
      dayLoad({
        now,
        tasks: dayState.tasks,
        events: dataState.data?.events ?? [],
        blocks: dataState.data?.blocks ?? [],
      }),
    [dataState.data, now, dayState.tasks],
  );
  const stalled = useMemo(() => stalledTasks(dayState.tasks, now), [dayState.tasks, now]);
  const candidates = useMemo(
    () => delegationCandidates(dayState.tasks).filter((task) => !delegatedIds.has(task.id)),
    [dayState.tasks, delegatedIds],
  );
  const agents = dataState.data?.agents ?? [];

  const projects = useMemo(() => dataState.data?.projects ?? [], [dataState.data]);

  const toggleComplete = useCallback(
    (task: Task, completed: boolean) => {
      const at = new Date().toISOString();
      dayDispatch({ type: "toggle_complete", taskId: task.id, completed, at });
      void client
        .invoke("update_task", {
          cmd: { task_id: task.id, status: completed ? "completed" : "planned" },
        })
        .catch(() => {
          dayDispatch({ type: "toggle_complete", taskId: task.id, completed: !completed, at });
        });
    },
    [client],
  );

  // Сохранение правок из модалки: изменённые поля уходят одним PATCH.
  // Сохранение правок из модалки: изменённые поля уходят одним PATCH,
  // правило повтора — отдельной командой (undefined — правило не трогать).
  const saveTask = useCallback(
    (cmd: UpdateTaskCommand | null, recurrence: RecurrenceRule | null | undefined) => {
      const withRecurrence = (task: Task): Task =>
        recurrence === undefined ? task : { ...task, recurrence: recurrence ?? undefined };
      const saveRecurrence = (taskId: string) => {
        if (recurrence === undefined) return;
        const call =
          recurrence === null
            ? client.invoke("clear_task_recurrence", { task_id: taskId, taskId })
            : client.invoke("set_task_recurrence", {
                cmd: { task_id: taskId, ...recurrence },
              });
        void call.catch(() => setActionStatus(t("myday.saveFailed")));
      };
      if (cmd === null) {
        if (editing !== null) {
          dayDispatch({ type: "update", task: withRecurrence(editing) });
          saveRecurrence(editing.id);
        }
        return;
      }
      void client
        .invoke<Task>("update_task", { cmd })
        .then((updated) => {
          dayDispatch({ type: "update", task: withRecurrence(updated) });
          saveRecurrence(cmd.task_id);
        })
        .catch(() => {
          setActionStatus(t("myday.saveFailed"));
        });
    },
    [client, editing, t],
  );

  // Отмена делегирования: задача возвращается владельцу, статус — в планы.
  const undelegateTask = useCallback(
    (taskId: string) => {
      void client
        .invoke<Task>("undelegate_task", { task_id: taskId, taskId })
        .then((restored) => {
          dayDispatch({ type: "update", task: restored });
        })
        .catch(() => {
          setActionStatus(t("myday.saveFailed"));
        });
    },
    [client, t],
  );

  const resolveSuggestion = useCallback(
    (card: SupervisorCard, action: "accept" | "snooze" | "suppress") => {
      const id = card.suggestion.id;
      if (action === "snooze") {
        const until = new Date(Date.now() + 24 * 60 * 60 * 1000).toISOString();
        suggestionsDispatch({ type: "snooze", id, until });
      } else if (action === "suppress") {
        suggestionsDispatch({
          type: "suppress",
          id,
          fingerprint: suggestionFingerprint(card.suggestion),
        });
      } else {
        suggestionsDispatch({ type: "accept", id });
      }
      void client
        .invoke("resolve_planning_suggestion", { id, action })
        .catch(() => undefined);
    },
    [client],
  );

  const delegateTask = useCallback(
    (task: Task, agentId: string, instructions?: string) => {
      void client
        .invoke("delegate_task", {
          cmd: { task_id: task.id, agent_id: agentId, instructions: instructions || undefined },
        })
        .then(() => {
          setDelegatedIds((prev) => new Set(prev).add(task.id));
          setActionStatus(t("myday.delegatedFlash", { title: task.title }));
        })
        .catch((err: unknown) => {
          setActionStatus(err instanceof Error ? err.message : t("myday.delegateFailed"));
        });
    },
    [client, t],
  );

  const groups = useMemo(() => groupTasksForDay(dayState.tasks, now), [dayState.tasks, now]);
  const obligations = [...groups.overdue, ...groups.dueToday, ...groups.scheduledToday, ...groups.unscheduled];

  // Поручения агентам: живые — за неделю, завершённые — за сутки (старые
  // записи не заполняют My Day — полная история остаётся во вкладке Agents).
  const delegated = useMemo(
    () => splitDelegated(dataState.data?.agentTasks ?? [], now),
    [dataState.data, now],
  );

  // Конфликты дня (—4.5): пересечения, перегрузка, риск срока — с действиями.
  const conflicts = useMemo(
    () =>
      detectConflicts({
        day: today,
        events: dataState.data?.events ?? [],
        blocks: dataState.data?.blocks ?? [],
        tasks: dayState.tasks,
        now,
      }),
    [today, dataState.data, dayState.tasks, now],
  );

  // Перемещение блока мышью (drag&drop шкалы) или действием конфликта.
  // Перемещение блоков мышью (drag&drop шкалы) или действием конфликта:
  // изменения уходят одним батчем, данные перечитываются один раз.
  const moveBlocks = useCallback(
    (moves: readonly { id: string; start: Date; end: Date }[]) => {
      void Promise.all(
        moves.map((move) =>
          client.invoke("move_time_block", {
            block_id: move.id,
            blockId: move.id,
            start: move.start.toISOString(),
            end: move.end.toISOString(),
          }),
        ),
      )
        .then(() => dataState.reload())
        .catch(() => setActionStatus(t("myday.moveFailed")));
    },
    [client, dataState.reload, t],
  );

  const moveBlock = useCallback(
    (blockId: string, start: Date, end: Date) => moveBlocks([{ id: blockId, start, end }]),
    [moveBlocks],
  );

  // Разрешение пересечения: блоки кластера раскладываются по времени …
  // встречи неподвижны, длительности сохраняются (одно действие на кластер).
  const restackConflict = useCallback(
    (conflict: CalendarConflict) => {
      const inCluster = (id: string) => conflict.overlapping_ids.includes(id);
      const items = [
        ...(dataState.data?.events ?? [])
          .filter((event) => inCluster(event.id))
          .map((event) => ({
            id: event.id,
            start: new Date(event.start),
            end: new Date(event.end),
            movable: false,
          })),
        ...(dataState.data?.blocks ?? [])
          .filter((block) => inCluster(block.id))
          .map((block) => ({
            id: block.id,
            start: new Date(block.start),
            end: new Date(block.end),
            movable: true,
          })),
      ];
      moveBlocks(planOverlapRestack(items));
    },
    [dataState.data, moveBlocks],
  );
  const pendingDecisions = (dataState.data?.hitl ?? []).filter(
    (r) => r.state === "pending" || r.state === "deferred",
  ).length;

  const renderTask = (task: Task) => (
    <TaskRow
      task={task}
      projects={projects}
      onToggle={(target) => toggleComplete(target, target.status !== "completed")}
    />
  );

  return (
    <div className="screen myday">
      <header className="screen-header">
        <div>
          <h1>My Day</h1>
          <div className="screen-subtitle">
            {formatDayLabel(today, now)} — {tPlural("myday.obligationsCount", obligations.length)}
            {todayLoadMinutes(groups) > 0 && <> · {t("myday.est", { time: formatMinutes(todayLoadMinutes(groups)) })}</>}
            {load.overloaded && (
              <>
                {" · "}
                <Badge tone="danger" title={t("myday.overloadTitle")}>
                  {t("myday.overloadBadge", { used: formatMinutes(load.loadMinutes), budget: formatMinutes(load.budgetMinutes) })}
                </Badge>
              </>
            )}
          </div>
        </div>
      </header>

      <QuickAdd
        projects={projects}
        autoFocus
        onCreateStart={(task) => dayDispatch({ type: "add_optimistic", task })}
        onCreateSuccess={(tempId, task) => dayDispatch({ type: "confirm_add", tempId, task })}
        onCreateError={(tempId) => dayDispatch({ type: "fail_add", tempId })}
      />

      {dataState.error !== undefined && (
        <Card title={t("myday.loadFailed")} subtitle={dataState.error}>
          <Button onClick={dataState.reload}>{t("common.retry")}</Button>
        </Card>
      )}
      {dataState.loading && dataState.data === undefined && <Skeleton lines={5} />}

      <div className="myday-grid">
        <section className="myday-timeline" aria-label={t("myday.timelineAria")}>
          <h2>{t("myday.timeline")}</h2>
          <DayTimeline
            events={dataState.data?.events ?? []}
            blocks={dataState.data?.blocks ?? []}
            day={today}
            now={now}
            onMoveBlock={moveBlock}
          />
        </section>

        <div className="myday-sections">
          {conflicts.length > 0 && (
            <section aria-label={t("myday.conflictsTitle")}>
              <h2>{t("myday.conflictsTitle")}</h2>
              <Card padded={false} className="task-list">
                {conflicts.map((conflict, index) => {
                  const conflictTask = dayState.tasks.find((task) => task.id === conflict.subject);
                  const hasBlock = conflict.overlapping_ids.some((id) =>
                    (dataState.data?.blocks ?? []).some((block) => block.id === id),
                  );
                  return (
                    <div className="task-row" key={`${conflict.kind}-${index}`}>
                      <div className="task-main">
                        <div className="task-meta">
                          <Badge tone="danger">{t(CONFLICT_KIND_LABELS[conflict.kind])}</Badge>
                          <span>{conflict.message}</span>
                        </div>
                      </div>
                      <div className="delegate-actions">
                        {conflict.kind === "deadline_risk" && conflictTask !== undefined && (
                          <Button size="sm" variant="secondary" onClick={() => setEditing(conflictTask)}>
                            {t("myday.conflictOpenTask")}
                          </Button>
                        )}
                        {conflict.kind === "event_overlap" && hasBlock && (
                          <Button
                            size="sm"
                            variant="secondary"
                            onClick={() => restackConflict(conflict)}
                          >
                            {t("myday.restack")}
                          </Button>
                        )}
                      </div>
                    </div>
                  );
                })}
              </Card>
            </section>
          )}

          <section aria-label={t("myday.obligations")}>
            <h2>{t("myday.obligations")}</h2>
            {obligations.length === 0 ? (
              <EmptyState
                compact
                title={t("myday.nothingDue")}
                description={t("myday.nothingDueDesc")}
              />
            ) : (
              <VirtualList
                items={obligations}
                itemHeight={TASK_ROW_HEIGHT}
                height={Math.min(TASK_LIST_HEIGHT, obligations.length * TASK_ROW_HEIGHT)}
                getKey={(task) => task.id}
                renderItem={renderTask}
                onActivate={setEditing}
                ariaLabel={t("myday.todayObligations")}
              />
            )}
            {groups.upcoming.length > 0 && (
              <details className="myday-details">
                <summary>{t("myday.laterCount", { count: groups.upcoming.length })}</summary>
                <VirtualList
                  items={groups.upcoming}
                  itemHeight={TASK_ROW_HEIGHT}
                  height={Math.min(TASK_LIST_HEIGHT, groups.upcoming.length * TASK_ROW_HEIGHT)}
                  getKey={(task) => task.id}
                  renderItem={renderTask}
                  onActivate={setEditing}
                  ariaLabel={t("myday.upcoming")}
                />
              </details>
            )}
          </section>

          <section aria-label={t("myday.delegated")}>
            <h2>{t("myday.delegated")}</h2>
            {delegated.attention.length === 0 && delegated.recent.length === 0 ? (
              <EmptyState compact title={t("myday.noDelegated")} description={t("myday.noDelegatedDesc")} />
            ) : (
              <>
                {delegated.attention.length > 0 && (
                  <Card padded={false} className="agent-task-list">
                    {delegated.attention.map((task) => (
                      <DelegatedRow
                        key={task.id}
                        task={task}
                        agents={dataState.data?.agents ?? []}
                      />
                    ))}
                  </Card>
                )}
                {delegated.recent.length > 0 && (
                  <details className="myday-details">
                    <summary>
                      {t("myday.delegatedDoneCount", { count: delegated.recent.length })}
                    </summary>
                    <Card padded={false} className="agent-task-list">
                      {delegated.recent.map((task) => (
                        <DelegatedRow
                          key={task.id}
                          task={task}
                          agents={dataState.data?.agents ?? []}
                        />
                      ))}
                    </Card>
                  </details>
                )}
              </>
            )}
          </section>

          <section aria-label={t("myday.waitingApprovals")}>
            <Card
              title={t("myday.waitingApprovals")}
              subtitle={
                pendingDecisions > 0
                  ? tPlural("myday.decisionsNeedInput", pendingDecisions)
                  : t("myday.nothingWaiting")
              }
              actions={
                <Button size="sm" onClick={onOpenWaiting} disabled={onOpenWaiting === undefined}>
                  {t("myday.review")}
                </Button>
              }
            >
              {pendingDecisions > 0 && <Badge tone="warning">{t("myday.pendingBadge", { count: pendingDecisions })}</Badge>}
            </Card>
          </section>

          <section aria-label={t("myday.supervisorRecs")}>
            <h2>{t("myday.supervisorRecs")}</h2>
            <AutonomyToggle value={autonomy} onChange={setAutonomy} />
            {actionStatus !== null && (
              <p className="myday-status" role="status">
                {actionStatus}
              </p>
            )}
            <Recommendations
              cards={activeCards}
              autonomy={autonomy}
              onApply={(card) => resolveSuggestion(card, "accept")}
              onSnooze={(card) => resolveSuggestion(card, "snooze")}
              onSuppress={(card) => resolveSuggestion(card, "suppress")}
            />
          </section>

          {stalled.length > 0 && (
            <section aria-label={t("myday.stalled")}>
              <h2>{t("myday.stalled")}</h2>
              <Card padded={false} className="task-list">
                {stalled.map((task) => (
                  <div className="task-row" key={task.id}>
                    <div className="task-main">
                      <div className="task-title">{task.title}</div>
                      <div className="task-meta">
                        <Badge tone="warning">{t(`taskStatus.${task.status}`)}</Badge>
                        <span className="recommendation-targets">
                          {t("myday.noUpdates", { days: Math.floor((now.getTime() - new Date(task.updated_at).getTime()) / 86_400_000) })}
                        </span>
                      </div>
                    </div>
                  </div>
                ))}
              </Card>
            </section>
          )}

          <section aria-label={t("myday.delegationCandidates")}>
            <h2>{t("myday.delegationCandidates")}</h2>
            {candidates.length === 0 ? (
              <EmptyState
                compact
                title={t("myday.noCandidates")}
                description={t("myday.noCandidatesDesc")}
              />
            ) : (
              <Card padded={false} className="task-list">
                {candidates.map((task) => {
                  const agentId = agentChoices[task.id] ?? agents[0]?.id ?? "";
                  return (
                    <div className="task-row" key={task.id}>
                      <div className="task-main">
                        <div className="task-title">{task.title}</div>
                        <div className="task-meta">
                          <Badge tone="info">{t(`priority.${task.priority}`)}</Badge>
                          {task.estimate_minutes !== undefined && (
                            <Badge tone="neutral">{formatMinutes(task.estimate_minutes)}</Badge>
                          )}
                        </div>
                      </div>
                      <div className="delegate-actions">
                        <select
                          className="select"
                          aria-label={t("myday.agentFor", { title: task.title })}
                          value={agentId}
                          disabled={agents.length === 0}
                          onChange={(event) =>
                            setAgentChoices((prev) => ({ ...prev, [task.id]: event.target.value }))
                          }
                        >
                          {agents.map((agent) => (
                            <option key={agent.id} value={agent.id}>
                              {agent.name}
                            </option>
                          ))}
                        </select>
                        <Button
                          size="sm"
                          variant="primary"
                          disabled={agentId === ""}
                          onClick={() => delegateTask(task, agentId)}
                        >
                          {t("myday.delegate")}
                        </Button>
                      </div>
                    </div>
                  );
                })}
              </Card>
            )}
          </section>

          <section aria-label={t("myday.completed")}>
            <h2>{t("myday.completed")}</h2>
            {groups.completed.length === 0 ? (
              <EmptyState compact title={t("myday.nothingCompleted")} description={t("myday.nothingCompletedDesc")} />
            ) : (
              <VirtualList
                items={groups.completed}
                itemHeight={TASK_ROW_HEIGHT}
                height={Math.min(TASK_LIST_HEIGHT, groups.completed.length * TASK_ROW_HEIGHT)}
                getKey={(task) => task.id}
                renderItem={renderTask}
                onActivate={setEditing}
                ariaLabel={t("myday.completedTasks")}
              />
            )}
          </section>
        </div>
      </div>

      <TaskEditModal
        task={editing}
        agents={agents}
        users={users}
        onClose={() => setEditing(null)}
        onSave={saveTask}
        onDelegate={(taskId, agentId, instructions) => {
          const target = dayState.tasks.find((task) => task.id === taskId);
          if (target !== undefined) delegateTask(target, agentId, instructions);
        }}
        onUndelegate={undelegateTask}
      />
    </div>
  );
}

// --- Загрузка данных экрана -------------------------------------------------

interface DayData {
  tasks: Task[];
  events: CalendarEvent[];
  blocks: TimeBlock[];
  agentTasks: AgentTask[];
  agents: Agent[];
  hitl: HITLRequestWithContext[];
  projects: Project[];
  suggestions: PlanningSuggestion[];
}

function useDayData(refreshKey?: number) {
  const client = getDesktopClient();
  // Лёгкая обёртка useAsync инлайнится здесь же: данные экрана загружаются одним батчем.
  const [data, setData] = useState<DayData | undefined>(undefined);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | undefined>(undefined);
  const [nonce, setNonce] = useState(0);

  useEffect(() => {
    let cancelled = false;
    setLoading(true);
    const day = new Date();
    const from = startOfDay(day).toISOString();
    const to = addDays(startOfDay(day), 1).toISOString();

    Promise.all([
      client.invoke<Task[]>("list_tasks"),
      client.invoke<CalendarEvent[]>("list_calendar_events", { from, to }),
      client.invoke<TimeBlock[]>("list_time_blocks", { day: dayKey(day) }).catch(() => [] as TimeBlock[]),
      client.invoke<AgentTask[]>("list_agent_tasks"),
      client.invoke<Agent[]>("list_agents").catch(() => [] as Agent[]),
      client.invoke<HITLRequestWithContext[]>("list_hitl_requests"),
      client.invoke<Project[]>("list_projects").catch(() => [] as Project[]),
      client
        .invoke<PlanningSuggestion[]>("list_planning_suggestions", { day: dayKey(day) })
        .catch(() => [] as PlanningSuggestion[]),
    ])
      .then(([tasks, events, blocks, agentTasks, agents, hitl, projects, suggestions]) => {
        if (cancelled) return;
        setData({ tasks, events, blocks, agentTasks, agents, hitl, projects, suggestions });
        setError(undefined);
      })
      .catch((err: unknown) => {
        if (cancelled) return;
        setError(err instanceof Error ? err.message : String(err));
      })
      .finally(() => {
        if (!cancelled) setLoading(false);
      });

    return () => {
      cancelled = true;
    };
  }, [client, nonce, refreshKey]);

  return {
    data,
    loading,
    error,
    reload: () => setNonce((n) => n + 1),
  };
}
