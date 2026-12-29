/**
 * Разбор тела вызова инструмента — общий для web и desktop: что перед нами
 * (JSON, документ или консольный вывод) и как это показать. Один разбор на
 * два клиента, чтобы строка трейса читалась одинаково хорошо везде.
 */

import { parseAnsiSegments, type AnsiSegment } from "./ansi";

export type OutputKind = "json" | "markdown" | "console";

/** Роль строки консольного вывода — по ней строка красится, даже если цветов
 *  в самом выводе не было. */
export type ConsoleRole = "normal" | "success" | "error" | "meta" | "dim";

/** Строка консоли после разбора: сегменты с цветами и роль строки. */
export interface ConsoleLine {
  segments: AnsiSegment[];
  /** Текст строки без escape-последовательностей: по нему считается роль. */
  text: string;
  role: ConsoleRole;
}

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

/**
 * Роль строки консольного вывода. Статус выхода важнее всего: по нему сразу
 * видно, прошла команда или нет. Ошибки красятся отдельно, остальное —
 * обычный вывод.
 */
export function consoleRole(line: string): ConsoleRole {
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

/**
 * Разбор консольного вывода построчно: escape-последовательности становятся
 * сегментами строки, а `exit_code=…`, `error:` и подобное получают роль.
 * Хвостовые пустые строки — особенность вывода команды, а не её содержание.
 */
export function parseConsoleLines(text: string): ConsoleLine[] {
  const lines: ConsoleLine[] = [];
  for (const raw of text.replace(/\r\n/g, "\n").split("\n")) {
    const segments = parseAnsiSegments(raw);
    const plain = segments.map((segment) => segment.text).join("");
    lines.push({ segments, text: plain, role: consoleRole(plain) });
  }
  while (lines.length > 0 && lines[lines.length - 1].text === "") lines.pop();
  return lines;
}
