/**
 * Семантика ленты диалога: пузыри переписки и тихая лента активности ходов
 * (в обеих клиентах «Ход 58 завершён» — компактная строка, а не сообщение
 * таймлайна; сбой хода остаётся видимым сообщением).
 */

/** Служебные сообщения прогресса: `turn` — ход, `turn_failed` — сбой хода. */
export const DIALOG_KIND_TURN = "turn";
export const DIALOG_KIND_TURN_FAILED = "turn_failed";

/** Минимальная форма сообщения диалога, достаточная для разделения ленты. */
export interface DialogMessageLike {
  id: string;
  role: string;
  content: string;
  created_at: string;
  kind?: string;
}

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
export function splitDialog<T extends DialogMessageLike>(messages: readonly T[]): {
  bubbles: T[];
  activity: DialogActivityItem[];
} {
  const bubbles: T[] = [];
  const activity: DialogActivityItem[] = [];
  for (const message of messages) {
    if (message.role === "system" && message.kind !== DIALOG_KIND_TURN_FAILED) {
      activity.push({ id: message.id, text: message.content, at: message.created_at });
    } else {
      bubbles.push(message);
    }
  }
  return { bubbles, activity };
}
