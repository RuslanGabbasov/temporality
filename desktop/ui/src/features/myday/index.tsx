/**
 * My Day — &#1086;&#1089;&#1085;&#1086;&#1074;&#1085;&#1086;&#1081; &#1101;&#1082;&#1088;&#1072;&#1085; &#1077;&#1078;&#1077;&#1076;&#1085;&#1077;&#1074;&#1085;&#1086;&#1081; &#1088;&#1072;&#1073;&#1086;&#1090;&#1099; (§3.2, §19.1):
 * &#1082;&#1072;&#1083;&#1077;&#1085;&#1076;&#1072;&#1088;&#1085;&#1072;&#1103; &#1096;&#1082;&#1072;&#1083;&#1072; &#1076;&#1085;&#1103;, &#1086;&#1073;&#1103;&#1079;&#1072;&#1090;&#1077;&#1083;&#1100;&#1089;&#1090;&#1074;&#1072;, &#1076;&#1077;&#1083;&#1077;&#1075;&#1080;&#1088;&#1086;&#1074;&#1072;&#1085;&#1085;&#1099;&#1077; &#1072;&#1075;&#1077;&#1085;&#1090;&#1072;&#1084; &#1079;&#1072;&#1076;&#1072;&#1095;&#1080;,
 * &#1086;&#1078;&#1080;&#1076;&#1072;&#1102;&#1097;&#1080;&#1077; &#1089;&#1086;&#1075;&#1083;&#1072;&#1089;&#1086;&#1074;&#1072;&#1085;&#1080;&#1103;, &#1088;&#1077;&#1082;&#1086;&#1084;&#1077;&#1085;&#1076;&#1072;&#1094;&#1080;&#1080; Supervisor, &#1073;&#1099;&#1089;&#1090;&#1088;&#1099;&#1081; &#1074;&#1074;&#1086;&#1076; &#1079;&#1072;&#1076;&#1072;&#1095;,
 * &#1089;&#1077;&#1082;&#1094;&#1080;&#1103; «&#1042;&#1099;&#1087;&#1086;&#1083;&#1085;&#1077;&#1085;&#1086;» (&#1079;&#1072;&#1076;&#1072;&#1095;&#1080; &#1085;&#1077; &#1080;&#1089;&#1095;&#1077;&#1079;&#1072;&#1102;&#1090; &#1080;&#1079; &#1080;&#1089;&#1090;&#1086;&#1088;&#1080;&#1080;).
 */

import { useCallback, useEffect, useMemo, useReducer, useState } from "react";

import type {
  Agent,
  AgentTask,
  CalendarEvent,
  HITLRequestWithContext,
  PlanningSuggestion,
  Project,
  Task,
  TimeBlock,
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
import { AutonomyToggle } from "./AutonomyToggle";
import type { AutonomyLevel } from "./autonomy";
import { dayReducer, initialDayState } from "./dayReducer";
import { groupTasksForDay, todayLoadMinutes } from "./grouping";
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
import "./myday.css";

export interface MyDayScreenProps {
  /** &#1054;&#1090;&#1082;&#1088;&#1099;&#1090;&#1100; Waiting for Me (&#1089;&#1095;&#1105;&#1090;&#1095;&#1080;&#1082; &#1089;&#1086;&#1075;&#1083;&#1072;&#1089;&#1086;&#1074;&#1072;&#1085;&#1080;&#1081;). */
  onOpenWaiting?: () => void;
  /** &#1048;&#1085;&#1082;&#1088;&#1077;&#1084;&#1077;&#1085;&#1090; — &#1092;&#1086;&#1088;&#1089;&#1080;&#1088;&#1091;&#1077;&#1090; &#1087;&#1077;&#1088;&#1077;&#1079;&#1072;&#1075;&#1088;&#1091;&#1079;&#1082;&#1091; &#1076;&#1072;&#1085;&#1085;&#1099;&#1093; (&#1085;&#1072;&#1087;&#1088;&#1080;&#1084;&#1077;&#1088;, &#1087;&#1086;&#1089;&#1083;&#1077; &#1073;&#1099;&#1089;&#1090;&#1088;&#1086;&#1075;&#1086; &#1074;&#1074;&#1086;&#1076;&#1072;). */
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

function TaskRow({ task, projects }: { task: Task; projects: Project[] }) {
  const project = projects.find((p) => p.id === task.project_id);
  const completed = task.status === "completed";
  return (
    <div className="task-row">
      <span className={`task-check${completed ? " task-check--on" : ""}`} aria-hidden="true">
        {completed ? "&#10003;" : ""}
      </span>
      <div className="task-main">
        <div className={`task-title${completed ? " task-title--done" : ""}`} title={task.title}>
          {task.title}
        </div>
        <div className="task-meta">
          {task.priority !== "normal" && (
            <Badge tone={PRIORITY_TONE[task.priority]}>{task.priority}</Badge>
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
          {task.status === "inbox" && <Badge tone="neutral">new</Badge>}
        </div>
      </div>
    </div>
  );
}

function DelegatedRow({ task, agents }: { task: AgentTask; agents: Agent[] }) {
  const agent = agents.find((a) => a.id === task.agent_id);
  const tone = task.status === "failed" ? "danger" : task.status === "completed" ? "success" : "info";
  return (
    <div className="agent-task-row">
      <div className="agent-task-main">
        <div className="task-title">{task.title}</div>
        <div className="task-meta">
          <Badge tone={tone}>{task.status}</Badge>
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
  const [dayState, dayDispatch] = useReducer(dayReducer, initialDayState);
  const [suggestionsState, suggestionsDispatch] = useReducer(
    suggestionsReducer,
    initialSuggestionsState,
  );
  const [autonomy, setAutonomy] = useState<AutonomyLevel>("advisory");
  const [delegatedIds, setDelegatedIds] = useState<Set<string>>(() => new Set());
  const [agentChoices, setAgentChoices] = useState<Record<string, string>>({});
  const [actionStatus, setActionStatus] = useState<string | null>(null);
  const [now, setNow] = useState(() => new Date());

  useEffect(() => {
    const timer = globalThis.setInterval(() => setNow(new Date()), 60_000);
    return () => globalThis.clearInterval(timer);
  }, []);

  const client = getDesktopClient();
  const today = useMemo(() => startOfDay(now), [now]);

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
  const localCards = useMemo(() => deriveSupervisorCards(personalInput), [personalInput]);
  // &#1057;&#1082;&#1074;&#1086;&#1079;&#1085;&#1086;&#1081; &#1074;&#1099;&#1079;&#1086;&#1074; Personal Supervisor &#1074; Core; &#1087;&#1088;&#1080; &#1085;&#1077;&#1076;&#1086;&#1089;&#1090;&#1091;&#1087;&#1085;&#1086;&#1081; &#1082;&#1086;&#1084;&#1072;&#1085;&#1076;&#1077; — &#1079;&#1077;&#1088;&#1082;&#1072;&#1083;&#1086;.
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
    [analysedCards, dataState.data, localCards],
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
    (task: Task, agentId: string) => {
      void client
        .invoke("delegate_task", { cmd: { task_id: task.id, agent_id: agentId } })
        .then(() => {
          setDelegatedIds((prev) => new Set(prev).add(task.id));
          setActionStatus(`Delegated «${task.title}» to the agent.`);
        })
        .catch((err: unknown) => {
          setActionStatus(err instanceof Error ? err.message : "Failed to delegate the task.");
        });
    },
    [client],
  );

  const groups = useMemo(() => groupTasksForDay(dayState.tasks, now), [dayState.tasks, now]);
  const obligations = [...groups.overdue, ...groups.dueToday, ...groups.scheduledToday, ...groups.unscheduled];
  const pendingDecisions = (dataState.data?.hitl ?? []).filter(
    (r) => r.state === "pending" || r.state === "deferred",
  ).length;

  const renderTask = (task: Task) => <TaskRow task={task} projects={projects} />;

  return (
    <div className="screen myday">
      <header className="screen-header">
        <div>
          <h1>My Day</h1>
          <div className="screen-subtitle">
            {formatDayLabel(today, now)} · {obligations.length} obligation
            {obligations.length === 1 ? "" : "s"}
            {todayLoadMinutes(groups) > 0 && <> · est. {formatMinutes(todayLoadMinutes(groups))}</>}
            {load.overloaded && (
              <>
                {" · "}
                <Badge tone="danger" title="&#1054;&#1073;&#1103;&#1079;&#1072;&#1090;&#1077;&#1083;&#1100;&#1089;&#1090;&#1074; &#1073;&#1086;&#1083;&#1100;&#1096;&#1077; &#1088;&#1072;&#1073;&#1086;&#1095;&#1077;&#1075;&#1086; &#1074;&#1088;&#1077;&#1084;&#1077;&#1085;&#1080; (§14.2)">
                  Overload {formatMinutes(load.loadMinutes)} / {formatMinutes(load.budgetMinutes)}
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
        <Card title="Failed to load My Day" subtitle={dataState.error}>
          <Button onClick={dataState.reload}>Retry</Button>
        </Card>
      )}
      {dataState.loading && dataState.data === undefined && <Skeleton lines={5} />}

      <div className="myday-grid">
        <section className="myday-timeline" aria-label="Day timeline">
          <h2>Timeline</h2>
          <DayTimeline
            events={dataState.data?.events ?? []}
            blocks={dataState.data?.blocks ?? []}
            day={today}
            now={now}
          />
        </section>

        <div className="myday-sections">
          <section aria-label="Obligations">
            <h2>Obligations</h2>
            {obligations.length === 0 ? (
              <EmptyState
                compact
                title="Nothing due"
                description="Tasks with deadlines and schedules for today will appear here."
              />
            ) : (
              <VirtualList
                items={obligations}
                itemHeight={TASK_ROW_HEIGHT}
                height={Math.min(TASK_LIST_HEIGHT, obligations.length * TASK_ROW_HEIGHT)}
                getKey={(task) => task.id}
                renderItem={renderTask}
                onActivate={(task) => toggleComplete(task, task.status !== "completed")}
                ariaLabel="Today's obligations"
              />
            )}
            {groups.upcoming.length > 0 && (
              <details className="myday-details">
                <summary>Later ({groups.upcoming.length})</summary>
                <VirtualList
                  items={groups.upcoming}
                  itemHeight={TASK_ROW_HEIGHT}
                  height={Math.min(TASK_LIST_HEIGHT, groups.upcoming.length * TASK_ROW_HEIGHT)}
                  getKey={(task) => task.id}
                  renderItem={renderTask}
                  onActivate={(task) => toggleComplete(task, task.status !== "completed")}
                  ariaLabel="Upcoming tasks"
                />
              </details>
            )}
          </section>

          <section aria-label="Delegated to agents">
            <h2>Delegated to agents</h2>
            {(dataState.data?.agentTasks ?? []).length === 0 ? (
              <EmptyState compact title="No delegated tasks" description="Delegate a task and track its progress here." />
            ) : (
              <Card padded={false} className="agent-task-list">
                {(dataState.data?.agentTasks ?? []).map((task) => (
                  <DelegatedRow
                    key={task.id}
                    task={task}
                    agents={dataState.data?.agents ?? []}
                  />
                ))}
              </Card>
            )}
          </section>

          <section aria-label="Waiting for approvals">
            <Card
              title="Waiting for approvals"
              subtitle={
                pendingDecisions > 0
                  ? `${pendingDecisions} decision${pendingDecisions === 1 ? "" : "s"} need your input`
                  : "Nothing is waiting for your decision"
              }
              actions={
                <Button size="sm" onClick={onOpenWaiting} disabled={onOpenWaiting === undefined}>
                  Review
                </Button>
              }
            >
              {pendingDecisions > 0 && <Badge tone="warning">{pendingDecisions} pending</Badge>}
            </Card>
          </section>

          <section aria-label="Supervisor recommendations">
            <h2>Supervisor recommendations</h2>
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
            <section aria-label="Tasks without movement">
              <h2>Tasks without movement</h2>
              <Card padded={false} className="task-list">
                {stalled.map((task) => (
                  <div className="task-row" key={task.id}>
                    <div className="task-main">
                      <div className="task-title">{task.title}</div>
                      <div className="task-meta">
                        <Badge tone="warning">{task.status}</Badge>
                        <span className="recommendation-targets">
                          no updates for {Math.floor((now.getTime() - new Date(task.updated_at).getTime()) / 86_400_000)} d
                        </span>
                      </div>
                    </div>
                  </div>
                ))}
              </Card>
            </section>
          )}

          <section aria-label="Delegation candidates">
            <h2>Delegation candidates</h2>
            {candidates.length === 0 ? (
              <EmptyState
                compact
                title="No delegation candidates"
                description="Routine tasks with an estimate of an hour or more can be handed to an agent."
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
                          <Badge tone="info">{task.priority}</Badge>
                          {task.estimate_minutes !== undefined && (
                            <Badge tone="neutral">{formatMinutes(task.estimate_minutes)}</Badge>
                          )}
                        </div>
                      </div>
                      <div className="delegate-actions">
                        <select
                          className="select"
                          aria-label={`Agent for ${task.title}`}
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
                          Delegate
                        </Button>
                      </div>
                    </div>
                  );
                })}
              </Card>
            )}
          </section>

          <section aria-label="Completed">
            <h2>Completed</h2>
            {groups.completed.length === 0 ? (
              <EmptyState compact title="Nothing completed yet" description="Completed tasks stay here — history is never lost." />
            ) : (
              <VirtualList
                items={groups.completed}
                itemHeight={TASK_ROW_HEIGHT}
                height={Math.min(TASK_LIST_HEIGHT, groups.completed.length * TASK_ROW_HEIGHT)}
                getKey={(task) => task.id}
                renderItem={renderTask}
                onActivate={(task) => toggleComplete(task, false)}
                ariaLabel="Completed tasks"
              />
            )}
          </section>
        </div>
      </div>
    </div>
  );
}

// --- &#1047;&#1072;&#1075;&#1088;&#1091;&#1079;&#1082;&#1072; &#1076;&#1072;&#1085;&#1085;&#1099;&#1093; &#1101;&#1082;&#1088;&#1072;&#1085;&#1072; -------------------------------------------------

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
  // &#1051;&#1105;&#1075;&#1082;&#1072;&#1103; &#1086;&#1073;&#1105;&#1088;&#1090;&#1082;&#1072; useAsync &#1080;&#1085;&#1083;&#1072;&#1081;&#1085;&#1080;&#1090;&#1089;&#1103; &#1079;&#1076;&#1077;&#1089;&#1100; &#1078;&#1077;: &#1076;&#1072;&#1085;&#1085;&#1099;&#1077; &#1101;&#1082;&#1088;&#1072;&#1085;&#1072; &#1079;&#1072;&#1075;&#1088;&#1091;&#1078;&#1072;&#1102;&#1090;&#1089;&#1103; &#1086;&#1076;&#1085;&#1080;&#1084; &#1073;&#1072;&#1090;&#1095;&#1077;&#1084;.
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
