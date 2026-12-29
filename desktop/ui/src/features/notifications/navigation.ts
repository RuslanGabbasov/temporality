/**
 * Переход из нативного уведомления к месту возникновения события (§5.3 ТЗ
 * next-ux-refactoring2: «Из любого элемента должно быть возможно вернуться
 * непосредственно к месту возникновения события»).
 *
 * «В центре уведомлений появляются операции, которые делает агент, но перейти
 * к ним невозможно.»
 *
 * Уведомления о работе агента несут глубокую ссылку: `task://<id>` для
 * локальной операции и `task://<id>#hreq-<id>` для запроса решения. Ссылка
 * формировалась и раньше, но не доходила ни до системы, ни до интерфейса —
 * нажатие на уведомление ничего не открывало.
 */

/** Событие приложения: нажали на уведомление, открыть то, о чём оно было. */
export const NOTIFICATION_OPEN_EVENT = "desktop://notification-open";

export interface NotificationTarget {
  /** Задача или запуск, о котором было уведомление. */
  taskId: string;
  /** Запрос решения, если уведомление было о нём (`#hreq-<id>`). */
  requestId?: string;
}

/**
 * Разбор глубокой ссылки уведомления.
 *
 * Принимаются только ссылки `task://…` — именно их формирует система
 * уведомлений. Чужая или непонятная ссылка не роняет переход: возвращается
 * null, и приложение просто выходит на передний план, не открывая наугад
 * первый попавшийся экран.
 */
export function parseNotificationLink(link: string): NotificationTarget | null {
  const raw = link.trim();
  if (raw === "") return null;
  if (!/^task:\/\//i.test(raw)) return null;
  const withoutScheme = raw.slice("task://".length);
  const [path, fragment] = withoutScheme.split("#", 2);
  const taskId = path.replace(/^task\//, "").replace(/\/+$/, "");
  if (taskId === "") return null;
  const requestId =
    fragment !== undefined && fragment.startsWith("hreq-") ? fragment.slice("hreq-".length) : undefined;
  return { taskId, requestId };
}

/**
 * Подписка на нажатия по уведомлениям.
 *
 * Вне Tauri (браузерная разработка и тесты) канала событий нет — подписки
 * просто не будет, и это честно: нативных уведомлений без приложения не
 * существует.
 */
export function subscribeNotificationOpen(handler: (link: string) => void): () => void {
  let unlisten: (() => void) | undefined;
  let cancelled = false;
  void (async () => {
    try {
      const { listen } = await import("@tauri-apps/api/event");
      if (cancelled) return;
      unlisten = await listen<string>(NOTIFICATION_OPEN_EVENT, (event) => {
        if (typeof event.payload === "string") handler(event.payload);
      });
    } catch {
      // Вне Tauri канала событий нет.
    }
  })();
  return () => {
    cancelled = true;
    unlisten?.();
  };
}
