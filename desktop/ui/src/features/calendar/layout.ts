/**
 * Размещение пересекающихся элементов шкалы по колонкам (§4.3 Day/Week).
 * Жадный алгоритм: элементы сортируются по началу, кластер пересечений
 * разбивается на колонки; ширина элемента = 1/колонок кластера.
 */

export interface LayoutSpan {
  start: Date;
  end: Date;
}

export interface PlacedItem<T extends LayoutSpan> {
  item: T;
  /** Индекс колонки внутри кластера пересечений (0-based). */
  column: number;
  /** Колонок в кластере (для вычисления ширины). */
  columns: number;
}

/**
 * Размещает элементы по колонкам: пересекающиеся элементы получают разные колонки,
 * непересекающиеся — колонку 0 и полную ширину. Порядок входа сохраняется
 * в порядке возрастания времени начала.
 */
export function layoutItems<T extends LayoutSpan>(items: readonly T[]): PlacedItem<T>[] {
  const sorted = [...items].sort((a, b) => {
    const byStart = a.start.getTime() - b.start.getTime();
    if (byStart !== 0) return byStart;
    // Длинные элементы идут раньше: вложенные события получают соседнюю колонку.
    return b.end.getTime() - a.end.getTime();
  });

  const placed: PlacedItem<T>[] = [];
  const flush = (from: number, to: number, ends: number[]): void => {
    const columns = Math.max(1, ends.length);
    for (let i = from; i < to; i += 1) {
      placed[i] = { ...placed[i], columns };
    }
  };

  let clusterStart = 0;
  let clusterEndMs = -Infinity;
  let columnEnds: number[] = [];

  sorted.forEach((item, index) => {
    const startMs = item.start.getTime();
    const endMs = item.end.getTime();
    if (index > 0 && startMs >= clusterEndMs) {
      flush(clusterStart, index, columnEnds);
      clusterStart = index;
      columnEnds = [];
      clusterEndMs = -Infinity;
    }
    let column = columnEnds.findIndex((end) => end <= startMs);
    if (column === -1) {
      column = columnEnds.length;
      columnEnds.push(endMs);
    } else {
      columnEnds[column] = endMs;
    }
    placed[index] = { item, column, columns: 1 };
    clusterEndMs = Math.max(clusterEndMs, endMs);
  });

  flush(clusterStart, sorted.length, columnEnds);
  return placed;
}

/** Левая граница элемента в % ширины контейнера. */
export function columnLeft(column: number, columns: number): number {
  return (column / Math.max(1, columns)) * 100;
}

/** Ширина элемента в % ширины контейнера (с зазором между колонками). */
export function columnWidth(columns: number, gapPercent = 1.5): number {
  return 100 / Math.max(1, columns) - gapPercent;
}
