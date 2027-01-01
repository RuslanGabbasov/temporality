/**
 * Живой поток работы агента для диалога (§8.2 ТЗ next-ux-refactoring2).
 *
 * Ход работы приходит по транспорту (`token_stream` desktop-протокола) и
 * существует только для показа: долговременная история диалога остаётся
 * источником истины. Хук держит состояние потока ОДНОГО диалога, поэтому
 * переключение сессий не смешивает потоки разных работ (§6 ТЗ).
 */

import { useEffect, useState } from "react";

import { getDesktopClient } from "../../api/client";
import type { ServerMessage } from "../../api/types";
import { applyToken, waitingStream, type StreamState } from "../agent/streaming";

export function useAgentStream(dialogId: string | undefined): StreamState | undefined {
  const [state, setState] = useState<StreamState | undefined>();

  useEffect(() => {
    setState(undefined);
    if (dialogId === undefined) return;
    const client = getDesktopClient();
    const unsubscribe = client.subscribe((message: ServerMessage) => {
      if (message.type !== "token_stream") return;
      const chunk = message.payload;
      // Поток относится к этому диалогу: ключ совпадает с id диалога или его
      // ходом (`conversation:<id>`). Чужие потоки не подмешиваются.
      const key = chunk.run_id ?? "";
      const belongs = chunk.task_id === dialogId || key === dialogId || key.endsWith(dialogId);
      if (!belongs) return;
      setState((prev) => {
        // Новый ход того же диалога: прошлый поток уже закрыт (done/error),
        // его ключ не совпадает с ключом нового хода — начинаем свежий сегмент.
        // Без сброса applyToken навсегда держал бы фазу done, и каждый следующий
        // ход диалога шёл бы без живого прогресса (ответ появлялся только
        // догоном ленты).
        const fresh =
          prev === undefined ||
          ((prev.phase === "done" || prev.phase === "error") && prev.originId !== key);
        const base = fresh
          ? waitingStream(key.startsWith("conversation:") ? "conversation" : "run", key)
          : prev;
        return applyToken(base, {
          turn: chunk.turn,
          kind: chunk.kind,
          text: chunk.text,
          reasoning: chunk.reasoning,
          thinking_label: chunk.thinking_label,
          tool: chunk.tool,
          args: chunk.args,
          run_id: chunk.run_id,
        });
      });
    });
    return unsubscribe;
  }, [dialogId]);

  return state;
}
