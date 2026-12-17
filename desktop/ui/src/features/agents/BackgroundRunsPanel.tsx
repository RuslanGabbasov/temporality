/**
 * Фоновые раны (§6.3): все запуски пользователя из журнала наблюдений —
 * в том числе conversation-задачи из чатов, которых нет в списке диалогов.
 * Строки обновляются автоматически; карточка рана показывает итог работы
 * (agent.summary) и компактный трейс, у живого рана карточка тоже обновляется.
 */

import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import type { AgentRun, AgentRunActivity, AgentRunDetail, AgentRunStatus, AgentRunTraceEntry } from "../../api/types";
import { Badge, Button, EmptyState, Markdown, Spinner, cx } from "../../design";
import { useReloadOnEvents, useReloadOnReconnect } from "../../app/useAsync";
import { useConnectionStatus } from "../../app/connection";
import { requestDialogJump } from "./navigation";
import { useLocale, type MessageKey } from "../../i18n";
import { ActivityView, eventInfo, type ActivityConnectionState, type ActivityViewLabels } from "@temporality/ui-core";
import "@temporality/ui-core/activity/activity.css";
import { continueRunTurn, loadAgentRunActivity, loadAgentRunDetail, loadAgentRuns, startRun, stopRun } from "./api";
import { buildPlanView } from "./planView";
import { foldDelegationNodes } from "./runTree";
import { ContinueIcon, PlayIcon, RetryIcon, StopIcon } from "./icons";

const STATUS_TITLES: Record<AgentRunStatus, MessageKey> = {
  running: "agentStatus.running",
  completed: "agentStatus.completed",
  failed: "agentStatus.failed",
  cancelled: "agents.runStatusCancelled",
};

const STATUS_TONES: Record<AgentRunStatus, "accent" | "success" | "danger" | "neutral"> = {
  running: "accent",
  completed: "success",
  failed: "danger",
  cancelled: "neutral",
};

/** Отметки состояний этапов плана (та же семантика, что в панели контекста). */
const PLAN_MARK: Record<string, string> = {
  pending: "○",
  running: "▸",
  done: "✓",
  failed: "✕",
  rework: "↻",
  skipped: "—",
};

const REFRESH_MS = 15000;

/** Фильтры списка фоновых ранов (N-05). */
export type RunsStatusFilter = "all" | "running" | "done" | "failed";

const STATUS_FILTER_MATCH: Record<RunsStatusFilter, (status: AgentRunStatus) => boolean> = {
  all: () => true,
  running: (status) => status === "running",
  done: (status) => status === "completed",
  failed: (status) => status === "failed" || status === "cancelled",
};

/** Поиск по списку ранов (N-05): заголовок, id, проект. */
export function filterRuns(
  runs: readonly AgentRun[],
  query: string,
  status: RunsStatusFilter,
): AgentRun[] {
  const needle = query.trim().toLowerCase();
  return runs.filter((run) => {
    if (!STATUS_FILTER_MATCH[status](run.status)) return false;
    if (needle === "") return true;
    return [run.title, run.run_id, run.project, run.task_id].some((field) =>
      (field ?? "").toLowerCase().includes(needle),
    );
  });
}

function formatTime(value: string | undefined, locale: string): string {
  if (!value) return "";
  return new Date(value).toLocaleString(locale, {
    hour: "2-digit",
    minute: "2-digit",
    day: "numeric",
    month: "short",
  });
}

function formatDuration(from: string | undefined, to: string | undefined, t: Translate): string {
  if (!from || !to) return "";
  const seconds = Math.max(0, Math.round((new Date(to).getTime() - new Date(from).getTime()) / 1000));
  const minutes = Math.floor(seconds / 60);
  const rest = seconds % 60;
  if (minutes === 0) return t("agents.runs.durationSec", { seconds: rest });
  return t("agents.runs.durationMinSec", { minutes, seconds: rest });
}

function formatMs(ms: number, t: Translate): string {
  const seconds = Math.max(1, Math.round(ms / 1000));
  const minutes = Math.floor(seconds / 60);
  const rest = seconds % 60;
  if (minutes === 0) return t("agents.runs.durationSec", { seconds: rest });
  return t("agents.runs.durationMinSec", { minutes, seconds: rest });
}

type Translate = ReturnType<typeof useLocale>["t"];

// Человеческий заголовок строки трейса: тулзы — имя инструмента, модельные
// записи и итог — свои имена, остальное — локализованное имя из общего
// словаря событий (eventCatalog, тот же язык, что в веб-трейсе); последний
// фолбэк — сырой тип.
function traceRowTitle(entry: AgentRunTraceEntry, t: Translate, locale: string): string {
  if (entry.event === "tool.running" || entry.event === "tool.completed" || entry.event === "tool.failed" || entry.event === "tool.blocked") {
    return `⚙ ${entry.text ?? ""}`.trim();
  }
  if (entry.event === "model.reasoning") return t("agents.thinking");
  if (entry.event === "model.completed") return t("agents.runs.traceResponse");
  if (entry.event === "agent.summary") return t("agents.runs.answer");
  const meta = eventInfo(entry.event);
  if (meta !== undefined) return meta[locale === "en" ? "en" : "ru"].title;
  return entry.event;
}

// События потока знаний/подсказок — в одну сводку, как в веб-трейсе.
function isKnowledgeEntry(entry: AgentRunTraceEntry): boolean {
  return entry.event.startsWith("hint.") || entry.event.startsWith("knowledge.");
}

// Свёртка трейса в секции (как foldTrace веба): записи одного хода —
// под шапкой «Ход N», поток знаний — одной сводкой в конце, старт/итог —
// отдельными строками.
type TraceSection =
  | { kind: "rows"; rows: AgentRunTraceEntry[] }
  | { kind: "turn"; turn: number; rows: AgentRunTraceEntry[] }
  | { kind: "knowledge"; rows: AgentRunTraceEntry[] };

function foldTraceSections(trace: AgentRunTraceEntry[]): TraceSection[] {
  const sections: TraceSection[] = [];
  const knowledge: AgentRunTraceEntry[] = [];
  const pushRows = (row: AgentRunTraceEntry) => {
    const last = sections[sections.length - 1];
    if (last !== undefined && last.kind === "rows") last.rows.push(row);
    else sections.push({ kind: "rows", rows: [row] });
  };
  for (const entry of trace) {
    if (isKnowledgeEntry(entry)) {
      knowledge.push(entry);
      continue;
    }
    const turn = entry.turn ?? 0;
    if (turn > 0) {
      const last = sections[sections.length - 1];
      if (last !== undefined && last.kind === "turn" && last.turn === turn) last.rows.push(entry);
      else sections.push({ kind: "turn", turn, rows: [entry] });
      continue;
    }
    pushRows(entry);
  }
  if (knowledge.length > 0) sections.push({ kind: "knowledge", rows: knowledge });
  return sections;
}

// Модификатор строки: тулза / ошибка / рамка рана (start и статусы — приглушённые).
function traceRowClass(entry: AgentRunTraceEntry): string {
  if (entry.event === "tool.failed" || entry.event === "tool.blocked") return "runs-trace__row runs-trace__row--error";
  if (entry.event.startsWith("tool.")) return "runs-trace__row runs-trace__row--tool";
  if (entry.event.startsWith("run.")) return "runs-trace__row runs-trace__row--muted";
  return "runs-trace__row";
}

export function BackgroundRunsPanel({ openRunId }: { openRunId?: string } = {}) {
  const { t, locale } = useLocale();
  // §9.8/§16: единый state-бейдж соединения (disconnected/reconnecting) —
  // тот же вид, что в web-панели Activity: состояние текстом, не только цветом.
  const connection = useConnectionStatus();
  const connectionState: ActivityConnectionState =
    connection.view.phase === "offline"
      ? "disconnected"
      : connection.view.phase === "connecting"
        ? "reconnecting"
        : "connected";
  const [runs, setRuns] = useState<AgentRun[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [detail, setDetail] = useState<AgentRunDetail | null>(null);
  const [detailLoading, setDetailLoading] = useState(false);
  // Activity UI (docs/agent-observability.md §9): снапшот и события протокола
  // того же рана; панель сворачивается — §11.2 «разворачиваемая панель».
  const [activity, setActivity] = useState<AgentRunActivity | null>(null);
  const [activityCollapsed, setActivityCollapsed] = useState(false);
  // Развернутые тела записей трейса и свёрнутые группы — локальное состояние
  // карточки, сбрасывается при открытии другого рана.
  const [expanded, setExpanded] = useState<ReadonlySet<number>>(new Set());
  const [collapsedTurns, setCollapsedTurns] = useState<ReadonlySet<string>>(new Set());
  const [knowledgeOpen, setKnowledgeOpen] = useState(false);
  const selectedRunRef = useRef<string | undefined>(undefined);
  // Навигация по ранам (N-05/N-06, P-04): поиск/фильтры списка, стек
  // родителей для перехода к дочернему рану и возврата.
  const [query, setQuery] = useState("");
  const [statusFilter, setStatusFilter] = useState<RunsStatusFilter>("all");
  const [parentStack, setParentStack] = useState<string[]>([]);
  const [notice, setNotice] = useState<string | null>(null);
  const flash = useCallback((text: string) => {
    setNotice(text);
    window.setTimeout(() => setNotice(null), 3000);
  }, []);

  const toggleRow = useCallback((index: number) => {
    setExpanded((prev) => {
      const next = new Set(prev);
      if (next.has(index)) next.delete(index);
      else next.add(index);
      return next;
    });
  }, []);

  const refresh = useCallback(async () => {
    try {
      setRuns(await loadAgentRuns());
      setError("");
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
    }
  }, []);

  const openRun = useCallback(async (runId: string, fromParent?: string) => {
    if (fromParent !== undefined) setParentStack((prev) => [...prev, fromParent]);
    selectedRunRef.current = runId;
    setDetailLoading(true);
    setExpanded(new Set());
    setCollapsedTurns(new Set());
    setKnowledgeOpen(false);
    setActivityCollapsed(false);
    const [loaded, runActivity] = await Promise.all([loadAgentRunDetail(runId), loadAgentRunActivity(runId)]);
    // Клик по другой строке успел обогнать ответ: показываем только актуальный.
    if (selectedRunRef.current === runId) {
      setDetail(loaded);
      setActivity(runActivity);
      setDetailLoading(false);
    }
  }, []);

  const closeDetail = useCallback(() => {
    selectedRunRef.current = undefined;
    setDetail(null);
    setActivity(null);
    setParentStack([]);
  }, []);

  /** Возврат к родительскому рану (P-04): стек переходов к дочерним ранам. */
  const backToParent = useCallback(() => {
    const parent = parentStack[parentStack.length - 1];
    if (parent === undefined) {
      closeDetail();
      return;
    }
    setParentStack((prev) => prev.slice(0, -1));
    void openRun(parent);
  }, [parentStack, openRun, closeDetail]);

  // Переход из уведомления к рану (N-06): карточка открывается с контекстом.
  useEffect(() => {
    if (openRunId !== undefined && openRunId !== "" && openRunId !== selectedRunRef.current) {
      void openRun(openRunId);
    }
  }, [openRunId, openRun]);

  // --- Операции жизненного цикла Run (R-04/R-06/R-07, §5.2) ----------------

  /** «Продолжить» прерванный Run (R-04): новый заход той же задачи — сервер
   *  подставляет хвост прошлого запуска (PriorTail). Подтверждение — run_id. */
  const continueRunAction = useCallback(async () => {
    const run = detail;
    if (run === null) return;
    if ((run.task_id ?? "") === "") {
      flash(t("agents.runContinueNoTask"));
      return;
    }
    try {
      const started = await startRun({
        task_id: run.task_id,
        project_id: run.project ?? "",
        agent_id: run.agent_id,
      });
      flash(t("agents.runContinueStarted", { id: started.run_id }));
      void refresh();
      if (selectedRunRef.current !== undefined) void openRun(selectedRunRef.current);
    } catch {
      flash(t("agents.runContinueFailed"));
    }
  }, [detail, flash, t, refresh, openRun]);

  /** Перезапуск зависшего хода живого Run (R-04, nudge): сервер подтверждает
   *  принятие; stale/already_gone честно показываются без «успеха». */
  const nudgeRunAction = useCallback(async () => {
    const run = detail;
    if (run === null) return;
    try {
      const result = await continueRunTurn(run.run_id, run.project ?? "", 0);
      flash(
        result.status === "accepted" ? t("agents.runs.nudgeSent") : (result.detail ?? t("agents.runs.nudgeFailed")),
      );
      void refresh();
    } catch {
      flash(t("agents.runs.nudgeFailed"));
    }
  }, [detail, flash, t, refresh]);

  /** Остановка ВСЕГО Run (R-07): подтверждение — cancel_requested (§5.4). */
  const stopRunAction = useCallback(async () => {
    const run = detail;
    if (run === null) return;
    try {
      const result = await stopRun(run.run_id, run.project ?? "");
      flash(result.status === "cancel_requested" ? t("agents.runStopRequested") : t("agents.runStopFailed"));
      void refresh();
      if (selectedRunRef.current !== undefined) void openRun(selectedRunRef.current);
    } catch {
      flash(t("agents.runStopFailed"));
    }
  }, [detail, flash, t, refresh, openRun]);

  useEffect(() => {
    void refresh();
    const timer = window.setInterval(() => {
      void refresh();
      // Открытая карточка живого рана обновляется вместе со списком.
      if (selectedRunRef.current !== undefined) void openRun(selectedRunRef.current);
    }, REFRESH_MS);
    return () => window.clearInterval(timer);
  }, [refresh, openRun]);

  // Итог фонового рана прилетает bus-событием conversation.task_result
  // (тип agent.completed) — обновляем список и открытую карточку сразу,
  // не дожидаясь страхового тика. События run.* держат статусы свежими
  // при переключении экранов (C-06/S-05).
  useReloadOnEvents(refresh, (eventType) =>
    eventType === "agent.completed" || eventType.startsWith("run.") || eventType === "model.nudged",
  );
  useReloadOnEvents(() => {
    if (selectedRunRef.current !== undefined) void openRun(selectedRunRef.current);
  }, (eventType) =>
    eventType === "agent.completed" || eventType.startsWith("run.") || eventType === "model.nudged",
  );
  // R-10/R-11: после reconnect и при старте — сверка с сервером, без
  // устаревших статусов (§5.4).
  useReloadOnReconnect(() => {
    void refresh();
    if (selectedRunRef.current !== undefined) void openRun(selectedRunRef.current);
  });

  // Подписи Activity UI из i18n приложения (§9: служебные подписи — из i18n
  // клиента, локализация состояний — общий словарь ui-core).
  const activityLabels: ActivityViewLabels = useMemo(
    () => ({
      current: t("agents.activity.current"),
      progress: (completed, total) => t("agents.activity.progress", { completed, total }),
      steps: t("agents.activity.steps"),
      feed: t("agents.activity.feed"),
      filters: {
        all: t("agents.activity.filterAll"),
        activity: t("agents.activity.filterActivity"),
        tools: t("agents.activity.filterTools"),
        results: t("agents.activity.filterResults"),
        errors: t("agents.activity.filterErrors"),
        delegation: t("agents.activity.filterDelegation"),
        human: t("agents.activity.filterHuman"),
      },
      raw: t("agents.activity.raw"),
      targets: t("agents.activity.targets"),
      agents: t("agents.activity.agents"),
      openFull: t("agents.activity.openFull"),
      stop: t("agents.activity.stop"),
      annotation: {
        badge: t("agents.activity.annotationBadge"),
        types: {
          progress: t("agents.activity.annotationTypeProgress"),
          summary: t("agents.activity.annotationTypeSummary"),
          explanation: t("agents.activity.annotationTypeExplanation"),
          warning: t("agents.activity.annotationTypeWarning"),
          decision_context: t("agents.activity.annotationTypeDecisionContext"),
          result: t("agents.activity.annotationTypeResult"),
        },
        related: t("agents.activity.annotationRelated"),
        operations: t("agents.activity.annotationOperations"),
        openEvent: t("agents.activity.annotationOpenEvent"),
      },
      connection: {
        connected: t("agents.activity.connectionConnected"),
        reconnecting: t("agents.activity.connectionReconnecting"),
        disconnected: t("agents.activity.connectionDisconnected"),
      },
      feedMore: t("agents.activity.feedMore"),
      focus: {
        title: t("agents.activity.focusTitle"),
        empty: t("agents.activity.focusEmpty"),
        modified: t("agents.activity.focusModified"),
        history: t("agents.activity.focusHistory"),
        showAll: t("agents.activity.focusShowAll"),
        openEvent: t("agents.activity.focusOpenEvent"),
        filterAll: t("agents.activity.focusFilterAll"),
        kinds: {
          file: t("agents.activity.focusKindFile"),
          directory: t("agents.activity.focusKindDirectory"),
          repository: t("agents.activity.focusKindRepository"),
          process: t("agents.activity.focusKindProcess"),
          service: t("agents.activity.focusKindService"),
          url: t("agents.activity.focusKindUrl"),
        },
      },
      health: {
        title: t("agents.activity.healthTitle"),
        warnings: t("agents.activity.healthWarnings"),
        humanRequests: t("agents.activity.healthHumanRequests"),
        errors: t("agents.activity.healthErrors"),
        retries: t("agents.activity.healthRetries"),
        budget: t("agents.activity.healthBudget"),
        validations: t("agents.activity.healthValidations"),
        unresolved: t("agents.activity.healthUnresolved"),
        anomalies: t("agents.activity.healthAnomalies"),
        anomalyKinds: {
          repeated_tool_calls: t("agents.activity.healthAnomalyRepeated"),
          no_progress: t("agents.activity.healthAnomalyNoprogress"),
        },
        sinceProgress: t("agents.activity.healthSinceProgress"),
        activeAgents: t("agents.activity.healthActiveAgents"),
        pendingSubtasks: t("agents.activity.healthPendingSubtasks"),
        tokens: t("agents.activity.healthTokens"),
        cost: t("agents.activity.healthCost"),
        expand: t("agents.activity.healthExpand"),
      },
      graph: {
        title: t("agents.activity.graphTitle"),
        empty: t("agents.activity.graphEmpty"),
        nodes: t("agents.activity.graphNodes"),
        artifacts: t("agents.activity.graphArtifacts"),
        result: t("agents.activity.graphResult"),
        executor: t("agents.activity.graphExecutor"),
        dependencies: t("agents.activity.graphDependencies"),
        openEvent: t("agents.activity.graphOpenEvent"),
        nodeTypes: {
          root: t("agents.activity.graphTypeRoot"),
          step: t("agents.activity.graphTypeStep"),
          branch: t("agents.activity.graphTypeBranch"),
          agent: t("agents.activity.graphTypeAgent"),
          artifact: t("agents.activity.graphTypeArtifact"),
          validation: t("agents.activity.graphTypeValidation"),
        },
      },
      supervisor: {
        title: t("agents.activity.supervisorTitle"),
        empty: t("agents.activity.supervisorEmpty"),
        manage: t("agents.activity.supervisorManage"),
        kinds: {
          cycle: t("agents.activity.supervisorKindCycle"),
          plan_deviation: t("agents.activity.supervisorKindPlanDeviation"),
          budget_risk: t("agents.activity.supervisorKindBudgetRisk"),
          no_progress: t("agents.activity.supervisorKindNoProgress"),
          repeated_tool_calls: t("agents.activity.supervisorKindRepeated"),
        },
        actions: {
          pause_run: t("agents.activity.supervisorActionPause"),
          stop_run: t("agents.activity.supervisorActionStop"),
          stop_operation: t("agents.activity.supervisorActionStopOperation"),
          clarification: t("agents.activity.supervisorActionClarify"),
          request_explanation: t("agents.activity.supervisorActionVerify"),
          restrict_mandate: t("agents.activity.supervisorActionRestrict"),
        },
        reason: t("agents.activity.supervisorReason"),
        openEvent: t("agents.activity.supervisorOpenEvent"),
      },
    }),
    [t],
  );

  if (loading) return <Spinner label={t("agents.loading")} />;

  if (detail !== null) {
    const status = detail.status as AgentRunStatus;
    const plan = activity !== null ? buildPlanView(activity.events) : null;
    const delegation = activity !== null ? foldDelegationNodes(activity.events) : [];
    return (
      <div className="runs-board">
        <div className="runs-board__bar">
          <button type="button" className="runs-board__back" onClick={backToParent}>
            ← {parentStack.length > 0 ? t("agents.runs.backToParent") : t("agents.runs.back")}
          </button>
          <Badge tone={STATUS_TONES[status] ?? "neutral"} dot>
            {t(STATUS_TITLES[status] ?? "agentStatus.idle")}
          </Badge>
          {/* R-04/R-06/R-07 (§5.2): продолжение, перезапуск хода и остановка
              Run — разные серверные операции; исход показывается по ответу. */}
          <span className="runs-card__actions">
            {(status === "failed" || status === "cancelled") && (
              <Button
                size="sm"
                variant="primary"
                icon={<ContinueIcon />}
                title={t("agents.runContinue")}
                aria-label={t("agents.runContinue")}
                onClick={() => void continueRunAction()}
              />
            )}
            {status === "running" && (
              <>
                <Button
                  size="sm"
                  variant="secondary"
                  icon={<RetryIcon />}
                  title={t("agents.runs.nudge")}
                  aria-label={t("agents.runs.nudge")}
                  onClick={() => void nudgeRunAction()}
                />
                <Button
                  size="sm"
                  variant="danger"
                  icon={<StopIcon />}
                  title={t("agents.stopRun")}
                  aria-label={t("agents.stopRun")}
                  onClick={() => void stopRunAction()}
                />
              </>
            )}
            <Button
              size="sm"
              variant="ghost"
              icon={<PlayIcon />}
              title={t("agents.runs.openInDialog")}
              aria-label={t("agents.runs.openInDialog")}
              onClick={() => requestDialogJump({ taskId: detail.task_id || detail.run_id })}
            />
          </span>
        </div>
        {notice !== null && (
          <div className="info-banner" role="status">
            {notice}
          </div>
        )}
        <h3 className="runs-card__title">
          {detail.title}
          {detailLoading && <Spinner label={t("common.loading")} />}
        </h3>
        <div className="runs-card__meta">
          <span>
            {t("agents.runs.started")}: {formatTime(detail.started_at, locale)}
          </span>
          {detail.completed_at && (
            <span>
              {t("agents.runs.finished")}: {formatTime(detail.completed_at, locale)}
              {formatDuration(detail.started_at, detail.completed_at, t) !== "" &&
                ` · ${formatDuration(detail.started_at, detail.completed_at, t)}`}
            </span>
          )}
          {detail.project && <span className="runs-card__chip">{detail.project}</span>}
          {detail.agent_id && <span className="runs-card__chip">{detail.agent_id}</span>}
        </div>
        {/* Activity UI (docs/agent-observability.md §9, §11.2): единая
            панель наблюдаемости рана поверх Unified Activity Protocol —
            Current Activity, прогресс, Semantic Stepper и лента; обновляется
            вместе с карточкой (та же страховочная периодичность). */}
        {activity !== null && (
          <div className="runs-card__activity">
            <ActivityView
              snapshot={activity.snapshot}
              events={activity.events}
              locale={locale}
              title={detail.title}
              executor={detail.agent_id}
              duration={formatDuration(detail.started_at, detail.completed_at ?? new Date().toISOString(), t)}
              labels={activityLabels}
              collapsed={activityCollapsed}
              connection={connectionState}
              onToggleCollapse={() => setActivityCollapsed((value) => !value)}
              canViewRaw
              focus={activity.focus}
              health={activity.health}
              graph={activity.graph}
              supervisor={activity.supervisor}
            />
          </div>
        )}
        {detail.answer !== undefined && detail.answer !== "" && (
          <section className="runs-card__section">
            <h4>{t("agents.runs.answer")}</h4>
            {/* Тот же markdown-стек, что и в чате/web: заголовки, списки, код. */}
            <Markdown content={detail.answer} className="runs-card__answer" />
          </section>
        )}
        {detail.error !== undefined && detail.error !== "" && (
          <div className="error-banner">{detail.error}</div>
        )}
        {/* P-01/P-02: план Run — те же события plan.*, что видит web. */}
        {plan !== null && plan.total > 0 && (
          <section className="runs-card__section">
            <h4>
              {t("agents.contextPlan")} ({t("agents.planProgress", { done: plan.done, total: plan.total })})
            </h4>
            {plan.goal !== "" && <div className="context-plan__goal">{plan.goal}</div>}
            {plan.tasks.map((item) => (
              <div key={item.id} className={`plan-item plan-item--${item.state}`}>
                <span className="plan-item__mark">{PLAN_MARK[item.state]}</span>
                <span className="plan-item__text">{item.id}</span>
                {item.agentId !== undefined && <span className="plan-item__agent"> · {item.agentId}</span>}
              </div>
            ))}
            <div className="plan-bar">
              <i style={{ width: plan.total > 0 ? `${(plan.done / plan.total) * 100}%` : "0%" }} />
            </div>
          </section>
        )}
        {/* P-03/P-04: дерево делегирования с переходом к дочернему Run
            (стек родителей хранит путь возврата). */}
        {delegation.length > 0 && (
          <section className="runs-card__section">
            <h4>{t("agents.runs.delegation")}</h4>
            <ul className="runs-delegation">
              {delegation.map((node) => (
                <li key={node.childRunId} className="runs-delegation__node">
                  <button
                    type="button"
                    className="runs-delegation__row"
                    title={t("agents.runs.openChild")}
                    onClick={() => void openRun(node.childRunId, detail.run_id)}
                  >
                    <Badge tone={STATUS_TONES[node.status === "incomplete" ? "failed" : node.status] ?? "neutral"}>
                      {t(
                        node.status === "running"
                          ? "agentStatus.running"
                          : node.status === "completed"
                            ? "agentStatus.completed"
                            : node.status === "failed"
                              ? "agentStatus.failed"
                              : "agents.runs.incomplete",
                      )}
                    </Badge>
                    <span className="runs-delegation__title">{node.agentId || node.childRunId}</span>
                    <span className="runs-delegation__id">#{node.childRunId.slice(-6)}</span>
                    {node.turns !== undefined && (
                      <span className="runs-trace__badge">
                        {t("agents.runTurns", { count: node.turns })}
                      </span>
                    )}
                  </button>
                  {node.error !== undefined && node.error !== "" && (
                    <div className="error-banner">{node.error}</div>
                  )}
                </li>
              ))}
            </ul>
          </section>
        )}
        <section className="runs-card__section">
          <h4>
            {t("agents.runs.trace")} ({detail.trace.length})
          </h4>
          {(() => {
            const sections = foldTraceSections(detail.trace);
            let cursor = 0;
            const renderRow = (entry: AgentRunTraceEntry) => {
              const index = cursor++;
              const body = entry.detail ?? "";
              const open = body !== "" && expanded.has(index);
              const expandable = body !== "";
              const classes = expandable
                ? `${traceRowClass(entry)} runs-trace__row--expandable`
                : traceRowClass(entry);
              return (
                <li key={`${entry.occurred_at}-${index}`} className={classes}>
                  <button
                    type="button"
                    className="runs-trace__head"
                    disabled={!expandable}
                    aria-expanded={expandable ? open : undefined}
                    onClick={() => toggleRow(index)}
                  >
                    <span className="runs-trace__time">{formatTime(entry.occurred_at, locale)}</span>
                    <span className="runs-trace__event">{traceRowTitle(entry, t, locale)}</span>
                    {entry.text && !entry.event.startsWith("tool.") && (
                      <span className="runs-trace__text">{entry.text}</span>
                    )}
                    {entry.tokens !== undefined && entry.tokens > 0 && (
                      <span className="runs-trace__badge">{t("agents.runs.traceTokens", { count: entry.tokens })}</span>
                    )}
                    {entry.duration_ms !== undefined && entry.duration_ms > 0 && (
                      <span className="runs-trace__badge">{formatMs(entry.duration_ms, t)}</span>
                    )}
                    {entry.exit_code !== undefined && entry.exit_code !== 0 && (
                      <span className="runs-trace__badge runs-trace__badge--error">exit {entry.exit_code}</span>
                    )}
                    {entry.running && (
                      <span className="runs-trace__badge runs-trace__badge--live">{t("agents.runs.traceRunning")}</span>
                    )}
                    {expandable && (
                      <span className="runs-trace__chevron" aria-hidden="true">{open ? "▾" : "▸"}</span>
                    )}
                  </button>
                  {open &&
                    (entry.markdown ? (
                      <Markdown content={body} className="runs-trace__body" />
                    ) : (
                      <pre className="runs-trace__body runs-trace__body--raw">{body}</pre>
                    ))}
                </li>
              );
            };
            return (
              <ul className="runs-trace">
                {sections.map((section) => {
                  if (section.kind === "rows") return section.rows.map(renderRow);
                  const key = section.kind === "turn" ? `turn-${section.turn}` : "knowledge";
                  const open =
                    section.kind === "turn" ? !collapsedTurns.has(key) : knowledgeOpen;
                  const toggle = () => {
                    if (section.kind === "turn") {
                      setCollapsedTurns((prev) => {
                        const next = new Set(prev);
                        if (next.has(key)) next.delete(key);
                        else next.add(key);
                        return next;
                      });
                    } else {
                      setKnowledgeOpen((value) => !value);
                    }
                  };
                  const tokens = section.rows.reduce((sum, row) => sum + (row.tokens ?? 0), 0);
                  return (
                    <li key={key} className="runs-trace__group">
                      <button
                        type="button"
                        className="runs-trace__group-head"
                        aria-expanded={open}
                        onClick={toggle}
                      >
                        <span className="runs-trace__group-title">
                          {section.kind === "turn"
                            ? t("agents.runs.traceTurn", { turn: section.turn })
                            : t("agents.runs.traceKnowledge")}
                        </span>
                        {section.kind === "knowledge" ? (
                          <span className="runs-trace__badge">
                            {t("agents.runs.traceHints", { count: section.rows.length })}
                          </span>
                        ) : (
                          tokens > 0 && (
                            <span className="runs-trace__badge">
                              {t("agents.runs.traceTokens", { count: tokens })}
                            </span>
                          )
                        )}
                        <span className="runs-trace__chevron" aria-hidden="true">{open ? "▾" : "▸"}</span>
                      </button>
                      {open && <ul className="runs-trace__group-body">{section.rows.map(renderRow)}</ul>}
                    </li>
                  );
                })}
              </ul>
            );
          })()}
        </section>
      </div>
    );
  }

  return (
    <div className="runs-board">
      <div className="runs-board__bar">
        <span className="muted">
          {t("agents.activeBadge", { count: runs.filter((run) => run.status === "running").length })}
        </span>
        {/* N-05: полноценная навигация по Background Runs — поиск и фильтры. */}
        <input
          type="search"
          className="runs-board__search"
          value={query}
          placeholder={t("agents.runs.searchPlaceholder")}
          aria-label={t("agents.runs.searchPlaceholder")}
          onChange={(event) => setQuery(event.target.value)}
        />
        <span className="runs-board__filters" role="group" aria-label={t("agents.runs.filterAll")}>
          {(
            [
              ["all", "agents.runs.filterAll"],
              ["running", "agents.runs.filterRunning"],
              ["done", "agents.runs.filterDone"],
              ["failed", "agents.runs.filterFailed"],
            ] as const
          ).map(([kind, key]) => (
            <button
              key={kind}
              type="button"
              className={cx("thread-filter", statusFilter === kind && "thread-filter--active")}
              aria-pressed={statusFilter === kind}
              onClick={() => setStatusFilter(kind)}
            >
              {t(key)}
            </button>
          ))}
        </span>
        <button type="button" className="runs-board__refresh" onClick={() => void refresh()}>
          {t("agents.runs.refresh")}
        </button>
      </div>
      {error !== "" && <div className="error-banner">{t("common.loadError", { error })}</div>}
      {runs.length === 0 ? (
        <EmptyState compact title={t("agents.runs.empty")} description={t("agents.runs.emptyDesc")} />
      ) : (
        (() => {
          const filtered = filterRuns(runs, query, statusFilter);
          return filtered.length === 0 ? (
            <EmptyState compact title={t("agents.runs.noMatches")} />
          ) : (
            <div className="runs-list">
              {filtered.map((run) => {
                const status = run.status as AgentRunStatus;
                return (
                  <button
                    key={run.run_id}
                    type="button"
                    className="runs-row"
                    onClick={() => void openRun(run.run_id)}
                  >
                    {status === "running" && <span className="stream-dot" aria-label={t("agents.generating")} />}
                    <Badge tone={STATUS_TONES[status] ?? "neutral"}>
                      {t(STATUS_TITLES[status] ?? "agentStatus.idle")}
                    </Badge>
                    <span className="runs-row__title">{run.title}</span>
                    {run.project && <span className="runs-card__chip">{run.project}</span>}
                    <span className="runs-row__time">{formatTime(run.started_at, locale)}</span>
                  </button>
                );
              })}
            </div>
          );
        })()
      )}
    </div>
  );
}
