/**
 * Математика виртуализации списков: окно видимых элементов
 * фиксированной высоты. Чистая функция — тестируется без DOM.
 */

export interface VirtualWindow {
  /** Первый рендеримый индекс (включительно). */
  start: number;
  /** Индекс за последним рендеримым элементом. */
  end: number;
  /** Смещение контента до первого рендеримого элемента, px. */
  offsetY: number;
  /** Полная высота контента, px. */
  totalHeight: number;
}

export function computeWindow(
  scrollTop: number,
  viewportHeight: number,
  itemCount: number,
  itemHeight: number,
  overscan = 4,
): VirtualWindow {
  const count = Math.max(0, Math.floor(itemCount));
  const height = Math.max(1, Math.floor(itemHeight));
  const totalHeight = count * height;

  if (count === 0) {
    return { start: 0, end: 0, offsetY: 0, totalHeight: 0 };
  }

  const viewport = Math.max(0, viewportHeight);
  const maxScroll = Math.max(0, totalHeight - viewport);
  const top = Math.min(Math.max(0, scrollTop), maxScroll);

  const firstVisible = Math.floor(top / height);
  const visibleCount = Math.ceil(viewport / height) + 1;
  const start = Math.max(0, firstVisible - Math.max(0, overscan));
  const end = Math.min(count, firstVisible + visibleCount + Math.max(0, overscan));

  return { start, end, offsetY: start * height, totalHeight };
}

/** Минимальный scrollTop, при котором элемент становится видимым. */
export function scrollTopFor(index: number, itemHeight: number, viewportHeight: number): number {
  const height = Math.max(1, Math.floor(itemHeight));
  const top = index * height;
  const bottom = top + height;
  const viewport = Math.max(0, viewportHeight);
  if (bottom > viewport) return Math.max(0, bottom - viewport);
  return 0;
}
