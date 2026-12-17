/**
 * Единая модель событий потока (Event Contract, docs/web-desktop-parity.md §4.3
 * «Требования к Event Contract»): общий контракт идентичности события и его
 * позиции в потоке для обоих клиентов. Транспорты различаются (web — SSE
 * journal-run-stream, desktop — WebSocket через Rust Core), гарантии доставки,
 * восстановления и отображения — одинаковые:
 *
 *  1. у события есть устойчивый идентификатор (event_id, поддержан и seq);
 *  2. последовательность в потоке — позиция (occurred_at, event_id): серверный
 *     курсор workspace.StreamCursor (сравнение строк журнала, см. §4.3 S-08);
 *  3. клиент может запросить события после известной позиции —
 *     `formatEventCursor` печатает курсор в формате серверного параметра
 *     `?after=` (`occurred_at|event_id`, см. workspace.ParseStreamCursor);
 *  4. повторная доставка не приводит к повторному UI-эффекту — см. ./dedup;
 *  5. пропуск последовательности инициирует восстановление (SequenceTracker);
 *  6. поток токенов и журнал событий логически связаны с одним Run — scope
 *     ключа дедупликации несёт run_id;
 *  7. события разных Run не смешиваются: scope входит в каждый ключ.
 */

/** Минимальная форма события потока, известная обоим клиентам. */
export interface StreamEventLike {
  /** Устойчивый идентификатор события (журнал observation_events). */
  event_id?: unknown;
  /** Sequence события в потоке (Activity API, WS-протокол Desktop). */
  seq?: unknown;
  sequence?: unknown;
  /** Run, которому принадлежит событие (scope потока). */
  run_id?: unknown;
  /** Время события — первая половина позиции в журнале. */
  occurred_at?: unknown;
  type?: unknown;
}

/**
 * Позиция события в журнале Run — серверный курсор потока
 * (workspace.StreamCursor): порядок (occurred_at, event_id).
 */
export interface EventCursor {
  occurredAt: string;
  eventId: string;
}

/**
 * Терминальные события Run — после них сервер закрывает run-stream (`done`).
 * Клиент не должен трактовать закрытие потока как остановку Run сам по себе
 * (§5.3): закрытие после терминального события — конец подписки, закрытие
 * по ошибке — повод к переподключению.
 */
export const TERMINAL_RUN_EVENTS: ReadonlySet<string> = new Set([
  "run.completed",
  "run.failed",
  "run.cancelled",
]);

function asString(value: unknown): string {
  return typeof value === "string" ? value : "";
}

/** Sequence события: `seq` (WS) или `sequence` (Activity API) — '' если нет. */
export function eventSeq(event: StreamEventLike): number | "" {
  const raw = typeof event.seq === "number" ? event.seq : event.sequence;
  return typeof raw === "number" && Number.isFinite(raw) ? raw : "";
}

/**
 * Устойчивый ключ идентичности события для дедупликации: scope (run) +
 * event_id (+ seq, когда поток его несёт). Повторная доставка того же события
 * даёт тот же ключ; события разных Run никогда не совпадают.
 *
 * Событие без event_id (сырой кадр) идентифицируется составным ключом
 * (type|occurred_at|seq) — это слабая идентичность, и транспорт без
 * устойчивых id считается неполноценным (S-07).
 */
export function eventKey(event: StreamEventLike, scope?: string): string {
  const scopeKey = scope || asString(event.run_id);
  const seq = eventSeq(event);
  const id = asString(event.event_id);
  if (id) {
    return `${scopeKey}|${id}|${seq}`;
  }
  return `${scopeKey}|~${asString(event.type)}|${asString(event.occurred_at)}|${seq}`;
}

/** Позиция события в журнале (курсор) — null, если event_id неизвестен. */
export function eventCursor(event: StreamEventLike): EventCursor | null {
  const id = asString(event.event_id);
  if (!id) return null;
  return { occurredAt: asString(event.occurred_at), eventId: id };
}

/**
 * Курсор в форме серверного параметра `?after=` — `occurred_at|event_id`
 * (workspace.ParseStreamCursor: голый event_id тоже принимается, но tuple
 * идёт по быстрому пути индекса журнала). Пустая строка — курсора нет.
 */
export function formatEventCursor(cursor: EventCursor | null): string {
  if (!cursor || !cursor.eventId) return "";
  return cursor.occurredAt ? `${cursor.occurredAt}|${cursor.eventId}` : cursor.eventId;
}

/** Разбор курсора `?after=` / позиции события обратно в EventCursor. */
export function parseEventCursor(raw: string): EventCursor | null {
  const text = (raw || "").trim();
  if (!text) return null;
  const at = text.indexOf("|");
  if (at >= 0) {
    return { occurredAt: text.slice(0, at), eventId: text.slice(at + 1) };
  }
  return { occurredAt: "", eventId: text };
}

/**
 * Порядок позиций журнала: (occurred_at, event_id) — тот же порядок, что у
 * серверной выдачи StreamRunEvents. Сравнение строк корректно для RFC3339Nano
 * (одинаковая длина, лексикографический порядок = хронологический).
 */
export function compareEventCursors(a: EventCursor, b: EventCursor): number {
  if (a.occurredAt !== b.occurredAt) return a.occurredAt < b.occurredAt ? -1 : 1;
  if (a.eventId !== b.eventId) return a.eventId < b.eventId ? -1 : 1;
  return 0;
}
