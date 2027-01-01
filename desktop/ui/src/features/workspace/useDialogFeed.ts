/**
 * Доставка ответа агента в ленту диалога (§8.1 ТЗ next-ux-refactoring2).
 *
 * Сообщение, отправленное человеком, сервер принимает сразу, а ответ агента
 * приходит позже и асинхронно. Лента обязана узнать о нём сама: события
 * журнала, живой поток токенов и редкий страховочный догон с сервера.
 *
 * Это тот же механизм, что был в прежнем экране диалога, — без него ответ
 * агента не появлялся в чате вовсе: сообщение уходило, а тишина оставалась.
 */

import { useEffect, useRef } from "react";

import { getDesktopClient } from "../../api/client";
import type { DialogMessage, ServerMessage } from "../../api/types";
import { loadDialog } from "../agent/api";

/** События журнала, после которых в диалоге могло появиться новое. */
const DIALOG_EVENT_TYPES = new Set([
  "run.user_note",
  "agent.message",
  "agent.summary",
  "agent.completed",
  "turn.started",
  "turn.completed",
  "turn.failed",
  "model.completed",
  "tool.started",
  "tool.completed",
  "tool.failed",
  "tool.blocked",
  "conversation.task_result",
]);

export interface DialogFeedOptions {
  /** Диалог, за которым следим. */
  dialogId: string | undefined;
  /** Диалог только что создан этим сообщением — историю не трогаем. */
  isJustCreated: (dialogId: string) => boolean;
  /** Лента: полная замена истории с сервера. */
  onHistory: (dialogId: string, messages: DialogMessage[]) => void;
  /** Пришёл ответ агента — живой поток можно закрывать. */
  onAgentReply: () => void;
  /**
   * Журнал принёс события работы (ходы, тулы, результаты): рабочему месту
   * пора перечитать запуски и их владельцев — карточка запуска появляется
   * в сессии, пока идёт работа, а не после перезахода. Вызывается не чаще
   * ACTIVITY_MIN_GAP, только из событий (не из страховочного догона).
   */
  onActivity?: () => void;
}

/** Редкий потолок перечитываний запусков: события тулов идут пачками. */
const ACTIVITY_MIN_GAP = 5000;

/**
 * Следит за появлением новых реплик в диалоге и догружает историю.
 *
 * Дебаунс 80 мс схлопывает пачку событий в одно перечитывание, но ответ
 * появляется сразу, а не через треть секунды.
 */
export function useDialogFeed({ dialogId, isJustCreated, onHistory, onAgentReply, onActivity }: DialogFeedOptions): void {
  const timers = useRef(new Map<string, ReturnType<typeof setTimeout>>());
  const handlers = useRef({ isJustCreated, onHistory, onAgentReply, onActivity });
  handlers.current = { isJustCreated, onHistory, onAgentReply, onActivity };
  const lastActivity = useRef(0);

  useEffect(() => {
    if (dialogId === undefined) return;

    const refresh = (id: string, notify: boolean): void => {
      if (handlers.current.isJustCreated(id)) return;
      void loadDialog(id)
        .then((history) => {
          handlers.current.onHistory(id, history);
          if (history.some((message) => message.role === "agent")) handlers.current.onAgentReply();
          if (notify && onActivity !== undefined) {
            const now = Date.now();
            if (now - lastActivity.current >= ACTIVITY_MIN_GAP) {
              lastActivity.current = now;
              onActivity();
            }
          }
        })
        .catch(() => undefined);
    };

    const schedule = (id: string): void => {
      if (timers.current.has(id)) return;
      timers.current.set(
        id,
        setTimeout(() => {
          timers.current.delete(id);
          refresh(id, true);
        }, 80),
      );
    };

    const client = getDesktopClient();
    const unsubscribe = client.subscribe((message: ServerMessage) => {
      if (message.type !== "events") return;
      // Разрыв последовательности: пропущенные события могли не дойти —
      // история перечитывается целиком.
      if (message.payload.gap) {
        schedule(dialogId);
        return;
      }
      const dirty = message.payload.events.some((envelope) => DIALOG_EVENT_TYPES.has(envelope.event_type));
      if (dirty) schedule(dialogId);
    });

    // Страховочный догон: события — основной путь, редкая проверка нужна на
    // случай, когда событие не дошло, а ответ уже есть. Догон перечитывает
    // только историю — перечитывание запусков рабочего места здесь не нужно:
    // без событий работы нет и новых запусков.
    const poll = setInterval(() => refresh(dialogId, false), 20000);

    return () => {
      unsubscribe();
      clearInterval(poll);
      for (const timer of timers.current.values()) clearTimeout(timer);
      timers.current.clear();
    };
  }, [dialogId]);
}
