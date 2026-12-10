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

type JumpListener = (jump: DialogJump) => void;

const listeners = new Set<JumpListener>();

export function requestDialogJump(jump: DialogJump): void {
  for (const listener of [...listeners]) listener(jump);
}

export function onDialogJump(listener: JumpListener): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}
