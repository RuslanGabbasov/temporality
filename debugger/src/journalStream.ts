/** Journal run-stream SSE reader. The kernel's /runs/{id}/stream endpoint
 * emits one NAMED event per journal row (`event: <type>`), so the browser
 * EventSource is a poor fit — it would need an addEventListener per event
 * type and silently drop any type added later. Parsing the stream directly
 * keeps the live trace agnostic to new event types.
 *
 * Гарантии Event Contract (docs/web-desktop-parity.md §4.3, §8.1) — общие
 * с десктопом, реализованы хелперами @temporality/ui-core:
 *  - устойчивый ключ события (event_id + seq) и однократное применение
 *    UI-эффекта: повторная доставка (reconnect, tail-replay, polling) гасится
 *    дедупликацией (S-07);
 *  - восстановление с последней известной позиции: переподключение идёт с
 *    курсором `?after=occurred_at|event_id` (workspace.StreamCursor), поэтому
 *    события не теряются и не дублируются (S-04/S-08);
 *  - честная индикация потери: если восстановление возможно только tail-окном
 *    и оно перепрыгнуло последнюю известную позицию, пропуск НЕ молчит —
 *    вызывается onEventsLost (S-04/S-10). */

import {
  StreamRecovery,
  createEventDeduplicator,
  eventCursor,
  eventKey,
  type EventCursor,
  type EventsLostInfo,
  type StreamEventLike,
} from '@temporality/ui-core'
import { waitOnline, isOffline } from './onlineWait'

export interface JournalFrame {
  event: string
  data: string
}

export type { EventCursor, EventsLostInfo }

/** Состояние журнал-стрима для state-бейджа панели (§9.8 disconnected/
 *  reconnecting, §16 «единообразное отображение»): соединение установлено,
 *  идёт переподключение с backoff или сеть недоступна. */
export type JournalStreamStatus = 'connected' | 'reconnecting' | 'disconnected'

/** Parse one blank-line-terminated SSE block into a frame. */
export function parseSSEBlock(block: string): JournalFrame | null {
  let event = ''
  const dataLines: string[] = []
  for (const line of block.split('\n')) {
    if (line.startsWith('event:')) event = line.slice(6).trim()
    else if (line.startsWith('data:')) dataLines.push(line.slice(5).replace(/^ /, ''))
  }
  if (dataLines.length === 0) return null
  return { event, data: dataLines.join('\n') }
}

/** Разобранное тело кадра журнала ({type, occurred_at, event_id, data}); null
 *  для маркеров/сырых кадров без JSON (stream.replayed и т.п.). */
export function journalFramePayload(frame: JournalFrame): StreamEventLike | null {
  try {
    const parsed = JSON.parse(frame.data) as Record<string, unknown>
    return { ...parsed, type: parsed.type ?? frame.event }
  } catch {
    return null
  }
}

/** Идентичность события кадра журнала (event_id + seq, scope = run). */
export function journalFrameKey(runId: string, frame: JournalFrame): string {
  const payload = journalFramePayload(frame)
  return payload ? eventKey(payload, runId) : `${runId}|~${frame.event}|${frame.data}`
}

/** Курсор позиции кадра в журнале (occurred_at, event_id) — null для маркеров. */
export function journalFrameCursor(frame: JournalFrame): EventCursor | null {
  const payload = journalFramePayload(frame)
  return payload ? eventCursor(payload) : null
}

/** Subscribe to a run's journal stream; onEvent fires once per frame. The
 * fetch resolves and the subscription ends when the server closes the stream
 * (run reached a terminal event) or the signal aborts. With tail=true the
 * server skips the journal backlog and sends only the recent past plus live
 * events — the right mode when the caller already has the history (REST
 * snapshot) and dedupes by event_id. A network drop or an unreachable
 * endpoint reconnects with capped backoff while the signal lives: a kernel
 * restart must not downgrade the trace to polling for the page's lifetime.
 * Reconnects resume from the last delivered position via ?after= — the
 * journal replays exactly the missed events (no duplicates, no loss); a
 * caller may seed the starting position with opts.after (its REST cursor).
 * When only a tail window can restore the stream and it jumps over the last
 * delivered position, opts.onEventsLost reports the gap instead of hiding it.
 * Errors that persist still degrade to the caller's polling fallback. */
export function subscribeRunJournal(
  runId: string,
  onEvent: (frame: JournalFrame) => void,
  signal: AbortSignal,
  opts?: {
    tail?: boolean
    onStatus?: (status: JournalStreamStatus) => void
    /** Позиция, с которой продолжать (курсор REST-снапшота вызывающего). */
    after?: EventCursor | null
    /** Честная индикация недозапрашиваемого пропуска событий (S-04/S-10). */
    onEventsLost?: (lost: EventsLostInfo) => void
  },
): void {
  const token = localStorage.getItem('temporality_token') ?? ''
  let backoff = 1_000
  // Курсор последней доставленной позиции + честная фиксация пропуска —
  // общий контракт восстановления (events/recovery в @temporality/ui-core).
  const recovery = new StreamRecovery({ after: opts?.after ?? null, onEventsLost: opts?.onEventsLost })
  const dedup = createEventDeduplicator({ limit: 16_384 })
  const connect = () => {
    if (signal.aborted) return
    const params = new URLSearchParams()
    if (token) params.set('token', token)
    // Восстановление с курсора: сервер шлёт ровно пропущенные события (§4.3
    // п.3). tail-режим — только первый вход без известной позиции.
    const resumeFrom = recovery.resumeParam()
    if (resumeFrom) params.set('after', resumeFrom)
    else if (opts?.tail) params.set('tail', '1')
    recovery.begin(resumeFrom ? 'resume' : opts?.tail ? 'tail' : 'full')
    const qs = params.toString()
    const url = `/kernel-api/v1/workspace/runs/${encodeURIComponent(runId)}/stream${qs ? `?${qs}` : ''}`
    void fetch(url, { signal, headers: { Accept: 'text/event-stream' } })
      .then(async (response) => {
        if (!response.ok || !response.body) {
          schedule()
          return
        }
        const reader = response.body.getReader()
        const decoder = new TextDecoder()
        let buffer = ''
        backoff = 1_000 // a successful open resets the ladder
        opts?.onStatus?.('connected')
        for (;;) {
          const { done, value } = await reader.read()
          if (done) break
          buffer += decoder.decode(value, { stream: true })
          // Frames are separated by a blank line; the trailing partial stays
          // buffered until the next chunk completes it.
          const blocks = buffer.split('\n\n')
          buffer = blocks.pop() ?? ''
          for (const block of blocks) {
            const frame = parseSSEBlock(block)
            if (!frame) continue
            const payload = journalFramePayload(frame)
            // Курсор и честная индикация пропуска (S-04) — до дедупликации:
            // проверка пропуска идёт по первому кадру соединения, включая
            // перекрытие tail-окна.
            if (payload) recovery.observe(payload)
            // S-07: повторная доставка события не приводит к повторному
            // UI-эффекту — кадр с уже применённым ключом не доходит до лент.
            dedup.apply(payload ? eventKey(payload, runId) : `${runId}|~${frame.event}|${frame.data}`, () => onEvent(frame))
          }
        }
        // The server closed a healthy stream: the run reached a terminal
        // event — this subscription is complete, no reconnect.
      })
      .catch(() => {
        // aborted (caller moved on) or the transport dropped mid-stream —
        // reconnect unless the caller aborted.
        schedule()
      })
  }
  const schedule = () => {
    if (signal.aborted) return
    // Offline (laptop slept through a network switch): retrying into a dead
    // socket fails instantly and the backoff loop hammers away for hours —
    // hundreds of dead requests bury the network log. Wait for 'online'
    // instead; it reconnects within a beat of the network returning.
    if (isOffline()) {
      opts?.onStatus?.('disconnected')
      void waitOnline(signal).then(() => {
        if (!signal.aborted) connect()
      })
      return
    }
    opts?.onStatus?.('reconnecting')
    const delay = backoff
    backoff = Math.min(backoff * 2, 30_000)
    const timer = window.setTimeout(connect, delay)
    signal.addEventListener('abort', () => window.clearTimeout(timer), { once: true })
  }
  connect()
}
