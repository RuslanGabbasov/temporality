/**
 * Блоки единой ленты чата: трасса выполнения в духе веб-клиента — что
 * запущено (инструмент + аргументы), что вышло (сводка результата, код
 * выхода), длительность и раскрываемые сырые данные (§4.3); компактная
 * лента активности (группы строк) и карточка вопроса HITL (§4.5) —
 * визуализация десктопа над общей моделью ui-core.
 */

import { useState } from "react";

import type {
  TimelineActivityItem,
  TimelineDelegationItem,
  TimelineQuestionItem,
  TimelineToolItem,
} from "@temporality/ui-core";
import { AGENT_STATUS_TONE, formatDuration } from "@temporality/ui-core";

import type { HITLDecisionKind } from "../../api/types";
import { Badge, Button, cx } from "../../design";
import type { BadgeTone } from "../../design";
import { useLocale } from "../../i18n";
import { decideRequest, deferRequest } from "../hitl/api";

/** Свёрнутая история строк активности: время и длительность каждого шага. */
export function ActivityGroup({
  items,
  elapsed,
}: {
  items: TimelineActivityItem[];
  /** Секунды с предыдущего шага ленты (длительность шага). */
  elapsed?: ReadonlyMap<string, number>;
}) {
  const { t } = useLocale();
  const renderLine = (item: TimelineActivityItem) => {
    const seconds = elapsed?.get(item.id);
    return (
      <div key={item.id} className="dialog-activity-line">
        <span className="dialog-activity-prefix">›</span>
        <span>{item.text}</span>
        {seconds !== undefined && (
          <span className="dialog-activity-time">+{formatDuration(seconds * 1000)}</span>
        )}
      </div>
    );
  };
  if (items.length === 1) {
    return <div className="dialog-activity">{renderLine(items[0]!)}</div>;
  }
  const last = items[items.length - 1]!;
  return (
    <div className="dialog-activity">
      <details>
        <summary>
          <span className="dialog-activity-live">› {last.text}</span>
          <span className="dialog-activity-count">
            {t("agents.traceSteps", { count: items.length })}
          </span>
        </summary>
        <div className="dialog-activity-feed">{items.map(renderLine)}</div>
      </details>
    </div>
  );
}

const TOOL_TONES: Record<string, BadgeTone> = {
  running: "accent",
  done: "success",
  failed: "danger",
  blocked: "warning",
};

const TOOL_STATE_KEYS: Record<string, "agents.toolRunning" | "agents.toolDone" | "agents.toolFailed" | "agents.toolBlocked"> = {
  running: "agents.toolRunning",
  done: "agents.toolDone",
  failed: "agents.toolFailed",
  blocked: "agents.toolBlocked",
};

/** Первая содержательная строка вывода — сводка результата в строке трассы. */
function outputSummary(output: string | undefined): string {
  if (output === undefined) return "";
  const line = output
    .split("\n")
    .map((part) => part.trim())
    .find((part) => part.length > 0) ?? "";
  return line.length > 120 ? `${line.slice(0, 117)}…` : line;
}

/**
 * Шаг трассы инструмента (§4.3): что запущено (имя + аргументы), что вышло
 * (сводка результата, код выхода), длительность; сырые данные — раскрыть.
 * Запущенный локальный вызов можно остановить прямо из ленты (§5.4).
 */
export function ToolCallBlock({ item, onCancel }: {
  item: TimelineToolItem;
  onCancel?: (requestId: string) => void;
}) {
  const { t } = useLocale();
  const durationMs =
    item.finishedAt !== undefined
      ? new Date(item.finishedAt).getTime() - new Date(item.at).getTime()
      : undefined;
  const summary = outputSummary(item.output);
  return (
    <div className={cx("tool-call", `tool-call--${item.state}`)}>
      <div className="tool-call__head">
        <span className="tool-call__icon" aria-hidden="true">⚙</span>
        <span className="tool-call__name">{item.tool}</span>
        {item.detail && <span className="tool-call__detail">{item.detail}</span>}
        <Badge tone={TOOL_TONES[item.state] ?? "neutral"}>{t(TOOL_STATE_KEYS[item.state] ?? "agents.toolRunning")}</Badge>
        {durationMs !== undefined && Number.isFinite(durationMs) && (
          <span className="tool-call__time">{formatDuration(durationMs)}</span>
        )}
        {item.exitCode !== undefined && (
          <span
            className={cx(
              "tool-call__exit",
              item.exitCode === 0 ? "tool-call__exit--ok" : "tool-call__exit--fail",
            )}
          >
            {t("agents.toolExit", { code: item.exitCode })}
          </span>
        )}
        {item.state === "running" && item.requestId !== undefined && onCancel !== undefined && (
          <Button size="sm" variant="danger" onClick={() => onCancel(item.requestId!)}>
            {t("agents.stopGeneration")}
          </Button>
        )}
      </div>
      {(item.error !== undefined || summary !== "") && (
        <div className="tool-call__result">
          {item.error !== undefined ? (
            <span className="tool-call__error">✗ {item.error}</span>
          ) : (
            <span className="tool-call__output">→ {summary}</span>
          )}
        </div>
      )}
      {(item.arguments !== undefined || item.output !== undefined || item.error !== undefined) && (
        <details className="tool-call__details">
          <summary>{t("agents.toolDetails")}</summary>
          {item.output !== undefined && (
            <div className="tool-call__raw">
              <span className="tool-call__detail-label">{t("agents.toolOutput")}</span>
              <pre className="artifact-content">{item.output}</pre>
            </div>
          )}
          {item.arguments !== undefined && (
            <details className="tool-call__raw">
              <summary>{t("agents.toolArguments")}</summary>
              <pre className="artifact-content">{item.arguments}</pre>
            </details>
          )}
          {item.error !== undefined && <p className="tool-call__error">{item.error}</p>}
        </details>
      )}
    </div>
  );
}

const QUESTION_TONES: Record<string, BadgeTone> = {
  pending: "warning",
  answered: "success",
  cancelled: "neutral",
  timed_out: "danger",
  rejected: "danger",
};

/** Карточка вопроса HITL в контексте диалога (§4.5): ответ и решения на месте. */
export function QuestionBlock({ item }: { item: TimelineQuestionItem }) {
  const { t } = useLocale();
  const [comment, setComment] = useState("");
  const [decided, setDecided] = useState(false);

  const decide = (kind: HITLDecisionKind): void => {
    setDecided(true);
    // Сервер — источник истины: состояние карточки придёт опросом диалога
    // (событие human.*), кнопки блокируются локально до обновления.
    void decideRequest({
      request_id: item.id,
      decision: kind,
      decided_by: "user",
      decided_at: new Date().toISOString(),
      comment: comment.trim() || undefined,
    });
    setComment("");
  };

  return (
    <div className={cx("dialog-question", `dialog-question--${item.state}`)}>
      <div className="tool-call__head">
        <Badge tone={QUESTION_TONES[item.state] ?? "warning"}>{t(`hitlState.${item.state}`)}</Badge>
        <span className="tool-call__name">{t("agents.questionLabel")}</span>
      </div>
      <p className="dialog-question__text">{item.question}</p>
      {item.policy !== undefined && <p className="muted">{item.policy}</p>}
      {item.answer !== undefined && (
        <p className="dialog-question__answer">
          <strong>{t("agents.questionAnswer")}:</strong> {item.answer}
        </p>
      )}
      {item.state === "pending" && (
        <div className="dialog-question__actions">
          <textarea
            className="composer__input"
            placeholder={t("hitl.commentPlaceholder")}
            value={comment}
            disabled={decided}
            onChange={(e) => setComment(e.target.value)}
          />
          <div className="chip-row">
            <Button size="sm" variant="primary" disabled={decided} onClick={() => decide("approve")}>
              {t("hitl.approve")}
            </Button>
            <Button size="sm" variant="danger" disabled={decided} onClick={() => decide("reject")}>
              {t("hitl.reject")}
            </Button>
            <Button
              size="sm"
              variant="ghost"
              disabled={decided}
              onClick={() => {
                setDecided(true);
                void deferRequest(item.id);
              }}
            >
              {t("hitl.deferAction")}
            </Button>
          </div>
        </div>
      )}
    </div>
  );
}

export const DELEGATION_TONES: Record<string, BadgeTone> = {
  waiting: AGENT_STATUS_TONE.waiting ?? "warning",
  answered: AGENT_STATUS_TONE.completed ?? "success",
  failed: AGENT_STATUS_TONE.failed ?? "danger",
};

export const DELEGATION_STATE_KEYS: Record<string, "agentStatus.waiting" | "hitlState.answered" | "agentStatus.failed"> = {
  waiting: "agentStatus.waiting",
  answered: "hitlState.answered",
  failed: "agentStatus.failed",
};

/** Переписка с агентом-собеседником (§4.4): компактный блок обмена. */
export function DelegationBlock({ item }: { item: TimelineDelegationItem }) {
  const { t } = useLocale();
  return (
    <div className={cx("dialog-delegation", `dialog-delegation--${item.state}`)}>
      <div className="tool-call__head">
        <Badge tone={DELEGATION_TONES[item.state] ?? "neutral"}>
          {t(DELEGATION_STATE_KEYS[item.state] ?? "agentStatus.waiting")}
        </Badge>
        <span className="tool-call__name">{item.peer}</span>
      </div>
      {item.lines.map((line) => (
        <div key={line.id} className="dialog-activity-line">
          <span className="dialog-activity-prefix">›</span>
          <span>{line.text}</span>
        </div>
      ))}
    </div>
  );
}
