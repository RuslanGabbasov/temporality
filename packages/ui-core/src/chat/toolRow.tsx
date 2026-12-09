/**
 * Строка вызова инструмента в ленте чата — унифицированный рендер (эталон —
 * ToolCallLine десктопа, по информативности — веб): имя инструмента,
 * краткое действие из аргументов (toolArgDetail), длительность и код выхода,
 * ошибка/блокировка; сырые аргументы и результат — в тихом раскрытии.
 * Запущенный локальный вызов можно остановить (onCancel — chrome платформы).
 */

import { useState, type ReactNode } from "react";
import { formatDuration } from "../format";
import type { TimelineToolItem } from "./timeline";

export interface ChatToolRowLabels {
  /** Заголовок раскрытия сырых аргументов (web/desktop: «Аргументы»). */
  argumentsLabel?: string;
  /** Подпись состояния blocked («Заблокировано»). */
  blockedLabel?: string;
  /** Остановка локального вызова («Стоп»). */
  stopLabel?: string;
}

export interface ChatToolRowProps {
  item: TimelineToolItem;
  labels?: ChatToolRowLabels;
  /** Остановить локальный вызов (§5.4) — кнопка видна для running-запросов. */
  onCancel?: (requestId: string) => void;
}

export function ChatToolRow({ item, labels, onCancel }: ChatToolRowProps): ReactNode {
  const [open, setOpen] = useState(false);
  const durationMs =
    item.finishedAt !== undefined
      ? new Date(item.finishedAt).getTime() - new Date(item.at).getTime()
      : undefined;
  const expandable = item.output !== undefined || item.arguments !== undefined || item.error !== undefined;
  return (
    <div className={`chat-stream-line chat-tool-line chat-tool-line--${item.state}`}>
      <span className="chat-stream-prefix">›</span>
      <span className="chat-tool-line__text">
        ⚙ {item.tool}
        {item.detail !== undefined ? `: ${item.detail}` : ""}
        {durationMs !== undefined && Number.isFinite(durationMs) ? ` · ${formatDuration(durationMs)}` : ""}
        {item.exitCode !== undefined && item.exitCode !== 0 ? ` · exit ${item.exitCode}` : ""}
      </span>
      {item.state === "failed" && item.error !== undefined && (
        <span className="chat-tool-line__error">✗ {item.error}</span>
      )}
      {item.state === "blocked" && (
        <span className="chat-tool-line__error">{labels?.blockedLabel ?? "blocked"}</span>
      )}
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
          {item.output !== undefined && <pre className="artifact-content">{item.output}</pre>}
          {item.error !== undefined && item.state !== "failed" && (
            <p className="danger-text">{item.error}</p>
          )}
          {item.arguments !== undefined && (
            <details>
              <summary>{labels?.argumentsLabel ?? "Arguments"}</summary>
              <pre className="artifact-content">{item.arguments}</pre>
            </details>
          )}
        </div>
      )}
    </div>
  );
}
