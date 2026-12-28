/**
 * Дополнение `@folder:` в композере (§20): пользователь набирает путь, а
 * варианты подсказываются — как дополнение путей в редакторе. Без этого
 * механизмом рабочей папки никто не пользуется: набирать
 * `~/Projects/temporality` целиком руками никто не станет.
 *
 * Здесь чистая логика — разбор токена и сборка строк меню; транспорт и React
 * живут отдельно.
 */

import type { FolderCandidate, FolderCompletion } from "../../api/types";
import type { MentionOption } from "./mentions";

/** Префикс, с которого начинается путь в упоминании. */
export const FOLDER_MENTION_PREFIX = "folder:";

/**
 * Набранный путь, если токен — это `@folder:…`. `null` — дополнять нечего
 * (обычное упоминание задачи или артефакта).
 *
 * Регистр префикса не важен (`@Folder:` — то же самое), а вот путь после
 * двоеточия возвращается как набран: регистр в именах каталогов значим.
 */
export function folderQueryOf(query: string): string | null {
  const trimmed = query.trimStart();
  if (trimmed.length < FOLDER_MENTION_PREFIX.length) {
    // `@folder` без двоеточия — ещё каркас вида, пути пока нет.
    return trimmed.toLowerCase() === "folder" ? "" : null;
  }
  if (trimmed.slice(0, FOLDER_MENTION_PREFIX.length).toLowerCase() !== FOLDER_MENTION_PREFIX) {
    return null;
  }
  return trimmed.slice(FOLDER_MENTION_PREFIX.length);
}

/** Строка меню для кандидата каталога. */
function candidateOption(candidate: FolderCandidate, index: number): MentionOption {
  return {
    // Ключ строки — абсолютный путь: он уникален, в отличие от имени.
    value: candidate.path,
    label: candidate.name,
    sub: candidate.is_git ? `${candidate.display} · git` : candidate.display,
    kind: "folder",
    // Выбор каталога открывает его содержимое: дополнение продолжается, как
    // в оболочке. Закончить выбор можно строкой `current` ниже.
    insert: `@folder:${candidate.display}/`,
    rank: 1 + index,
  };
}

/**
 * Строки меню по ответу дополнения:
 *
 * * первая строка — «выбрать то, что уже набрано», если набранный путь и
 *   вправду существует как каталог: это единственный способ закончить выбор,
 *   не углубляясь (и способ выбрать не-git каталог);
 * * дальше — подкаталоги; выбор каталога открывает его содержимое, поэтому
 *   монорепозиторий (`repo/debugger`) набирается тем же движением.
 */
export function folderOptionsFromCompletion(
  completion: FolderCompletion,
  labels: { choose: (display: string) => string; hint: string },
): MentionOption[] {
  const options: MentionOption[] = [];
  const current = completion.current ?? undefined;
  if (current !== undefined && current !== null) {
    options.push({
      value: `choose:${current.path}`,
      label: labels.choose(current.display),
      sub: current.is_git ? `${labels.hint} · git` : labels.hint,
      kind: "folder",
      insert: `@folder:${current.display} `,
      rank: 0,
    });
  }
  completion.candidates.forEach((candidate, index) => {
    options.push(candidateOption(candidate, index));
  });
  return options;
}

/** Заканчивает ли вставка выбор: пробел на конце — да, дополнение завершено. */
export function insertionCompletes(inserted: string): boolean {
  return inserted.endsWith(" ");
}
