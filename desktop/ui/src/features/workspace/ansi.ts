/**
 * Разбор вывода терминала (§8.4 ТЗ next-ux-refactoring2).
 *
 * PTY отдаёт поток с управляющими последовательностями ANSI: цвета, начертание,
 * перерисовка строки. Здесь разбор в строки с атрибутами — полный для того,
 * что реально используют инструменты разработчика:
 *
 * - 16 базовых цветов (30–37, 90–97) и их фоны (40–47, 100–107);
 * - 256-цветный режим xterm (`38;5;N`, `48;5;N`);
 * - truecolor (`38;2;R;G;B`, `48;2;R;G;B`);
 * - начертание: жирный, приглушённый, курсив, подчёркивание, инверсия,
 *   зачёркивание;
 * - возврат каретки как перерисовка строки и `\r\n` как один перевод строки.
 *
 * Палитра и цвета — из `ansiPalette`, отдельно для светлой и тёмной темы.
 * Управляющий символ пишется как `\u001b`, а не вставляется в исходник.
 */

import { color256, trueColor, type AnsiTheme } from "./ansiPalette";

const ESC = "\u001b";

export interface TerminalSpan {
  text: string;
  /** Цвет текста: значение из палитры или truecolor. */
  color?: string;
  /** Цвет фона. */
  background?: string;
  bold?: boolean;
  dim?: boolean;
  italic?: boolean;
  underline?: boolean;
  inverse?: boolean;
  strike?: boolean;
}

export interface TerminalLine {
  spans: TerminalSpan[];
}

interface Style {
  color?: string;
  background?: string;
  bold?: boolean;
  dim?: boolean;
  italic?: boolean;
  underline?: boolean;
  inverse?: boolean;
  strike?: boolean;
}

/** SGR 30–37 и 90–97 → индекс в базовой палитре. */
const FOREGROUND: Record<number, number> = {
  30: 0, 31: 1, 32: 2, 33: 3, 34: 4, 35: 5, 36: 6, 37: 7,
  90: 8, 91: 9, 92: 10, 93: 11, 94: 12, 95: 13, 96: 14, 97: 15,
};

/** SGR 40–47 и 100–107 → тот же индекс, но для фона. */
const BACKGROUND: Record<number, number> = {
  40: 0, 41: 1, 42: 2, 43: 3, 44: 4, 45: 5, 46: 6, 47: 7,
  100: 8, 101: 9, 102: 10, 103: 11, 104: 12, 105: 13, 106: 14, 107: 15,
};

function sameStyle(a: Style, b: Style): boolean {
  return (
    a.color === b.color &&
    a.background === b.background &&
    a.bold === b.bold &&
    a.dim === b.dim &&
    a.italic === b.italic &&
    a.underline === b.underline &&
    a.inverse === b.inverse &&
    a.strike === b.strike
  );
}

/**
 * Разбор SGR-последовательности целиком.
 *
 * Возвращает новый стиль и число съеденных параметров: `38;5;123` — это один
 * цвет из трёх параметров, и наивный разбор «по числу» показал бы «123» как
 * отдельный код.
 */
export function applySgr(style: Style, codes: number[], theme: AnsiTheme): { style: Style; used: number } {
  const next: Style = { ...style };
  let used = 0;
  for (let i = 0; i < codes.length; i += 1) {
    const code = codes[i]!;
    used = i + 1;
    switch (true) {
      case code === 0:
        delete next.color;
        delete next.background;
        delete next.bold;
        delete next.dim;
        delete next.italic;
        delete next.underline;
        delete next.inverse;
        delete next.strike;
        break;
      case code === 1:
        next.bold = true;
        break;
      case code === 2:
        next.dim = true;
        break;
      case code === 3:
        next.italic = true;
        break;
      case code === 4:
        next.underline = true;
        break;
      case code === 7:
        next.inverse = true;
        break;
      case code === 9:
        next.strike = true;
        break;
      case code === 22:
        delete next.bold;
        delete next.dim;
        break;
      case code === 23:
        delete next.italic;
        break;
      case code === 24:
        delete next.underline;
        break;
      case code === 27:
        delete next.inverse;
        break;
      case code === 29:
        delete next.strike;
        break;
      case code === 39:
        delete next.color;
        break;
      case code === 49:
        delete next.background;
        break;
      case FOREGROUND[code] !== undefined:
        next.color = color256(FOREGROUND[code]!, theme);
        break;
      case BACKGROUND[code] !== undefined:
        next.background = color256(BACKGROUND[code]!, theme);
        break;
      case code === 38 || code === 48: {
        // Расширенный цвет: 5;N — палитра xterm, 2;R;G;B — truecolor.
        const isForeground = code === 38;
        const mode = codes[i + 1];
        if (mode === 5 && codes[i + 2] !== undefined) {
          const value = color256(codes[i + 2]!, theme);
          if (isForeground) next.color = value;
          else next.background = value;
          i += 2;
          used = i + 1;
        } else if (mode === 2 && codes[i + 4] !== undefined) {
          const value = trueColor(codes[i + 2]!, codes[i + 3]!, codes[i + 4]!);
          if (isForeground) next.color = value;
          else next.background = value;
          i += 4;
          used = i + 1;
        }
        break;
      }
      default:
        // Неизвестный код съедается молча: вывод инструмента не должен
        // ломаться из-за того, что мы не знаем какого-то режима.
        break;
    }
  }
  return { style: next, used };
}

/**
 * Превращает поток вывода PTY в строки со стилями.
 *
 * Возврат каретки без перевода строки означает «перерисовать строку» — так
 * оболочки обновляют её на месте; содержимое текущей строки заменяется.
 */
export function parseAnsi(output: string, theme: AnsiTheme = "dark"): TerminalLine[] {
  const lines: TerminalLine[] = [];
  let current: TerminalSpan[] = [];
  let style: Style = {};
  let buffer = "";

  const pushText = (text: string): void => {
    if (text === "") return;
    const last = current[current.length - 1];
    if (last !== undefined && sameStyle(last, style)) {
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
      const csi = new RegExp(`^${ESC}\\[([0-9;:?]*)([A-Za-z])`).exec(rest);
      if (csi !== null) {
        const params = csi[1] ?? "";
        const command = csi[2];
        if (command === "m") {
          const codes = (params === "" ? "0" : params)
            .split(";")
            .map((part) => Number.parseInt(part, 10))
            .filter((code) => !Number.isNaN(code));
          style = applySgr(style, codes, theme).style;
        } else if (command === "K") {
          // Очистка строки. Параметр 0 (и его отсутствие) — «от курсора до
          // конца строки», а мы всегда дописываем в конец, поэтому стирать
          // нечего. Параметр 2 — «вся строка», тогда содержимое уходит.
          if (params === "2") current = [];
        }
        index += csi[0].length;
        continue;
      }
      // OSC — смена заголовка окна, гиперссылки: текста не несёт, но обязана
      // съедаться целиком, иначе «]0;заголовок» появится как обычный текст.
      const osc = new RegExp(`^${ESC}\\][\\s\\S]*?(?:\\u0007|${ESC}\\\\)`).exec(rest);
      if (osc !== null) {
        index += osc[0].length;
        continue;
      }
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
