import { useCallback, useEffect, useRef, useState } from "react";
import type { CSSProperties, ReactNode } from "react";

import { cx } from "./cx";
import { useListKeyboard } from "./useListKeyboard";
import type { ListRenderState } from "./List";
import { computeWindow } from "./virtual";

export interface VirtualListProps<T> {
  items: T[];
  /** Фиксированная высота строки, px. */
  itemHeight: number;
  /** Высота окна прокрутки: число (px) или CSS-значение. */
  height: number | string;
  overscan?: number;
  getKey: (item: T, index: number) => string;
  renderItem: (item: T, index: number, state: ListRenderState) => ReactNode;
  onActivate?: (item: T, index: number) => void;
  ariaLabel?: string;
  className?: string;
  emptyState?: ReactNode;
}

/**
 * Виртуализированный список фиксированной высоты строки: рендерятся только
 * видимые строки (плюс overscan), полная высота задаётся спейсерами (§18.1).
 * Клавиатурная навигация: ↑/↓/Home/End с прокруткой к выбору, Enter/Space.
 */
export function VirtualList<T>({
  items,
  itemHeight,
  height,
  overscan = 4,
  getKey,
  renderItem,
  onActivate,
  ariaLabel,
  className,
  emptyState,
}: VirtualListProps<T>) {
  const containerRef = useRef<HTMLDivElement | null>(null);
  const [scrollTop, setScrollTop] = useState(0);
  const [viewportHeight, setViewportHeight] = useState(
    typeof height === "number" ? height : 320,
  );

  const measure = useCallback(() => {
    const el = containerRef.current;
    if (el && el.clientHeight > 0) setViewportHeight(el.clientHeight);
  }, []);

  useEffect(() => {
    measure();
    globalThis.addEventListener?.("resize", measure);
    return () => globalThis.removeEventListener?.("resize", measure);
  }, [measure]);

  const ensureVisible = useCallback(
    (index: number) => {
      const el = containerRef.current;
      if (!el) return;
      const top = index * itemHeight;
      const bottom = top + itemHeight;
      if (top < el.scrollTop) {
        el.scrollTop = top;
      } else if (bottom > el.scrollTop + el.clientHeight) {
        el.scrollTop = bottom - el.clientHeight;
      }
    },
    [itemHeight],
  );

  const keyboard = useListKeyboard({
    count: items.length,
    onIndexChange: ensureVisible,
    onActivate: (index) => {
      const item = items[index];
      if (item !== undefined) onActivate?.(item, index);
    },
  });

  if (items.length === 0 && emptyState !== undefined) {
    return <>{emptyState}</>;
  }

  const win = computeWindow(
    scrollTop,
    typeof height === "number" ? height : viewportHeight,
    items.length,
    itemHeight,
    overscan,
  );
  const style: CSSProperties = typeof height === "number" ? { height } : { height };
  const visible = items.slice(win.start, win.end);

  return (
    <div
      ref={containerRef}
      className={cx("vlist", className)}
      style={style}
      role="listbox"
      aria-label={ariaLabel}
      tabIndex={0}
      onKeyDown={keyboard.onKeyDown}
      onScroll={(e) => setScrollTop(e.currentTarget.scrollTop)}
    >
      <div className="vlist-spacer" style={{ height: win.offsetY }} aria-hidden="true" />
      {visible.map((item, offset) => {
        const index = win.start + offset;
        return (
          <div
            key={getKey(item, index)}
            role="option"
            aria-selected={keyboard.activeIndex === index}
            className={cx(
              "vlist-item",
              keyboard.activeIndex === index && "vlist-item--active",
            )}
            style={{ height: itemHeight }}
            onMouseDown={() => keyboard.setActiveIndex(index)}
            onClick={() => onActivate?.(item, index)}
          >
            {renderItem(item, index, { index, active: keyboard.activeIndex === index })}
          </div>
        );
      })}
      <div
        className="vlist-spacer"
        style={{ height: Math.max(0, win.totalHeight - win.offsetY - visible.length * itemHeight) }}
        aria-hidden="true"
      />
    </div>
  );
}
