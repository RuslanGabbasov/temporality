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
  folder: null,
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
      project_id: '', saga_id: '', owner_id: '', priority: 'medium' as const, status: 'ready' as const,
      scheduled_start: '', scheduled_end: '', expected_result: '', expected_at: '', next_event: '', blocker: '', tags: [],
    }
    expect('owner_id' in taskPatchOf(base)).toBe(false)
    expect(taskPatchOf({ ...base, owner_id: 'u2' }).owner_id).toBe('u2')
  })

  // The participants table: a pick in the autosuggest IS the add — the row
  // appears at once, the empty row clears itself for the next person, and
  // there is no separate «Добавить» button. The set rides in the SAME body
  // as the task on submit — one save, one truth.
  it('a picked participant becomes a row at once and rides in the task body on submit', async () => {
    await mountCreate()
    expect(container.querySelector('[data-testid="form-participant-add"]'), 'no separate add button').toBeNull()
    expect(container.querySelectorAll('[data-testid="form-participant-row"]')).toHaveLength(0)

    // Open the list and pick a suggestion, like a real click.
    const user = container.querySelector('[data-testid="form-participant-user"]') as HTMLInputElement
    expect(user).toBeTruthy()
    await act(async () => { user.dispatchEvent(new FocusEvent('focusin', { bubbles: true })) })
    await settle()
    const option = container.querySelector('[data-testid="form-participant-user-option"]') as HTMLButtonElement
    expect(option).toBeTruthy()
    await act(async () => { option.click() })
    await settle()

    // The row is here, with the default role and its own remove button.
    const rows = container.querySelectorAll('[data-testid="form-participant-row"]')
    expect(rows).toHaveLength(1)
    expect(rows[0].textContent).toContain('Мария')
    expect((rows[0].querySelector('[data-testid="form-participant-role"]') as HTMLSelectElement).value).toBe('contributor')
    expect(rows[0].querySelector('[data-testid="form-participant-remove"]')).toBeTruthy()
    // The empty row is empty again and no longer offers the person just added.
    expect(user.value, 'the empty row must clear itself after a pick').toBe('')
    await act(async () => { user.dispatchEvent(new FocusEvent('focusin', { bubbles: true })) })
    await settle()
    const texts = [...container.querySelectorAll('[data-testid="form-participant-user-option"]')].map((o) => o.textContent ?? '')
    expect(texts.some((x) => x.includes('Мария')), 'an added participant is hidden from the list').toBe(false)

    // Submit: the participant is in the create body, not a separate call.
    vi.mocked(createWorkTask).mockResolvedValue({ task: { id: 't-new' } } as never)
    await act(async () => { (container.querySelector('[data-testid="task-form-submit"]') as HTMLButtonElement).click() })
    await settle()
    expect(vi.mocked(createWorkTask)).toHaveBeenCalledTimes(1)
    expect(vi.mocked(createWorkTask)).toHaveBeenCalledWith(expect.objectContaining({
      participants: expect.arrayContaining([expect.objectContaining({ user_id: 'u2', role: 'contributor' })]),
    }))
    expect(vi.mocked(addWorkTaskParticipant)).not.toHaveBeenCalled()
  })

  it('a row removed with ✕ is gone from the set that is sent', async () => {
    await mountCreate()
    const pick = async () => {
      const user = container.querySelector('[data-testid="form-participant-user"]') as HTMLInputElement
      await act(async () => { user.dispatchEvent(new FocusEvent('focusin', { bubbles: true })) })
      await settle()
      await act(async () => { (container.querySelector('[data-testid="form-participant-user-option"]') as HTMLButtonElement).click() })
      await settle()
    }
    await pick()
    await pick()
    expect(container.querySelectorAll('[data-testid="form-participant-row"]')).toHaveLength(2)
    const first = container.querySelector('[data-testid="form-participant-row"]') as HTMLElement
    const gone = first.textContent ?? ''
    await act(async () => { (first.querySelector('[data-testid="form-participant-remove"]') as HTMLButtonElement).click() })
    await settle()
    expect(container.querySelectorAll('[data-testid="form-participant-row"]')).toHaveLength(1)
    expect((container.querySelector('[data-testid="form-participant-row"]') as HTMLElement).textContent).not.toBe(gone)

    vi.mocked(createWorkTask).mockResolvedValue({ task: { id: 't-new' } } as never)
    await act(async () => { (container.querySelector('[data-testid="task-form-submit"]') as HTMLButtonElement).click() })
    await settle()
    const body = vi.mocked(createWorkTask).mock.calls[0][0] as { participants?: { user_id: string }[] }
    expect(body.participants).toHaveLength(1)
  })

  // Regression: in edit mode the picked participant is written by «Сохранить»
  // in the same PATCH body — never by a direct call on the pick. The whole set
  // travels, so the row table is exactly what is stored. «Предложить
  // участников» sits in the block header, on the title line.
  it('edit: «Сохранить» sends the full participant set in the PATCH body', async () => {
    vi.mocked(workTask).mockImplementation(async () => ({
      task: { id: 't-edit' } as never,
      participants: [{ user_id: 'u3', role: 'reviewer', name: 'Пётр' } as never],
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

    // The stored set is on screen, and the trigger is in the card's header.
    const card = container.querySelector('[data-testid="form-card-participants"]') as HTMLElement
    expect(card).toBeTruthy()
    const header = card.firstElementChild as HTMLElement
    expect(header.querySelector('[data-testid="participant-suggest-trigger"]'), 'the trigger sits on the title line').toBeTruthy()
    const stored = card.querySelectorAll('[data-testid="form-participant-row"]')
    expect(stored).toHaveLength(1)
    expect((stored[0].querySelector('[data-testid="form-participant-role"]') as HTMLSelectElement).value).toBe('reviewer')

    const user = container.querySelector('[data-testid="form-participant-user"]') as HTMLInputElement
    await act(async () => { user.dispatchEvent(new FocusEvent('focusin', { bubbles: true })) })
    await settle()
    const option = container.querySelector('[data-testid="form-participant-user-option"]') as HTMLButtonElement
    expect(option).toBeTruthy()
    await act(async () => { option.click() })
    await settle()
    expect(card.querySelectorAll('[data-testid="form-participant-row"]')).toHaveLength(2)

    // The pick collects locally — nothing is written yet.
    expect(vi.mocked(addWorkTaskParticipant)).not.toHaveBeenCalled()
    expect(vi.mocked(updateWorkTask)).not.toHaveBeenCalled()

    // «Сохранить» is the single write point: the whole set is in the body.
    await act(async () => { (container.querySelector('[data-testid="task-form-save"]') as HTMLButtonElement).click() })
    await settle()
    expect(vi.mocked(updateWorkTask)).toHaveBeenCalledWith('t-edit', expect.objectContaining({
      participants: expect.arrayContaining([
        expect.objectContaining({ user_id: 'u3', role: 'reviewer' }),
        expect.objectContaining({ user_id: 'u2', role: 'contributor' }),
      ]),
    }))
    expect(vi.mocked(updateWorkTask).mock.calls[0][1].participants).toHaveLength(2)
    expect(vi.mocked(addWorkTaskParticipant)).not.toHaveBeenCalled()
  })
})

describe('TaskForm workflow buttons', () => {
  const editTask = (status: string) => ({
    id: 't-live', title: 't', description: '', intent: '', status, priority: 'medium',
    owner_id: 'me-1', created_by: 'me-1', tags: [], context_refs: [], source_refs: [],
    sort: 0, created_at: '', updated_at: '',
  } as never)

  async function mountEdit(task: ReturnType<typeof editTask>, participants: unknown[] = []) {
    vi.mocked(workTask).mockImplementation(async () => ({ task, participants, dependencies: [] } as never))
    vi.mocked(updateWorkTask).mockResolvedValue({ task: { id: 't-live' } } as never)
    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)
    const saved = vi.fn()
    act(() => {
      root.render(
        <I18nProvider>
          <TaskForm mode="edit" task={task} projects={[]} onSaved={saved} />
        </I18nProvider>,
      )
    })
    await settle()
    return saved
  }

  it('edit: a dated «отобрана» task saves as «запланирована», a dateless one back as «отобрана»', async () => {
    await mountEdit(editTask('ready'))
    const save = () => act(async () => { (container.querySelector('[data-testid="task-form-save"]') as HTMLButtonElement).click() })

    // No deadline yet — the status stays as it is.
    await save()
    await settle()
    expect(vi.mocked(updateWorkTask)).toHaveBeenCalledWith('t-live', expect.objectContaining({ status: 'ready' }))

    // A date is a plan: the pick-up becomes scheduled.
    const dateInput = container.querySelector('[data-testid="detail-deadline"]') as HTMLInputElement
    await typeInto(dateInput, '12/05/2026') // en parses month-first → 5 December
    await save()
    await settle()
    expect(vi.mocked(updateWorkTask)).toHaveBeenLastCalledWith('t-live', expect.objectContaining({ status: 'scheduled' }))

    // Clearing the date un-plans it back to «отобрана».
    await typeInto(dateInput, '')
    await save()
    await settle()
    expect(vi.mocked(updateWorkTask)).toHaveBeenLastCalledWith('t-live', expect.objectContaining({ status: 'ready' }))
  })

  it('«Взять в работу» PATCHes in_progress live, then пауза/блок/завершить appear', async () => {
    const saved = await mountEdit(editTask('scheduled'))
    const start = container.querySelector('[data-testid="task-action-start"]') as HTMLButtonElement
    expect(start.textContent).toContain('Take on')
    await act(async () => { start.click() })
    await settle()
    expect(vi.mocked(updateWorkTask)).toHaveBeenCalledWith('t-live', { status: 'in_progress' })
    expect(saved).toHaveBeenCalledWith(expect.objectContaining({ id: 't-live' }))
    // The same footer now offers the in-progress step of the lifecycle.
    expect(container.querySelector('[data-testid="task-action-pause"]')).toBeTruthy()
    expect(container.querySelector('[data-testid="task-action-block"]')).toBeTruthy()
    expect(container.querySelector('[data-testid="task-action-finish"]')).toBeTruthy()
    expect(container.querySelector('[data-testid="task-action-start"]')).toBeFalsy()
  })

  it('«Завершить» routes to the reviewer when one participates', async () => {
    await mountEdit(editTask('in_progress'), [{ user_id: 'u3', role: 'reviewer', name: 'Пётр' }])
    await act(async () => { (container.querySelector('[data-testid="task-action-finish"]') as HTMLButtonElement).click() })
    await settle()
    expect(vi.mocked(updateWorkTask)).toHaveBeenCalledWith('t-live', { status: 'review' })
  })

  it('«Завершить» without a reviewer closes the task outright', async () => {
    await mountEdit(editTask('in_progress'))
    await act(async () => { (container.querySelector('[data-testid="task-action-finish"]') as HTMLButtonElement).click() })
    await settle()
    expect(vi.mocked(updateWorkTask)).toHaveBeenCalledWith('t-live', { status: 'done' })
  })
})
