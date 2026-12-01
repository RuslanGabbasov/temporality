// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import Triggers from './Triggers'
import { I18nProvider } from './i18n'
import { observationApi, type ObservationEvent } from './observationApi'
import { workspaceApi } from './workspaceApi'

vi.mock('./orgUnits', () => ({
  useOrgUnits: () => ({ units: [], flat: [], byId: new Map(), isAdmin: false }),
  OrgBadge: () => null,
  OrgUnitSelect: () => null,
}))
vi.mock('./workspaceApi', () => ({
  workspaceApi: {
    listTriggers: vi.fn(async () => ({ triggers: ['webhook', 'event', 'schedule'].map((type) => ({
      id: type, name: `${type} configuration`, type, project_id: 'p', enabled: true, config: {},
    })) })),
    listAllAgents: async () => ({ agents: [] }),
    listExecutionIdentities: async () => ({ identities: [] }),
    listProjects: async () => ({ projects: [] }),
  },
}))
vi.mock('./observationApi', () => ({ observationApi: { events: vi.fn() } }))

function outcome(source: string, type = 'trigger.accepted', id = source): ObservationEvent {
  return {
    schema: 'temporality.event/1', event_id: id, occurred_at: '2026-12-01T09:00:00Z', received_at: '2026-12-01T09:00:00Z',
    source: { id: 'kernel', integration: 'temporality-agent-kernel' },
    context: { project: 'p', run: `run-${id}` }, type,
    data: { source, trigger_name: `${id} outcome`, ...(type === 'trigger.rejected' ? { reason: 'Permission denied' } : {}) },
  }
}

beforeEach(() => { vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true) })

afterEach(() => {
  localStorage.clear()
  vi.clearAllMocks()
  vi.unstubAllGlobals()
})

it('filters only history by source before limiting rows, and preserves outcome links and reasons', async () => {
  localStorage.setItem('temporality_locale', 'en')
  vi.mocked(observationApi.events).mockResolvedValue({ events: [
    { ...outcome('webhook', 'trigger.duplicate', 'duplicate'), data: { source: 'webhook', trigger_name: 'duplicate outcome', run_id: 'original-run' } },
    ...Array.from({ length: 21 }, (_, i) => outcome('webhook', 'trigger.accepted', `hook-${i}`)),
    outcome('event'), outcome('schedule'), outcome('schedule', 'trigger.rejected', 'denied'),
  ], count: 25 })
  const container = document.createElement('div')
  document.body.appendChild(container)
  const root = createRoot(container)
  try {
    await act(async () => { root.render(<I18nProvider><Triggers project="p" /></I18nProvider>) })
    const select = container.querySelector<HTMLSelectElement>('#trigger-history-source')!
    const history = container.querySelector('section[aria-label="Trigger history"]')!
    const choose = async (value: string) => {
      await act(async () => { select.value = value; select.dispatchEvent(new Event('change', { bubbles: true })) })
      expect(container.querySelectorAll('[role="switch"][id^="toggle-"]')).toHaveLength(3)
    }
    expect(history.querySelectorAll('a')).toHaveLength(20)
    await choose('event')
    expect(history.textContent).toContain('event outcome')
    expect(history.textContent).not.toContain('hook-0 outcome')
    expect(history.querySelector('a')?.getAttribute('href')).toBe('/agents?project=p&run=run-event')
    await choose('schedule')
    expect(history.textContent).toContain('schedule outcome')
    expect(history.textContent).toContain('Permission denied')
    expect(history.querySelectorAll('a')).toHaveLength(1)
    expect(history.querySelector('a')?.getAttribute('href')).toBe('/agents?project=p&run=run-schedule')
    await choose('webhook')
    expect(history.querySelectorAll('a')).toHaveLength(20)
    expect(history.querySelector('a')?.getAttribute('href')).toBe('/agents?project=p&run=original-run')
    expect(history.textContent).not.toContain('schedule outcome')
    await choose('')
    expect(history.querySelectorAll('a')).toHaveLength(20)
    expect(observationApi.events).toHaveBeenCalledTimes(1)
  } finally {
    act(() => root.unmount())
    container.remove()
  }
})

it('shows history for a schedule-only project and an empty result for a different source', async () => {
  localStorage.setItem('temporality_locale', 'en')
  vi.mocked(workspaceApi.listTriggers).mockResolvedValueOnce({ triggers: [{
    id: 'schedule', name: 'Scheduled report', type: 'schedule', project_id: 'p', enabled: true,
    config: {}, agent_id: '', created_at: '', updated_at: '',
  }] })
  vi.mocked(observationApi.events).mockResolvedValue({ events: [outcome('schedule')], count: 1 })
  const container = document.createElement('div')
  document.body.appendChild(container)
  const root = createRoot(container)
  try {
    await act(async () => { root.render(<I18nProvider><Triggers project="p" /></I18nProvider>) })
    expect(container.textContent).toContain('Trigger history')
    const select = container.querySelector<HTMLSelectElement>('#trigger-history-source')!
    await act(async () => { select.value = 'event'; select.dispatchEvent(new Event('change', { bubbles: true })) })
    expect(container.textContent).toContain('No matching trigger outcomes')
    expect(container.textContent).toContain('Scheduled report')
    expect(container.querySelector('a[href*="run="]')).toBeNull()
  } finally {
    act(() => root.unmount())
    container.remove()
  }
})
