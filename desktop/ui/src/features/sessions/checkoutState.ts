/**
 * Состояние рабочей копии и безопасный следующий шаг (§4.2, §6.3 переработки
 * Desktop).
 *
 * Главное правило §4.2: при открытии сессии НИКОГДА не выполняется `git pull`.
 * Синхронизация безопасна и учитывает локальные изменения человека. Если
 * обновиться нельзя или опасно — мы сохраняем его работу, объясняем причину,
 * предлагаем безопасный шаг и не блокируем просмотр остальной сессии.
 *
 * Здесь чистая логика: как прочитать состояние человеческим языком и что
 * предложить. Без React и без транспорта.
 */

import type { CheckoutGitState } from "../../api/types";

/** Что показать про копию человеку (§4.2). */
export interface CheckoutStateView {
  /** Короткая строка состояния: ветка, коммит, чисто/грязно. */
  summary: string;
  /** Требует внимания: конфликты или расхождение с удалённой веткой. */
  needsAttention: boolean;
  /** Ключ локализации пояснения о синхронизации (git.advice.*). */
  adviceKey: string;
  /** Параметры для пояснения: сколько коммитов, сколько файлов. */
  adviceVars: { ahead: number; behind: number; changed: number; conflicts: number };
  /** Что мешает прочитать состояние (нет git, путь не найден). */
  problem?: string;
}

/** Безопасный следующий шаг по состоянию копии. */
export function checkoutAdvice(state: CheckoutGitState): { key: string } {
  if (state.error !== undefined && state.error !== "") return { key: "git.advice.unavailable" };
  if (state.conflicted.length > 0) return { key: "git.advice.conflicts" };
  if (state.no_commits) return { key: "git.advice.noCommits" };
  if (state.upstream_gone) return { key: "git.advice.upstreamGone" };
  if (state.detached) return { key: "git.advice.detached" };
  // Отстали от удалённой ветки, но есть незакоммиченная работа: обновляться
  // нельзя — сначала сохранить работу человека.
  if (state.behind > 0 && !state.clean) return { key: "git.advice.behindDirty" };
  if (state.behind > 0) return { key: "git.advice.behindClean" };
  if (state.ahead > 0) return { key: "git.advice.ahead" };
  if (!state.clean) return { key: "git.advice.dirty" };
  return { key: "git.advice.clean" };
}

/** Собирает представление состояния копии. */
export function checkoutStateView(state: CheckoutGitState): CheckoutStateView {
  const branch = state.branch ?? (state.detached ? "HEAD" : "—");
  const commit = state.commit ?? "";
  const parts = [branch];
  if (commit !== "") parts.push(commit);
  if (state.no_commits) parts.push("—");
  const changed = state.changed_count;
  if (changed > 0) parts.push(`±${changed}`);

  const advice = checkoutAdvice(state);
  return {
    summary: parts.join(" · "),
    needsAttention: state.conflicted.length > 0 || state.behind > 0,
    adviceKey: advice.key,
    adviceVars: {
      ahead: state.ahead,
      behind: state.behind,
      changed,
      conflicts: state.conflicted.length,
    },
    problem: state.error,
  };
}

/** Слияние состояний нескольких копий: что требует внимания прямо сейчас. */
export function checkoutsNeedingAttention(states: CheckoutGitState[]): CheckoutGitState[] {
  return states.filter((state) => state.conflicted.length > 0 || state.behind > 0 || (state.error !== undefined && state.error !== ""));
}
