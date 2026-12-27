/**
 * Переход «к репозиторию» (§13 ТЗ next-ux-refactoring): командная палитра
 * находит репозиторий по названию и ведёт к нему, а не просто в общий список
 * репозиториев. Устроено как остальные переходы приложения (см.
 * features/agents/navigation): оболочка переключает раздел, экран подсвечивает
 * нужную карточку, а при переходе до монтирования событие откладывается.
 */

export interface RepositoryJump {
  repositoryId: string;
}

type RepositoryJumpListener = (jump: RepositoryJump) => void;

const listeners = new Set<RepositoryJumpListener>();
let pendingRepositoryJump: RepositoryJump | undefined;

export function requestRepositoryJump(jump: RepositoryJump): void {
  pendingRepositoryJump = jump;
  for (const listener of [...listeners]) listener(jump);
}

/** Забрать отложенный переход к репозиторию (undefined — отложенного нет). */
export function consumeRepositoryJump(): RepositoryJump | undefined {
  const jump = pendingRepositoryJump;
  pendingRepositoryJump = undefined;
  return jump;
}

export function onRepositoryJump(listener: RepositoryJumpListener): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}
