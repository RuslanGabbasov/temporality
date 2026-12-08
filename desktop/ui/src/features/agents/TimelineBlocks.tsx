/**
 * Блоки единой ленты чата: компактная лента активности (группы строк
 * исполнения), блок вызова инструмента (§4.3) и карточка вопроса HITL
 * (§4.5) — визуализация десктопа над общей моделью ui-core.
 */

import type {
  TimelineActivityItem,
  TimelineQuestionItem,
  TimelineToolItem,
} from "@temporality/ui-core";
import { formatDuration } from "@temporality/ui-core";

import { Badge, cx } from "../../design";
import type { BadgeTone } from "../../design";
import { useLocale } from "../../i18n";

/** Группа соседних строк активности — свёрнутая история ходов и событий. */
export function ActivityGroup({ items }: { items: TimelineActivityItem[] }) {
  const { t } = useLocale();
  if (items.length === 1) {
    const item = items[0]!;
    return (
      <div className="dialog-activity">
        <span className="dialog-activity-live">› {item.text}</span>
      </div>
    );
  }
  const last = items[items.length - 1]!;
  return (
    <div className="dialog-activity">
      <details>
        <summary>
          <span className="dialog-activity-live">› {last.text}</span>
          <span className="dialog-activity-count">
            {t("agents.turnsCount", { count: items.length })}
          </span>
        </summary>
        <div className="dialog-activity-feed">
          {items.map((item) => (
            <div key={item.id} className="dialog-activity-line">
              <span className="dialog-activity-prefix">›</span>
              <span>{item.text}</span>
            </div>
          ))}
        </div>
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

/** Блок вызова инструмента: имя, действие, состояние, результат (§4.3). */
export function ToolCallBlock({ item }: { item: TimelineToolItem }) {
  const { t } = useLocale();
  const durationMs =
    item.finishedAt !== undefined
      ? new Date(item.finishedAt).getTime() - new Date(item.at).getTime()
      : undefined;
  return (
    <div className={cx("tool-call", `tool-call--${item.state}`)}>
      <div className="tool-call__head">
        <Badge tone={TOOL_TONES[item.state] ?? "neutral"}>{t(TOOL_STATE_KEYS[item.state] ?? "agents.toolRunning")}</Badge>
        <span className="tool-call__name">{item.tool}</span>
        {item.detail && <span className="tool-call__detail">{item.detail}</span>}
        {durationMs !== undefined && Number.isFinite(durationMs) && (
          <span className="tool-call__time">{formatDuration(durationMs)}</span>
        )}
      </div>
      {(item.arguments !== undefined || item.output !== undefined || item.error !== undefined) && (
        <details className="tool-call__details">
          <summary>{t("agents.toolDetails")}</summary>
          {item.error !== undefined && <p className="tool-call__error">{item.error}</p>}
          {item.output !== undefined && <pre className="artifact-content">{item.output}</pre>}
          {item.arguments !== undefined && (
            <details>
              <summary>{t("agents.toolArguments")}</summary>
              <pre className="artifact-content">{item.arguments}</pre>
            </details>
          )}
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

/** Карточка вопроса HITL в контексте диалога (§4.5). */
export function QuestionBlock({ item }: { item: TimelineQuestionItem }) {
  const { t } = useLocale();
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
    </div>
  );
}
