/**
 * Подсказка упоминаний в композере диалога (§9.1 ТЗ next-ux-refactoring2).
 *
 * Один компонент на всё, что можно назвать в разговоре. Пока это каталоги —
 * `@folder:` с дополнением от машины. Список уже известных каталогов сессии
 * идёт первым: чаще всего человек называет то, что уже привязано.
 *
 * Здесь только показ списка. Варианты собирает useComposerSuggestions, а выбор
 * и клавиатуру держит композер: стрелки ходят по списку, Enter вставляет
 * выбранное, Escape закрывает подсказку.
 */

import { useEffect, useRef } from "react";

import { cx } from "../../design";
import { useLocale } from "../../i18n";
import type { MentionOption } from "../agent/mentions";

export interface ComposerSuggestProps {
  /** Что показано в списке. Пустой список не рисуется. */
  options: MentionOption[];
  /** Номер варианта, выбранного стрелками. */
  activeIndex: number;
  /** Подсказка закрыта человеком по Escape. */
  onPick: (option: MentionOption) => void;
  /** Наведение мышью тоже выбирает вариант — как в любом списке. */
  onHover: (index: number) => void;
  /** id списка для aria-activedescendant поля ввода. */
  listId: string;
}

export function ComposerSuggest({ options, activeIndex, onPick, onHover, listId }: ComposerSuggestProps) {
  const { t } = useLocale();
  const listRef = useRef<HTMLUListElement | null>(null);

  // Выбранный стрелками пункт остаётся на виду: список прокручивается за ним.
  useEffect(() => {
    const list = listRef.current;
    if (list === null) return;
    const active = list.querySelector<HTMLElement>('[aria-selected="true"]');
    active?.scrollIntoView?.({ block: "nearest" });
  }, [activeIndex]);

  if (options.length === 0) return null;

  return (
    <ul
      className="composer-suggest"
      role="listbox"
      id={listId}
      ref={listRef}
      aria-label={t("composer.suggestLabel")}
    >
      {options.map((option, index) => (
        <li key={`${option.kind ?? ""}:${option.value}`}>
          <button
            type="button"
            role="option"
            id={`${listId}-${index}`}
            aria-selected={index === activeIndex}
            className={cx(
              "composer-suggest__item",
              index === activeIndex && "composer-suggest__item--active",
            )}
            // Мышь не должна уводить фокус из поля ввода: человек продолжает
            // набирать сообщение.
            onMouseDown={(event) => event.preventDefault()}
            onMouseEnter={() => onHover(index)}
            onClick={() => onPick(option)}
          >
            <span className="composer-suggest__label">{option.label}</span>
            {option.sub !== undefined && <span className="composer-suggest__sub muted">{option.sub}</span>}
          </button>
        </li>
      ))}
    </ul>
  );
}
