import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { teamosApi, type TeamGoal } from './teamosApi'
import { ApiError } from './workspaceApi'

// teamosApi rides the same /kernel-api proxy and bearer token as every other
// kernel route (see workspaceApi.test.ts for the sibling stub pattern).
const BASE = '/kernel-api'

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
    getItem: (key: string) => (key === 'temporality_token' ? 'admin-token' : null),
    setItem: () => {},
    removeItem: () => {},
  })
})

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('teamosApi workspaces', () => {
  it('lists workspaces with the bearer token', async () => {
    const calls = stubFetch(() => ({
      body: { workspaces: [{ id: 'ws-1', name: 'Release', created_at: '2026-12-01T09:00:00Z', updated_at: '2026-12-01T09:00:00Z' }] },
    }))
    const page = await teamosApi.listWorkspaces()
    expect(calls[0].url).toBe(`${BASE}/v1/desktop/workspaces`)
    expect((calls[0].init?.headers as Record<string, string>).Authorization).toBe('Bearer admin-token')
    expect(page.workspaces[0].name).toBe('Release')
  })

  it('creates a workspace via POST with the body verbatim', async () => {
    const calls = stubFetch(() => ({ body: { workspace_id: 'ws-2', name: 'Ops' } }))
    const res = await teamosApi.createWorkspace({ name: 'Ops', description: 'day-to-day' })
    expect(calls[0].init?.method).toBe('POST')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({ name: 'Ops', description: 'day-to-day' })
    expect(res.workspace_id).toBe('ws-2')
  })

  it('archives a workspace via PATCH', async () => {
    const calls = stubFetch(() => ({ body: { workspace_id: 'ws-1', archived: true } }))
    await teamosApi.updateWorkspace('ws-1', { archived: true })
    expect(calls[0].url).toBe(`${BASE}/v1/desktop/workspaces/ws-1`)
    expect(calls[0].init?.method).toBe('PATCH')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({ archived: true })
  })

  it('removes a member via DELETE', async () => {
    const calls = stubFetch(() => ({ body: { removed: true } }))
    await teamosApi.removeMember('ws-1', 'ruslan')
    expect(calls[0].url).toBe(`${BASE}/v1/desktop/workspaces/ws-1/members/ruslan`)
    expect(calls[0].init?.method).toBe('DELETE')
  })
})

describe('teamosApi goals', () => {
  const goal: TeamGoal = {
    id: 'g-1', workspace_id: 'ws-1', title: 'Ship v2', status: 'draft',
    updated_at: '2026-12-01T09:00:00Z',
  }

  it('creates a goal with criteria and progress kind', async () => {
    const calls = stubFetch(() => ({ status: 201, body: { goal } }))
    const res = await teamosApi.createGoal({
      workspace_id: 'ws-1', title: 'Ship v2', progress_kind: 'criteria',
      criteria: [{ title: 'tests green', kind: 'checkbox', done: false, weight: 2 }],
    })
    expect(calls[0].url).toBe(`${BASE}/v1/desktop/goals`)
    expect(calls[0].init?.method).toBe('POST')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      workspace_id: 'ws-1', title: 'Ship v2', progress_kind: 'criteria',
      criteria: [{ title: 'tests green', kind: 'checkbox', done: false, weight: 2 }],
    })
    expect(res.goal.id).toBe('g-1')
  })

  it('lists goals with filters as query params', async () => {
    const calls = stubFetch(() => ({ body: { goals: [goal] } }))
    await teamosApi.listGoals('ws-1', { status: 'active', include_archived: true })
    expect(calls[0].url).toBe(`${BASE}/v1/desktop/goals?workspace_id=ws-1&status=active&include_archived=true`)
    expect(calls[0].init?.method).toBeUndefined()
  })

  it('drives the status machine via POST /status', async () => {
    const calls = stubFetch(() => ({ body: { goal: { ...goal, status: 'active' } } }))
    await teamosApi.setGoalStatus('g-1', 'active')
    expect(calls[0].url).toBe(`${BASE}/v1/desktop/goals/g-1/status`)
    expect(calls[0].init?.method).toBe('POST')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({ status: 'active' })
  })

  it('surfaces the 422 validation text as ApiError', async () => {
    stubFetch(() => ({ status: 422, body: { error: 'invalid transition draft -> achieved' } }))
    const err = await teamosApi.setGoalStatus('g-1', 'achieved').then(
      () => null,
      (e: unknown) => e,
    )
    expect(err).toBeInstanceOf(ApiError)
    expect((err as ApiError).status).toBe(422)
    expect((err as ApiError).message).toBe('invalid transition draft -> achieved')
  })

  it('archives a goal via DELETE', async () => {
    const calls = stubFetch(() => ({ body: { archived: true } }))
    await teamosApi.archiveGoal('g-1')
    expect(calls[0].url).toBe(`${BASE}/v1/desktop/goals/g-1`)
    expect(calls[0].init?.method).toBe('DELETE')
  })

  it('pages history with the cursor', async () => {
    const calls = stubFetch(() => ({ body: { items: [], next_cursor: 'c2', has_more: true } }))
    const page = await teamosApi.goalHistory('g-1', { cursor: 'c1', limit: 20 })
    expect(calls[0].url).toBe(`${BASE}/v1/desktop/goals/g-1/history?cursor=c1&limit=20`)
    expect(page.next_cursor).toBe('c2')
    expect(page.has_more).toBe(true)
  })
})

describe('teamosApi stages and discussions', () => {
  it('reorders stages with stage_ids', async () => {
    const calls = stubFetch(() => ({ body: { stages: [] } }))
    await teamosApi.reorderStages('ws-1', ['s-2', 's-1'])
    expect(calls[0].url).toBe(`${BASE}/v1/desktop/workspaces/ws-1/stages/reorder`)
    expect(calls[0].init?.method).toBe('POST')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({ stage_ids: ['s-2', 's-1'] })
  })

  it('transitions a stage via POST /transition', async () => {
    const calls = stubFetch(() => ({ body: { stage: {} } }))
    await teamosApi.transitionStage('s-1', 'active')
    expect(calls[0].url).toBe(`${BASE}/v1/desktop/stages/s-1/transition`)
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({ status: 'active' })
  })

  it('sends a message with author_kind', async () => {
    const calls = stubFetch(() => ({ body: { message: { id: 7, body: 'ping' } } }))
    await teamosApi.sendMessage('d-1', { body: 'ping', author_kind: 'human' })
    expect(calls[0].url).toBe(`${BASE}/v1/desktop/discussions/d-1/messages`)
    expect(calls[0].init?.method).toBe('POST')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({ body: 'ping', author_kind: 'human' })
  })

  it('closes and reopens via the dedicated POSTs', async () => {
    const calls = stubFetch(() => ({ body: { discussion: {} } }))
    await teamosApi.closeDiscussion('d-1')
    await teamosApi.reopenDiscussion('d-1')
    expect(calls[0].url).toBe(`${BASE}/v1/desktop/discussions/d-1/close`)
    expect(calls[0].init?.method).toBe('POST')
    expect(calls[1].url).toBe(`${BASE}/v1/desktop/discussions/d-1/reopen`)
  })
})

describe('teamosApi activity, budgets, cost', () => {
  it('queries activity with scope and filters', async () => {
    const calls = stubFetch(() => ({ body: { items: [], has_more: false } }))
    await teamosApi.activity({ workspace_id: 'ws-1', kinds: 'goal.status,stage.transition', limit: 50 })
    expect(calls[0].url).toBe(`${BASE}/v1/desktop/activity?workspace_id=ws-1&kinds=goal.status%2Cstage.transition&limit=50`)
  })

  it('queries budgets by scope', async () => {
    const calls = stubFetch(() => ({ body: { budgets: [] } }))
    await teamosApi.listBudgets('goal', 'g-1')
    expect(calls[0].url).toBe(`${BASE}/v1/desktop/budgets?scope_kind=goal&scope_id=g-1`)
  })

  it('creates a budget with period and on_exceed', async () => {
    const calls = stubFetch(() => ({ body: { budget: {} } }))
    await teamosApi.createBudget({ scope_kind: 'workspace', scope_id: 'ws-1', limit_usd: 25, period_kind: 'month', warn_threshold_pct: 80, on_exceed: 'pause' })
    expect(calls[0].url).toBe(`${BASE}/v1/desktop/budgets`)
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      scope_kind: 'workspace', scope_id: 'ws-1', limit_usd: 25,
      period_kind: 'month', warn_threshold_pct: 80, on_exceed: 'pause',
    })
  })

  it('fetches the cost summary for a scope', async () => {
    const calls = stubFetch(() => ({
      body: {
        scope: 'workspace', scope_id: 'ws-1', workspace_id: 'ws-1', complete: false,
        note: 'no telemetry yet',
        spend: { total_cost_usd: 0, total_tokens: 0, prompt_tokens: 0, completion_tokens: 0, cached_tokens: 0, run_count: 0, model_calls: 0, elapsed_ms: 0, active_ms: 0 },
        budgets: [],
      },
    }))
    const summary = await teamosApi.costSummary('workspace', 'ws-1')
    expect(calls[0].url).toBe(`${BASE}/v1/desktop/cost/summary?scope=workspace&scope_id=ws-1`)
    expect(summary.complete).toBe(false)
    expect(summary.note).toBe('no telemetry yet')
  })

  it('fetches the task overview', async () => {
    const calls = stubFetch(() => ({ body: { schema: 'teamos.task_overview/1', task: { id: 't-1' } } }))
    const overview = await teamosApi.taskOverview('t-1')
    expect(calls[0].url).toBe(`${BASE}/v1/desktop/tasks/t-1/overview`)
    expect(overview.task.id).toBe('t-1')
  })
})
