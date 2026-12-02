// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import TaskCard from './TaskCard'
import { I18nProvider } from '../i18n'
import type { WorkTask } from '../kernelApi'
import { updateWorkTask, workTask, workTaskEvents } from '../kernelApi'
import { workspaceApi } from '../workspaceApi'

// TaskCard (ТЗ §12.3): quick ops patch inline — no edit page. The expanded
// card (TaskDetail) saves the deadline + deadline_type from its editor.

vi.mock('../kernelApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../kernelApi')>()
  return {
    ...actual,
    updateWorkTask: vi.fn(async () => ({ task: {} })),
    workTask: vi.fn(async () => ({ task: {}, participants: [], dependencies: [] })),
    workTaskEvents: vi.fn(async () => ({ events: [] })),
    workTasks: vi.fn(async () => ({ tasks: [], total: 0 })),
    deleteWorkTask: vi.fn(async () => ({ deleted: true })),
  }
})

vi.mock('../workspaceApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../workspaceApi')>()
  return {
    ...actual,
    workspaceApi: {
      ...actual.workspaceApi,
      listUsers: vi.fn(async () => ({ users: [{ id: 'u1', name: 'Me Me', email: '', role: 'user' }] })),
    },
  }
})

function makeTask(patch: Partial<WorkTask> = {}): WorkTask {
  return {
    id: 'task-1',
    title: 'Разобрать производительность базы знаний',
    description: '',
    intent: '',
    status: 'ready',
    priority: 'high',
    owner_id: 'u1',
    owner_name: 'Me Me',
    created_by: 'u1',
    deadline: '2026-12-05T18:00:00Z',
    deadline_type: 'target',
    scheduled_start: null,
    scheduled_end: null,
    estimated_minutes: 90,
    actual_minutes: null,
    project_id: '',
    saga_id: '',
    parent_task_id: '',
    tags: ['perf'],
    context_refs: [],
    source_refs: [],
    expectation: null,
    delegation: null,
    sort: 0,
    created_at: '2026-12-01T10:00:00Z',
    updated_at: '2026-12-01T10:00:00Z',
    completed_at: null,
    ...patch,
  }
}

let root: Root
let container: HTMLElement

async function settle() {
  for (let i = 0; i < 5; i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })
  }
}

async function mountCard(task: WorkTask) {
  vi.mocked(workTask).mockResolvedValue({ task, participants: [], dependencies: [] })
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root.render(
      <I18nProvider>
        <TaskCard task={task} projects={[{ id: 'p1', name: 'Knowledge' }]} today="2026-12-02" onUpdated={() => {}} onDeleted={() => {}} />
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

async function typeInto(input: HTMLInputElement, value: string) {
  const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
  await act(async () => {
    setValue.call(input, value)
    input.dispatchEvent(new Event('input', { bubbles: true }))
    input.dispatchEvent(new Event('change', { bubbles: true }))
  })
  await settle()
}

beforeAll(() => {
  class ResizeObserverStub { observe() {} unobserve() {} disconnect() {} }
  ;(window as unknown as { ResizeObserver: unknown }).ResizeObserver = ResizeObserverStub
  // Pin the UI culture: DateInput formats follow the locale (en → DD/MM/YYYY).
  localStorage.setItem('temporality_locale', 'en')
})

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
  vi.mocked(updateWorkTask).mockClear()
  vi.mocked(workTaskEvents).mockClear()
})

describe('TaskCard quick ops', () => {
  // The quick ops live behind the row's «⋯» menu (TaskMenu): open it first.
  async function openMenu() {
    const trigger = container.querySelector('[data-testid="task-menu-task-1"]') as HTMLButtonElement
    expect(trigger).toBeTruthy()
    await act(async () => { trigger.click() })
    await settle()
    const body = container.querySelector('[data-testid="task-menu-body-task-1"]') as HTMLElement
    expect(body).toBeTruthy()
    return body
  }

  it('the title button sheds the browser button chrome (no grey box around the row title)', async () => {
    await mountCard(makeTask())
    const titleButton = [...container.querySelectorAll<HTMLButtonElement>('button')]
      .find((b) => b.getAttribute('title')?.match(/card|карточк/i))!
    expect(titleButton).toBeTruthy()
    // rowTitleStyle is element-agnostic: on a <button> it must reset the chrome,
    // otherwise the UA default background/border/font leak through.
    expect(titleButton.style.backgroundColor).toBe('transparent')
    expect(titleButton.style.borderStyle).toBe('none')
    expect(titleButton.style.padding).toBe('0px')
    // `font: inherit` — the title uses the row's font, not the UA button font
    // (jsdom keeps the shorthand verbatim; the browser resolves it).
    expect(titleButton.style.font).toContain('inherit')
    expect(titleButton.textContent).toContain('Разобрать производительность базы знаний')
  })

  it('sends a PATCH on a quick status change', async () => {
    await mountCard(makeTask())
    const body = await openMenu()
    const statusSelect = body.querySelectorAll('select')[0]
    expect(statusSelect).toBeTruthy()
    await setSelect(statusSelect, 'done')

    expect(vi.mocked(updateWorkTask)).toHaveBeenCalledWith('task-1', { status: 'done' })
  })

  it('sends a PATCH on a quick priority change', async () => {
    await mountCard(makeTask())
    const body = await openMenu()
    const prioritySelect = body.querySelectorAll('select')[1]
    await setSelect(prioritySelect, 'low')

    expect(vi.mocked(updateWorkTask)).toHaveBeenCalledWith('task-1', { priority: 'low' })
  })
})

describe('TaskCard expanded editor', () => {
  it('saves the deadline and deadline_type', async () => {
    await mountCard(makeTask())

    // Expand by clicking the title row.
    const titleButton = [...container.querySelectorAll('button')]
      .find((b) => (b.textContent ?? '').includes('Разобрать производительность'))!
    await act(async () => { titleButton.click() })
    await settle()

    const detail = container.querySelector('[data-testid="task-detail"]') as HTMLElement
    expect(detail).toBeTruthy()
    expect(vi.mocked(workTask)).toHaveBeenCalledWith('task-1')

    // The locale-aware DateInput (a text field following the UI locale — jsdom's
    // default is en, so DD/MM/YYYY), not the browser-locale <input type="date">.
    const dateInput = detail.querySelector('[data-testid="detail-deadline"]') as HTMLInputElement
    expect(dateInput.tagName).toBe('INPUT')
    expect(dateInput.getAttribute('placeholder')).toBe('DD/MM/YYYY')
    // en is month-first: 12/10/2026 → 10 December.
    await typeInto(dateInput, '12/10/2026')
    const deadlineTypeSelect = detail.querySelectorAll('select')[0]
    await setSelect(deadlineTypeSelect, 'hard')

    const save = [...detail.querySelectorAll('button')].find((b) => b.textContent?.trim() === 'Save')!
    expect(save).toBeTruthy()
    await act(async () => { save.click() })
    await settle()

    expect(vi.mocked(updateWorkTask)).toHaveBeenCalledWith('task-1', expect.objectContaining({
      deadline: '2026-12-10T18:00:00Z',
      deadline_type: 'hard',
    }))
  })

  it('renders the change history newest first', async () => {
    vi.mocked(workTaskEvents).mockResolvedValue({
      events: [
        { id: 'e1', kind: 'task.created', actor: 'u1', payload: null, created_at: '2026-12-01T10:00:00Z' },
        { id: 'e2', kind: 'task.status_changed', actor: 'u1', payload: { to: 'ready' }, created_at: '2026-12-01T12:00:00Z' },
      ],
    })
    await mountCard(makeTask())
    const titleButton = [...container.querySelectorAll('button')]
      .find((b) => (b.textContent ?? '').includes('Разобрать производительность'))!
    await act(async () => { titleButton.click() })
    await settle()

    const detail = container.querySelector('[data-testid="task-detail"]') as HTMLElement
    const text = detail.textContent ?? ''
    expect(text).toContain('task.status_changed')
    expect(text).toContain('task.created')
    expect(text.indexOf('task.status_changed')).toBeLessThan(text.indexOf('task.created'))
  })
})
