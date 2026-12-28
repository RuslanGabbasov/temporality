/**
 * Ход работы агента человеческим языком (§8.2 ТЗ next-ux-refactoring2).
 *
 * «Используй уже существующую удачную реализацию трасс веб-клиента. Не
 * придумывай новый формат отображения прогресса. Сохрани возможность
 * постепенно раскрывать подробности: краткий результат; основные этапы и
 * значимые действия; полная трасса инструментов и ошибок».
 *
 * Поэтому здесь не новая трасса, а компактная ступень: заголовок текущего
 * действия, список значимых шагов и раскрытие полной трассы по требованию.
 */

import { useEffect, useState } from "react";

import type { AgentRun, AgentRunDetail } from "../../api/types";
import { cx } from "../../design";
import { useLocale } from "../../i18n";
import { loadAgentRunDetail } from "../agent/api";
import type { StreamState } from "../agent/streaming";

export interface ProgressStepsProps {
  stream?: StreamState;
  runs: AgentRun[];
  status: string;
}

export function ProgressSteps({ stream, runs, status }: ProgressStepsProps) {
  const { t } = useLocale();
  const [open, setOpen] = useState(true);
  const [detail, setDetail] = useState<AgentRunDetail | null>(null);
  const [traceOpen, setTraceOpen] = useState(false);

  const run = runs.find((item) => item.status === "running") ?? runs[runs.length - 1];

  useEffect(() => {
    if (!traceOpen || run === undefined) return;
    let cancelled = false;
    void loadAgentRunDetail(run.run_id).then((loaded) => {
      if (!cancelled) setDetail(loaded);
    });
    return () => {
      cancelled = true;
    };
  }, [traceOpen, run?.run_id]);

  const headline =
    stream?.label ??
    stream?.tool ??
    (run?.title ?? undefined) ??
    t(status === "waiting" ? "progress.waiting" : "progress.working");

  const steps = (detail?.trace ?? []).slice(-6);
  // Значимые шаги работы (§8.2 «основные этапы и значимые действия»): из
  // трассы берутся события инструментов и заметки, а не каждая строка лога.
  const milestones = (detail?.trace ?? [])
    .filter((entry) => entry.event.startsWith("tool.") || entry.event.startsWith("agent.message"))
    .slice(-4);

  return (
    <section className={cx("ws-progress", open && "ws-progress--open")}>
      <button
        type="button"
        className="ws-progress__head"
        aria-expanded={open}
        onClick={() => setOpen((value) => !value)}
      >
        <span className={cx("ws-progress__spinner", stream !== undefined && "ws-progress__spinner--live")} aria-hidden="true" />
        <span className="ws-progress__title">{headline}</span>
        <span className="ws-progress__chevron" aria-hidden="true">
          {open ? "⌃" : "⌄"}
        </span>
      </button>

      {open && (
        <div className="ws-progress__body">
          {stream?.reasoning !== undefined && stream.reasoning !== "" && (
            <p className="ws-progress__reasoning">{stream.reasoning}</p>
          )}
          {stream?.shown !== undefined && stream.shown !== "" && (
            <p className="ws-progress__live">{stream.shown}</p>
          )}
          {run !== undefined && (
            <ol className="ws-progress__steps">
              {milestones.length > 0 ? (
                milestones.map((entry, index) => (
                  <li
                    key={`${entry.occurred_at}-${index}`}
                    className={cx(
                      "ws-progress__step",
                      entry.event.endsWith("completed") && "ws-progress__step--done",
                      entry.event.endsWith("started") && "ws-progress__step--active",
                    )}
                  >
                    {entry.text ?? entry.event}
                  </li>
                ))
              ) : (
                <>
                  <li className="ws-progress__step ws-progress__step--done">
                    {t("progress.started", { id: run.run_id })}
                  </li>
                  {stream?.tool !== undefined && (
                    <li className="ws-progress__step ws-progress__step--active">
                      {t("progress.tool", { tool: stream.tool })}
                    </li>
                  )}
                  {run.status === "completed" && (
                    <li className="ws-progress__step ws-progress__step--done">{t("progress.done")}</li>
                  )}
                  {run.status === "completed" ? null : (
                    <li className="ws-progress__step ws-progress__step--active">
                      {t(status === "waiting" ? "progress.waiting" : "progress.working")}
                    </li>
                  )}
                </>
              )}
            </ol>
          )}
          {run !== undefined && (
            <button type="button" className="ws-progress__trace-toggle" onClick={() => setTraceOpen((value) => !value)}>
              {traceOpen ? t("progress.hideTrace") : t("progress.showTrace")}
            </button>
          )}
          {traceOpen && (
            <ol className="ws-progress__trace">
              {detail === null && <li className="muted">{t("progress.traceLoading")}</li>}
              {steps.map((entry, index) => (
                <li key={`${entry.occurred_at}-${index}`} className="ws-progress__trace-row">
                  <span className="ws-progress__trace-event">{entry.event}</span>
                  {entry.text !== undefined && <span className="muted">{entry.text}</span>}
                </li>
              ))}
            </ol>
          )}
        </div>
      )}
    </section>
  );
}
