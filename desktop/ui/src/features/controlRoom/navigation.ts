/**
 * Навигация Control Room ↔ Live Execution View (§8.5/§10): экраны переключаются
 * оболочкой (AppShell), а запрос перехода хранится до монтирования экрана —
 * по образцу `features/agents/navigation.ts`.
 */

export interface LiveViewRequest {
  /** Run, чей Live View открывается (§10.1). */
  runId: string;
  /** Сфокусировать поле инструкции (§10.4) — «Send Instruction» из Control Room. */
  focusInstruction?: boolean;
  /** Среда исполнения для перехода в Target Monitor (§9). */
  targetId?: string;
}

type LiveViewListener = (request: LiveViewRequest) => void;

const listeners = new Set<LiveViewListener>();
let pending: LiveViewRequest | null = null;

/** Открыть Live View Run (из Control Room, Target Monitor, Quick Panel). */
export function requestLiveView(request: LiveViewRequest): void {
  pending = request;
  for (const listener of [...listeners]) listener(request);
}

/** Подписка на запросы открытия Live View. Возвращает отписку. */
export function onLiveView(listener: LiveViewListener): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

/** Запрос, ожидający монтирования Live View (однократно). */
export function consumePendingLiveView(): LiveViewRequest | null {
  const request = pending;
  pending = null;
  return request;
}
