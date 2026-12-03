// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import TaskCard from './TaskCard'
import { I18nProvider } from '../i18n'
import type { WorkTask } from '../kernelApi'
import { listSagas, updateWorkTask, addWorkTaskDependency, removeWorkTaskDependency, workTask, workTaskEvents, workTasks, type WorkTaskDependency } from '../kernelApi'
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
    addWorkTaskDependency: vi.fn(async () => ({ dependency: {} })),
    removeWorkTaskDependency: vi.fn(async () => ({ removed: true })),
    listSagas: vi.fn(async (project: string) => ({ project, sagas: [{ saga_id: 'saga-intake-1', title: 'Intake Refactoring', goal: 'убрать дубли' }] })),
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

async function mountCard(task: WorkTask, dependencies: WorkTaskDependency[] = []) {
  vi.mocked(workTask).mockResolvedValue({ task, participants: [], dependencies })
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
  // React 19 + createRoot outside a testing-library setup: without this flag
  // every popover/async update spams an act(...) warning.
  ;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT: boolean }).IS_REACT_ACT_ENVIRONMENT = true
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
    // The deadline type is the icon menu at the left of the date (same
    // pattern as the dependency kinds): open it, pick «капец всему».
    await act(async () => { (detail.querySelector('[data-testid="detail-deadline-kind"]') as HTMLButtonElement).click() })
    await settle()
    await act(async () => { (detail.querySelector('[data-testid="detail-deadline-kind-hard"]') as HTMLButtonElement).click() })
    await settle()

    const save = [...detail.querySelectorAll('button')].find((b) => b.textContent?.trim() === 'Save')!
    expect(save).toBeTruthy()
    await act(async () => { save.click() })
    await settle()

    expect(vi.mocked(updateWorkTask)).toHaveBeenCalledWith('task-1', expect.objectContaining({
      deadline: '2026-12-10T18:00:00Z',
      deadline_type: 'hard',
    }))
  })

  it('renders the change history localized, folded until the toggle opens it', async () => {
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
    // The history lives inside the «Дополнительно» drawer now — open it first.
    const more = detail.querySelector('[data-testid="task-form-more"]') as HTMLButtonElement
    expect(more).toBeTruthy()
    await act(async () => { more.click() })
    await settle()
    // Folded by default: the audit trail never leaks raw kinds into the card.
    const toggle = detail.querySelector('[data-testid="task-history-toggle"]') as HTMLButtonElement
    expect(toggle).toBeTruthy()
    expect(toggle.getAttribute('aria-expanded')).toBe('false')
    const folded = detail.textContent ?? ''
    expect(folded).not.toContain('task.status_changed')
    expect(folded).not.toContain('task.created')

    await act(async () => { toggle.click() })
    await settle()

    const text = detail.textContent ?? ''
    // Localized labels — raw kinds and JSON payloads stay out of the screen.
    expect(text).not.toContain('task.status_changed')
    expect(text).not.toContain('task.created')
    expect(text).toContain('Status')
    expect(text).toContain('Created')
    expect(text.indexOf('Status')).toBeLessThan(text.indexOf('Created'))
  })
})

describe('TaskDetail compact layout', () => {
  async function openDetail(task: WorkTask = makeTask({ project_id: 'p1', saga_id: 'saga-intake-1' })) {
    await mountCard(task)
    const titleButton = [...container.querySelectorAll('button')]
      .find((b) => (b.textContent ?? '').includes(task.title))!
    await act(async () => { titleButton.click() })
    await settle()
    return container.querySelector('[data-testid="task-detail"]') as HTMLElement
  }

  it('the field tiles (Срок with the estimate / Теги) share one row; Участники and Контекст share the next', async () => {
    const detail = await openDetail()
    const fields = detail.querySelector('[data-testid="task-form-fields"]') as HTMLElement
    const tiles = [...fields.children].map((d) => d.textContent ?? '')
    expect(tiles.length).toBe(2)
    expect(tiles[0]).toContain('Deadline')
    // The estimate lives inside the Срок tile now.
    expect(tiles[0]).toContain('Estimate')
    expect(tiles[0]).toContain('1:30')
    expect(tiles[1]).toContain('Tags')
    const context = detail.querySelector('[data-testid="task-form-context"]') as HTMLElement
    const cards = [...context.children].map((d) => d.textContent ?? '')
    expect(cards.length).toBe(2)
    expect(cards[0]).toContain('Participants')
    expect(cards[1]).toContain('Context')
    // The project select moved into Контекст (проект + сага).
    expect(context.querySelector('[data-testid="detail-project"]')).toBeTruthy()
  })

  it('the estimate shows a «≈ h:mm» preview next to the minutes', async () => {
    const detail = await openDetail(makeTask({ estimated_minutes: 90, project_id: 'p1' }))
    expect(detail.textContent).toContain('≈ 1:30')
  })

  it('the saga field is a combobox showing the saga title for a bound id, and picks by title', async () => {
    const detail = await openDetail()
    const saga = detail.querySelector('[data-testid="detail-saga"]') as HTMLInputElement
    expect(saga.getAttribute('role')).toBe('combobox')
    // Not loaded until focus: the raw id is what is shown first.
    expect(saga.value).toBe('saga-intake-1')
    await act(async () => { saga.dispatchEvent(new FocusEvent('focusin', { bubbles: true })) })
    await settle()
    expect(listSagas).toHaveBeenCalledWith('p1')
    expect(saga.value).toBe('Intake Refactoring')
    expect(saga.getAttribute('title')).toBe('saga-intake-1')

    // A pick goes through the same save as the rest of the draft.
    const option = detail.querySelector('[data-testid="detail-saga-option"]') as HTMLButtonElement
    await act(async () => { option.click() })
    await settle()
    const save = [...detail.querySelectorAll('button')].find((b) => b.textContent?.trim() === 'Save')!
    await act(async () => { save.click() })
    await settle()
    expect(vi.mocked(updateWorkTask)).toHaveBeenCalledWith('task-1', expect.objectContaining({ project_id: 'p1', saga_id: 'saga-intake-1' }))
  })

  it('the deadline field has a calendar button that opens the platform picker', async () => {
    const detail = await openDetail()
    const button = detail.querySelector('[data-testid="detail-deadline-picker"]') as HTMLButtonElement
    expect(button).toBeTruthy()
    expect(button.getAttribute('title')).toBe('Pick from the calendar')
  })

  it('the dependency table shows the kind icon per row and adds from the bottom row', async () => {
    vi.mocked(workTasks).mockResolvedValue({ tasks: [makeTask({ id: 'task-3', title: 'Третья' })], total: 1 })
    await mountCard(makeTask(), [{ linked_task_id: 'task-2', kind: 'blocks', linked_title: 'Другая задача' }])
    const titleButton = [...container.querySelectorAll('button')]
      .find((b) => (b.textContent ?? '').includes('Разобрать производительность'))!
    await act(async () => { titleButton.click() })
    await settle()
    const detail = container.querySelector('[data-testid="task-detail"]') as HTMLElement
    const more = detail.querySelector('[data-testid="task-form-more"]') as HTMLButtonElement
    await act(async () => { more.click() })
    await settle()

    // The existing link is one borderless row with the kind icon on the left.
    const rows = [...detail.querySelectorAll('[data-testid="dep-row"]')]
    expect(rows).toHaveLength(1)
    expect(rows[0].textContent).toContain('Другая задача')
    const kindButton = rows[0].querySelector('[data-testid="dep-kind-task-2"]') as HTMLButtonElement
    expect(kindButton.getAttribute('title')).toBe('blocks')

    // The icon opens the kind menu; picking another kind rewrites the link.
    await act(async () => { kindButton.click() })
    await settle()
    const related = detail.querySelector('[data-testid="dep-kind-task-2-related"]') as HTMLButtonElement
    expect(related).toBeTruthy()
    await act(async () => { related.click() })
    await settle()
    expect(vi.mocked(removeWorkTaskDependency)).toHaveBeenCalledWith('task-1', 'task-2', 'blocks')
    expect(vi.mocked(addWorkTaskDependency)).toHaveBeenCalledWith('task-1', { linked_task_id: 'task-2', kind: 'related' })

    // The bottom row stays on its placeholder: picking a task adds the link
    // and the select is immediately ready for the next one.
    const addSelect = [...detail.querySelectorAll('select')]
      .find((s) => s.options[0]?.text === 'add a dependency…') as HTMLSelectElement
    expect(addSelect).toBeTruthy()
    await setSelect(addSelect, 'task-3')
    expect(vi.mocked(addWorkTaskDependency)).toHaveBeenCalledWith('task-1', { linked_task_id: 'task-3', kind: 'depends_on' })
    expect(addSelect.value).toBe('')
  })
})
