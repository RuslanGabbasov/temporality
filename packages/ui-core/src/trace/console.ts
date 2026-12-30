/**
 * Модель консоли операции (run_command) — общий для web и desktop
 * (docs/web-desktop-parity.md): буферы stdout/stderr с лимитами хвоста,
 * разбор SSE-фреймов, сборка состояния из снапшота и чистые решения панели.
 *
 * Транспорт (fetch/SSE в вебе, Tauri-команды на десктопе) остаётся у
 * платформы: здесь только то, что должно считаться одинаково — иначе лимит
 * хвоста или разбор `done` пришлось бы чинить в двух местах.
 */

/** Канонический адрес консоли операции. Единственная точка сборки, чтобы
 *  гарантия `console://` (никогда `artifact://`) была проверяемой. */
export function consoleURI(operationId: string): string {
  return `console://${operationId}`;
}

/** Клиентские лимиты хвоста (§11.2): не больше 2000 строк и 256 КиБ на
 *  поток; старые строки отбрасываются и считаются для пометки «хвост». */
export const CONSOLE_LINE_LIMIT = 2000;
export const CONSOLE_BYTE_LIMIT = 256 * 1024;

/** Буфер одного потока: текст плюс счётчики обрезки. `droppedLines` /
 *  `droppedBytes` считают то, что отбросил ЭТОТ клиент (серверный хвост
 *  ограничен своим бюджетом и сообщает только флаг). */
export interface TailBuffer {
  text: string;
  bytes: number;
  lines: number;
  droppedLines: number;
  droppedBytes: number;
}

export function emptyTailBuffer(): TailBuffer {
  return { text: "", bytes: 0, lines: 0, droppedLines: 0, droppedBytes: 0 };
}

const utf8 = new TextEncoder();

function utf8Length(text: string): number {
  return utf8.encode(text).length;
}

function countNewlines(text: string): number {
  let count = 0;
  for (let index = text.indexOf("\n"); index !== -1; index = text.indexOf("\n", index + 1)) count += 1;
  return count;
}

/** Дописать хвост и соблюсти оба лимита, отбрасывая со СТАРОГО конца (консоль
 *  показывает хвост, а не историю). Строки режутся целиком; по байтовому
 *  лимиту старая недописанная строка может разрезаться — остаток всё равно
 *  рисуется, поэтому считаются только удалённые байты. Чистая функция:
 *  возвращает новый буфер. */
export function appendTail(buffer: TailBuffer, chunk: string): TailBuffer {
  if (!chunk) return buffer;
  let text = buffer.text + chunk;
  let bytes = buffer.bytes + utf8Length(chunk);
  let droppedLines = buffer.droppedLines;
  let droppedBytes = buffer.droppedBytes;
  const newlines = countNewlines(text);
  if (newlines > CONSOLE_LINE_LIMIT) {
    const dropLines = newlines - CONSOLE_LINE_LIMIT;
    let seen = 0;
    let cut = -1;
    for (let index = text.indexOf("\n"); index !== -1; index = text.indexOf("\n", index + 1)) {
      seen += 1;
      if (seen === dropLines) {
        cut = index + 1;
        break;
      }
    }
    if (cut > 0) {
      const dropped = text.slice(0, cut);
      droppedBytes += utf8Length(dropped);
      droppedLines += dropLines;
      text = text.slice(cut);
      bytes -= utf8Length(dropped);
    }
  }
  if (bytes > CONSOLE_BYTE_LIMIT) {
    const overflow = bytes - CONSOLE_BYTE_LIMIT;
    let cutChars = 0;
    let cutBytes = 0;
    for (const character of text) {
      cutBytes += utf8Length(character);
      cutChars += character.length;
      if (cutBytes >= overflow) break;
    }
    droppedBytes += cutBytes;
    text = text.slice(cutChars);
    bytes -= cutBytes;
  }
  return {
    text,
    bytes,
    lines: countNewlines(text) + (text.length > 0 && !text.endsWith("\n") ? 1 : 0),
    droppedLines,
    droppedBytes,
  };
}

/** Один SSE-фрейм консоли: `stdout`/`stderr` несут `{"chunk": …}`, `done` —
 *  `{"exit_code": …}`. */
export interface ConsoleFrame {
  event: string;
  data: string;
}

/** Полное клиентское состояние консоли одной операции. `consoleUri` —
 *  канонический адрес `console://`, который показывается и копируется. */
export interface ConsoleState {
  operationId: string;
  consoleUri: string;
  stdout: TailBuffer;
  stderr: TailBuffer;
  /** Сервер сам ограничил свой буфер — точный объём неизвестен. */
  truncated: boolean;
  done: boolean;
  exitCode: number | null;
}

export function emptyConsoleState(operationId: string, consoleUri: string): ConsoleState {
  return {
    operationId,
    consoleUri,
    stdout: emptyTailBuffer(),
    stderr: emptyTailBuffer(),
    truncated: false,
    done: false,
    exitCode: null,
  };
}

/** Свести один SSE-фрейм в состояние. Неизвестные события и битый JSON
 *  оставляют состояние как есть (сломанный фрём не должен убивать поток). */
export function applyConsoleFrame(state: ConsoleState | null, frame: ConsoleFrame): ConsoleState | null {
  let parsed: { chunk?: unknown; exit_code?: unknown } = {};
  try {
    parsed = JSON.parse(frame.data) as typeof parsed;
  } catch {
    return state;
  }
  const base = state ?? emptyConsoleState("", consoleURI(""));
  if (frame.event === "stdout") {
    return { ...base, stdout: appendTail(base.stdout, typeof parsed.chunk === "string" ? parsed.chunk : "") };
  }
  if (frame.event === "stderr") {
    return { ...base, stderr: appendTail(base.stderr, typeof parsed.chunk === "string" ? parsed.chunk : "") };
  }
  if (frame.event === "done") {
    return {
      ...base,
      done: true,
      exitCode: typeof parsed.exit_code === "number" ? parsed.exit_code : base.exitCode,
    };
  }
  return state;
}

/** Форма `GET /v1/agent/console/{operationID}` по контракту T1. Все поля
 *  опциональны: старое ядро отвечает 404 и панель показывает отказ, новое
 *  может добавить поля, которые клиент игнорирует. */
export interface ConsoleTailPayload {
  operation_id?: string;
  console_uri?: string;
  stdout_tail?: string;
  stderr_tail?: string;
  bytes?: number;
  lines?: number;
  truncated?: boolean;
  done?: boolean;
  exit_code?: number | null;
}

/** Собрать состояние из снапшота хвоста. Серверный хвост проходит через тот
 *  же клиентский лимитер, поэтому инвариант в 2000 строк держится, даже если
 *  серверный бюджет больше; `console_uri` из ответа берётся только если это
 *  адрес `console://` — иначе канонический конструктор (DoD-5 держит
 *  `artifact://` подальше от вывода консоли). */
export function consoleStateFromTail(operationId: string, payload: ConsoleTailPayload): ConsoleState {
  const stdout = appendTail(emptyTailBuffer(), typeof payload.stdout_tail === "string" ? payload.stdout_tail : "");
  const stderr = appendTail(emptyTailBuffer(), typeof payload.stderr_tail === "string" ? payload.stderr_tail : "");
  const id = String(payload.operation_id ?? operationId);
  const sent = typeof payload.console_uri === "string" ? payload.console_uri : "";
  return {
    operationId: id,
    consoleUri: sent.startsWith("console://") ? sent : consoleURI(id),
    stdout,
    stderr,
    truncated: Boolean(payload.truncated),
    done: Boolean(payload.done),
    exitCode: typeof payload.exit_code === "number" ? payload.exit_code : null,
  };
}

/** Текст за кнопкой «копировать»: буфер активного потока. */
export function consoleCopyText(state: ConsoleState, stream: "stdout" | "stderr"): string {
  return stream === "stderr" ? state.stderr.text : state.stdout.text;
}

/** Есть ли в консоли что показать для пометки «отброшено»: клиентские
 *  счётчики (точно) или флаг сервера (точный объём неизвестен). */
export function consoleTailShort(state: ConsoleState): boolean {
  return (
    state.truncated ||
    state.stdout.droppedLines > 0 ||
    state.stdout.droppedBytes > 0 ||
    state.stderr.droppedLines > 0 ||
    state.stderr.droppedBytes > 0
  );
}

export function consoleDroppedLines(state: ConsoleState): number {
  return state.stdout.droppedLines + state.stderr.droppedLines;
}

export function consoleDroppedBytes(state: ConsoleState): number {
  return state.stdout.droppedBytes + state.stderr.droppedBytes;
}

/** Политика автопрокрутки: следуем за хвостом, пока читатель не отмотал
 *  вверх; ручной скролл вверх ставит следование на паузу до возврата вниз.
 *  Чистое решение, проверяется тестами. */
export function shouldAutoScroll(distanceFromBottomPx: number): boolean {
  return distanceFromBottomPx <= 24;
}

/** Один проход разэкранирования JSON-строки: литеральные \n, \t, \", \\
 *  становятся реальными символами. Защищено: битый вход возвращается как есть. */
export function unescapeOnce(text: string): string {
  try {
    const parsed = JSON.parse(`"${text.replace(/^"|"$/g, "").replace(/"/g, '\\"')}"`);
    return typeof parsed === "string" ? parsed : text;
  } catch {
    return text;
  }
}

/**
 * Транспорт консоли — то, что у платформ своё: снапшот хвоста, подписка на
 * поток и (по желанию) журнальная копия, когда буфер в памяти ядра пропал.
 * Панель зовёт его через AbortSignal, поэтому уход со страницы гасит и
 * fetch, и подписку одной отменой.
 */
export interface ConsoleTransport {
  /** `GET /v1/agent/console/{operationID}` — снапшот хвоста. */
  loadTail: (operationId: string, project: string, signal: AbortSignal) => Promise<ConsoleState>;
  /** Живой поток: вызывается только когда ран ещё жив и хвост не закрыт. */
  subscribe: (
    operationId: string,
    project: string,
    onFrame: (frame: ConsoleFrame) => void,
    signal: AbortSignal,
    opts?: { tail?: boolean },
  ) => void;
  /**
   * Журнальная копия вывода, когда память ядра потеряна (перезапуск воркера):
   * tool.completed несёт до 1 КБ хвоста — его и отдаём вместо мёртвой консоли.
   * Опционально: без него панель честно показывает «вывод недоступен».
   */
  recoverSaved?: (runId: string, operationId: string, project: string, signal: AbortSignal) => Promise<string | null>;
}
