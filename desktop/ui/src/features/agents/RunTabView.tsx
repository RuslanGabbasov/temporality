/**
 * Консоль рана как вкладка беседы (web-desktop-parity §6.4): не чат, а трейс
 * хода, в который можно докинуть сообщение, когда видно, что агент делает
 * что-то не так (add_run_instruction, §5.2). У каждой вкладки свой ввод.
 */

import { useState } from "react";

import type { AgentRun, AgentRunDetail } from "../../api/types";
import { Badge, Button, Spinner, cx } from "../../design";
import { useLocale, type MessageKey } from "../../i18n";
import { RunTraceList } from "./RunTrace";
import { isActiveRun } from "./sendSemantics";
import { ContinueIcon, SendIcon, StopIcon } from "./icons";

const STATUS_TONE: Record<string, "accent" | "success" | "danger" | "neutral"> = {
  running: "accent",
  started: "accent",
  waiting: "accent",
  blocked: "accent",
  completed: "success",
  failed: "danger",
  cancelled: "neutral",
};

const STATUS_LABEL: Record<string, MessageKey> = {
  running: "agentStatus.running",
  started: "agentStatus.running",
  waiting: "agentStatus.waiting",
  blocked: "agentStatus.blocked",
  completed: "agentStatus.completed",
  failed: "agentStatus.failed",
  cancelled: "agents.runStatusCancelled",
};

export function RunTabView({
  run,
  detail,
  loading,
  notice,
  onInstruction,
  onStop,
  onContinue,
}: {
  run: AgentRun;
  detail: AgentRunDetail | null;
  loading: boolean;
  notice?: string | null;
  /** Докинуть сообщение в текущий ход (только живому Run); true — принято,
   *  иначе текст остаётся в консоли. */
  onInstruction: (text: string) => Promise<boolean> | boolean;
  onStop: () => void;
  onContinue: () => void;
}) {
  const { t } = useLocale();
  const [text, setText] = useState("");
  const active = isActiveRun(run);
  const interrupted = run.status === "failed" || run.status === "cancelled";

  const submit = async () => {
    const value = text.trim();
    if (value === "") return;
    const accepted = await onInstruction(value);
    if (accepted) setText("");
  };

  return (
    <div className="run-console">
      <header className="run-console__head">
        <strong className="run-console__title">{run.title !== "" ? run.title : run.run_id}</strong>
        <Badge tone={STATUS_TONE[run.status] ?? "neutral"}>
          {STATUS_LABEL[run.status] !== undefined ? t(STATUS_LABEL[run.status]) : run.status}
        </Badge>
        <code className="run-console__id">#{run.run_id.slice(-8)}</code>
        <div className="run-console__actions">
          {active && (
            <Button
              size="sm"
              variant="danger"
              icon={<StopIcon />}
              title={t("agents.stopRun")}
              aria-label={t("agents.stopRun")}
              onClick={onStop}
            />
          )}
          {interrupted && (
            <Button size="sm" variant="secondary" icon={<ContinueIcon />} onClick={onContinue}>
              {t("agents.runContinue")}
            </Button>
          )}
        </div>
      </header>
      {notice != null && notice !== "" && <span className="composer__notice">{notice}</span>}
      <div className="run-console__trace">
        {loading && detail === null ? (
          <Spinner />
        ) : detail === null || detail.trace.length === 0 ? (
          <p className="run-console__empty">{t("agents.runs.traceEmpty")}</p>
        ) : (
          <RunTraceList key={run.run_id} trace={detail.trace} truncated={detail.trace_truncated === true} />
        )}
      </div>
      <div className="run-console__input">
        {active ? (
          <>
            <textarea
              className="run-console__field"
              value={text}
              placeholder={t("agents.runConsolePlaceholder")}
              aria-label={t("agents.runConsolePlaceholder")}
              onChange={(e) => setText(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter" && !e.shiftKey) {
                  e.preventDefault();
                  void submit();
                }
              }}
            />
            <Button
              variant="primary"
              icon={<SendIcon />}
              title={t("agents.send")}
              aria-label={t("agents.send")}
              disabled={text.trim() === ""}
              onClick={submit}
            />
          </>
        ) : (
          <p className={cx("run-console__closed")}>{t("agents.runConsoleClosed")}</p>
        )}
      </div>
    </div>
  );
}
