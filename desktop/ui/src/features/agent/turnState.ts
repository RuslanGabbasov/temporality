/**
 * Компактное состояние текущего хода (§5.4): что именно происходит сейчас —
 * генерация, ожидание инструмента или ответа пользователя. Важнее показать
 * происходящее, чем анимировать статус.
 */

import type { TimelineNode } from "@temporality/ui-core";

import { isBusy, type StreamState } from "./streaming";

export type TurnPhase = "idle" | "working" | "waiting_tool" | "waiting_user" | "error";

/**
 * Фаза текущего хода по ленте и потоку: последний значимый сигнал
 * (открытый вопрос, выполняющийся инструмент) важнее общего «работает».
 */
export function deriveTurnPhase(
  nodes: readonly TimelineNode[],
  stream: StreamState | undefined,
): TurnPhase {
  if (stream?.phase === "error") return "error";
  for (let i = nodes.length - 1; i >= 0; i -= 1) {
    const node = nodes[i]!;
    if (node.type === "question" && node.item.state === "pending") return "waiting_user";
    if (node.type === "tool" && node.item.state === "running") return "waiting_tool";
  }
  return stream !== undefined && isBusy(stream) ? "working" : "idle";
}
