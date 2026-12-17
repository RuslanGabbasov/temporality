/**
 * Правила дедупликации событий (docs/web-desktop-parity.md §6.1, §4.3 S-07,
 * §8.1 «Нет повторного применения событий после восстановления») — общий
 * модуль для web и desktop. Обе стороны применяют эффект события ровно один
 * раз на устойчивый ключ (см. ./types eventKey): повторная доставка после
 * reconnect/tail-reload/polling не приводит к повторному UI-эффекту.
 */

import { eventKey, type StreamEventLike } from "./types";

export type EventApplyOutcome = "applied" | "duplicate";

export interface EventDeduplicatorOptions {
  /**
   * Потолок памяти (число запомненных ключей). Старые ключи вытесняются
   * FIFO: повтор НАСТОЛЬКО старого события может пройти повторно. При
   * cursor-восстановлении повторы всегда недавние, поэтому разумный потолок
   * (по умолчанию 8192) покрывает длинные переподключения без роста памяти.
   */
  limit?: number;
}

/**
 * Гейт применения события: `apply(key, effect)` исполняет effect ровно один
 * раз на ключ. Повтор возвращает "duplicate" и эффект не исполняет.
 *
 * Критичный для дедупликации код должен находиться ВНУТРИ effect: если
 * эффект упал, ключ уже занят (повторное применение всё равно запрещено —
 * безопаснее потерять повтор, чем применить эффект дважды).
 */
export class EventDeduplicator {
  private readonly seenKeys = new Map<string, true>();
  private readonly limit: number;

  constructor(opts?: EventDeduplicatorOptions) {
    this.limit = Math.max(16, opts?.limit ?? 8192);
  }

  /** Применить эффект события, если такой ключ ещё не применялся. */
  apply(key: string, effect?: () => void): EventApplyOutcome {
    if (key === "") return "applied"; // без ключа идентичность неизвестна
    if (this.seenKeys.has(key)) return "duplicate";
    this.seenKeys.set(key, true);
    if (this.seenKeys.size > this.limit) {
      // Map хранит порядок вставки — вытесняем самый старый ключ.
      const oldest = this.seenKeys.keys().next();
      if (!oldest.done) this.seenKeys.delete(oldest.value);
    }
    effect?.();
    return "applied";
  }

  /** Тот же эффект, что apply, но ключ вычисляется из события. */
  applyEvent(event: StreamEventLike, scope?: string, effect?: () => void): EventApplyOutcome {
    return this.apply(eventKey(event, scope), effect);
  }

  /** Ключ уже применялся? (без регистрации) */
  seen(key: string): boolean {
    return this.seenKeys.has(key);
  }

  /** Забыть ключ (например, при принудительном повторном применении). */
  forget(key: string): void {
    this.seenKeys.delete(key);
  }

  reset(): void {
    this.seenKeys.clear();
  }

  get size(): number {
    return this.seenKeys.size;
  }
}

export function createEventDeduplicator(opts?: EventDeduplicatorOptions): EventDeduplicator {
  return new EventDeduplicator(opts);
}

export type SequenceOutcome = "first" | "in_order" | "duplicate" | "gap";

/**
 * Трекер последовательности потока (Event Contract п.2 и п.5): события несут
 * сквозной seq внутри scope (run). Пропуск последовательности возвращает
 * "gap" — клиент обязан инициировать восстановление (дозапросить события
 * после последней применённой позиции), а не молча продолжать.
 *
 * На "gap" позиция НЕ продвигается: восстановление запрашивается после
 * последней применённой seq, и дозапрошенные события догоняют поток.
 */
export class SequenceTracker {
  private readonly lastSeq = new Map<string, number>();

  observe(scope: string, seq: number): SequenceOutcome {
    if (!Number.isFinite(seq)) return "duplicate";
    const previous = this.lastSeq.get(scope);
    if (previous === undefined) {
      this.lastSeq.set(scope, seq);
      return "first";
    }
    if (seq <= previous) return "duplicate";
    if (seq === previous + 1) {
      this.lastSeq.set(scope, seq);
      return "in_order";
    }
    return "gap";
  }

  /** Принять seq как новую позицию после того, как восстановление догнало. */
  accept(scope: string, seq: number): void {
    if (Number.isFinite(seq)) this.lastSeq.set(scope, seq);
  }

  /** Последняя применённая seq scope — точка продолжения восстановления. */
  last(scope: string): number | undefined {
    return this.lastSeq.get(scope);
  }

  reset(scope?: string): void {
    if (scope === undefined) this.lastSeq.clear();
    else this.lastSeq.delete(scope);
  }
}
