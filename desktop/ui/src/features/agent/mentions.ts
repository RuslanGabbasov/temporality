/**
 * Упоминания в поле ввода диалога (аналог MentionMenu веб-версии): токен
 * «@слово» открывает подсказку, выбор вставляет упоминание в текст.
 *
 * Вставка каноническая, как в веб-композере (docs/chat-mentions.md):
 * `@<kind>:<id> ` — ядро резолвит такую ссылку в момент старта рана. Без вида
 * остаётся старое поведение `@<название> ` (ссылка по имени), а каркас вида
 * вставляется без пробела, чтобы путь дописали руками.
 */

export interface MentionOption {
  /** Значение, которое подставляется в текст (id или имя). */
  value: string;
  /** Основная строка в меню (название). */
  label: string;
  /** Дополнительная строка (тип/идентификатор). */
  sub?: string;
  /** Сортировочный вес: меньше — выше в меню. */
  rank?: number;
  /** Канонический вид упоминания (`task`, `artifact`, `folder` …): с ним
   *  в текст уходит `@<kind>:<value> `, а не `@<название>`. */
  kind?: string;
  /** Готовый текст вставки — перекрывает всё выше (каркас вида `@folder:`). */
  insert?: string;
}

export interface MentionToken {
  /** Положение токена в тексте. */
  start: number;
  /** Текст после @ (без символа). */
  query: string;
}

/** Находит токен упоминания в позиции конца текста (конец ввода). Слэш, тире,
 *  двоеточие и `~` — часть токена: `@folder:src/backend` и `@folder:~/Projects`
 *  набираются руками одним словом, меню их не рвёт. */
export function mentionTokenAt(text: string): MentionToken | null {
  const match = /(^|\s)@([^\s@]{0,128})$/.exec(text);
  if (match === null) return null;
  return { start: match.index + match[1].length, query: match[2] };
}

/** Фильтр опций по подстроке (label/value/sub, регистронезависимо). */
export function filterMentionOptions(options: MentionOption[], query: string): MentionOption[] {
  const needle = query.trim().toLowerCase();
  const hits = needle === ""
    ? options
    : options.filter((option) =>
        [option.label, option.value, option.sub, option.kind].some(
          (field) => field !== undefined && field.toLowerCase().includes(needle),
        ),
      );
  return [...hits].sort(
    (a, b) => (a.rank ?? 100) - (b.rank ?? 100) || a.label.localeCompare(b.label),
  );
}

/** Текст, который уйдёт в поле при выборе опции. */
export function mentionInsertText(option: MentionOption): string {
  if (option.insert !== undefined) return option.insert;
  if (option.kind !== undefined && option.kind !== "" && option.value !== "") {
    return `@${option.kind}:${option.value} `;
  }
  return `@${option.label} `;
}

/** Вставляет выбранное упоминание вместо токена; курсор — после вставки. */
export function insertMention(text: string, token: MentionToken, option: MentionOption): { text: string; caret: number } {
  const inserted = mentionInsertText(option);
  const next = text.slice(0, token.start) + inserted + text.slice(token.start + 1 + token.query.length);
  return { text: next, caret: token.start + inserted.length };
}
