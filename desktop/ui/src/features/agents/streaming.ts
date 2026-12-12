/**
 * Живая потоковая передача ответа агента (§6): дельты текста приходят из
 * транспорта (token_stream desktop-протокола) и заменяют текст текущего хода.
 * Это только представление — долговременная история диалога авторитетна,
 * поток существует для оперативного отображения до догрузки журнала.
 */

export type StreamPhase = "waiting" | "streaming" | "done" | "error";

export interface StreamState {
  phase: StreamPhase;
  /** Ход генерации: смена хода начинает новый текстовый сегмент. */
  turn: number;
  /** Накопленный текст текущего хода. */
  shown: string;
  /** Живые размышления хода — «облачко» прогресса до первого текста. */
  reasoning?: string;
  /** Текущий вызов инструмента и поток его аргументов (live). */
  tool?: string;
  args?: string;
  error?: string;
}

/** Дельта живого потока (эфемерная, не durable). */
export interface TokenChunk {
  turn: number;
  kind: "snapshot" | "delta" | "done";
  text: string;
  reasoning?: string;
  tool?: string;
  args?: string;
}

/** Отправка начата: компактный индикатор ожидания первого текста. */
export function waitingStream(): StreamState {
  return { phase: "waiting", turn: 0, shown: "" };
}

/**
 * Дельта потока: текст хода приходит накопленно и заменяет показанное —
 * потеря эфемерных дельт не портит отображение, а более новый ход
 * начинает новый сегмент.
 */
export function applyToken(state: StreamState, chunk: TokenChunk): StreamState {
  if (state.phase === "error" || state.phase === "done") return state;
  if (chunk.turn < state.turn) return state;
  return {
    phase: chunk.kind === "done" ? "done" : "streaming",
    turn: chunk.turn,
    shown: chunk.text,
    reasoning: chunk.reasoning,
    tool: chunk.tool,
    args: chunk.args,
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
