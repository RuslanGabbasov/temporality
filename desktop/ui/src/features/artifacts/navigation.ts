/**
 * Переход «к артефакту» (§6/§11): из Waiting for Me — к карточке артефакта
 * в разделе «Артефакты». Оболочка переключает раздел, экран выбирает
 * артефакт: событие помимо живых слушателей откладывается и забирается
 * через consume при монтировании (см. features/agents/navigation).
 */

export interface ArtifactJump {
  artifactId: string;
}

type ArtifactJumpListener = (jump: ArtifactJump) => void;

const listeners = new Set<ArtifactJumpListener>();
let pendingArtifactJump: ArtifactJump | undefined;

export function requestArtifactJump(jump: ArtifactJump): void {
  pendingArtifactJump = jump;
  for (const listener of [...listeners]) listener(jump);
}

/** Забрать отложенный переход к артефакту (undefined — отложенного нет). */
export function consumeArtifactJump(): ArtifactJump | undefined {
  const jump = pendingArtifactJump;
  pendingArtifactJump = undefined;
  return jump;
}

export function onArtifactJump(listener: ArtifactJumpListener): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}
