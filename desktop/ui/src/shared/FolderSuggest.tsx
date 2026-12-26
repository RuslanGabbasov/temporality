/**
 * Дополнение пути `@folder:` в поле быстрого ввода (§20): та же подсказка
 * каталогов, что и в композере диалога. Один компонент на обе поверхности
 * (Quick Panel и «Мой день») — дублировать меню нельзя.
 */

import { useEffect, useState } from "react";

import type { FolderCompletion } from "../api/types";
import { completeFolder } from "../features/agents/folderComplete";
import { folderOptionsFromCompletion, folderQueryOf, insertionCompletes } from "../features/agents/folderSuggest";
import { useLocale } from "../i18n";

export interface FolderSuggestion {
  /** Текст, который заменит токен `@folder:…` в поле. */
  insert: string;
  label: string;
  sub: string;
}

export interface FolderSuggestProps {
  /** Весь текст поля: подсказка смотрит на токен `@folder:` в конце. */
  text: string;
  /** Выбрана подсказка: поле заменяет токен на `insert`. */
  onPick: (suggestion: FolderSuggestion) => void;
  className?: string;
}

/** Токен `@folder:…` в конце текста поля и его начало, либо null. */
export function folderTokenAtEnd(text: string): { start: number; query: string } | null {
  const match = /(^|\s)(@folder:[^\s@]*)$/i.exec(text);
  if (match === null) return null;
  return { start: match.index + match[1].length, query: match[2].slice(1) };
}

export function FolderSuggest({ text, onPick, className }: FolderSuggestProps) {
  const { t } = useLocale();
  const token = folderTokenAtEnd(text);
  const query = token === null ? null : folderQueryOf(token.query);
  const [completion, setCompletion] = useState<FolderCompletion | null>(null);
  const [dismissed, setDismissed] = useState<string | null>(null);

  useEffect(() => {
    setDismissed(null);
    if (query === null) {
      setCompletion(null);
      return;
    }
    let cancelled = false;
    const timer = globalThis.setTimeout(() => {
      void completeFolder(query)
        .then((next) => {
          if (!cancelled) setCompletion(next);
        })
        .catch(() => {
          // Подсказка не обязана ломать ввод: путь можно набрать и руками.
          if (!cancelled) setCompletion(null);
        });
    }, 100);
    return () => {
      cancelled = true;
      globalThis.clearTimeout?.(timer);
    };
  }, [query]);

  if (query === null || completion === null || dismissed === text) return null;
  const options = folderOptionsFromCompletion(completion, {
    choose: (display: string) => t("agents.mentionFolderChoose", { path: display }),
    hint: t("agents.mentionFolderHint"),
  });
  if (options.length === 0) return null;

  return (
    <ul className={className ?? "folder-suggest"} role="listbox" aria-label={t("agents.mentionFolder")}>
      {options.slice(0, 8).map((option) => (
        <li key={option.value}>
          <button
            type="button"
            role="option"
            aria-selected={false}
            className="folder-suggest__option"
            // mousedown, а не click: клик сначала снял бы фокус с поля ввода.
            onMouseDown={(event) => {
              event.preventDefault();
              setDismissed(insertionCompletes(option.insert ?? "") ? text : null);
              onPick({ insert: option.insert ?? "", label: option.label, sub: option.sub ?? "" });
            }}
          >
            <span className="folder-suggest__label">{option.label}</span>
            {option.sub !== "" && <span className="folder-suggest__sub">{option.sub}</span>}
          </button>
        </li>
      ))}
    </ul>
  );
}
