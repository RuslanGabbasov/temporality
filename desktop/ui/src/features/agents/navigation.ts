/**
 * Переходы «в контекст диалога» (§5/§10/§11): из Waiting for Me и панели
 * контекста — к нужной карточке вопроса в диалоге. Оболочка переключает
 * раздел, экран агентов выбирает диалог и прокручивает к карточке.
 */

export interface DialogJump {
  /** Поток-задача диалога (AgentTask.id). */
  taskId: string;
  /** Карточка вопроса, к которой нужно прокрутить (id HITL-запроса). */
  questionId?: string;
}

/** Переход к карточке фонового Run (N-06): уведомление → Run + контекст. */
export interface RunJump {
  runId: string;
}

type JumpListener = (jump: DialogJump) => void;
type RunJumpListener = (jump: RunJump) => void;

const listeners = new Set<JumpListener>();
const runListeners = new Set<RunJumpListener>();

export function requestDialogJump(jump: DialogJump): void {
  for (const listener of [...listeners]) listener(jump);
}

export function onDialogJump(listener: JumpListener): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function requestRunJump(jump: RunJump): void {
  for (const listener of [...runListeners]) listener(jump);
}

export function onRunJump(listener: RunJumpListener): () => void {
  runListeners.add(listener);
  return () => {
    runListeners.delete(listener);
  };
}
