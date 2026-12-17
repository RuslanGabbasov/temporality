/**
 * Восстановление потока событий (docs/web-desktop-parity.md §4.3 S-03/S-04/
 * S-08/S-10, §8.1): курсор последней доставленной позиции и честная фиксация
 * пропуска событий. Общий модуль web и desktop (§6.1 «правила дедупликации
 * событий», «типы общих событий»).
 *
 * Сценарии:
 *  - reconnect продолжает поток с курсора (?after=occurred_at|event_id —
 *    workspace.StreamCursor): пропущенные события дозапрашиваются, дублей нет;
 *  - tail-восстановление (окно последних N) не гарантирует полноту: если окно
 *    перепрыгнуло последнюю доставленную позицию, события между ними потеряны
 *    безвозвратно — это НЕ молчит, а отдаётся в onEventsLost (UI показывает
 *    «часть событий пропущена»);
 *  - полный проигрывание (первая подписка без хвоста) — пропусков нет.
 */

import {
  compareEventCursors,
  eventCursor,
  formatEventCursor,
  type EventCursor,
  type StreamEventLike,
} from "./types";

/** Режим (пере)подключения потока. */
export type StreamConnectionMode =
  /** Хвост: сервер шлёт последние N событий — пропуск возможен. */
  | "tail"
  /** Продолжение с курсора: сервер шлёт ровно пропущенные события. */
  | "resume"
  /** Полный проигрывание с начала журнала. */
  | "full";

export interface EventsLostInfo {
  /** Последняя доставленная позиция перед пропуском. */
  after: EventCursor;
  /** Первая доставленная позиция после пропуска. */
  before: EventCursor;
}

export interface StreamRecoveryOptions {
  /** Честная индикация недозапрашиваемого пропуска событий. */
  onEventsLost?: (lost: EventsLostInfo) => void;
}

/**
 * Трекер позиции потока: observe() двигает курсор и (в tail-режиме) фиксирует
 * пропуск по первому кадру соединения. Клиент запрашивает события после
 * позиции через `resumeParam()` и при пропуске инициирует восстановление
 * (Event Contract п.5) либо честно показывает потерю, когда дозапросить
 * нечего.
 */
export class StreamRecovery {
  private cursor: EventCursor | null;
  private mode: StreamConnectionMode = "full";
  private firstOfConnection = true;
  private readonly onEventsLost?: (lost: EventsLostInfo) => void;

  constructor(opts?: StreamRecoveryOptions & { after?: EventCursor | null }) {
    this.cursor = opts?.after ?? null;
    this.onEventsLost = opts?.onEventsLost;
  }

  /**
   * Начало (пере)подключения. `mode` — точно то, что сервер отдаст в этом
   * соединении (tail-окно / продолжение с курсора / полный проигрывание);
   * `after` — позиция вызывающего (REST-снапшот), которая становится курсором,
   * если поток ещё ничего не доставлял.
   */
  begin(mode: StreamConnectionMode, after?: EventCursor | null): void {
    if (!this.cursor && after) this.cursor = after;
    this.mode = mode;
    this.firstOfConnection = true;
  }

  /** Кадр/событие потока: курсор двигается, пропуск tail-окна фиксируется. */
  observe(event: StreamEventLike): void {
    const position = eventCursor(event);
    if (!position) return; // маркеры без позиции (stream.replayed и т.п.)
    if (this.firstOfConnection) {
      this.firstOfConnection = false;
      if (this.mode === "tail" && this.cursor && compareEventCursors(position, this.cursor) > 0) {
        this.onEventsLost?.({ after: this.cursor, before: position });
      }
    }
    // Курсор монотонен: запоздалое событие не отматывает позицию восстановления.
    if (!this.cursor || compareEventCursors(position, this.cursor) > 0) {
      this.cursor = position;
    }
  }

  /** Последняя доставленная позиция. */
  lastCursor(): EventCursor | null {
    return this.cursor;
  }

  /** Курсор для серверного параметра ?after=; '' — позиции пока нет. */
  resumeParam(): string {
    return formatEventCursor(this.cursor);
  }
}
