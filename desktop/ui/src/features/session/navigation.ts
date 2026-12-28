/**
 * Переход «в сессию к месту возникновения запроса» (§5.4 переработки Desktop):
 * из центра активности — в конкретную сессию и конкретный диалог, где возник
 * вопрос. Как и другие переходы, событие откладывается: раздел переключает
 * оболочка, и слушатель может появиться позже самого запроса.
 */

export interface SessionJump {
  /** Сессия, в которой возник запрос. */
  sessionId: string;
  /** Диалог внутри сессии, к которому перейти (если известен). */
  dialogId?: string;
}

type SessionJumpListener = (jump: SessionJump) => void;

const listeners = new Set<SessionJumpListener>();
let pendingJump: SessionJump | undefined;

export function requestSessionJump(jump: SessionJump): void {
  pendingJump = jump;
  for (const listener of [...listeners]) listener(jump);
}

/** Забрать отложенный переход (undefined — отложенного нет). */
export function consumeSessionJump(): SessionJump | undefined {
  const jump = pendingJump;
  pendingJump = undefined;
  return jump;
}

export function onSessionJump(listener: SessionJumpListener): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}
