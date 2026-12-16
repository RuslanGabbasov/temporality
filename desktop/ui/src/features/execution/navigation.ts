/**
 * Навигация в Target Monitor (§9): из Control Room и Live View открывается
 * карточка среды исполнения («Среды исполнения») с выбранной средой.
 * Оболочка переключает раздел, экран сред выбирает Target.
 */

export interface TargetMonitorRequest {
  targetId: string;
  /** Якорь раздела карточки: «mandates» — к активным мандатам (§8.5). */
  section?: "mandates" | "runs" | "activity";
}

type TargetMonitorListener = (request: TargetMonitorRequest) => void;

const listeners = new Set<TargetMonitorListener>();
let pending: TargetMonitorRequest | null = null;

/** Открыть Target Monitor среды. */
export function requestTargetMonitor(request: TargetMonitorRequest): void {
  pending = request;
  for (const listener of [...listeners]) listener(request);
}

/** Подписка на запросы открытия Target Monitor. Возвращает отписку. */
export function onTargetMonitor(listener: TargetMonitorListener): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

/** Запрос, ожидający монтирования экрана сред (однократно). */
export function consumePendingTargetMonitor(): TargetMonitorRequest | null {
  const request = pending;
  pending = null;
  return request;
}
