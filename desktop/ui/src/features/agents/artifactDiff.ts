/**
 * Сравнение версий артефактов построчно (§6.4). Чистые функции — покрыты vitest.
 *
 * Алгоритм — классический LCS-дифф по строкам: детерминирован, без внешних
 * зависимостей, достаточно для просмотра изменений документа/отчёта/кода.
 */

export type DiffRowType = "same" | "add" | "del";

export interface DiffRow {
  type: DiffRowType;
  /** Номер строки в левой (старой) версии; undefined для добавленных. */
  leftLine?: number;
  /** Номер строки в правой (новой) версии; undefined для удалённых. */
  rightLine?: number;
  text: string;
}

export interface DiffStats {
  added: number;
  removed: number;
  unchanged: number;
}

export function splitLines(text: string): string[] {
  return text.length === 0 ? [] : text.split("\n");
}

/** Построчный diff двух версий: строки левой версии → удалённые, правой → добавленные. */
export function diffLines(left: string, right: string): DiffRow[] {
  const a = splitLines(left);
  const b = splitLines(right);

  // LCS длиной наибольшей общей подпоследовательности строк.
  const n = a.length;
  const m = b.length;
  const lcs: number[][] = Array.from({ length: n + 1 }, () => new Array<number>(m + 1).fill(0));
  for (let i = n - 1; i >= 0; i--) {
    for (let j = m - 1; j >= 0; j--) {
      lcs[i][j] = a[i] === b[j] ? lcs[i + 1][j + 1] + 1 : Math.max(lcs[i + 1][j], lcs[i][j + 1]);
    }
  }

  const rows: DiffRow[] = [];
  let i = 0;
  let j = 0;
  while (i < n && j < m) {
    if (a[i] === b[j]) {
      rows.push({ type: "same", leftLine: i + 1, rightLine: j + 1, text: a[i] });
      i++;
      j++;
    } else if (lcs[i + 1][j] >= lcs[i][j + 1]) {
      rows.push({ type: "del", leftLine: i + 1, text: a[i] });
      i++;
    } else {
      rows.push({ type: "add", rightLine: j + 1, text: b[j] });
      j++;
    }
  }
  while (i < n) {
    rows.push({ type: "del", leftLine: i + 1, text: a[i] });
    i++;
  }
  while (j < m) {
    rows.push({ type: "add", rightLine: j + 1, text: b[j] });
    j++;
  }
  return rows;
}

export function diffStats(rows: DiffRow[]): DiffStats {
  const stats: DiffStats = { added: 0, removed: 0, unchanged: 0 };
  for (const row of rows) {
    if (row.type === "add") stats.added++;
    else if (row.type === "del") stats.removed++;
    else stats.unchanged++;
  }
  return stats;
}

/** Изменения есть, если строки добавлены или удалены. */
export function hasChanges(rows: DiffRow[]): boolean {
  return rows.some((row) => row.type !== "same");
}
