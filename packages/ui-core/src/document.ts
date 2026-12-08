/**
 * Документы (§6 плана UX): структура и предобработка markdown для клиентов —
 * outline по заголовкам, сегменты mermaid-диаграмм, нормализация таблиц в
 * цитатах. Общая логика web + desktop (перенесена из debugger — эталон
 * поведения); визуализация остаётся в приложениях.
 */

export interface OutlineHeading {
  level: number;
  /** Отображаемый текст: инлайновая разметка заголовка снята. */
  text: string;
  /** Стабильный slug, уникальный внутри документа. */
  id: string;
}

// A fenced code block: ``` / ~~~ (the closing fence may be longer, never
// shorter).
const FENCE_RE = /^\s{0,3}(`{3,}|~{3,})/;
// ATX heading, optionally inside a block quote.
const ATX_RE = /^\s{0,3}(?:>\s?)*?(#{1,6})\s+(.+?)\s*#*\s*$/;
// Setext underline (=== → h1, --- → h2) — only valid right after a paragraph
// line; the paragraph guard lives in parseOutline.
const SETEXT_RE = /^\s{0,3}(?:>\s?)*?([=-])[=-]*\s*$/;

/** Снять инлайновую разметку заголовка: ссылки оставляют текст, выделение и
 *  код-маркиры исчезают, сырые HTML-теги убираются. */
function headingText(raw: string): string {
  return raw
    .replace(/!?\[([^\]]*)\]\([^)]*\)/g, "$1")
    .replace(/`([^`]+)`/g, "$1")
    .replace(/[*_~]{1,3}([^*_~]+)[*_~]{1,3}/g, "$1")
    .replace(/<[^>]+>/g, "")
    .trim();
}

function slugify(text: string): string {
  const base = text.toLowerCase().replace(/[^\p{L}\p{N}]+/gu, "-").replace(/^-+|-+$/g, "");
  return base || "section";
}

/** Дерево заголовков документа в порядке источника. Чистая функция:
 *  код-блоки заголовков не дают; setext-подчёркивания считаются только
 *  после абзаца (разделитель таблицы — не заголовок). */
export function parseOutline(content: string): OutlineHeading[] {
  const out: OutlineHeading[] = [];
  const seen = new Map<string, number>();
  const push = (level: number, rawText: string) => {
    const text = headingText(rawText);
    if (!text) return;
    const base = slugify(text);
    const n = (seen.get(base) ?? 0) + 1;
    seen.set(base, n);
    out.push({ level, text, id: n === 1 ? base : `${base}-${n}` });
  };
  let inFence = false;
  let fenceMarker = "";
  let prevText = "";
  for (const raw of content.split("\n")) {
    if (inFence) {
      if (raw.trim().startsWith(fenceMarker)) { inFence = false; fenceMarker = ""; }
      continue;
    }
    const fence = raw.match(FENCE_RE);
    if (fence) {
      // A fence closes on a marker of at least the opening length; tracking
      // the opening run is exact, a 3-char run of the same char is enough.
      fenceMarker = fence[1]![0]!.repeat(3);
      inFence = true;
      prevText = "";
      continue;
    }
    const atx = raw.match(ATX_RE);
    if (atx) { push(atx[1]!.length, atx[2]!); prevText = ""; continue; }
    const setext = raw.match(SETEXT_RE);
    // Setext applies to a paragraph: the previous line must be non-blank
    // prose — not a list item, not a table row, not another heading.
    const prose = prevText && !/^([-*+]|\d+[.)])\s/.test(prevText) && !prevText.includes("|");
    if (setext && prose) { push(setext[1] === "=" ? 1 : 2, prevText); prevText = ""; continue; }
    prevText = raw.trim() === "" ? "" : headingText(raw);
  }
  return out;
}

/** Соотнести записи outline с отрендеренными заголовками. Оба ряда идут из
 *  одного источника — порядок совпадает 1:1; при расхождении выравнивание
 *  держится на текстовом совпадении. */
export function resolveHeadingEls(
  root: HTMLElement,
  outline: readonly OutlineHeading[],
): Array<HTMLElement | undefined> {
  const els = Array.from(root.querySelectorAll("h1, h2, h3, h4, h5, h6")) as HTMLElement[];
  if (els.length === outline.length) return els;
  const norm = (s: string | null) => (s ?? "").replace(/\s+/g, " ").trim().toLowerCase();
  const used = new Set<number>();
  return outline.map((item) => {
    const at = els.findIndex((el, i) => !used.has(i) && norm(el.textContent) === norm(item.text));
    if (at < 0) return undefined;
    used.add(at);
    return els[at];
  });
}

export type MarkdownSegment =
  | { kind: "markdown"; text: string }
  | { kind: "mermaid"; chart: string };

// ```mermaid fenced blocks render as diagrams, not as code — agents emit
// them in artifacts and answers (ER charts, sequences, state machines).
const MERMAID_SEGMENT_RE = /```mermaid\n([\s\S]*?)```/g;

/** Разбить содержимое на тела mermaid-диаграмм и markdown между ними. */
export function splitMermaidSegments(content: string): MarkdownSegment[] {
  const segments: MarkdownSegment[] = [];
  let cursor = 0;
  for (const match of content.matchAll(MERMAID_SEGMENT_RE)) {
    const start = match.index ?? 0;
    if (start > cursor) segments.push({ kind: "markdown", text: content.slice(cursor, start) });
    segments.push({ kind: "mermaid", chart: match[1]! });
    cursor = start + match[0].length;
  }
  if (cursor < content.length) segments.push({ kind: "markdown", text: content.slice(cursor) });
  return segments;
}

/** Строка цитаты, за которой сразу идёт строка таблицы (без пустой строки),
 *  заставляет CommonMark свернуть всю таблицу в цитату как ленивое продолжение
 *  — агенты время от времени пишут в таком виде. Фикс — пустая строка после
 *  цитаты. */
export function normalizeBlockquoteTable(content: string): string {
  const lines = content.split("\n");
  const out: string[] = [];
  let inCode = false;
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i]!;
    if (/^\s*(```|~~~)/.test(line)) inCode = !inCode;
    out.push(line);
    if (inCode) continue;
    const isQuote = /^\s*>\s?\S/.test(line);
    const next = lines[i + 1];
    const nextIsTable = next !== undefined && /^\s*\|/.test(next);
    const nextNotBlank = next !== undefined && next.trim() !== "";
    if (isQuote && nextNotBlank && nextIsTable) {
      out.push("");
    }
  }
  return out.join("\n");
}

/** Внутридокументовая ссылка («См. [Установка](#setup)») — читатель
 *  прокручивает к разделу, а не открывает новую вкладку. */
export function isInternalHref(href: string | undefined): boolean {
  return !!href && href.startsWith("#");
}

// Ссылки между артефактами: [Runbook](artifact:a1). Читатель открывает
// связанный документ на месте; трансформер URL react-markdown отбрасывает
// неизвестные схемы, поэтому artifact: разбирается здесь.
const ARTIFACT_HREF_RE = /^artifact:(?:\/\/)?([A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9_-])?)$/;

/** Разбирает ссылку на артефакт (`artifact:<id>`): id или null. */
export function parseArtifactRef(href: string | undefined): string | null {
  if (!href) return null;
  const match = href.match(ARTIFACT_HREF_RE);
  return match === null ? null : match[1]!;
}
