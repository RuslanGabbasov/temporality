/**
 * Навигация из уведомлений (§13): action_route уведомления → целевой экран.
 * Поддерживается маршрут к диалогу задачи (`task://{task_id}` с опциональным
 * `#hreq-{request_id}` — карточка вопроса в ленте); остальное — null, кнопки
 * перехода у таких уведомлений нет. Решение HITL остаётся в чате — переход
 * только показывает контекст.
 */

import { requestDialogJump } from "../features/agents/navigation";

export interface NotificationTarget {
  taskId: string;
  questionId?: string;
}

export function parseNotificationTarget(route: string): NotificationTarget | null {
  if (!route.startsWith("task://")) return null;
  const [taskId, fragment] = route.slice("task://".length).split("#");
  if (!taskId) return null;
  // Фрагмент — id карточки вопроса (question-{id} в ленте диалога); незнакомые
  // фрагменты игнорируем, но к задаче всё равно переходим.
  const questionId = fragment && fragment.startsWith("hreq-") ? fragment : undefined;
  return questionId ? { taskId, questionId } : { taskId };
}

/** Перейти к цели уведомления; false — маршрут не навигабелен. */
export function openNotificationTarget(route: string): boolean {
  const target = parseNotificationTarget(route);
  if (!target) return false;
  requestDialogJump(target);
  return true;
}
