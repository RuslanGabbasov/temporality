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
  /**
   * Конкретный шаг трассы (§10.2 ТЗ next-ux-refactoring): «пользователь должен
   * попадать на конкретный шаг, а не в начало большого журнала». Стабильный
   * ключ шага — occurred_at + event, которые есть в каждой записи трассы.
   */
  stepKey?: string;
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

// Запрос нового диалога извне (§13 «Командная палитра и быстрые действия»):
// горячая клавиша и командная палитра должны уметь начать новый диалог тем же
// путём, что и кнопка в интерфейсе. Событие может прийти до монтирования
// экрана агентов, поэтому откладывается и забирается через consume.
type NewDialogListener = () => void;
const newDialogListeners = new Set<NewDialogListener>();
let pendingNewDialog = false;

export function requestNewDialogJump(): void {
  pendingNewDialog = true;
  for (const listener of [...newDialogListeners]) listener();
}

export function consumeNewDialogJump(): boolean {
  const pending = pendingNewDialog;
  pendingNewDialog = false;
  return pending;
}

export function onNewDialogJump(listener: NewDialogListener): () => void {
  newDialogListeners.add(listener);
  return () => {
    newDialogListeners.delete(listener);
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
