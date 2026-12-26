/**
 * Обнаружение изменений рабочей копии с прошлого осмотра (§6.3 переработки
 * Desktop: «обнаружение изменений ветки», «информация о происхождении
 * изменений»).
 *
 * Полноценного отслеживания файловой системы здесь нет и не нужно: человек
 * возвращается в сессию, и ему важно увидеть, что с прошлого раза ветка
 * сменилась, появились новые коммиты или работа ушла вперёд/назад. Последнее
 * состояние копии хранится локально — это свойство машины, а не репозитория.
 */

import type { CheckoutGitState } from "../../api/types";

/** Что мы помним о копии с прошлого осмотра. */
export interface CheckoutSnapshot {
  branch?: string;
  commit?: string;
  checkedAt?: string;
}

/** Что изменилось с прошлого осмотра. */
export interface CheckoutChange {
  kind: "branch_changed" | "new_commits" | "commit_changed" | "became_dirty" | "became_clean";
  /** Подробности человеческим языком. */
  detail?: string;
}

/**
 * Сравнивает текущее состояние копии с прошлым осмотром. `previous` пуст —
 * сравнивать не с чем, и изменений не выдумывается.
 */
export function detectCheckoutChanges(
  current: CheckoutGitState,
  previous: CheckoutSnapshot | undefined,
): CheckoutChange[] {
  if (previous === undefined) return [];
  if (current.error !== undefined && current.error !== "") return [];
  const changes: CheckoutChange[] = [];

  const branch = current.branch ?? undefined;
  if (previous.branch !== undefined && branch !== undefined && previous.branch !== branch) {
    changes.push({ kind: "branch_changed", detail: `${previous.branch} → ${branch}` });
  } else if (
    previous.commit !== undefined &&
    current.commit !== undefined &&
    previous.commit !== current.commit
  ) {
    // Ветка та же, коммит другой: кто-то (человек или агент) закоммитил.
    changes.push({ kind: "new_commits", detail: `${previous.commit} → ${current.commit}` });
  }
  return changes;
}

/** Помним ли мы состояние копии, с которым можно сравнивать. */
export function snapshotOf(state: CheckoutGitState): CheckoutSnapshot {
  return {
    branch: state.branch,
    commit: state.commit,
    checkedAt: state.checked_at,
  };
}

// --- Хранение последнего состояния (личное, на машине человека) ------------

const SNAPSHOTS_KEY = "temporality.desktop.sessions.checkout-snapshots";

export function loadCheckoutSnapshots(): Record<string, CheckoutSnapshot> {
  try {
    const raw = globalThis.localStorage?.getItem(SNAPSHOTS_KEY);
    if (raw === null || raw === undefined) return {};
    const parsed: unknown = JSON.parse(raw);
    if (typeof parsed !== "object" || parsed === null) return {};
    return parsed as Record<string, CheckoutSnapshot>;
  } catch {
    return {};
  }
}

export function saveCheckoutSnapshot(path: string, snapshot: CheckoutSnapshot): void {
  const all = loadCheckoutSnapshots();
  all[path] = snapshot;
  try {
    globalThis.localStorage?.setItem(SNAPSHOTS_KEY, JSON.stringify(all));
  } catch {
    // Недоступное хранилище не должно мешать работе.
  }
}

export function loadCheckoutSnapshot(path: string): CheckoutSnapshot | undefined {
  return loadCheckoutSnapshots()[path];
}
