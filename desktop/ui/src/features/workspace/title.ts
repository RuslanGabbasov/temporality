/**
 * Как называть сессию в рабочем месте (§5.1, §8 ТЗ next-ux-refactoring2).
 *
 * Рабочая сессия называется работой: «Тикет #1842 · Исправление авторизации».
 * Заголовок не выдумывается — он собирается из того, что уже есть в сессии, а
 * при отсутствии данных показывается честный запасной вариант, а не пустота.
 */

import type { WorkSession } from "../../api/types";

export interface SessionTitleParts {
  /** Короткая метка в хлебных крошках: «Тикет #1842», если работа так названа. */
  crumb?: string;
  /** Заголовок рабочего места. */
  title: string;
}

export function sessionTitleParts(session: WorkSession): SessionTitleParts {
  const raw = (session.title ?? "").trim();
  if (raw === "") return { crumb: session.id.slice(-6), title: session.id };
  // «Тикет #1842 · Исправление авторизации» → крошка «Тикет #1842»,
  // заголовок «Исправление авторизации»: так работа читается сразу.
  const parts = raw.split(/\s*[·—-]\s+/).map((part) => part.trim()).filter((part) => part !== "");
  if (parts.length >= 2) {
    return { crumb: parts[0], title: parts.slice(1).join(" · ") };
  }
  // Разделителя нет — значит название цельное, и в крошках ему делать нечего:
  // «Рабочие сессии › Переработка…» над заголовком «Переработка…» это повтор.
  return { crumb: undefined, title: raw };
}

