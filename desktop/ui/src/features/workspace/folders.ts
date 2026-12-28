/**
 * Папки, названные человеком в разговоре (§4.2, §7.1 ТЗ next-ux-refactoring2).
 *
 * «Именно в чате я могу если нужно указать папку, в которой агенту работать, и
 * после этого она появляется в списке папок сессии».
 *
 * Разбор здесь чистый и без React: `@folder:~/Projects/app` в тексте означает,
 * что этот каталог — рабочее место агента, и он должен появиться среди папок
 * сессии. Тот же вид упоминания понимает ядро (docs/chat-mentions.md), поэтому
 * путь уезжает агенту как рабочая директория, а не как пожелание в прозе.
 */

const FOLDER_MENTION = /@folder:("[^"]+"|[^\s@]+)/gi;

/** Пути, названные в тексте сообщения, в порядке упоминания. */
export function extractFolders(text: string): string[] {
  const out: string[] = [];
  for (const match of text.matchAll(FOLDER_MENTION)) {
    const raw = (match[1] ?? "").replace(/^"|"$/g, "").trim();
    if (raw === "") continue;
    // Завершающий слеш не делает путь другим каталогом.
    const normalized = raw.replace(/\/+$/, "");
    if (normalized !== "" && !out.includes(normalized)) out.push(normalized);
  }
  return out;
}

/** Тот же ли это каталог: `~/Projects/app` и `/Users/x/Projects/app` — разные
 *  строки, но сравнивать их здесь нечем, поэтому сравнение по написанному. */
export function sameFolder(a: string, b: string): boolean {
  return a.replace(/\/+$/, "") === b.replace(/\/+$/, "");
}
