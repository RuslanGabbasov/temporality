// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import TaskForm, { taskPatchOf, type TaskFormValues } from './TaskForm'
import { I18nProvider } from '../i18n'
import { addWorkTaskDependency, addWorkTaskParticipant, createWorkTask, removeWorkTaskDependency, updateWorkTask, workTask } from '../kernelApi'
import type { ParsedDraft } from './smartInput'

// The task card of creation («Создание задачи») per the product mock: the
// hero (big title + the markdown description), two field tiles (Срок и
// приоритет / Теги), the Участники (with the pinned Ответственный = owner_id;
// the participants add-row no longer offers the owner role) / Контекст pair,
// the «Дополнительно» drawer (range picker, expectation, dependencies), the
// «Что мы определили» provenance chips and the Очистить / Отмена / Добавить
// задачу footer.

vi.mock('../kernelApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../kernelApi')>()
  return {
    ...actual,
    createWorkTask: vi.fn(),
    updateWorkTask: vi.fn(),
    deleteWorkTask: vi.fn(),
    addWorkTaskParticipant: vi.fn(async () => ({ participant: {} })),
    workTask: vi.fn(async () => ({ task: {}, participants: [], dependencies: [] })),
    workTaskEvents: vi.fn(async () => ({ events: [] })),
    addWorkTaskDependency: vi.fn(async () => ({ dependency: {} })),
    removeWorkTaskDependency: vi.fn(async () => ({ removed: true })),
    whoami: vi.fn(async () => ({ subject: 'me', role: 'user', projects: [], auth_enabled: false, user_id: 'me-1' })),
  }
})
vi.mock('../workspaceApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../workspaceApi')>()
  return { ...actual, workspaceApi: { ...actual.workspaceApi, listUsers: vi.fn(async () => ({ users: [{ id: 'u2', name: 'Мария' }, { id: 'u3', name: 'Пётр' }] })), artifactTags: vi.fn(async () => ({ tags: [] })) } }
})

let root: Root
let container: HTMLElement

const SUGGESTIONS: ParsedDraft = {
  title: 'Изучить трейс супервайзером',
  tags: ['архитектура'],
  priority: null,
  project: 'Directum Workspace',
  minutes: 120,
  deadline: '2026-12-05T18:00:00Z',
  deadlineType: 'target',
  warnings: [],
}

async function settle() {
  for (let i = 0; i < 5; i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })
  }
}

const CREATE_INITIAL: Partial<TaskFormValues> = {
  title: SUGGESTIONS.title, tags: [...SUGGESTIONS.tags], estimated_minutes: SUGGESTIONS.minutes ?? 0,
  deadline: '2026-12-05', deadline_type: 'target', project_id: 'p1',
}

async function mountCreate(initial: Partial<TaskFormValues> = CREATE_INITIAL) {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root.render(
      <I18nProvider>
        <TaskForm
          mode="create"
          projects={[{ id: 'p1', name: 'Directum Workspace' }]}
          initial={initial}
          suggestions={SUGGESTIONS}
          onCreated={() => {}}
          onCancel={() => {}}
          onInbox={() => {}}
        />
      </I18nProvider>,
    )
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
  ;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT: boolean }).IS_REACT_ACT_ENVIRONMENT = true
})

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
  vi.mocked(createWorkTask).mockReset()
  vi.mocked(updateWorkTask).mockReset()
  vi.mocked(addWorkTaskParticipant).mockClear()
})

describe('TaskForm create card', () => {
  it('renders the mock structure: hero, two field tiles, participants+context pair, drawer and footer', async () => {
    await mountCreate()
    const form = container.querySelector('[data-testid="task-form"]') as HTMLElement
    expect(form).toBeTruthy()
    expect(form.textContent).toContain('Create task')

    // The hero: a big title input and the markdown description editor.
    expect(form.querySelector('[data-testid="task-form-title"]')).toBeTruthy()
    const description = form.querySelector('[data-testid="task-form-description"]') as HTMLElement
    expect(description).toBeTruthy()
    expect(description.querySelector('.mdxeditor')).toBeTruthy()

    // Two field tiles: Срок и приоритет (deadline + estimate + priority
    // inside) and Теги.
    const fields = form.querySelector('[data-testid="task-form-fields"]') as HTMLElement
    expect([...fields.children]).toHaveLength(2)
    expect(fields.textContent).toContain('Deadline')
    expect(fields.querySelector('[data-testid="detail-deadline"]')).toBeTruthy()
    expect(fields.querySelector('[data-testid="detail-estimate"]')).toBeTruthy()
    expect(fields.querySelector('[data-testid="detail-priority"]')).toBeTruthy()
    expect(fields.textContent).toContain('Tags')

    // Участники | Контекст (проект + сага) pair; the pinned Ответственный row
    // lives inside Участники (owner_id — the single source of truth).
    const context = form.querySelector('[data-testid="task-form-context"]') as HTMLElement
    expect([...context.children]).toHaveLength(2)
    expect(context.textContent).toContain('Participants')
    expect(context.textContent).toContain('Context')
    expect(context.querySelector('[data-testid="form-owner"]')).toBeTruthy()
    expect(context.querySelector('[data-testid="detail-project"]')).toBeTruthy()
    expect(context.querySelector('[data-testid="detail-saga"]')).toBeTruthy()

    // «Дополнительно» starts folded…
    const more = form.querySelector('[data-testid="task-form-more"]') as HTMLButtonElement
    expect(more.getAttribute('aria-expanded')).toBe('false')
    expect(form.querySelector('[data-testid="task-form-more-body"]')).toBeNull()

    // …and the footer carries the mock's actions.
    expect(form.querySelector('[data-testid="task-form-clear"]')).toBeTruthy()
    expect(form.querySelector('[data-testid="task-form-inbox"]')).toBeTruthy()
    const submit = form.querySelector('[data-testid="task-form-submit"]') as HTMLButtonElement
    expect(submit.textContent).toContain('Add task')
  })

  it('the estimate field reads what a human types and previews «≈ h:mm»', async () => {
    await mountCreate()
    const estimate = container.querySelector('[data-testid="detail-estimate"]') as HTMLInputElement
    expect(estimate.tagName).toBe('INPUT')
    expect(estimate.type).toBe('text') // not the spinner number input
    // initial 120 min renders the canonical human form + the quiet preview.
    expect(estimate.value).toBe('2ч')
    expect(container.textContent).toContain('≈ 2:00')

    await typeInto(estimate, '1ч 30м')
    expect(container.textContent).toContain('≈ 1:30')
  })

  it('the expectation block folds to one quiet line until asked for', async () => {
    await mountCreate()
    const more = container.querySelector('[data-testid="task-form-more"]') as HTMLButtonElement
    await act(async () => { more.click() })
    await settle()

    // Folded: a quiet line + «set one», no raw fields.
    expect(container.querySelector('[data-testid="expectation-add"]')).toBeTruthy()
    expect(container.querySelector('[data-testid="detail-expected-at"]')).toBeNull()

    await act(async () => { (container.querySelector('[data-testid="expectation-add"]') as HTMLButtonElement).click() })
    await settle()
    expect(container.querySelector('[data-testid="detail-expected-at"]')).toBeTruthy()
    expect(container.textContent).toContain('Waiting for')
    expect(container.textContent).toContain('Signal')
    expect(container.textContent).toContain('What blocks it')
  })

  it('the schedule is one range picker: two clicks lay out a range', async () => {
    await mountCreate()
    const more = container.querySelector('[data-testid="task-form-more"]') as HTMLButtonElement
    await act(async () => { more.click() })
    await settle()

    const trigger = container.querySelector('[data-testid="detail-schedule-range"]') as HTMLButtonElement
    expect(trigger).toBeTruthy()
    expect(trigger.textContent).toContain('pick a range')
    await act(async () => { trigger.click() })
    await settle()

    const panel = container.querySelector('[data-testid="detail-schedule-range-panel"]') as HTMLElement
    expect(panel).toBeTruthy()
    await act(async () => { (panel.querySelector('[data-testid="range-day-2026-12-05"]') as HTMLButtonElement).click() })
    await settle()
    // The start is set, the end stays open — the chip shows it.
    expect((container.querySelector('[data-testid="detail-schedule-range"]') as HTMLElement).textContent).toContain('Dec 5 09:00 – …')

    await act(async () => { (container.querySelector('[data-testid="range-day-2026-12-07"]') as HTMLButtonElement).click() })
    await settle()
    expect((container.querySelector('[data-testid="detail-schedule-range"]') as HTMLElement).textContent).toContain('Dec 5 09:00 – Dec 7 10:00')
  })

  it('shows «Что мы определили» chips and dropping one clears the field', async () => {
    await mountCreate()
    const sug = container.querySelector('[data-testid="task-form-suggestions"]') as HTMLElement
    expect(sug).toBeTruthy()
    expect(sug.textContent).toContain('What we figured out')
    expect(sug.textContent).toContain('Directum Workspace')

    const deadlineChip = sug.querySelector('[data-testid="chip-deadline"]') as HTMLElement
    expect(deadlineChip).toBeTruthy()
    const dateInput = container.querySelector('[data-testid="detail-deadline"]') as HTMLInputElement
    expect(dateInput.value).toBeTruthy()
    await act(async () => {
      (deadlineChip.querySelector('button') as HTMLButtonElement).click()
    })
    await settle()
    expect(container.querySelector('[data-testid="chip-deadline"]')).toBeNull()
    expect((container.querySelector('[data-testid="detail-deadline"]') as HTMLInputElement).value).toBe('')
  })

  it('«Добавить задачу» creates the task with the draft values', async () => {
    await mountCreate()
    vi.mocked(createWorkTask).mockResolvedValue({ task: { id: 't-new' } } as never)
    const submit = container.querySelector('[data-testid="task-form-submit"]') as HTMLButtonElement
    await act(async () => { submit.click() })
    await settle()
    expect(vi.mocked(createWorkTask)).toHaveBeenCalledWith(expect.objectContaining({
      title: 'Изучить трейс супервайзером',
      status: 'ready',
      project_id: 'p1',
      estimated_minutes: 120,
      deadline: '2026-12-05T18:00:00Z',
      // The owner defaults to the caller — the select shows «me» and the
      // payload carries the id (an explicit "" is a server 422).
      owner_id: 'me-1',
    }))
  })

  it('a date with no declared type starts soft — «Flexible», not «No deadline»', async () => {
    // The smart line's parse handed a deadline over without a strictness.
    await mountCreate({ title: 'Со сроком из умной строки', deadline: '2026-12-05', project_id: 'p1' })
    const kind = container.querySelector('[data-testid="detail-deadline-kind"]') as HTMLButtonElement
    expect(kind.getAttribute('title')).toBe('Flexible')

    vi.mocked(createWorkTask).mockResolvedValue({ task: { id: 't-new' } } as never)
    await act(async () => { (container.querySelector('[data-testid="task-form-submit"]') as HTMLButtonElement).click() })
    await settle()
    expect(vi.mocked(createWorkTask)).toHaveBeenCalledWith(expect.objectContaining({
      deadline: '2026-12-05T18:00:00Z',
      deadline_type: 'suggested',
    }))
  })

  it('typing a date while «без срока» escalates the type to suggested', async () => {
    await mountCreate({ title: 'Срок руками' })
    const dateInput = container.querySelector('[data-testid="detail-deadline"]') as HTMLInputElement
    // en parses month-first: 12/05/2026 → 5 December.
    await typeInto(dateInput, '12/05/2026')

    vi.mocked(createWorkTask).mockResolvedValue({ task: { id: 't-new' } } as never)
    await act(async () => { (container.querySelector('[data-testid="task-form-submit"]') as HTMLButtonElement).click() })
    await settle()
    expect(vi.mocked(createWorkTask)).toHaveBeenCalledWith(expect.objectContaining({
      deadline: '2026-12-05T18:00:00Z',
      deadline_type: 'suggested',
    }))
  })

  it('taskPatchOf omits an empty owner_id — the server then defaults to the caller', () => {
    const base = {
      title: 't', description: '', deadline: '', deadline_type: 'none' as const, estimated_minutes: 0,
      project_id: '', saga_id: '', owner_id: '', priority: 'medium' as const,
      scheduled_start: '', scheduled_end: '', expected_result: '', expected_at: '', next_event: '', blocker: '', tags: [],
    }
    expect('owner_id' in taskPatchOf(base)).toBe(false)
    expect(taskPatchOf({ ...base, owner_id: 'u2' }).owner_id).toBe('u2')
  })

  // Regression: a participant picked in the autosuggest and confirmed with
  // «Добавить» must reach the API. The picker's blur fires before the button's
  // click, so a self-clearing field silently swallowed the add. Participants
  // now ride in the SAME body as the task — one save, one truth.
  it('a picked participant is saved: it rides in the task body on submit', async () => {
    await mountCreate()
    const user = container.querySelector('[data-testid="form-participant-user"]') as HTMLInputElement
    expect(user).toBeTruthy()

    // Open the list and pick a suggestion, like a real click.
    await act(async () => { user.dispatchEvent(new FocusEvent('focusin', { bubbles: true })) })
    await settle()
    const option = container.querySelector('[data-testid="form-participant-user-option"]') as HTMLButtonElement
    expect(option).toBeTruthy()
    await act(async () => { option.click() })
    await settle()

    const add = container.querySelector('[data-testid="form-participant-add"]') as HTMLButtonElement
    expect(add, 'the add button must be enabled after a pick').toBeTruthy()
    expect(add.disabled).toBe(false)
    // A real click blurs the picker first — reproduce that order.
    await act(async () => { user.dispatchEvent(new FocusEvent('focusout', { bubbles: true })) })
    await settle()
    expect(add.disabled, 'blur must not clear the picked participant').toBe(false)
    await act(async () => { add.click() })
    await settle()

    // Submit: the participant is in the create body, not a separate call.
    vi.mocked(createWorkTask).mockResolvedValue({ task: { id: 't-new' } } as never)
    await act(async () => { (container.querySelector('[data-testid="task-form-submit"]') as HTMLButtonElement).click() })
    await settle()
    expect(vi.mocked(createWorkTask)).toHaveBeenCalledTimes(1)
    expect(vi.mocked(createWorkTask)).toHaveBeenCalledWith(expect.objectContaining({
      participants: expect.arrayContaining([expect.objectContaining({ user_id: 'u2' })]),
    }))
    expect(vi.mocked(addWorkTaskParticipant)).not.toHaveBeenCalled()
  })

  // Regression: in edit mode the picked participant is written by «Сохранить»
  // in the same PATCH body — not by a direct call on «Добавить». The whole set
  // travels, so the chip row is exactly what is stored.
  it('edit: «Сохранить» sends the full participant set in the PATCH body', async () => {
    vi.mocked(workTask).mockImplementation(async () => ({
      task: { id: 't-edit' } as never,
      participants: [],
      dependencies: [],
    }))
    vi.mocked(updateWorkTask).mockResolvedValue({ task: { id: 't-edit' } } as never)
    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)
    act(() => {
      root.render(
        <I18nProvider>
          <TaskForm mode="edit" task={{ id: 't-edit', title: 't', description: '', intent: '', status: 'ready', priority: 'medium', owner_id: 'me-1', created_by: 'me-1', tags: [], context_refs: [], source_refs: [], sort: 0, created_at: '', updated_at: '' } as never} projects={[]} onSaved={() => {}} />
        </I18nProvider>,
      )
    })
    await settle()

    const user = container.querySelector('[data-testid="form-participant-user"]') as HTMLInputElement
    await act(async () => { user.dispatchEvent(new FocusEvent('focusin', { bubbles: true })) })
    await settle()
    const option = container.querySelector('[data-testid="form-participant-user-option"]') as HTMLButtonElement
    expect(option).toBeTruthy()
    await act(async () => { option.click() })
    await settle()

    const add = container.querySelector('[data-testid="form-participant-add"]') as HTMLButtonElement
    expect(add.disabled).toBe(false)
    await act(async () => { user.dispatchEvent(new FocusEvent('focusout', { bubbles: true })) })
    await settle()
    expect(add.disabled, 'blur must not clear the pick').toBe(false)
    await act(async () => { add.click() })
    await settle()

    // «Добавить» in edit collects locally — nothing is written yet.
    expect(vi.mocked(addWorkTaskParticipant)).not.toHaveBeenCalled()
    expect(vi.mocked(updateWorkTask)).not.toHaveBeenCalled()

    // «Сохранить» is the single write point: the participant is in the body.
    await act(async () => { (container.querySelector('[data-testid="task-form-save"]') as HTMLButtonElement).click() })
    await settle()
    expect(vi.mocked(updateWorkTask)).toHaveBeenCalledWith('t-edit', expect.objectContaining({
      participants: expect.arrayContaining([expect.objectContaining({ user_id: 'u2' })]),
    }))
    expect(vi.mocked(addWorkTaskParticipant)).not.toHaveBeenCalled()
  })
})
