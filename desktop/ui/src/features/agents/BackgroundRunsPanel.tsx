/**
 * Фоновые раны (§6.3): все запуски пользователя из журнала наблюдений —
 * в том числе conversation-задачи из чатов, которых нет в списке диалогов.
 * Строки обновляются автоматически; карточка рана показывает итог работы
 * (agent.summary) и компактный трейс, у живого рана карточка тоже обновляется.
 */

import { useCallback, useEffect, useRef, useState } from "react";

import type { AgentRun, AgentRunDetail, AgentRunStatus, AgentRunTraceEntry } from "../../api/types";
import { Badge, EmptyState, Markdown, Spinner } from "../../design";
import { useReloadOnEvents } from "../../app/useAsync";
import { useLocale, type MessageKey } from "../../i18n";
import { loadAgentRunDetail, loadAgentRuns } from "./api";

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

const REFRESH_MS = 15000;

function formatTime(value: string | undefined, locale: string): string {
  if (!value) return "";
  return new Date(value).toLocaleString(locale, {
    hour: "2-digit",
    minute: "2-digit",
    day: "numeric",
    month: "short",
  });
}

function formatDuration(from: string | undefined, to: string | undefined): string {
  if (!from || !to) return "";
  const seconds = Math.max(0, Math.round((new Date(to).getTime() - new Date(from).getTime()) / 1000));
  const minutes = Math.floor(seconds / 60);
  const rest = seconds % 60;
  if (minutes === 0) return `${rest} s`;
  return `${minutes} min ${rest} s`;
}

function formatMs(ms: number): string {
  const seconds = Math.max(1, Math.round(ms / 1000));
  const minutes = Math.floor(seconds / 60);
  const rest = seconds % 60;
  if (minutes === 0) return `${rest} s`;
  return `${minutes} min ${rest} s`;
}

type Translate = ReturnType<typeof useLocale>["t"];

// Человеческий заголовок строки трейса: терминальные статусы и модельные
// записи локализуются, тулзы — имя инструмента, остальное — сырой тип.
function traceRowTitle(entry: AgentRunTraceEntry, t: Translate): string {
  if (entry.event === "tool.running" || entry.event === "tool.completed" || entry.event === "tool.failed" || entry.event === "tool.blocked") {
    return `⚙ ${entry.text ?? ""}`.trim();
  }
  if (entry.event === "model.reasoning") return t("agents.thinking");
  if (entry.event === "model.completed") return t("agents.runs.traceResponse");
  if (entry.event === "agent.summary") return t("agents.runs.answer");
  const runEvent: Record<string, MessageKey> = {
    "run.started": "agents.runs.traceStarted",
    "run.completed": "agentStatus.completed",
    "run.failed": "agentStatus.failed",
    "run.cancelled": "agents.runStatusCancelled",
  };
  if (entry.event in runEvent) return t(runEvent[entry.event]);
  return entry.event;
}

// Модификатор строки: тулза / ошибка / рамка рана (start и статусы — приглушённые).
function traceRowClass(entry: AgentRunTraceEntry): string {
  if (entry.event === "tool.failed" || entry.event === "tool.blocked") return "runs-trace__row runs-trace__row--error";
  if (entry.event.startsWith("tool.")) return "runs-trace__row runs-trace__row--tool";
  if (entry.event.startsWith("run.")) return "runs-trace__row runs-trace__row--muted";
  return "runs-trace__row";
}

export function BackgroundRunsPanel() {
  const { t, locale } = useLocale();
  const [runs, setRuns] = useState<AgentRun[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [detail, setDetail] = useState<AgentRunDetail | null>(null);
  const [detailLoading, setDetailLoading] = useState(false);
  // Развернутые тела записей трейса — локальное состояние карточки,
  // сбрасывается при открытии другого рана.
  const [expanded, setExpanded] = useState<ReadonlySet<number>>(new Set());
  const selectedRunRef = useRef<string | undefined>(undefined);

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

  const openRun = useCallback(async (runId: string) => {
    selectedRunRef.current = runId;
    setDetailLoading(true);
    setExpanded(new Set());
    const loaded = await loadAgentRunDetail(runId);
    // Клик по другой строке успел обогнать ответ: показываем только актуальный.
    if (selectedRunRef.current === runId) {
      setDetail(loaded);
      setDetailLoading(false);
    }
  }, []);

  const closeDetail = useCallback(() => {
    selectedRunRef.current = undefined;
    setDetail(null);
  }, []);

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
  // не дожидаясь страхового тика.
  useReloadOnEvents(refresh, (eventType) => eventType === "agent.completed");
  useReloadOnEvents(() => {
    if (selectedRunRef.current !== undefined) void openRun(selectedRunRef.current);
  }, (eventType) => eventType === "agent.completed");

  if (loading) return <Spinner label={t("agents.loading")} />;

  if (detail !== null) {
    const status = detail.status as AgentRunStatus;
    return (
      <div className="runs-board">
        <div className="runs-board__bar">
          <button type="button" className="runs-board__back" onClick={closeDetail}>
            ← {t("agents.runs.back")}
          </button>
          <Badge tone={STATUS_TONES[status] ?? "neutral"} dot>
            {t(STATUS_TITLES[status] ?? "agentStatus.idle")}
          </Badge>
        </div>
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
              {formatDuration(detail.started_at, detail.completed_at) !== "" &&
                ` · ${formatDuration(detail.started_at, detail.completed_at)}`}
            </span>
          )}
          {detail.project && <span className="runs-card__chip">{detail.project}</span>}
          {detail.agent_id && <span className="runs-card__chip">{detail.agent_id}</span>}
        </div>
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
        <section className="runs-card__section">
          <h4>
            {t("agents.runs.trace")} ({detail.trace.length})
          </h4>
          <ul className="runs-trace">
            {detail.trace.map((entry, index) => {
              const body = entry.detail ?? "";
              const open = body !== "" && expanded.has(index);
              const expandable = body !== "";
              const classes = expandable ? `${traceRowClass(entry)} runs-trace__row--expandable` : traceRowClass(entry);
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
                    <span className="runs-trace__event">{traceRowTitle(entry, t)}</span>
                    {entry.text && !entry.event.startsWith("tool.") && (
                      <span className="runs-trace__text">{entry.text}</span>
                    )}
                    {entry.turn !== undefined && entry.turn > 0 && (
                      <span className="runs-trace__badge">{t("agents.runs.traceTurn", { turn: entry.turn })}</span>
                    )}
                    {entry.tokens !== undefined && entry.tokens > 0 && (
                      <span className="runs-trace__badge">{t("agents.runs.traceTokens", { count: entry.tokens })}</span>
                    )}
                    {entry.duration_ms !== undefined && entry.duration_ms > 0 && (
                      <span className="runs-trace__badge">{formatMs(entry.duration_ms)}</span>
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
            })}
          </ul>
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
        <button type="button" className="runs-board__refresh" onClick={() => void refresh()}>
          {t("agents.runs.refresh")}
        </button>
      </div>
      {error !== "" && <div className="error-banner">{t("common.loadError", { error })}</div>}
      {runs.length === 0 ? (
        <EmptyState compact title={t("agents.runs.empty")} description={t("agents.runs.emptyDesc")} />
      ) : (
        <div className="runs-list">
          {runs.map((run) => {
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
      )}
    </div>
  );
}
