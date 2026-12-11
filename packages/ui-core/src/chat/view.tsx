/**
 * Визуальный тир ленты чата (§4.3 плана UX): тихие строки-хлебные крошки
 * хода (события, вызовы инструментов, делегирование) под пузырём сообщения —
 * компонент общий для web и desktop (перенесён из Workspace.tsx веба),
 * стилизует каждый клиент своими токенами через классы
 * `chat-activity-scroll` / `chat-stream-line` / `chat-stream-prefix` /
 * `chat-stream-fragment`. Тайминг шага (`line.time`, «+2s») — правый край
 * строки (`chat-stream-time`); веб его не заполняет.
 */

import { useEffect, useRef } from "react";

import type { ChatStreamLine } from "./streamEvents";

/** Лента активности пузыря: автоскролл к свежим строкам, пока читатель
 *  не отмотал вверх. */
export function ChatStreamLines({ lines }: { lines: ChatStreamLine[] }) {
  const ref = useRef<HTMLDivElement>(null);
  const mounted = useRef(false);
  useEffect(() => {
    const el = ref.current;
    if (!el) return;
    if (!mounted.current || el.scrollHeight - el.scrollTop - el.clientHeight < 48) {
      el.scrollTop = el.scrollHeight;
    }
    mounted.current = true;
  }, [lines.length]);
  return (
    <div ref={ref} className="chat-activity-scroll">
      {lines.map((line, li) => (
        <div
          key={li}
          className={
            line.fragment
              ? "chat-stream-line chat-stream-fragment"
              : line.local
                ? "chat-stream-line chat-stream-line--local"
                : "chat-stream-line"
          }
        >
          <span className="chat-stream-prefix">›</span>
          {line.text}
          {line.time !== undefined && <span className="chat-stream-time">{line.time}</span>}
        </div>
      ))}
    </div>
  );
}
