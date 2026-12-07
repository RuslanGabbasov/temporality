/**
 * Упоминания в поле ввода диалога (аналог MentionMenu веб-версии): токен
 * «@слово» открывает подсказку, выбор вставляет упоминание в текст.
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
}

export interface MentionToken {
  /** Положение токена в тексте. */
  start: number;
  /** Текст после @ (без символа). */
  query: string;
}

/** Находит токен упоминания в позиции конца текста (конец ввода). */
export function mentionTokenAt(text: string): MentionToken | null {
  const match = /(^|\s)@([^\s@]{0,64})$/.exec(text);
  if (match === null) return null;
  return { start: match.index + match[1].length, query: match[2] };
}

/** Фильтр опций по подстроке (label/value/sub, регистронезависимо). */
export function filterMentionOptions(options: MentionOption[], query: string): MentionOption[] {
  const needle = query.trim().toLowerCase();
  const hits = needle === ""
    ? options
    : options.filter((option) =>
        [option.label, option.value, option.sub].some(
          (field) => field !== undefined && field.toLowerCase().includes(needle),
        ),
      );
  return [...hits].sort(
    (a, b) => (a.rank ?? 100) - (b.rank ?? 100) || a.label.localeCompare(b.label),
  );
}

/** Вставляет выбранное упоминание вместо токена; курсор — после вставки. */
export function insertMention(text: string, token: MentionToken, option: MentionOption): { text: string; caret: number } {
  const inserted = `@${option.label} `;
  const next = text.slice(0, token.start) + inserted + text.slice(token.start + 1 + token.query.length);
  return { text: next, caret: token.start + inserted.length };
}
