/**
 * Клавиатура в подсказках композера (docs/chat-mentions.md, §9.1).
 *
 * «Саггесты в диалоге работают плохо: выбор стрелками не работает, и Enter
 * сразу отправляет сообщение в чат вместо того, чтобы вставить текст
 * подсказки.»
 *
 * Подсказка — это список выбора, и вести себя он обязан как список выбора:
 * стрелки ходят по вариантам, Enter вставляет выбранное, Escape закрывает
 * список. Отправка сообщения — это то, что происходит, когда списка нет.
 * Иначе человек, набрав `@folder`, нажимает Enter и отправляет в чат
 * недописанное «@folder».
 *
 * Здесь чистое решение «что делает эта клавиша» — без React и без DOM, чтобы
 * поведение проверялось тестами, а не на глаз в браузере.
 */

export type SuggestAction =
  /** Ничего не делать: клавиша принадлежит полю ввода. */
  | { type: "none" }
  /** Перейти к варианту с этим номером. */
  | { type: "move"; index: number }
  /** Вставить вариант с этим номером. */
  | { type: "pick"; index: number }
  /** Закрыть список, ничего не вставляя. */
  | { type: "dismiss" };

export interface SuggestKeyState {
  /** Сколько вариантов показано. Ноль — списка нет. */
  count: number;
  /** Номер выбранного варианта. */
  active: number;
  /** Нажата ли клавиша вместе с Shift (Enter+Shift — перенос строки). */
  shift?: boolean;
}

/** Следующий номер по кругу: вниз с последнего ведёт на первый. */
export function nextActiveIndex(count: number, active: number, step: number): number {
  if (count <= 0) return 0;
  const normalized = ((active % count) + count) % count;
  return (normalized + step + count) % count;
}

/**
 * Что делает клавиша, когда на экране есть подсказки.
 *
 * Пустой список не перехватывает ничего: без подсказок Enter по-прежнему
 * отправляет сообщение, а стрелки двигают курсор в тексте.
 */
export function suggestKeyAction(key: string, state: SuggestKeyState): SuggestAction {
  if (state.count <= 0) return { type: "none" };
  const active = ((state.active % state.count) + state.count) % state.count;

  switch (key) {
    case "ArrowDown":
      return { type: "move", index: nextActiveIndex(state.count, active, 1) };
    case "ArrowUp":
      return { type: "move", index: nextActiveIndex(state.count, active, -1) };
    case "Enter":
      // Enter с переносом строки остаётся переносом строки: человек дописывает
      // сообщение, а не выбирает подсказку.
      if (state.shift === true) return { type: "none" };
      return { type: "pick", index: active };
    case "Tab":
      // Tab тоже вставляет выбранное — как в дополнении путей в редакторе.
      return { type: "pick", index: active };
    case "Escape":
      return { type: "dismiss" };
    default:
      return { type: "none" };
  }
}
