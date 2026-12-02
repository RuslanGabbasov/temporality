// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import TaskList from './TaskList'
import { I18nProvider } from '../i18n'
import type { WorkTask } from '../kernelApi'
import { whoami, workProjects, workTasks, workTaskTags } from '../kernelApi'
import { workspaceApi } from '../workspaceApi'

// Задачи (§7.1/§7.6): the tag multi-select narrows the query with AND
// semantics (tag=a,b) and the «По участникам» mode groups rows under
// participant headers with the viewer's group first.

vi.mock('../kernelApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../kernelApi')>()
  return {
    ...actual,
    workTasks: vi.fn(async () => ({ tasks: [], total: 0 })),
    workProjects: vi.fn(async () => ({ projects: [] })),
    whoami: vi.fn(async () => ({ subject: 'u1', role: 'reader', projects: [], auth_enabled: false, user_id: 'u1' })),
    workTaskTags: vi.fn(async () => ({ tags: [{ tag: 'perf', count: 3 }, { tag: 'kb', count: 1 }] })),
    // Read by the expanded TaskDetail.
    workTask: vi.fn(async () => ({ task: {}, participants: [], dependencies: [] })),
    workTaskEvents: vi.fn(async () => ({ events: [] })),
  }
})

vi.mock('../workspaceApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../workspaceApi')>()
  return {
    ...actual,
    workspaceApi: {
      ...actual.workspaceApi,
      listUsers: vi.fn(async () => ({ users: [{ id: 'u1', name: 'Ann' }, { id: 'u2', name: 'Bob' }] })),
      artifactTags: vi.fn(async () => ({ tags: [{ tag: 'kb', count: 4 }] })),
    },
  }
})

function workTaskRow(id: string, ownerID: string, ownerName: string, patch: Partial<WorkTask> = {}): WorkTask {
  return {
    id, title: `Задача ${id}`, description: '', intent: '', status: 'ready', priority: 'medium',
    owner_id: ownerID, owner_name: ownerName, created_by: ownerID,
    deadline: null, deadline_type: 'none', scheduled_start: null, scheduled_end: null,
    estimated_minutes: null, actual_minutes: null, project_id: '', saga_id: '', parent_task_id: '',
    tags: [], context_refs: [], source_refs: [], expectation: null, delegation: null, sort: 0,
    created_at: '2026-12-01T10:00:00Z', updated_at: '2026-12-01T10:00:00Z', completed_at: null,
    ...patch,
  }
}

const rows = [
  workTaskRow('t1', 'u2', 'Bob'),
  workTaskRow('t2', 'u1', 'Ann'),
  workTaskRow('t3', 'u2', 'Bob'),
]

let root: Root
let container: HTMLElement

async function settle() {
  for (let i = 0; i < 5; i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })
  }
}

async function mountList(props: { expandTaskID?: string } = {}) {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root.render(
      <I18nProvider>
        <TaskList {...props} />
      </I18nProvider>,
    )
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

beforeAll(() => {
  class ResizeObserverStub { observe() {} unobserve() {} disconnect() {} }
  ;(window as unknown as { ResizeObserver: unknown }).ResizeObserver = ResizeObserverStub
  localStorage.setItem('temporality_locale', 'en')
})

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
  vi.mocked(workTasks).mockClear()
})

async function openFilters(): Promise<HTMLElement> {
  const toggle = container.querySelector('[data-testid="task-filters-toggle"]') as HTMLButtonElement
  expect(toggle).toBeTruthy()
  await act(async () => { toggle.click() })
  await settle()
  const body = container.querySelector('[data-testid="task-filters-body"]') as HTMLElement
  expect(body).toBeTruthy()
  return body
}

describe('tag filter', () => {
  it('narrows the query with AND semantics (tag=a,b)', async () => {
    await mountList()
    const body = await openFilters()
    const tagSelect = body.querySelector('select[data-testid="filter-tag-add"]') as HTMLSelectElement
    expect(tagSelect).toBeTruthy()
    await setSelect(tagSelect, 'perf')
    await setSelect(tagSelect, 'kb')

    expect(vi.mocked(workTasks)).toHaveBeenLastCalledWith(expect.objectContaining({ tag: 'perf,kb' }))

    // Removing one chip relaxes the conjunction. The popover stays open on
    // clicks inside it, so the chip is still in the body.
    const chip = body.querySelector('[data-testid="tag-filter-perf"]') as HTMLButtonElement
    expect(chip).toBeTruthy()
    await act(async () => { chip.click() })
    await settle()
    expect(vi.mocked(workTasks)).toHaveBeenLastCalledWith(expect.objectContaining({ tag: 'kb' }))
  })

  it('sends no tag param without a selection', async () => {
    await mountList()
    const call = vi.mocked(workTasks).mock.calls.at(-1)![0] as Record<string, unknown>
    expect(call.tag).toBeUndefined()
    expect(call.participant).toBeUndefined()
  })
})

describe('expanded card is not squeezed into the scroll box', () => {
  it('drops the body maxHeight while a card editor is open and restores it on collapse', async () => {
    vi.mocked(workTasks).mockResolvedValue({ tasks: rows, total: rows.length })
    await mountList()

    const body = () => container.querySelector('[data-testid="task-list-body"]') as HTMLElement
    expect(body().style.maxHeight).toBe('20rem')

    const titleButton = () => [...container.querySelectorAll('[data-testid="task-card"] button')]
      .find((b) => (b.textContent ?? '').includes('Задача t1')) as HTMLButtonElement
    await act(async () => { titleButton().click() })
    await settle()

    expect(container.querySelector('[data-testid="task-detail"]')).toBeTruthy()
    expect(body().style.maxHeight).toBe('none')
    expect(body().getAttribute('data-expanded')).toBe('true')

    // The «Collapse» action at the bottom of the editor closes it too.
    const collapse = [...container.querySelectorAll('[data-testid="task-detail"] button')]
      .find((b) => (b.textContent ?? '').trim() === 'Collapse card') as HTMLButtonElement
    expect(collapse).toBeTruthy()
    await act(async () => { collapse.click() })
    await settle()

    expect(container.querySelector('[data-testid="task-detail"]')).toBeNull()
    expect(body().style.maxHeight).toBe('20rem')
    expect(body().getAttribute('data-expanded')).toBeNull()
  })
})

describe('«По участникам» grouping', () => {
  it('groups rows under participant headers with the viewer group first', async () => {
    vi.mocked(workTasks).mockResolvedValue({ tasks: rows, total: rows.length })
    await mountList()
    await openFilters()

    await act(async () => { (container.querySelector('[data-testid="group-toggle"]') as HTMLButtonElement).click() })
    await settle()

    const group1 = container.querySelector('[data-testid="participant-group-u1"]')!
    const group2 = container.querySelector('[data-testid="participant-group-u2"]')!
    expect(group1).toBeTruthy()
    expect(group2).toBeTruthy()
    // The viewer's own group renders first («owner group first»).
    expect(group1.compareDocumentPosition(group2) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(group1.textContent).toContain('Ann')
    expect(group1.textContent).toContain('Задача t2')
    expect(group2.textContent).toContain('Задача t1')
    expect(group2.textContent).toContain('Задача t3')
    expect(group2.querySelectorAll('[data-testid="task-card"]').length).toBe(2)
  })
})

describe('completed tasks are folded', () => {
  const mixed = [
    workTaskRow('a', 'u1', 'Ann', { status: 'inbox' }),
    workTaskRow('b', 'u1', 'Ann', { status: 'in_progress' }),
    workTaskRow('c', 'u1', 'Ann', { status: 'ready', deadline: '2026-12-10T18:00:00Z' }),
    workTaskRow('d', 'u1', 'Ann', { status: 'ready', deadline: '2026-12-03T18:00:00Z' }),
    workTaskRow('e', 'u1', 'Ann', { status: 'done' }),
    workTaskRow('f', 'u1', 'Ann', { status: 'cancelled' }),
  ]
  const cardIDs = () => [...container.querySelectorAll('[data-testid="task-card"]')].map((c) => c.id)

  it('shows only active tasks sorted (status → deadline), completed behind «Показать завершённые»', async () => {
    vi.mocked(workTasks).mockResolvedValue({ tasks: mixed, total: mixed.length })
    await mountList()

    // The header reads «Задачи · N активных · M завершённых» while folded.
    const header = container.querySelector('[data-testid="task-list"] > div')!
    expect(header.textContent).toContain('4 active')
    expect(header.textContent).toContain('2 completed')

    // Actives first: in_progress, then ready by deadline, then the rest.
    expect(cardIDs()).toEqual(['task-b', 'task-d', 'task-c', 'task-a'])

    // Completed fold behind the expander; the header count stays.
    const toggle = container.querySelector('[data-testid="task-done-toggle"]') as HTMLButtonElement
    expect(toggle.textContent).toContain('Show completed (2)')
    await act(async () => { toggle.click() })
    await settle()
    expect(cardIDs()).toEqual(['task-b', 'task-d', 'task-c', 'task-a', 'task-e', 'task-f'])
    expect((container.querySelector('[data-testid="task-done-toggle"]') as HTMLButtonElement).textContent).toContain('Hide completed')
  })

  it('a deep link to a completed task unfolds the completed list', async () => {
    vi.mocked(workTasks).mockResolvedValue({ tasks: mixed, total: mixed.length })
    await mountList({ expandTaskID: 'e' })
    expect(container.querySelector('#task-e')).toBeTruthy()
  })

  it('a done-status filter shows completed rows directly — no dead empty list', async () => {
    vi.mocked(workTasks).mockImplementation(async (query) => {
      const q = (query ?? {}) as { status?: string }
      return q.status === 'done'
        ? { tasks: mixed.filter((t) => t.status === 'done'), total: 1 }
        : { tasks: mixed, total: mixed.length }
    })
    await mountList()
    await openFilters()
    await act(async () => { (container.querySelector('[data-testid="filter-status-done"]') as HTMLButtonElement).click() })
    await settle()

    expect(cardIDs()).toEqual(['task-e'])
    expect(container.querySelector('[data-testid="task-done-toggle"]')).toBeNull()
  })
})
