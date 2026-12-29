/**
 * ANSI-разбор вывода консоли — общий для web и desktop (docs/web-desktop-parity.md):
 * один и тот же текст команды должен одинаково выглядеть в обоих клиентах.
 *
 * Без зависимостей: SGR-коды цвета и жирности становятся сегментами, всё
 * прочее (движение курсора, OSC-полезные нагрузки) вырезается — сырые ESC
 * байты в веб-панели читаются как мусор и никому не помогают. Цвета — 16
 * базовых именами (тема каждой платформы красит их по-своему) плюс
 * 256-цветный и truecolor, которые именем не выразить: они приходят
 * посчитанными в `rgb`.
 */

/** 16 базовых цветов SGR (30-37, 90-97) именами: их назначает тема платформы. */
export type AnsiColorName =
  | "black"
  | "red"
  | "green"
  | "yellow"
  | "blue"
  | "magenta"
  | "cyan"
  | "white"
  | "brightBlack"
  | "brightRed"
  | "brightGreen"
  | "brightYellow"
  | "brightBlue"
  | "brightMagenta"
  | "brightCyan"
  | "brightWhite";

export interface AnsiSegment {
  text: string;
  /** Базовый цвет: платформа рисует его своей темой (классом). */
  color?: AnsiColorName;
  /** 256-цветный и truecolor: цвет уже посчитан, классом его не выразить. */
  rgb?: string;
  bold?: boolean;
}

/** Токийская палитра (семейство Tokyo-Night) — цвет по умолчанию для тех,
 *  кто рисует hex'ом: веб-трейс и любая платформа без своей темы. */
export const ANSI_HEX: Record<AnsiColorName, string> = {
  black: "#565f89",
  red: "#f7768e",
  green: "#9ece6a",
  yellow: "#e0af68",
  blue: "#7aa2f7",
  magenta: "#bb9af7",
  cyan: "#7dcfff",
  white: "#c0caf5",
  brightBlack: "#a9b1d6",
  brightRed: "#ff7a93",
  brightGreen: "#b9f27c",
  brightYellow: "#efc986",
  brightBlue: "#89ddff",
  brightMagenta: "#c792ea",
  brightCyan: "#89ddff",
  brightWhite: "#e6f0fa",
};

/** Цвет сегмента для платформ, рисующих инлайном: rgb важнее, иначе палитра. */
export function ansiSegmentColor(segment: AnsiSegment): string | undefined {
  return segment.rgb ?? (segment.color !== undefined ? ANSI_HEX[segment.color] : undefined);
}

/** Управляющие символы собираются кодом: литералы-байты в исходнике ломают
 *  чтение файла и попадают в бандл как мусор. */
const ESC = String.fromCharCode(27);
const BEL = String.fromCharCode(7);

/** Порядок базовых цветов: индекс 0-15 в шкале xterm256. */
const BASIC_ORDER: AnsiColorName[] = [
  "black", "red", "green", "yellow", "blue", "magenta", "cyan", "white",
  "brightBlack", "brightRed", "brightGreen", "brightYellow",
  "brightBlue", "brightMagenta", "brightCyan", "brightWhite",
];

/** SGR-код → имя базового цвета (30-37 и 90-97). */
const SGR_NAMES: Record<number, AnsiColorName> = {
  30: "black", 31: "red", 32: "green", 33: "yellow",
  34: "blue", 35: "magenta", 36: "cyan", 37: "white",
  90: "brightBlack", 91: "brightRed", 92: "brightGreen", 93: "brightYellow",
  94: "brightBlue", 95: "brightMagenta", 96: "brightCyan", 97: "brightWhite",
};

/** Цвет из индекса xterm256 (0-255): 16 базовых из палитры, дальше куб
 *  6x6x6 и шкала серого — арифметикой, а не таблицей. */
export function xterm256Color(index: number): string {
  const clamped = Math.max(0, Math.min(255, Math.floor(index)));
  if (clamped < 16) return ANSI_HEX[BASIC_ORDER[clamped]];
  if (clamped < 232) {
    const value = clamped - 16;
    const step = (component: number) => (component === 0 ? 0 : 55 + component * 40);
    const toHex = (component: number) => step(component).toString(16).padStart(2, "0");
    return `#${toHex(Math.floor(value / 36))}${toHex(Math.floor((value % 36) / 6))}${toHex(value % 6)}`;
  }
  const gray = (8 + (clamped - 232) * 10).toString(16).padStart(2, "0");
  return `#${gray}${gray}${gray}`;
}

/** Числа SGR-параметров: пустой список — 0 («сброс»). */
function codes(params: string): number[] {
  if (params === "") return [0];
  return params.split(";").map((part) => {
    const parsed = Number.parseInt(part, 10);
    return Number.isNaN(parsed) ? 0 : parsed;
  });
}

/** Применить SGR-коды к текущему состоянию. Непонятные коды поглощаются
 *  без изменений: подчёркивание и инверсия текст не окрашивают. */
function applyCodes(
  params: string,
  state: { color: AnsiColorName | undefined; rgb: string | undefined; bold: boolean | undefined },
): void {
  const values = codes(params);
  for (let i = 0; i < values.length; i += 1) {
    const code = values[i];
    if (code === 0) {
      state.color = undefined;
      state.rgb = undefined;
      state.bold = undefined;
    } else if (code === 1) {
      state.bold = true;
    } else if (code === 22) {
      state.bold = undefined;
    } else if (code === 39) {
      state.color = undefined;
      state.rgb = undefined;
    } else if (SGR_NAMES[code] !== undefined) {
      state.color = SGR_NAMES[code];
      state.rgb = undefined;
    } else if (code === 38 || code === 48) {
      // 38;5;n — индекс палитры, 38;2;r;g;b — truecolor. Фон (48) поглощается
      // целиком, иначе его компоненты читались бы как отдельные коды цвета.
      const mode = values[i + 1];
      if (mode === 5 && values[i + 2] !== undefined) {
        if (code === 38) {
          state.rgb = xterm256Color(values[i + 2]);
          state.color = undefined;
        }
        i += 2;
      } else if (mode === 2 && values[i + 4] !== undefined) {
        if (code === 38) {
          const hex = (component: number) =>
            Math.max(0, Math.min(255, component)).toString(16).padStart(2, "0");
          state.rgb = `#${hex(values[i + 2])}${hex(values[i + 3])}${hex(values[i + 4])}`;
          state.color = undefined;
        }
        i += 4;
      }
    }
  }
}

/**
 * Разбор текста с ANSI-последовательностями в сегменты. Состояние (цвет,
 * жирность) живёт от последовательности к последовательности; не-SGR-коды
 * (движение курсора, OSC-полезные нагрузки) и обрезанный на границе буфера
 * хвост вырезаются, а не доезжают в UI как мусор.
 */
export function parseAnsiSegments(text: string): AnsiSegment[] {
  const segments: AnsiSegment[] = [];
  const state: { color: AnsiColorName | undefined; rgb: string | undefined; bold: boolean | undefined } = {
    color: undefined,
    rgb: undefined,
    bold: undefined,
  };
  let plain = "";
  let index = 0;

  const flush = () => {
    if (plain !== "") {
      segments.push({ text: plain, color: state.color, rgb: state.rgb, bold: state.bold });
      plain = "";
    }
  };

  while (index < text.length) {
    if (text[index] !== ESC) {
      plain += text[index];
      index += 1;
      continue;
    }
    // Стиль применился к накопленному тексту — он уходит со старым состоянием.
    flush();
    // ESC [ … финальный-байт — CSI: m это SGR, остальное (курсор, режимы) вырезаем.
    if (text[index + 1] === "[") {
      let end = index + 2;
      while (end < text.length && text[end] !== ESC && !/[a-zA-Z]/.test(text[end])) end += 1;
      if (end >= text.length) break; // обрезанная последовательность на краю буфера
      if (text[end] === ESC) {
        // Финального байта не было: новый ESC оборвал прошлую последовательность.
        // Вырезаем недописанную — иначе её параметры съели бы следующий код
        // (так "48;2;…;30" + "ESC[31m" превращалось в один код без цвета).
        index = end;
        continue;
      }
      const final = text[end];
      const params = text.slice(index + 2, end);
      index = end + 1;
      if (final !== "m") continue;
      applyCodes(params, state);
      continue;
    }
    // OSC (ESC ] … BEL / ST) и двухбайтовые экранировки (ESC ( B): целиком.
    if (text[index + 1] === "]") {
      const bell = text.indexOf(BEL, index);
      const st = text.indexOf(`${ESC}\\`, index + 2);
      if (bell === -1 && st === -1) break;
      index = bell !== -1 && (st === -1 || bell < st) ? bell + 1 : st + 2;
      continue;
    }
    index += 2;
  }
  flush();
  return segments;
}

/** Тот же проход без стилей: что видит буфер обмена и поиск. */
export function stripAnsi(text: string): string {
  return parseAnsiSegments(text)
    .map((segment) => segment.text)
    .join("");
}
