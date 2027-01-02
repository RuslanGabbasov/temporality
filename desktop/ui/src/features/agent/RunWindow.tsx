/**
 * Отдельное окно трассы Agent Run (§3.2 ТЗ multi-window).
 *
 * «Трасса выполнения Agent Run» как сущность со своим маршрутом и id: итог и
 * подробный журнал одного запуска — тот же `RunTraceList`, что в панели
 * «Работа агентов», без навигации главного окна (§13.4). Ран живёт своей
 * жизнью: окно перечитывает его, пока открыто, и не зависит от того, какая
 * сессия выбрана в главном окне (§5).
 */

import { useCallback, useEffect, useState } from "react";

import type { AgentRun, AgentRunDetail, WorkSession } from "../../api/types";
import { Badge, Icon, Markdown, cx } from "../../design";
import { useLocale } from "../../i18n";
import { useReloadOnStateSnapshot } from "../../app/useAsync";
import { openDialogInWindow } from "../../app/openInWindow";
import { listWorkSessions } from "../session/api";
import { loadAgentRunDetail, loadAgentRuns } from "./api";
import { RunTraceList } from "./RunTrace";
import "./runs.css";

/** Как часто ран перечитывается сам, пока окно открыто (как в панели ранов). */
const REFRESH_MS = 15000;

const STATUS_TONE: Record<AgentRun["status"], "accent" | "warning" | "success" | "danger" | "neutral"> = {
  running: "accent",
  blocked: "warning",
  completed: "success",
  failed: "danger",
  cancelled: "neutral",
};

export function RunWindow({ runId }: { runId: string }) {
  const { t, locale } = useLocale();
  const [run, setRun] = useState<AgentRun | null>(null);
  const [detail, setDetail] = useState<AgentRunDetail | null>(null);
  const [sessions, setSessions] = useState<WorkSession[]>([]);
  const [error, setError] = useState<string | undefined>();
  const [loading, setLoading] = useState(true);

  const reload = useCallback(async () => {
    try {
      const [runs, loadedDetail, loadedSessions] = await Promise.all([
        loadAgentRuns(),
        loadAgentRunDetail(runId),
        listWorkSessions().catch(() => [] as WorkSession[]),
      ]);
      // Карточка рана приходит и списком, и деталями; списка может не быть
      // (ран старше потолка журнала) — тогда мета берётся из деталей.
      setRun(runs.find((item) => item.run_id === runId) ?? loadedDetail);
      setDetail(loadedDetail);
      setSessions(loadedSessions);
      setError(undefined);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
    }
  }, [runId]);

  useEffect(() => {
    void reload();
    const timer = globalThis.setInterval(() => void reload(), REFRESH_MS);
    return () => globalThis.clearInterval(timer);
  }, [reload]);

  // Данные общие (§5): снимок State Sync — сигнал перечитать ран.
  useReloadOnStateSnapshot(() => void reload());

  if (error !== undefined) {
    return (
      <div className="runwindow">
        <div className="error-banner" role="alert">{t("windows.runLoadFailed", { error })}</div>
      </div>
    );
  }
  if (loading) {
    return (
      <div className="runwindow">
        <p className="muted">{t("runs.loading")}</p>
      </div>
    );
  }
  if (run === null) {
    // Ран не найден (удалён, недоступен) — честная ошибка вместо пустоты
    // (§10.8 ТЗ multi-window: недоступная сущность обрабатывается понятно).
    return (
      <div className="runwindow">
        <div className="error-banner" role="alert">{t("windows.runLoadFailed", { error: "not found" })}</div>
      </div>
    );
  }

  return (
    <div className="runwindow">
      <header className="runwindow__head">
        <div className="runwindow__title">
          <h1>{run.title === "" ? t("overview.agentWork") : run.title}</h1>
          <div className="runwindow__meta">
            <Badge tone={STATUS_TONE[run.status]} title={run.status === "blocked" ? run.error : undefined}>
              {run.status === "blocked"
                ? t("agentStatus.awaiting_approval")
                : t(`agentStatus.${run.status}` as never)}
            </Badge>
            {run.project !== undefined && run.project !== "" && <span>{run.project}</span>}
            {run.started_at !== undefined && (
              <span>
                {new Date(run.started_at).toLocaleString(locale, {
                  day: "numeric",
                  month: "short",
                  hour: "2-digit",
                  minute: "2-digit",
                })}
              </span>
            )}
          </div>
        </div>
        {run.dialog_id !== undefined && run.dialog_id !== "" && (
          <button
            type="button"
            className="runwindow__dialog"
            onClick={() => openDialogInWindow(run, sessions)}
          >
            <Icon name="openWindow" size={14} />
            {t("overview.openDialog")}
          </button>
        )}
      </header>

      {run.error !== undefined && run.error !== "" && (
        <p className={cx("runwindow__error", run.status === "blocked" && "runwindow__error--warn")}>{run.error}</p>
      )}
      {detail?.answer !== undefined && detail.answer !== "" && (
        <Markdown content={detail.answer} className="runwindow__answer" />
      )}
      {detail === null ? (
        <p className="muted">{t("runs.traceUnavailable")}</p>
      ) : detail.trace.length === 0 ? (
        <p className="muted">{t("runs.traceEmpty")}</p>
      ) : (
        <RunTraceList trace={detail.trace} truncated={detail.trace_truncated} project={detail.project} />
      )}
    </div>
  );
}
