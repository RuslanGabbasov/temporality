/**
 * Разделение ленты диалога: пузыри переписки и тихая лента активности ходов
 * (как activity-feed веб-версии: «Ход 58 завершён» — компактная строка, а не
 * сообщение таймлайна).
 */

import type { DialogMessage } from "../../api/types";

export interface DialogActivityItem {
  id: string;
  text: string;
  at: string;
}

/**
 * Пузыри — переписка и сбои ходов (сбой важно видеть явно); в ленту
 * активности уходят служебные строки прогресса (kind `turn`). Старый сервер
 * без поля `kind`: все system-сообщения считаются строками активности.
 */
export function splitDialog(messages: readonly DialogMessage[]): {
  bubbles: DialogMessage[];
  activity: DialogActivityItem[];
} {
  const bubbles: DialogMessage[] = [];
  const activity: DialogActivityItem[] = [];
  for (const message of messages) {
    if (message.role === "system" && message.kind !== "turn_failed") {
      activity.push({ id: message.id, text: message.content, at: message.created_at });
    } else {
      bubbles.push(message);
    }
  }
  return { bubbles, activity };
}
