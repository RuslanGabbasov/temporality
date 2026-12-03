// @vitest-environment jsdom
import { act, useState } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import Delegate, { DelegateToggle } from './Delegate'
import { I18nProvider } from '../i18n'
import type { WorkTask } from '../kernelApi'
import { delegateAgent, delegateHuman, workTask } from '../kernelApi'
import { workspaceApi } from '../workspaceApi'

// Делегирование (§7.4): the human path calls delegate-human and shows the
// waiting state; the agent path calls delegate-agent and THEN startRun with
// the returned workspace_task_id — a failed start keeps the delegation and
// offers a «Запустить» retry.

vi.mock('../kernelApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../kernelApi')>()
  return {
    ...actual,
    delegateHuman: vi.fn(async () => ({ item: {}, task: {} })),
    delegateAgent: vi.fn(async () => ({ delegation: {}, workspace_task_id: '', project_id: '', agent_id: '' })),
    workTask: vi.fn(async () => ({ task: {}, participants: [], dependencies: [] })),
  }
})

vi.mock('../workspaceApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../workspaceApi')>()
  return {
    ...actual,
    workspaceApi: {
      ...actual.workspaceApi,
      listAllAgents: vi.fn(async () => ({ agents: [{ id: 'a1', name: 'Scout', description: '', model: '' }] })),
      startRun: vi.fn(async () => ({ run_id: 'r-1', task_id: 'wt-1', project: 'p1', status: 'running' })),
      listRuns: vi.fn(async () => ({ runs: [{ id: 'r-1', task_id: 'wt-1', project_id: 'p1', agent_id: 'a1', status: 'running' }] })),
    },
  }
})

function makeTask(patch: Partial<WorkTask> = {}): WorkTask {
  return {
    id: 'task-1', title: 'Разобрать отчёт', description: '', intent: '', status: 'ready', priority: 'high',
    owner_id: 'u1', owner_name: 'Ann', created_by: 'u1',
    deadline: '2026-12-05T18:00:00Z', deadline_type: 'target',
    scheduled_start: null, scheduled_end: null, estimated_minutes: 90, actual_minutes: null,
    project_id: '', saga_id: '', parent_task_id: '', tags: [], context_refs: [], source_refs: [],
    expectation: null, delegation: null, sort: 0,
    created_at: '2026-12-01T10:00:00Z', updated_at: '2026-12-01T10:00:00Z', completed_at: null,
    ...patch,
  }
}

const users = [{ id: 'u1', name: 'Ann' }, { id: 'u2', name: 'Bob' }]

function Harness({ initial, spy }: { initial: WorkTask; spy: (t: WorkTask) => void }) {
  const [task, setTask] = useState(initial)
  const [open, setOpen] = useState(false)
  return (
    <I18nProvider>
      {/* The toggle lives with the caller (the form footer) — the component
          itself is controlled. */}
      <DelegateToggle onClick={() => setOpen(true)} />
      <Delegate
        task={task}
        users={users}
        open={open}
        onOpenChange={setOpen}
        onUpdated={(next) => { setTask(next); spy(next) }}
      />
    </I18nProvider>
  )
}

let root: Root
let container: HTMLElement
const updatedSpy = vi.fn()

async function settle() {
  for (let i = 0; i < 5; i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })
  }
}

async function mountDelegate(initial = makeTask()) {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => { root.render(<Harness initial={initial} spy={updatedSpy} />) })
  await settle()
  await act(async () => {
    (container.querySelector('[data-testid="delegate-toggle"]') as HTMLButtonElement).click()
  })
  await settle()
}

async function setSelect(select: HTMLSelectElement, value: string) {
  const setValue = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value')!.set!
  await act(async () => {
    setValue.call(select, value)
    select.dispatchEvent(new Event('change', { bubbles: true }))
  })
  await settle()
}

async function typeInto(input: HTMLInputElement | HTMLTextAreaElement, value: string) {
  const proto = input instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype
  const setValue = Object.getOwnPropertyDescriptor(proto, 'value')!.set!
  await act(async () => {
    setValue.call(input, value)
    input.dispatchEvent(new Event('input', { bubbles: true }))
    input.dispatchEvent(new Event('change', { bubbles: true }))
  })
  await settle()
}

async function click(testid: string) {
  const el = container.querySelector(`[data-testid="${testid}"]`) as HTMLElement
  expect(el, testid).toBeTruthy()
  await act(async () => { el.click() })
  await settle()
}

beforeAll(() => {
  class ResizeObserverStub { observe() {} unobserve() {} disconnect() {} }
  ;(window as unknown as { ResizeObserver: unknown }).ResizeObserver = ResizeObserverStub
})

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
  updatedSpy.mockClear()
  vi.mocked(delegateHuman).mockClear()
  vi.mocked(delegateAgent).mockClear()
  vi.mocked(workspaceApi.startRun).mockClear()
  vi.mocked(workspaceApi.listRuns).mockClear()
  vi.mocked(workspaceApi.startRun).mockImplementation(async () => ({ run_id: 'r-1', task_id: 'wt-1', project: 'p1', status: 'running' }))
})

describe('delegate to a human', () => {
  it('picks a user, calls delegate-human and shows the waiting state', async () => {
    vi.mocked(delegateHuman).mockResolvedValue({
      item: { id: 'wi-1' } as never,
      task: makeTask({
        status: 'waiting',
        delegation: { kind: 'human', user_id: 'u2', name: 'Bob', status: 'pending', expected_result: 'отчёт в PDF', requested_at: '2026-12-02T10:00:00Z' },
        expectation: { expected_result: 'отчёт в PDF', expected_at: '2026-12-05T18:00:00Z' },
      }),
    })
    await mountDelegate()

    // The user picker is a single-pick autosuggest: type to narrow, click the
    // suggestion row.
    await typeInto(container.querySelector('[data-testid="delegate-human-user"]') as HTMLInputElement, 'Bob')
    await click('delegate-user-option')
    await typeInto(container.querySelector('[data-testid="delegate-human-result"]') as HTMLTextAreaElement, 'отчёт в PDF')
    await click('delegate-human-submit')

    expect(vi.mocked(delegateHuman)).toHaveBeenCalledWith('task-1', expect.objectContaining({
      user_id: 'u2',
      expected_result: 'отчёт в PDF',
    }))

    // Waiting state: the delegation chip + expectation facts are visible.
    const text = container.textContent ?? ''
    expect(text).toMatch(/(awaiting confirmation|ожидает подтверждения)/)
    expect(container.querySelector('[data-testid="delegate-expectation"]')!.textContent).toContain('отчёт в PDF')
    expect(updatedSpy).toHaveBeenCalled()
  })
})

describe('delegate to an agent', () => {
  it('calls delegate-agent and then startRun with the returned workspace_task_id', async () => {
    vi.mocked(delegateAgent).mockResolvedValue({
      delegation: { kind: 'agent', agent_id: 'a1', workspace_task_id: 'wt-1' },
      workspace_task_id: 'wt-1', project_id: 'p1', agent_id: 'a1',
    })
    await mountDelegate()

    // Switch to the agent path and pick the agent + mode.
    await act(async () => {
      const tab = [...container.querySelectorAll('button')].find((b) => b.textContent?.trim() === 'To an agent')!
      tab.click()
    })
    await settle()
    await setSelect(container.querySelector('[data-testid="delegate-agent-id"]') as HTMLSelectElement, 'a1')
    await setSelect(container.querySelector('[data-testid="delegate-agent-mode"]') as HTMLSelectElement, 'research')
    await click('delegate-agent-submit')

    expect(vi.mocked(delegateAgent)).toHaveBeenCalledWith('task-1', expect.objectContaining({
      agent_id: 'a1', mode: 'research',
    }))
    expect(vi.mocked(workspaceApi.startRun)).toHaveBeenCalledWith('wt-1', { agent_id: 'a1' })

    // Run progress lists the launched run with a status.
    const runs = container.querySelector('[data-testid="delegate-runs"]')!
    expect(runs.textContent).toContain('r-1')
    expect(runs.textContent).toContain('running')
  })

  it('shows the «Запустить» retry when startRun fails', async () => {
    vi.mocked(delegateAgent).mockResolvedValue({
      delegation: { kind: 'agent', agent_id: 'a1', workspace_task_id: 'wt-1' },
      workspace_task_id: 'wt-1', project_id: 'p1', agent_id: 'a1',
    })
    vi.mocked(workspaceApi.startRun).mockRejectedValueOnce(new Error('quota'))
    await mountDelegate()

    await act(async () => {
      const tab = [...container.querySelectorAll('button')].find((b) => b.textContent?.trim() === 'To an agent')!
      tab.click()
    })
    await settle()
    await setSelect(container.querySelector('[data-testid="delegate-agent-id"]') as HTMLSelectElement, 'a1')
    await click('delegate-agent-submit')

    // The delegation exists (delegateAgent ran) but the launch failed.
    expect(vi.mocked(delegateAgent)).toHaveBeenCalledTimes(1)
    expect(vi.mocked(workspaceApi.startRun)).toHaveBeenCalledTimes(1)
    expect(container.querySelector('[data-testid="delegate-start-retry"]')).toBeTruthy()

    // Retry launches again with the same workspace task.
    const retry = container.querySelector('[data-testid="delegate-start-retry"] button') as HTMLButtonElement
    await act(async () => { retry.click() })
    await settle()
    expect(vi.mocked(workspaceApi.startRun)).toHaveBeenCalledTimes(2)
    expect(vi.mocked(workspaceApi.startRun)).toHaveBeenLastCalledWith('wt-1', { agent_id: 'a1' })
  })
})
