/**
 * Работа агентов (§8.2 ТЗ worksessions.md, §17 этап 1 «Сохранить фоновые Agent
 * Run»).
 *
 * «В центре уведомлений появляются операции, которые делает агент, но перейти к
 * ним невозможно, и при этом в самом клиенте я вообще не вижу трейс этих
 * фоновых ранов нигде.»
 *
 * Так и было: при переделке интерфейса на рабочие сессии панель фоновых ранов
 * удалили целиком, а готовый рендер трассы (`RunTraceList`) остался без
 * единого экрана. ТЗ прямо требовало обратного — «Сохранить существующие
 * диалоги и трассы» (§8.2) и «переиспользовать» удачные механизмы трассировки
 * (§13.3).
 *
 * Здесь список всех запусков пользователя из журнала наблюдений. Строка
 * раскрывается в итог работы и подробную трассу — тот самый готовый
 * `RunTraceList`, а не новый его аналог (§8.2 «Не дублировать трассу в
 * нескольких местах»).
 */

import { useCallback, useEffect, useMemo, useState } from "react";

import type { AgentRun, AgentRunDetail, AgentRunStatus } from "../../api/types";
import { Badge, Button, EmptyState, Icon, Markdown, cx } from "../../design";
import { useLocale } from "../../i18n";
import { openInWindow, openMonitorWindow } from "../../app/openInWindow";
import { loadAgentRunDetail, loadAgentRuns } from "./api";
import { RunTraceList } from "./RunTrace";
import "./runs.css";

/** Как часто список обновляется сам, пока панель открыта. */
const REFRESH_MS = 15000;

export type RunsFilter = "all" | "running" | "completed" | "failed";

const MATCH: Record<RunsFilter, (status: AgentRunStatus) => boolean> = {
  all: () => true,
  running: (status) => status === "running",
  completed: (status) => status === "completed",
  failed: (status) => status === "failed" || status === "cancelled",
};

const STATUS_TONE: Record<AgentRunStatus, "accent" | "warning" | "success" | "danger" | "neutral"> = {
  running: "accent",
  blocked: "warning",
  completed: "success",
  failed: "danger",
  cancelled: "neutral",
};

export interface RunsPanelProps {
  /** Открыть диалог, в котором идёт работа (§8.2 «перейти к агенту»). */
  onOpenDialog?: (run: AgentRun) => void;
}

export function RunsPanel({ onOpenDialog }: RunsPanelProps) {
  const { t, locale } = useLocale();
  const [runs, setRuns] = useState<AgentRun[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | undefined>();
  const [filter, setFilter] = useState<RunsFilter>("all");
  const [openId, setOpenId] = useState<string | undefined>();
  const [detail, setDetail] = useState<AgentRunDetail | null>(null);
  const [detailLoading, setDetailLoading] = useState(false);

  const reload = useCallback(async () => {
    try {
      setRuns(await loadAgentRuns());
      setError(undefined);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void reload();
  }, [reload]);

  // Живые раны обновляются сами: список открыт, пока человек смотрит, что
  // делают его агенты.
  useEffect(() => {
    const timer = globalThis.setInterval(() => void reload(), REFRESH_MS);
    return () => globalThis.clearInterval(timer);
  }, [reload]);

  // Трасса раскрытого запуска читается по требованию.
  useEffect(() => {
    if (openId === undefined) {
      setDetail(null);
      return;
    }
    let cancelled = false;
    setDetailLoading(true);
    void loadAgentRunDetail(openId)
      .then((loaded) => {
        if (!cancelled) setDetail(loaded);
      })
      .finally(() => {
        if (!cancelled) setDetailLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [openId]);

  const visible = useMemo(() => runs.filter((run) => MATCH[filter](run.status)), [runs, filter]);
  const runningCount = useMemo(() => runs.filter((run) => run.status === "running").length, [runs]);
  const blockedCount = useMemo(() => runs.filter((run) => run.status === "blocked").length, [runs]);

  return (
    <section className="runs" aria-label={t("runs.title")}>
      <header className="runs__head">
        <div>
          <h1>{t("runs.title")}</h1>
          <p className="muted">
            {runningCount > 0
              ? t("runs.runningNow", { count: runningCount })
              : blockedCount > 0
                ? t("runs.awaitingApprovalNow", { count: blockedCount })
                : t("runs.subtitle")}
          </p>
        </div>
        <div className="runs__head-actions">
          {/* Окно наблюдения (§3.3 ТЗ multi-window): сводка отдельной колонкой. */}
          <Button variant="ghost" size="sm" onClick={() => void openMonitorWindow()}>
            {t("windows.openMonitor")}
          </Button>
        </div>
      </header>

      <div className="runs__filters" role="group" aria-label={t("runs.filterLabel")}>
        {(["all", "running", "completed", "failed"] as RunsFilter[]).map((item) => (
          <button
            key={item}
            type="button"
            className={cx("runs__filter", filter === item && "runs__filter--active")}
            aria-pressed={filter === item}
            onClick={() => setFilter(item)}
          >
            {t(`runs.filter.${item}` as never)}
            {item === "running" && runningCount > 0 && <Badge tone="accent">{runningCount}</Badge>}
          </button>
        ))}
      </div>

      {error !== undefined && <div className="error-banner">{error}</div>}

      {loading ? (
        <p className="muted">{t("runs.loading")}</p>
      ) : visible.length === 0 ? (
        <EmptyState title={t("runs.emptyTitle")} description={t("runs.emptyHint")} />
      ) : (
        <ul className="runs__list">
          {visible.map((run) => {
            const open = openId === run.run_id;
            return (
              <li key={run.run_id} className={cx("runs__row", open && "runs__row--open")}>
                <button
                  type="button"
                  className="runs__row-main"
                  aria-expanded={open}
                  onClick={() => setOpenId((prev) => (prev === run.run_id ? undefined : run.run_id))}
                >
                  <span
                    className={cx("runs__row-icon", run.status === "blocked" && "runs__row-icon--warn")}
                    aria-hidden="true"
                  >
                    <Icon name={run.status === "running" || run.status === "blocked" ? "sparkle" : "check"} size={14} />
                  </span>
                  <span className="runs__row-body">
                    <span className="runs__row-title">{run.title === "" ? t("overview.agentWork") : run.title}</span>
                    <span className="muted runs__row-meta">
                      <Badge
                        tone={STATUS_TONE[run.status]}
                        title={run.status === "blocked" ? run.error : undefined}
                      >
                        {run.status === "blocked"
                          ? t("agentStatus.awaiting_approval")
                          : t(`agentStatus.${run.status}` as never)}
                      </Badge>
                      {run.project !== undefined && run.project !== "" && <span>{run.project}</span>}
                      {run.started_at !== undefined && (
                        <span>{new Date(run.started_at).toLocaleString(locale, { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" })}</span>
                      )}
                    </span>
                    {run.status === "blocked" && run.error !== undefined && run.error !== "" && (
                      <span className="runs__row-reason" title={run.error}>
                        {run.error}
                      </span>
                    )}
                  </span>
                  <Icon name={open ? "chevronUp" : "chevronDown"} size={14} className="runs__row-chevron" />
                </button>

                {open && (
                  <div className="runs__detail">
                    {run.error !== undefined && run.error !== "" && (
                      <p className={cx("runs__error", run.status === "blocked" && "runs__error--warn")}>{run.error}</p>
                    )}
                    {detailLoading ? (
                      <p className="muted">{t("runs.traceLoading")}</p>
                    ) : detail === null ? (
                      <p className="muted">{t("runs.traceUnavailable")}</p>
                    ) : (
                      <>
                        {detail.answer !== undefined && detail.answer !== "" && (
                          /* Итоговый ответ модели — разметка: заголовки, списки, код,
                             выделение. Раньше он печатался простым текстом, и «**не успел**»
                             было видно вместе со звёздочками. */
                          <Markdown content={detail.answer} className="runs__answer" />
                        )}
                        {/* Трасса — тот же готовый компонент, что и в карточке
                            запуска в ленте диалога (§13.3 «переиспользовать»). */}
                        {detail.trace.length === 0 ? (
                          <p className="muted">{t("runs.traceEmpty")}</p>
                        ) : (
                          <RunTraceList
                            trace={detail.trace}
                            truncated={detail.trace_truncated}
                            project={detail.project}
                          />
                        )}
                      </>
                    )}
                    {onOpenDialog !== undefined && run.dialog_id !== undefined && run.dialog_id !== "" && (
                      <Button variant="ghost" size="sm" onClick={() => onOpenDialog(run)}>
                        {t("overview.openDialog")}
                      </Button>
                    )}
                    {/* §4.1 ТЗ multi-window: трасса открывается и отдельным окном,
                        не только раскрытием строки в панели. */}
                    <Button
                      variant="ghost"
                      size="sm"
                      onClick={() => void openInWindow({ kind: "run", entityId: run.run_id, title: run.title })}
                    >
                      {t("windows.openInNewWindow")}
                    </Button>
                  </div>
                )}
              </li>
            );
          })}
        </ul>
      )}
    </section>
  );
}
