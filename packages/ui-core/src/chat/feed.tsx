/**
 * Лента событий между сообщениями чата — унифицированный рендер (эталон —
 * EventFeed десктопа, семантика строк — веб): текстовые строки (активность,
 * делегирование) собираются в тихие группы (общий ChatStreamLines), вызовы
 * инструментов — содержательные строки ChatToolRow. Тайминг шага («+2s») —
 * слот-контур страницы (elapsed), веб его не заполняет.
 */

import type { ReactNode } from "react";
import { formatDuration } from "../format";
import type { ChatStreamLine } from "./streamEvents";
import type { TimelineNode } from "./timeline";
import { ChatToolRow, type ChatToolRowLabels } from "./toolRow";
import { ChatStreamLines } from "./view";

export interface ChatEventFeedProps {
  nodes: readonly TimelineNode[];
  /** Секунды с предыдущего шага ленты (длительность шага) по id элемента. */
  elapsed?: ReadonlyMap<string, number>;
  /** Остановить локальный вызов инструмента (§5.4) — chrome платформы. */
  onCancelTool?: (requestId: string) => void;
  /** Подписи строки инструмента (локализация платформы). */
  toolLabels?: ChatToolRowLabels;
}

export function ChatEventFeed({ nodes, elapsed, onCancelTool, toolLabels }: ChatEventFeedProps): ReactNode {
  const rows: ReactNode[] = [];
  let plain: ChatStreamLine[] = [];
  const flushPlain = (): void => {
    if (plain.length === 0) return;
    rows.push(<ChatStreamLines key={`feed-${rows.length}`} lines={plain} />);
    plain = [];
  };
  for (const node of nodes) {
    if (node.type === "activity") {
      plain.push(
        ...node.items
          .map((item) => ({ text: item.text, time: stepTime(elapsed, item.id) }))
          .filter((line) => line.text.trim() !== ""),
      );
    } else if (node.type === "delegation") {
      plain.push(...node.item.lines.map((line) => ({ text: line.text })).filter((line) => line.text.trim() !== ""));
    } else if (node.type === "tool") {
      flushPlain();
      rows.push(<ChatToolRow key={node.item.id} item={node.item} labels={toolLabels} onCancel={onCancelTool} />);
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
