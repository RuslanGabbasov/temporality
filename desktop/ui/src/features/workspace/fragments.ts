/**
 * Фрагменты кода в ответах агента.
 *
 * «В самом чате подсветил небольшой фрагмент, над которым работал агент, и по
 * клику открываешь соседнюю вкладку в нужном месте.»
 *
 * Агент сам называет файлы, над которыми работал: «Посмотрел auth/session.ts.
 * Исправил сравнение в src/sync.rs:42». Такие упоминания превращаются в
 * небольшие подсвеченные фрагменты прямо в тексте ответа, и по клику на них
 * открывается вкладка «Изменения» сразу на нужном файле и строке.
 *
 * Разбор намеренно осторожный: подсвечиваются только пути, которые выглядят
 * как пути к файлам с расширением, и только в обычном тексте. Внутри блоков
 * кода и внутри уже готовых ссылок ничего не трогается — там подсветка
 * сломала бы сам код.
 */

export { FRAGMENT_SCHEME, fragmentHref, parseFragmentRef } from "../../design/fragmentRef";
export type { FragmentRef } from "../../design/fragmentRef";
import { fragmentHref, type FragmentRef } from "../../design/fragmentRef";

/**
 * Путь к файлу, как его пишут в разговоре: `auth/session.ts`, `src/sync.rs:42`,
 * `./tools/build.sh`, `/abs/path/file.yml:12:5`.
 *
 * Расширение обязательно: без него «git status» или «make build» стали бы
 * ссылками, а это команды, а не файлы. Похожие на адреса и на версии номера
 * вроде «1.2.3» отсеиваются требованием буквенного расширения.
 */
const FILE_PATH = /(?:\.{0,2}\/)?(?:[\w.@+-]+\/)*[\w@+-]+(?:\.[\w@+-]+)*\.[A-Za-z][A-Za-z0-9]{0,9}(?::(\d+)(?::\d+)?)?/g;

/** Похоже ли на путь к файлу, а не на что-то другое с точкой внутри. */
function looksLikeFilePath(candidate: string): boolean {
  if (candidate.length < 3) return false;
  // Адреса электронной почты и домены — не файлы.
  if (candidate.includes("@") && !candidate.includes("/")) return false;
  // Голые расширения вроде «.ts» и пути из одного расширения — не файлы.
  const withoutLine = candidate.split(":")[0] ?? "";
  const name = withoutLine.split("/").pop() ?? "";
  if (name.startsWith(".")) return false;
  return true;
}

/**
 * Находит фрагменты кода в обычном тексте.
 *
 * Возвращает отрезки в порядке появления: обычный текст и найденные ссылки.
 * Это чистая функция — её легко проверить, и на ней строится подсветка.
 */
export type FragmentSegment =
  | { kind: "text"; text: string }
  | { kind: "fragment"; ref: FragmentRef; text: string };

export function splitFragments(text: string): FragmentSegment[] {
  const out: FragmentSegment[] = [];
  let last = 0;
  FILE_PATH.lastIndex = 0;
  let match: RegExpExecArray | null;
  while ((match = FILE_PATH.exec(text)) !== null) {
    const raw = match[0];
    const start = match.index;
    // Границы слова: «main.go» внутри «domain.go» — не отдельное упоминание.
    const before = start > 0 ? text[start - 1]! : "";
    if (before !== "" && /[\w.@+/-]/.test(before)) continue;
    if (!looksLikeFilePath(raw)) continue;
    const line = match[1] === undefined ? undefined : Number.parseInt(match[1], 10);
    const path = line === undefined ? raw : raw.slice(0, raw.lastIndexOf(":"));
    if (start > last) out.push({ kind: "text", text: text.slice(last, start) });
    out.push({ kind: "fragment", ref: line === undefined ? { path } : { path, line }, text: raw });
    last = start + raw.length;
  }
  if (last < text.length) out.push({ kind: "text", text: text.slice(last) });
  return out;
}

/**
 * Превращает упоминания файлов в markdown-ссылки на фрагменты.
 *
 * Блоки кода (```…```) и уже готовые ссылки пропускаются: внутри кода подсветка
 * сломала бы сам код, а ссылку ссылкой делать нельзя.
 */
export function linkFragmentsInMarkdown(markdown: string): string {
  const parts = markdown.split(/(```[\s\S]*?```|`[^`\n]*`)/g);
  return parts
    .map((part, index) => {
      // Нечётные части — это код в кавычках и блоки кода: их не трогаем.
      if (index % 2 === 1) return part;
      // Уже готовые markdown-ссылки не переписываем.
      return part.replace(/\[[^\]]*\]\([^)]*\)/g, (link) => link)
        .split(/(\[[^\]]*\]\([^)]*\))/g)
        .map((piece) => (piece.startsWith("[") ? piece : linkFragmentText(piece)))
        .join("");
    })
    .join("");
}

/** Обычный текст → текст со ссылками на найденные фрагменты. */
function linkFragmentText(text: string): string {
  return splitFragments(text)
    .map((segment) => {
      if (segment.kind === "text") return segment.text;
      return `[${segment.text}](${fragmentHref(segment.ref)})`;
    })
    .join("");
}
