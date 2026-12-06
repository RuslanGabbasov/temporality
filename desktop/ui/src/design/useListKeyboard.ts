import { useCallback, useState } from "react";
import type { KeyboardEvent as ReactKeyboardEvent } from "react";

import { moveSelection, navKeyOf } from "./keyboard";

export interface UseListKeyboardOptions {
  count: number;
  onActivate?: (index: number) => void;
  onIndexChange?: (index: number) => void;
  /** Циклическое перемещение выбора. */
  wrap?: boolean;
}

export interface ListKeyboard {
  activeIndex: number;
  setActiveIndex: (index: number) => void;
  onKeyDown: (e: ReactKeyboardEvent) => void;
}

/**
 * Общий клавиатурный контур списков: ↑/↓/Home/End, Enter/Space — активация.
 * Контейнер держит фокус (tabIndex=0), выбор отображается через `activeIndex`.
 */
export function useListKeyboard({
  count,
  onActivate,
  onIndexChange,
  wrap = false,
}: UseListKeyboardOptions): ListKeyboard {
  const [activeIndex, setActiveIndexState] = useState(0);

  const setActiveIndex = useCallback(
    (index: number) => {
      setActiveIndexState(index);
      onIndexChange?.(index);
    },
    [onIndexChange],
  );

  const onKeyDown = useCallback(
    (e: ReactKeyboardEvent) => {
      const nav = navKeyOf(e.key);
      if (nav && (nav === "up" || nav === "down" || nav === "home" || nav === "end")) {
        e.preventDefault();
        setActiveIndexState((current) => {
          const next = moveSelection(current, count, nav, wrap);
          onIndexChange?.(next);
          return next;
        });
        return;
      }
      if (e.key === "Enter" || e.key === " ") {
        if (count === 0) return;
        e.preventDefault();
        onActivate?.(Math.min(Math.max(activeIndex, 0), count - 1));
      }
    },
    [activeIndex, count, onActivate, onIndexChange, wrap],
  );

  return { activeIndex, setActiveIndex, onKeyDown };
}
