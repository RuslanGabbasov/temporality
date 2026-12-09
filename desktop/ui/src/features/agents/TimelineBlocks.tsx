/**
 * Блоки ленты чата (§4.3 плана UX): визуальный язык — как в веб-клиенте
 * (Workspace.tsx). События хода — тихие строки ленты активности (общий
 * ChatStreamLines из ui-core, те же классы `chat-stream-line`), вызов
 * инструмента — компактная строка с раскрытием результата и остановкой,
 * вопрос HITL — интерактивная карточка. Стилизация — токены приложения.
 */

import { useState, type ReactNode } from "react";

import type {
  ChatStreamLine,
  TimelineNode,
  TimelineQuestionItem,
  TimelineToolItem,
} from "@temporality/ui-core";
import { ChatStreamLines } from "@temporality/ui-core/chat/view";
import { formatDuration } from "@temporality/ui-core";

import type { HITLDecisionKind } from "../../api/types";
import { Badge, Button, cx } from "../../design";
import type { BadgeTone } from "../../design";
import { useLocale } from "../../i18n";
import { decideRequest, deferRequest } from "../hitl/api";

/**
 * Лента событий между сообщениями: текстовые строки (активность, делегирование)
 * рисует общий ChatStreamLines; интерактивные строки инструментов — те же
 * `chat-stream-line` с раскрытием результата. Содержательная трасса: у строк
 * активности — тайминг шага («+2s») на правом краю.
 */
export function EventFeed({
  nodes,
  elapsed,
  onCancelTool,
}: {
  nodes: TimelineNode[];
  /** Секунды с предыдущего шага ленты (длительность шага). */
  elapsed?: ReadonlyMap<string, number>;
  onCancelTool?: (requestId: string) => void;
}) {
  const rows: ReactNode[] = [];
  let plain: ChatStreamLine[] = [];
  const flushPlain = (): void => {
    if (plain.length === 0) return;
    rows.push(<ChatStreamLines key={`feed-${rows.length}`} lines={plain} />);
    plain = [];
  };
  for (const node of nodes) {
    if (node.type === "activity") {
      plain.push(...node.items.map((item) => ({ text: item.text, time: stepTime(elapsed, item.id) })));
    } else if (node.type === "delegation") {
      plain.push(...node.item.lines.map((line) => ({ text: line.text })));
    } else if (node.type === "tool") {
      flushPlain();
      rows.push(<ToolCallLine key={node.item.id} item={node.item} onCancel={onCancelTool} />);
    }
  }
  flushPlain();
  return <div className="event-feed">{rows}</div>;
}

/** «+2s» — длительность шага трассы по его таймингу (elapsed). */
function stepTime(elapsed: ReadonlyMap<string, number> | undefined, id: string): string | undefined {
  const seconds = elapsed?.get(id);
  return seconds !== undefined ? `+${formatDuration(seconds * 1000)}` : undefined;
}

/** Строка вызова инструмента в ленте: ⚙ имя · действие · длительность,
 *  результат — в тихом раскрытии; запущенный локальный вызов можно остановить. */
export function ToolCallLine({
  item,
  onCancel,
}: {
  item: TimelineToolItem;
  onCancel?: (requestId: string) => void;
}) {
  const { t } = useLocale();
  const [open, setOpen] = useState(false);
  const durationMs =
    item.finishedAt !== undefined
      ? new Date(item.finishedAt).getTime() - new Date(item.at).getTime()
      : undefined;
  const expandable = item.output !== undefined || item.arguments !== undefined || item.error !== undefined;
  return (
    <div className={cx("chat-stream-line", "chat-tool-line", `chat-tool-line--${item.state}`)}>
      <span className="chat-stream-prefix">›</span>
      <span className="chat-tool-line__text">
        ⚙ {item.tool}
        {item.detail !== undefined ? `: ${item.detail}` : ""}
        {durationMs !== undefined && Number.isFinite(durationMs) ? ` · ${formatDuration(durationMs)}` : ""}
      </span>
      {item.state === "failed" && item.error !== undefined && (
        <span className="chat-tool-line__error">✗ {item.error}</span>
      )}
      {item.state === "blocked" && (
        <span className="chat-tool-line__error">{t("agents.toolBlockedShort")}</span>
      )}
      {item.state === "running" && item.requestId !== undefined && onCancel !== undefined && (
        <button type="button" className="chat-tool-stop" onClick={() => onCancel(item.requestId!)}>
          {t("agents.stopGeneration")}
        </button>
      )}
      {expandable && (
        <button
          type="button"
          className="chat-tool-toggle"
          aria-expanded={open}
          onClick={() => setOpen((value) => !value)}
        >
          {open ? "▴" : "▾"}
        </button>
      )}
      {open && (
        <div className="chat-tool-details">
          {item.output !== undefined && <pre className="artifact-content">{item.output}</pre>}
          {item.error !== undefined && item.state !== "failed" && (
            <p className="danger-text">{item.error}</p>
          )}
          {item.arguments !== undefined && (
            <details>
              <summary>{t("agents.toolArguments")}</summary>
              <pre className="artifact-content">{item.arguments}</pre>
            </details>
          )}
        </div>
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
    // Сервер — источник истины: состояние карточки придёт событием журнала.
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
      <div className="dialog-question__head">
        <Badge tone={QUESTION_TONES[item.state] ?? "warning"}>{t(`hitlState.${item.state}`)}</Badge>
        <span className="dialog-question__label">{t("agents.questionLabel")}</span>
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
            onChange={(event) => setComment(event.target.value)}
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
