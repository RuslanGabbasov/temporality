import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  canReconcile,
  isReconcileEffect,
  operations,
  reasonText,
  reconcile,
  whoami,
  KERNEL_API,
  CALENDAR_PRE_SAVE_ID,
  createWorkCalendar,
  deleteWorkCalendar,
  syncWorkCalendar,
  testWorkCalendar,
  updateWorkCalendar,
  workCalendars,
} from './kernelApi'

const sampleOp = {
  project: 'repo-a',
  run_id: 'run-1',
  operation_id: 'run-1/turn/01/call-9',
  tool: 'run_command',
  arguments_hash: 'sha256:abc',
  started_at: '2026-09-25T18:17:33Z',
  started_event_id: 'agent-run-1/event/000007',
  source_id: 'temporality-agent-kernel',
  state: 'uncertain',
  reason: 'failed_uncertain',
}

function stubFetch(handler: (url: string, init?: RequestInit) => { status?: number; body: unknown }) {
  const calls: { url: string; init?: RequestInit }[] = []
  vi.stubGlobal('fetch', vi.fn(async (url: string, init?: RequestInit) => {
    calls.push({ url, init })
    const { status = 200, body } = handler(url, init)
    return {
      ok: status >= 200 && status < 300,
      status,
      json: async () => body,
      text: async () => JSON.stringify(body),
    }
  }))
  return calls
}

beforeEach(() => {
  vi.stubGlobal('localStorage', {
    getItem: (key: string) => (key === 'temporality_token' ? 'operator-token' : null),
    setItem: () => {},
    removeItem: () => {},
  })
})

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('kernelApi', () => {
  it('operations lists uncertain operations for a project', async () => {
    const calls = stubFetch(() => ({ body: { operations: [sampleOp], count: 1 } }))
    const page = await operations('repo a')
    expect(calls[0].url).toBe(`${KERNEL_API}/v1/agent/operations?project=repo%20a`)
    expect((calls[0].init?.headers as Record<string, string>).Authorization).toBe('Bearer operator-token')
    expect(page.count).toBe(1)
    expect(page.operations[0].operation_id).toBe('run-1/turn/01/call-9')
    expect(page.operations[0].reason).toBe('failed_uncertain')
  })

  it('operations without a project asks for the global listing (activity-scoping §5)', async () => {
    const calls = stubFetch(() => ({ body: { operations: [], count: 0 } }))
    await operations('')
    await operations(undefined)
    expect(calls[0].url).toBe(`${KERNEL_API}/v1/agent/operations`)
    expect(calls[1].url).toBe(`${KERNEL_API}/v1/agent/operations`)
  })

  it('whoami reports the token identity', async () => {
    stubFetch(() => ({ body: { subject: 'ruslan', role: 'operator', projects: ['repo-a'], auth_enabled: true } }))
    const identity = await whoami()
    expect(identity.role).toBe('operator')
    expect(identity.auth_enabled).toBe(true)
  })

  it('reconcile posts the verdict and returns the receipt', async () => {
    const calls = stubFetch(() => ({ status: 201, body: { event_id: 'reconciled/abc', operation_id: sampleOp.operation_id, effect: 'occurred', recorded: true } }))
    const receipt = await reconcile({
      project: 'repo-a',
      run_id: 'run-1',
      operation_id: sampleOp.operation_id,
      effect: 'occurred',
      note: 'verified downstream',
      actor_id: 'ruslan',
      started_event_id: sampleOp.started_event_id,
    })
    expect(calls[0].url).toBe(`${KERNEL_API}/v1/agent/operations/reconcile`)
    expect(calls[0].init?.method).toBe('POST')
    const body = JSON.parse(String(calls[0].init?.body))
    expect(body).toMatchObject({ effect: 'occurred', actor_id: 'ruslan', started_event_id: sampleOp.started_event_id })
    expect(receipt.recorded).toBe(true)
    expect(receipt.event_id).toBe('reconciled/abc')
  })

  it('surfaces HTTP errors with the status code', async () => {
    stubFetch(() => ({ status: 403, body: { error: 'token has role reader, need operator' } }))
    await expect(reconcile({ project: 'repo-a', run_id: 'run-1', operation_id: 'op', effect: 'none', actor_id: 'x' })).rejects.toThrow(/^403 /)
  })
})

describe('operations UI helpers', () => {
  it('only operator and admin may record verdicts', () => {
    expect(canReconcile('reader')).toBe(false)
    expect(canReconcile('writer')).toBe(false)
    expect(canReconcile('operator')).toBe(true)
    expect(canReconcile('admin')).toBe(true)
  })

  it('exposes the closed effect vocabulary', () => {
    expect(isReconcileEffect('none')).toBe(true)
    expect(isReconcileEffect('occurred')).toBe(true)
    expect(isReconcileEffect('unknown')).toBe(true)
    expect(isReconcileEffect('maybe')).toBe(false)
  })

  it('explains the reasons in operator language', () => {
    expect(reasonText('crash_window')).toContain('terminal event')
    expect(reasonText('failed_uncertain')).toContain('execution boundary')
    expect(reasonText('something-new')).toBe('something-new')
  })
})

describe('calendar connections (§8.3)', () => {
  it('lists the connections without ever round-tripping credentials', async () => {
    const calls = stubFetch(() => ({ body: { calendars: [{ id: 'c1', name: 'iCloud', has_password: true }] } }))
    const page = await workCalendars()
    expect(calls[0].url).toBe(`${KERNEL_API}/v1/dashboard/calendars`)
    expect(page.calendars[0].has_password).toBe(true)
  })

  it('creates, patches (write-only password) and deletes a connection', async () => {
    const calls = stubFetch(() => ({ status: 201, body: { calendar: { id: 'c1' } } }))
    await createWorkCalendar({ name: 'iCloud', provider: 'caldav', url: 'https://caldav.example.com/', password: 'secret' })
    expect(calls[0].url).toBe(`${KERNEL_API}/v1/dashboard/calendars`)
    expect(calls[0].init?.method).toBe('POST')
    expect(JSON.parse(String(calls[0].init?.body))).toMatchObject({ provider: 'caldav', password: 'secret' })

    await updateWorkCalendar('c1', { enabled: false })
    expect(calls[1].url).toBe(`${KERNEL_API}/v1/dashboard/calendars/c1`)
    expect(calls[1].init?.method).toBe('PATCH')
    expect(JSON.parse(String(calls[1].init?.body))).toEqual({ enabled: false })

    await deleteWorkCalendar('c1')
    expect(calls[2].url).toBe(`${KERNEL_API}/v1/dashboard/calendars/c1`)
    expect(calls[2].init?.method).toBe('DELETE')
  })

  it('tests a connection pre-save under the sentinel id with the draft body', async () => {
    const calls = stubFetch(() => ({ body: { ok: true, message: 'found 3 events', sample: 3 } }))
    const result = await testWorkCalendar(CALENDAR_PRE_SAVE_ID, { name: 'New', provider: 'ics', url: 'https://cal.example.com/secret.ics' })
    expect(calls[0].url).toBe(`${KERNEL_API}/v1/dashboard/calendars/new/test`)
    expect(calls[0].init?.method).toBe('POST')
    expect(result).toEqual({ ok: true, message: 'found 3 events', sample: 3 })

    await testWorkCalendar('c1')
    expect(calls[1].url).toBe(`${KERNEL_API}/v1/dashboard/calendars/c1/test`)
    expect(calls[1].init?.body).toBeUndefined()
  })

  it('syncs on demand and returns the refreshed row', async () => {
    const calls = stubFetch(() => ({ body: { calendar: { id: 'c1', last_sync_at: '2026-12-02T08:00:00Z', last_sync_error: null } } }))
    const res = await syncWorkCalendar('c1')
    expect(calls[0].url).toBe(`${KERNEL_API}/v1/dashboard/calendars/c1/sync`)
    expect(calls[0].init?.method).toBe('POST')
    expect(res.calendar.last_sync_at).toBe('2026-12-02T08:00:00Z')
  })
})
