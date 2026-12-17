// @vitest-environment jsdom
import { describe, expect, it, vi } from 'vitest'
import { journalFrameCursor, journalFrameKey, parseSSEBlock, subscribeRunJournal } from './journalStream'

describe('parseSSEBlock', () => {
  it('parses a named event with its data payload', () => {
    const frame = parseSSEBlock('event: model.completed\ndata: {"type":"model.completed","turn":3}')
    expect(frame).toEqual({ event: 'model.completed', data: '{"type":"model.completed","turn":3}' })
  })

  it('joins multi-line data payloads', () => {
    const frame = parseSSEBlock('event: agent.summary\ndata: line one\ndata: line two')
    expect(frame?.data).toBe('line one\nline two')
  })

  it('returns null for blocks without data', () => {
    expect(parseSSEBlock('event: done')).toBeNull()
    expect(parseSSEBlock('')).toBeNull()
  })

  it('ignores comment lines', () => {
    const frame = parseSSEBlock(': keepalive\nevent: turn.completed\ndata: {}')
    expect(frame?.event).toBe('turn.completed')
    expect(frame?.data).toBe('{}')
  })
})

describe('идентичность и курсор кадра журнала', () => {
  it('ключ = scope + event_id + seq, повторная доставка совпадает (S-07)', () => {
    const frame = {
      event: 'tool.started',
      data: '{"type":"tool.started","event_id":"evt-1","seq":3,"occurred_at":"2026-12-07T10:00:00Z"}',
    }
    expect(journalFrameKey('run-1', frame)).toBe(journalFrameKey('run-1', { ...frame }))
    expect(journalFrameKey('run-1', frame)).toContain('evt-1')
    expect(journalFrameKey('run-2', frame)).not.toBe(journalFrameKey('run-1', frame))
  })

  it('курсор кадра — (occurred_at, event_id), маркеры без позиции — null', () => {
    expect(journalFrameCursor({
      event: 'model.completed',
      data: '{"type":"model.completed","event_id":"evt-9","occurred_at":"2026-12-07T10:00:05Z"}',
    })).toEqual({ occurredAt: '2026-12-07T10:00:05Z', eventId: 'evt-9' })
    expect(journalFrameCursor({ event: 'stream.replayed', data: '{"count":3}' })).toBeNull()
    expect(journalFrameCursor({ event: 'done', data: 'not json' })).toBeNull()
  })
})

/** Ответ EventSource-стрима: кадры отдаются по мере чтения, обрыв (fail)
 *  наступает ПОСЛЕ доставки всех кадров — как реальный сетевой разрыв. */
function streamResponse(chunks: string[], opts?: { fail?: boolean }): Response {
  const encoder = new TextEncoder()
  let index = 0
  const stream = new ReadableStream<Uint8Array>({
    pull(controller) {
      if (index < chunks.length) {
        controller.enqueue(encoder.encode(chunks[index]))
        index += 1
        return
      }
      if (opts?.fail) controller.error(new Error('network drop'))
      else controller.close()
    },
  })
  return { ok: true, body: stream } as unknown as Response
}

describe('subscribeRunJournal', () => {
  it('reconnect продолжает с курсора (?after=) и гасит повторную доставку (S-04/S-07/S-08)', async () => {
    const urls: string[] = []
    const received: string[] = []
    let call = 0
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      urls.push(String(input))
      call += 1
      const first = 'event: model.completed\ndata: {"type":"model.completed","event_id":"evt-1","occurred_at":"2026-12-07T10:00:00Z"}\n\n'
      const second = 'event: tool.started\ndata: {"type":"tool.started","event_id":"evt-2","occurred_at":"2026-12-07T10:00:01Z"}\n\n'
      if (call === 1) return streamResponse([first], { fail: true })
      // Сервер по ?after= шлёт перекрытие (evt-1) + следующее событие.
      return streamResponse([first, second])
    }))
    const controller = new AbortController()
    subscribeRunJournal('run-1', (frame) => received.push(frame.event), controller.signal, { tail: true })
    await vi.waitFor(() => expect(urls.length).toBe(2), { timeout: 4000 })
    // Первый вход — tail-окно; восстановление — с последней позиции.
    expect(urls[0]).toContain('tail=1')
    const resumed = new URL(urls[1], 'http://localhost')
    expect(resumed.searchParams.get('after')).toBe('2026-12-07T10:00:00Z|evt-1')
    expect(resumed.searchParams.get('tail')).toBeNull()
    // Повторная доставка evt-1 не приводит к повторному UI-эффекту.
    await vi.waitFor(() => expect(received).toEqual(['model.completed', 'tool.started']), { timeout: 2000 })
    controller.abort()
    vi.unstubAllGlobals()
  })

  it('seed-курсор вызывающего (REST-снапшот) уходит в ?after= на первом же входе', async () => {
    const urls: string[] = []
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      urls.push(String(input))
      return streamResponse(['event: done\ndata: {}\n\n'])
    }))
    const controller = new AbortController()
    subscribeRunJournal('run-1', () => {}, controller.signal, {
      tail: true,
      after: { occurredAt: '2026-12-07T10:00:00Z', eventId: 'evt-1' },
    })
    await vi.waitFor(() => expect(urls.length).toBe(1), { timeout: 2000 })
    expect(new URL(urls[0], 'http://localhost').searchParams.get('after')).toBe('2026-12-07T10:00:00Z|evt-1')
    expect(urls[0]).not.toContain('tail=1')
    controller.abort()
    vi.unstubAllGlobals()
  })

  it('кадры разных Run не смешиваются: ключ несёт scope run (§4.3 п.7)', () => {
    const frame = { event: 'tool.started', data: '{"event_id":"evt-1","occurred_at":"2026-12-07T10:00:00Z"}' }
    expect(journalFrameKey('run-a', frame)).not.toBe(journalFrameKey('run-b', frame))
  })
})
