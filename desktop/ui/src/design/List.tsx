import type { ReactNode } from "react";

import { cx } from "./cx";
import { useListKeyboard } from "./useListKeyboard";

export interface ListRenderState {
  index: number;
  active: boolean;
}

export interface ListProps<T> {
  items: T[];
  getKey: (item: T, index: number) => string;
  renderItem: (item: T, index: number, state: ListRenderState) => ReactNode;
  onActivate?: (item: T, index: number) => void;
  ariaLabel?: string;
  className?: string;
  wrap?: boolean;
  emptyState?: ReactNode;
}

/**
 * Список с клавиатурной навигацией (§18.4). Для длинных списков (>50 строк)
 * использовать `VirtualList`.
 */
export function List<T>({
  items,
  getKey,
  renderItem,
  onActivate,
  ariaLabel,
  className,
  wrap,
  emptyState,
}: ListProps<T>) {
  const keyboard = useListKeyboard({
    count: items.length,
    wrap,
    onActivate: (index) => {
      const item = items[index];
      if (item !== undefined) onActivate?.(item, index);
    },
  });

  if (items.length === 0 && emptyState !== undefined) {
    return <>{emptyState}</>;
  }

  return (
    <div
      className={cx("list", className)}
      role="listbox"
      aria-label={ariaLabel}
      tabIndex={0}
      onKeyDown={keyboard.onKeyDown}
    >
      {items.map((item, index) => (
        <div
          key={getKey(item, index)}
          role="option"
          aria-selected={keyboard.activeIndex === index}
          className={cx("list-item", keyboard.activeIndex === index && "list-item--active")}
          onMouseDown={() => keyboard.setActiveIndex(index)}
          onClick={() => onActivate?.(item, index)}
        >
          {renderItem(item, index, { index, active: keyboard.activeIndex === index })}
        </div>
      ))}
    </div>
  );
}
