/**
 * Разбор вывода терминала (§8.4 ТЗ next-ux-refactoring2).
 *
 * PTY отдаёт поток с управляющими последовательностями ANSI: цвета, очистка
 * строки, возврат каретки. Показывать их как текст нельзя — человек увидит
 * мусор. Здесь минимальный разбор в строки с атрибутами: ровно столько,
 * сколько нужно для читаемого вывода оболочки, без попытки стать полноценным
 * эмулятором терминала.
 *
 * Управляющий символ пишется как `\u001b`, а не вставляется в исходник: так
 * файл читаем и не ломается при копировании.
 */

const ESC = "\u001b";

export interface TerminalSpan {
  text: string;
  color?: string;
  bold?: boolean;
  dim?: boolean;
}

export interface TerminalLine {
  spans: TerminalSpan[];
}

/** Базовая палитра ANSI: имя цвета, а не конкретный оттенок — его задаёт тема. */
const ANSI_COLORS: Record<number, string> = {
  30: "black",
  31: "red",
  32: "green",
  33: "yellow",
  34: "blue",
  35: "magenta",
  36: "cyan",
  37: "white",
  90: "brightBlack",
  91: "brightRed",
  92: "brightGreen",
  93: "brightYellow",
  94: "brightBlue",
  95: "brightMagenta",
  96: "brightCyan",
  97: "brightWhite",
};

interface Style {
  color?: string;
  bold?: boolean;
  dim?: boolean;
}

function applySgr(style: Style, codes: number[]): Style {
  const next: Style = { ...style };
  for (const code of codes) {
    if (code === 0) {
      delete next.color;
      delete next.bold;
      delete next.dim;
    } else if (code === 1) {
      next.bold = true;
    } else if (code === 2) {
      next.dim = true;
    } else if (code === 22) {
      delete next.bold;
      delete next.dim;
    } else if (code === 39) {
      delete next.color;
    } else if (ANSI_COLORS[code] !== undefined) {
      next.color = ANSI_COLORS[code];
    }
  }
  return next;
}

/**
 * Превращает поток вывода PTY в строки со стилями.
 *
 * Возврат каретки без перевода строки означает «перерисовать строку» — так
 * оболочки обновляют её на месте; содержимое текущей строки заменяется.
 */
export function parseAnsi(output: string): TerminalLine[] {
  const lines: TerminalLine[] = [];
  let current: TerminalSpan[] = [];
  let style: Style = {};
  let buffer = "";

  const pushText = (text: string): void => {
    if (text === "") return;
    const last = current[current.length - 1];
    if (
      last !== undefined &&
      last.color === style.color &&
      last.bold === style.bold &&
      last.dim === style.dim
    ) {
      last.text += text;
      return;
    }
    current.push({ text, ...style });
  };

  const flush = (): void => {
    if (buffer !== "") {
      pushText(buffer);
      buffer = "";
    }
  };

  const endLine = (): void => {
    flush();
    lines.push({ spans: current });
    current = [];
  };

  let index = 0;
  while (index < output.length) {
    const char = output[index];
    if (char === ESC) {
      flush();
      const rest = output.slice(index);
      const csi = new RegExp(`^${ESC}\\[([0-9;?]*)([A-Za-z])`).exec(rest);
      if (csi !== null) {
        const params = csi[1];
        const command = csi[2];
        if (command === "m") {
          const codes = (params === "" ? "0" : params)
            .split(";")
            .map((part) => Number.parseInt(part, 10))
            .filter((code) => !Number.isNaN(code));
          style = applySgr(style, codes);
        } else if (command === "K") {
          // Очистка строки. Параметр 0 (и его отсутствие) — «от курсора до
          // конца строки», а мы всегда дописываем в конец, поэтому стирать
          // нечего. Параметр 2 — «вся строка», вот тогда содержимое уходит.
          // Раньше любая очистка строки стирала уже напечатанное, и вывод
          // оболочки терял целые куски.
          if (params === "2") current = [];
        }
        index += csi[0].length;
        continue;
      }
      // OSC — «операционная система»: смена заголовка окна, цвет курсора,
      // гиперссылки. Текста не несёт, но обязана съедаться целиком, иначе
      // «]0;заголовок» появится на экране как обычный текст.
      const osc = new RegExp(`^${ESC}\\][\\s\\S]*?(?:\\u0007|${ESC}\\\\)`).exec(rest);
      if (osc !== null) {
        index += osc[0].length;
        continue;
      }
      // Прочие управляющие последовательности (режимы, кодировки) не несут
      // текста и просто пропускаются.
      const other = new RegExp(`^${ESC}[()][A-Z0-9]|^${ESC}[=>78]`).exec(rest);
      index += other !== null ? other[0].length : 1;
      continue;
    }
    if (char === "\r") {
      // Оболочка пишет перевод строки как \r\n — это ОДИН перевод строки, а не
      // перерисовка. Раньше возврат каретки стирал только что напечатанное, и
      // вывод терминала оказывался пустым.
      if (output[index + 1] === "\n") {
        endLine();
        index += 2;
        continue;
      }
      flush();
      // Одинокий возврат каретки: строка перерисовывается с начала — так
      // оболочки обновляют приглашение и индикаторы на месте.
      current = [];
      index += 1;
      continue;
    }
    if (char === "\n") {
      endLine();
      index += 1;
      continue;
    }
    if (char === "\u0007" || char === "\u0000") {
      index += 1;
      continue;
    }
    buffer += char;
    index += 1;
  }
  flush();
  if (current.length > 0) lines.push({ spans: current });
  return lines;
}

/** Текст без оформления — для копирования и для проверок. */
export function plainText(lines: TerminalLine[]): string {
  return lines.map((line) => line.spans.map((span) => span.text).join("")).join("\n");
}
