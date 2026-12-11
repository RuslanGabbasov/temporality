/**
 * Блок вызова инструмента в ленте чата — унифицированный рендер (эталон —
 * ToolCallLine десктопа, по информативности — веб), композиция по §5.2:
 * свёрнутый вид — действие, состояние и длительность; раскрытый — аргументы,
 * результат, ошибки и диагностика. Сырые JSON-объекты ленту не загромождают.
 * Запущенный локальный вызов можно остановить (onCancel — chrome платформы).
 */

import { useState, type ReactNode } from "react";
import { formatDuration } from "../format";
import type { TimelineToolItem } from "./timeline";
import { isLocalExecutionTool } from "./streamEvents";

export interface ChatToolRowLabels {
  /** Заголовок раздела аргументов («Аргументы»). */
  argumentsLabel?: string;
  /** Заголовок раздела результата («Результат»). */
  resultLabel?: string;
  /** Заголовок раздела ошибок («Ошибка»). */
  errorLabel?: string;
  /** Подпись состояния blocked («Заблокировано»). */
  blockedLabel?: string;
  /** Остановка локального вызова («Стоп»). */
  stopLabel?: string;
  /** Пояснение знака локального исполнения («локальная операция», §5.2). */
  localLabel?: string;
}

export interface ChatToolRowProps {
  item: TimelineToolItem;
  labels?: ChatToolRowLabels;
  /** Остановить локальный вызов (§5.4) — кнопка видна для running-запросов. */
  onCancel?: (requestId: string) => void;
}

const STATE_MARK: Record<TimelineToolItem["state"], string> = {
  running: "",
  done: "✓",
  failed: "✕",
  blocked: "⊘",
};

/** Имя инструмента для ленты: mcp__server__tool → «server: tool» (§5.2). */
export function displayToolName(tool: string): string {
  const match = /^mcp__(.+)__(.+)$/.exec(tool);
  return match !== null ? `${match[1]}: ${match[2]}` : tool;
}

export function ChatToolRow({ item, labels, onCancel }: ChatToolRowProps): ReactNode {
  const [open, setOpen] = useState(false);
  const durationMs =
    item.finishedAt !== undefined
      ? new Date(item.finishedAt).getTime() - new Date(item.at).getTime()
      : undefined;
  const failedExit = item.exitCode !== undefined && item.exitCode !== 0;
  // Локальное исполнение (§5.2) идёт на машине пользователя — опасная
  // операция: строка выделяется цветом опасности и знаком ⚠.
  const local = isLocalExecutionTool(item.tool);
  const expandable =
    item.output !== undefined ||
    item.arguments !== undefined ||
    item.error !== undefined ||
    failedExit;
  return (
    <div className={`chat-stream-line chat-tool-line chat-tool-line--${item.state}${local ? " chat-tool-line--local" : ""}`}>
      <span className="chat-stream-prefix">›</span>
      <span className="chat-tool-line__text">
        {local && (
          <span
            className="chat-tool-local-mark"
            title={labels?.localLabel ?? "local execution"}
            aria-label={labels?.localLabel ?? "local execution"}
          >
            ⚠
          </span>
        )}
        ⚙ {displayToolName(item.tool)}
        {item.detail !== undefined ? `: ${item.detail}` : ""}
      </span>
      <span className={`chat-tool-state chat-tool-state--${item.state}`}>
        {item.state === "running" && <span className="chat-tool-spin" aria-hidden="true" />}
        {STATE_MARK[item.state]}
        {item.state === "blocked" ? ` ${labels?.blockedLabel ?? "blocked"}` : ""}
        {durationMs !== undefined && Number.isFinite(durationMs) ? ` · ${formatDuration(durationMs)}` : ""}
      </span>
      {item.state === "running" && item.requestId !== undefined && onCancel !== undefined && (
        <button type="button" className="chat-tool-stop" onClick={() => onCancel(item.requestId!)}>
          {labels?.stopLabel ?? "Stop"}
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
          {item.arguments !== undefined && (
            <div className="chat-tool-section">
              <div className="chat-tool-section__title">{labels?.argumentsLabel ?? "Arguments"}</div>
              <pre className="artifact-content">{item.arguments}</pre>
            </div>
          )}
          {item.output !== undefined && (
            <div className="chat-tool-section">
              <div className="chat-tool-section__title">{labels?.resultLabel ?? "Result"}</div>
              <pre className="artifact-content">{item.output}</pre>
            </div>
          )}
          {(item.error !== undefined || failedExit) && (
            <div className="chat-tool-section">
              <div className="chat-tool-section__title">{labels?.errorLabel ?? "Error"}</div>
              {item.error !== undefined && <p className="danger-text">{item.error}</p>}
              {failedExit && <p className="danger-text">exit {item.exitCode}</p>}
            </div>
          )}
        </div>
      )}
    </div>
  );
}
