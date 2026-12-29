/**
 * Содержимое вызова инструмента в трассе (§8.2 ТЗ worksessions.md).
 *
 * «Развернутое содержание вызовов тулов показывается в основном плейнтекстом
 * json или не раскрашенным ответом консоли. Хотелось бы современной консольной
 * красоты.»
 *
 * Так и было: тело вызова печаталось как есть. Настоящая трасса со стенда
 * содержит и минифицированный JSON одной строкой (`[{"adapter":…}]`), и вывод
 * консоли с `exit_code=…`, и целые документы markdown — всё одинаково серым
 * текстом.
 *
 * Здесь чистое распознавание и разбор: что перед нами, JSON или консольный
 * вывод, и как это показать — с цветами, отступами и статусом выхода.
 */

export type OutputKind = "json" | "markdown" | "console";

/** Строка вывода после разбора: текст и его роль в консоли. */
export interface ConsoleLine {
  text: string;
  /** Роль строки — по ней строка получает цвет. */
  role: "normal" | "success" | "error" | "meta" | "dim";
  /** Цвет из ANSI-последовательности, если она была в выводе. */
  color?: AnsiColor;
  bold?: boolean;
}

export type AnsiColor =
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

/**
 * Что перед нами. JSON узнаётся разбором, а не по внешнему виду; markdown — по
 * явным признакам разметки, чтобы обычный вывод с решёткой не притворялся
 * документом. Всё остальное — консольный вывод.
 */
export function classifyOutput(text: string): OutputKind {
  const trimmed = text.trim();
  if (trimmed === "") return "console";
  if (looksLikeJson(trimmed)) return "json";
  if (looksLikeMarkdown(trimmed)) return "markdown";
  return "console";
}

function looksLikeJson(trimmed: string): boolean {
  const first = trimmed[0];
  if (first !== "{" && first !== "[") return false;
  try {
    JSON.parse(trimmed);
    return true;
  } catch {
    return false;
  }
}

/**
 * Похоже ли на документ markdown: заголовки, жирный текст, списки или ссылки.
 * Проверяем именно разметку, а не длину: короткий ответ «ok» документом не
 * является.
 */
function looksLikeMarkdown(trimmed: string): boolean {
  const lines = trimmed.split("\n");
  const headings = lines.filter((line) => /^#{1,6}\s+\S/.test(line)).length;
  if (headings > 0) return true;
  if (/^\s*[-*+]\s+\S/m.test(trimmed) && lines.length > 2) return true;
  if (/\*\*[^*\n]+\*\*/.test(trimmed)) return true;
  if (/\[[^\]\n]+\]\([^)\n]+\)/.test(trimmed)) return true;
  return false;
}

/** JSON с отступами: минифицированную строку человек не читает. */
export function prettyJson(text: string): string {
  try {
    return JSON.stringify(JSON.parse(text), null, 2);
  } catch {
    return text;
  }
}

const ANSI_COLORS: Record<number, AnsiColor> = {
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

const ANSI_PATTERN = /\u001b\[([0-9;]*)m/g;

/**
 * Разбор консольного вывода: ANSI-последовательности становятся цветом строки,
 * а `exit_code=…`, `error:` и подобное получают роль — по ней строка красится,
 * даже если цветов в выводе не было.
 */
export function parseConsoleOutput(text: string): ConsoleLine[] {
  const out: ConsoleLine[] = [];
  for (const raw of text.replace(/\r\n/g, "\n").split("\n")) {
    const { text: plain, color, bold } = stripAnsi(raw);
    out.push({ text: plain, role: consoleRole(plain), color, bold });
  }
  // Хвостовая пустая строка — особенность вывода команды, а не её содержание.
  while (out.length > 0 && out[out.length - 1].text === "") out.pop();
  return out;
}

/** Снимает ANSI-последовательности, запоминая цвет и жирность текста. */
export function stripAnsi(raw: string): { text: string; color?: AnsiColor; bold?: boolean } {
  // Цвет берётся тот, что действовал, когда появился видимый текст. Сброс
  // `\u001b[0m` в конце строки его не обнуляет: иначе «\u001b[31mошибка\u001b[0m»
  // оставалось бы без цвета.
  let color: AnsiColor | undefined;
  let bold = false;
  let textColor: AnsiColor | undefined;
  let textBold = false;
  let seenText = false;
  let plain = "";
  let offset = 0;

  ANSI_PATTERN.lastIndex = 0;
  let match: RegExpExecArray | null;
  while ((match = ANSI_PATTERN.exec(raw)) !== null) {
    const chunk = raw.slice(offset, match.index);
    plain += chunk;
    if (!seenText && chunk.trim() !== "") {
      seenText = true;
      textColor = color;
      textBold = bold;
    }
    for (const code of match[1].split(";")) {
      const value = Number(code);
      if (value === 0) {
        color = undefined;
        bold = false;
      } else if (value === 1) {
        bold = true;
      } else if (ANSI_COLORS[value] !== undefined) {
        color = ANSI_COLORS[value];
      }
    }
    offset = match.index + match[0].length;
  }
  const tail = raw.slice(offset);
  plain += tail;
  if (!seenText && tail.trim() !== "") {
    textColor = color;
    textBold = bold;
  }

  return { text: plain, color: textColor, bold: textBold || undefined };
}

/**
 * Роль строки консольного вывода. Статус выхода важнее всего: по нему сразу
 * видно, прошла команда или нет. Ошибки красятся отдельно, остальное —
 * обычный вывод.
 */
export function consoleRole(line: string): ConsoleLine["role"] {
  const trimmed = line.trim();
  if (trimmed === "") return "normal";
  const exit = /^exit_code=(-?\d+)\b/.exec(trimmed);
  if (exit !== null) return exit[1] === "0" ? "success" : "error";
  if (/^(error|fatal|panic)\b/i.test(trimmed)) return "error";
  if (/^(ok|done|success|passed)\b/i.test(trimmed)) return "success";
  if (/^(warning|warn)\b/i.test(trimmed)) return "meta";
  // Строка-разделитель вроде «---» или «====» — не содержание, а отбивка.
  if (/^[-=*_]{3,}$/.test(trimmed)) return "dim";
  return "normal";
}

/** Код выхода команды, если он есть в выводе: по нему красится шапка блока. */
export function exitCodeOf(text: string): number | undefined {
  // Код выхода ищется в любом месте строки: инструмент сообщает о нём и
  // отдельной строкой «exit_code=0», и внутри сообщения об ошибке
  // «error: local tool failed: exit_code=1».
  const match = /\bexit_code=(-?\d+)\b/.exec(text);
  if (match === null) return undefined;
  return Number(match[1]);
}
