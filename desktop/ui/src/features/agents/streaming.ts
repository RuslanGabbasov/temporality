/**
 * Живая потоковая передача ответа агента (§6): дельты текста приходят из
 * транспорта (token_stream desktop-протокола) и заменяют текст текущего хода.
 * Это только представление — долговременная история диалога авторитетна,
 * поток существует для оперативного отображения до догрузки журнала.
 */

export type StreamPhase = "waiting" | "streaming" | "done" | "error";

/** Источник текущего хода: ход диалога (прерываемый) или модель внутри Run. */
export type StreamOrigin = "conversation" | "run";

export interface StreamState {
  phase: StreamPhase;
  /** Ход генерации: смена хода начинает новый текстовый сегмент. */
  turn: number;
  /** Накопленный текст текущего хода. */
  shown: string;
  /** Живые размышления хода — «облачко» прогресса до первого текста. */
  reasoning?: string;
  /** Когда началось рассуждение сегмента (Date.now()) — для счётчика секунд. */
  reasoningAt?: number;
  /** Эфемерная суть размышлений (thinking digest) — заголовок прогресса. */
  label?: string;
  /** Текущий вызов инструмента и поток его аргументов (live). */
  tool?: string;
  args?: string;
  error?: string;
  /** Кто крутит ход (R-06: прервать ход ≠ остановить Run). */
  origin?: StreamOrigin;
  /** id потока токенов/рана источника. */
  originId?: string;
}

/** Дельта живого потока (эфемерная, не durable). */
export interface TokenChunk {
  turn: number;
  kind: "snapshot" | "delta" | "label" | "done";
  text: string;
  reasoning?: string;
  /** Thinking digest — суть размышлений одной фразой на языке пользователя. */
  thinking_label?: string;
  tool?: string;
  args?: string;
  /** Ключ потока токенов: conversation:* — ход диалога, иначе — Run. */
  run_id?: string;
}

/** Отправка начата: компактный индикатор ожидания первого текста. */
export function waitingStream(
  origin: StreamOrigin = "conversation",
  originId?: string,
): StreamState {
  return { phase: "waiting", turn: 0, shown: "", origin, originId };
}

/** Источник хода по ключу потока токенов: conversation:* — ход диалога. */
export function originOfChunk(runId: string | undefined): StreamOrigin | undefined {
  if (runId === undefined || runId === "") return undefined;
  return runId.startsWith("conversation:") ? "conversation" : "run";
}

/**
 * Дельта потока: текст хода приходит накопленно и заменяет показанное —
 * потеря эфемерных дельт не портит отображение, а более новый ход
 * начинает новый сегмент.
 */
export function applyToken(state: StreamState, chunk: TokenChunk): StreamState {
  if (state.phase === "error" || state.phase === "done") return state;
  if (chunk.turn < state.turn) return state;
  // Digest-лейбл живёт в рамках хода: новая дельта без лейбла не стирает
  // предыдущий, смена хода — стирает (у шины смена хода сбрасывает сегмент).
  const turnChanged = chunk.turn > state.turn;
  const label =
    chunk.thinking_label !== undefined && chunk.thinking_label !== ""
      ? chunk.thinking_label
      : turnChanged
        ? undefined
        : state.label;
  // Момент начала рассуждения сегмента: фиксируется на первом непустом
  // reasoning, сбрасывается со сменой хода.
  const freshReasoning = chunk.reasoning !== undefined && chunk.reasoning !== "";
  const reasoningAt = freshReasoning
    ? turnChanged || state.reasoningAt === undefined
      ? Date.now()
      : state.reasoningAt
    : turnChanged
      ? undefined
      : state.reasoningAt;
  return {
    phase: chunk.kind === "done" ? "done" : "streaming",
    turn: chunk.turn,
    shown: chunk.text,
    reasoning: chunk.reasoning,
    reasoningAt,
    label,
    tool: chunk.tool,
    args: chunk.args,
    origin: originOfChunk(chunk.run_id) ?? state.origin,
    originId: chunk.run_id ?? state.originId,
  };
}

/** Поток закрыт: текст остаётся до замены durable-сообщением. */
export function completeStream(state: StreamState): StreamState {
  return { ...state, phase: "done" };
}

export function failStream(message: string): StreamState {
  return { phase: "error", turn: 0, shown: "", error: message };
}

/** Остановка пользователем: поток закрывается, показанное сохраняется. */
export function cancelStream(state: StreamState): StreamState {
  return { ...state, phase: "done" };
}

/** Идёт генерация (показывается живой блок и индикатор). */
export function isBusy(state: StreamState): boolean {
  return state.phase === "waiting" || state.phase === "streaming";
}
