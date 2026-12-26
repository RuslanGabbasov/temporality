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

// Переход обычно происходит до монтирования целевого экрана (оболочка
// переключает раздел асинхронно), поэтому событие помимо живых слушателей
// откладывается: экран забирает его через consume* при монтировании.
let pendingDialogJump: DialogJump | undefined;
let pendingRunJump: RunJump | undefined;

export function requestDialogJump(jump: DialogJump): void {
  pendingDialogJump = jump;
  for (const listener of [...listeners]) listener(jump);
}

/** Забрать отложенный переход к диалогу (undefined — отложенного нет). */
export function consumeDialogJump(): DialogJump | undefined {
  const jump = pendingDialogJump;
  pendingDialogJump = undefined;
  return jump;
}

export function onDialogJump(listener: JumpListener): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function requestRunJump(jump: RunJump): void {
  pendingRunJump = jump;
  for (const listener of [...runListeners]) listener(jump);
}

/** Забрать отложенный переход к Run (undefined — отложенного нет). */
export function consumeRunJump(): RunJump | undefined {
  const jump = pendingRunJump;
  pendingRunJump = undefined;
  return jump;
}

export function onRunJump(listener: RunJumpListener): () => void {
  runListeners.add(listener);
  return () => {
    runListeners.delete(listener);
  };
}

// Черновик композера, подготовленный снаружи (§20 «работать в этой папке»):
// раздел репозиториев кладёт в него `@folder:<путь>` и открывает диалог.
// Как и переходы, запрос может прийти ДО монтирования экрана — поэтому он
// откладывается и забирается через consume.
let pendingComposerDraft: string | undefined;

export function requestComposerDraft(text: string): void {
  pendingComposerDraft = text;
  for (const listener of [...draftListeners]) listener(text);
}

/** Забрать отложенный черновик (undefined — подготовленного нет). */
export function consumeComposerDraft(): string | undefined {
  const text = pendingComposerDraft;
  pendingComposerDraft = undefined;
  return text;
}

type DraftListener = (text: string) => void;
const draftListeners = new Set<DraftListener>();

export function onComposerDraft(listener: DraftListener): () => void {
  draftListeners.add(listener);
  return () => {
    draftListeners.delete(listener);
  };
}
