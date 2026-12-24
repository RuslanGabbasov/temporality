/**
 * Переход «к задаче» (§5.3): из Waiting for Me — к карточке задачи на канбане
 * в разделе «Рабочие пространства». Оболочка переключает раздел, экран
 * открывает вид канбана и подсвечивает задачу: событие помимо живых
 * слушателей откладывается и забирается через consume при монтировании
 * (см. features/agents/navigation).
 */

export interface TaskJump {
  taskId: string;
}

type TaskJumpListener = (jump: TaskJump) => void;

const listeners = new Set<TaskJumpListener>();
let pendingTaskJump: TaskJump | undefined;

export function requestTaskJump(jump: TaskJump): void {
  pendingTaskJump = jump;
  for (const listener of [...listeners]) listener(jump);
}

/** Забрать отложенный переход к задаче (undefined — отложенного нет). */
export function consumeTaskJump(): TaskJump | undefined {
  const jump = pendingTaskJump;
  pendingTaskJump = undefined;
  return jump;
}

export function onTaskJump(listener: TaskJumpListener): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}
