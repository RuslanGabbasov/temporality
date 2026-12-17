/**
 * Навигация из уведомлений (§13, N-06): action_route уведомления → целевой
 * экран. Поддерживаются маршруты к диалогу задачи (`task://{task_id}` с
 * опциональным `#hreq-{request_id}` — карточка вопроса в ленте) и к фоновому
 * Run (`run://{run_id}` — карточка Run с контекстом). Решение HITL остаётся
 * в чате — переход только показывает контекст.
 */

import { requestDialogJump, requestRunJump } from "../features/agents/navigation";

export interface NotificationTarget {
  taskId: string;
  questionId?: string;
}

export interface NotificationRunTarget {
  runId: string;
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

/** Цель «к Run»: `run://{run_id}` (запуск/итог фонового рана). */
export function parseNotificationRunTarget(route: string): NotificationRunTarget | null {
  if (!route.startsWith("run://")) return null;
  const runId = route.slice("run://".length).split("#")[0] ?? "";
  if (!runId) return null;
  return { runId };
}

/** Перейти к цели уведомления; false — маршрут не навигабелен. */
export function openNotificationTarget(route: string): boolean {
  const runTarget = parseNotificationRunTarget(route);
  if (runTarget) {
    requestRunJump(runTarget);
    return true;
  }
  const target = parseNotificationTarget(route);
  if (!target) return false;
  requestDialogJump(target);
  return true;
}
