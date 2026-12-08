/**
 * Визуальный стриминг ответа агента (§6.2): поэтапное проявление текста и
 * индикатор генерации. Чистые функции — покрыты vitest.
 *
 * Диалог не является хранилищем состояния долгой работы (§6.2) — стриминг здесь
 * только представление; состояние задач живёт в AgentTask.
 */

export type StreamPhase = "idle" | "waiting" | "streaming" | "done" | "error";

export interface StreamState {
  phase: StreamPhase;
  /** Отображённая часть текста. */
  shown: string;
  /** Полный текст, когда он известен (визуальный стриминг). */
  full?: string;
  error?: string;
}

export function idleStream(): StreamState {
  return { phase: "idle", shown: "" };
}

/** Отправка начата: показываем индикатор ожидания ответа. */
export function waitingStream(): StreamState {
  return { phase: "waiting", shown: "" };
}

/**
 * Полный ответ получен: включаем визуальный стриминг — текст проявляется
 * поэтапно через {@link revealStep}.
 */
export function startReveal(text: string): StreamState {
  return { phase: "streaming", shown: "", full: text };
}

/** Дельта потоковой генерации (текст сервера ещё не завершён). */
export function appendDelta(state: StreamState, delta: string): StreamState {
  return { ...state, phase: "streaming", shown: state.shown + delta };
}

/** Шаг визуального проявления текста (на тик таймера). */
export function revealStep(state: StreamState, step: number): StreamState {
  if (!state.full) return state;
  const next = Math.min(state.shown.length + Math.max(step, 1), state.full.length);
  if (next === state.shown.length) return state;
  return { ...state, shown: state.full.slice(0, next) };
}

export function isComplete(state: StreamState): boolean {
  return state.full !== undefined && state.shown.length >= state.full.length;
}

/** Завершить поток: показать текст целиком. */
export function completeStream(state: StreamState): StreamState {
  return { ...state, phase: "done", shown: state.full ?? state.shown };
}

export function failStream(message: string): StreamState {
  return { phase: "error", shown: "", error: message };
}

/** Остановка генерации пользователем: поток закрывается в конечное состояние. */
export function cancelStream(state: StreamState): StreamState {
  return { ...state, phase: "done" };
}

/** Активна ли генерация (показывается индикатор). */
export function isBusy(state: StreamState): boolean {
  return state.phase === "waiting" || state.phase === "streaming";
}
