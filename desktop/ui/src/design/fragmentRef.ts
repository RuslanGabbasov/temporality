/**
 * Ссылка на фрагмент кода внутри markdown.
 *
 * «В самом чате подсветил небольшой фрагмент, над которым работал агент, и по
 * клику открываешь соседнюю вкладку в нужном месте.»
 *
 * Ссылка вида `[auth/session.ts](fragment:auth%2Fsession.ts#L42)` рендерится
 * как небольшой подсвеченный фрагмент, и по клику приложение открывает
 * вкладку изменений на нужном файле и строке. Разбор живёт в дизайн-системе,
 * потому что им пользуется и Markdown, и чат.
 */

/** Ссылка на фрагмент кода: путь к файлу и, если агент её назвал, строка. */
export interface FragmentRef {
  path: string;
  line?: number;
}

/** Схема ссылки внутри markdown. */
export const FRAGMENT_SCHEME = "fragment:";

/** Ссылка в виде, пригодном для markdown. */
export function fragmentHref(ref: FragmentRef): string {
  return `${FRAGMENT_SCHEME}${encodeURIComponent(ref.path)}${ref.line === undefined ? "" : `#L${ref.line}`}`;
}

/** Разбор ссылки вида `fragment:auth%2Fsession.ts#L42`. `null` — не наша ссылка. */
export function parseFragmentRef(href: string | undefined): FragmentRef | null {
  if (typeof href !== "string" || !href.startsWith(FRAGMENT_SCHEME)) return null;
  const rest = href.slice(FRAGMENT_SCHEME.length);
  const hash = rest.indexOf("#");
  const rawPath = hash === -1 ? rest : rest.slice(0, hash);
  const anchor = hash === -1 ? "" : rest.slice(hash + 1);
  let path: string;
  try {
    path = decodeURIComponent(rawPath);
  } catch {
    return null;
  }
  if (path === "") return null;
  const lineMatch = /^L(\d+)$/.exec(anchor);
  const line = lineMatch === null ? undefined : Number.parseInt(lineMatch[1]!, 10);
  return line === undefined ? { path } : { path, line };
}
