// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import TaskForm from './TaskForm'
import { I18nProvider } from '../i18n'
import { createWorkTask } from '../kernelApi'
import type { ParsedDraft } from './smartInput'

// The task card of creation («Создание задачи») per the product mock: the hero
// (title + description), the four field tiles, the Участники / Связи pair, the
// «Дополнительно» drawer, the «Что мы определили» provenance chips and the
// Очистить / Отмена / Добавить задачу footer.

vi.mock('../kernelApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../kernelApi')>()
  return { ...actual, createWorkTask: vi.fn(), updateWorkTask: vi.fn(), deleteWorkTask: vi.fn() }
})
vi.mock('../workspaceApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../workspaceApi')>()
  return { ...actual, workspaceApi: { ...actual.workspaceApi, listUsers: vi.fn(async () => ({ users: [] })), artifactTags: vi.fn(async () => ({ tags: [] })) } }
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

async function mountCreate() {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root.render(
      <I18nProvider>
        <TaskForm
          mode="create"
          projects={[{ id: 'p1', name: 'Directum Workspace' }]}
          initial={{ title: SUGGESTIONS.title, tags: [...SUGGESTIONS.tags], estimated_minutes: SUGGESTIONS.minutes ?? 0, deadline: '2026-12-05', deadline_type: 'target', project_id: 'p1' }}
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

beforeAll(() => {
  ;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT: boolean }).IS_REACT_ACT_ENVIRONMENT = true
})

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
  vi.mocked(createWorkTask).mockReset()
})

describe('TaskForm create card', () => {
  it('renders the mock structure: hero, four field tiles, relations pair, drawer and footer', async () => {
    await mountCreate()
    const form = container.querySelector('[data-testid="task-form"]') as HTMLElement
    expect(form).toBeTruthy()
    expect(form.textContent).toContain('Create task')

    // The hero: a big title input and the quiet description.
    expect(form.querySelector('[data-testid="task-form-title"]')).toBeTruthy()
    expect(form.querySelector('[data-testid="task-form-description"]')).toBeTruthy()

    // The four field tiles share one row.
    const fields = form.querySelector('[data-testid="task-form-fields"]') as HTMLElement
    expect([...fields.children]).toHaveLength(4)

    // Участники | Связи pair.
    const relations = form.querySelector('[data-testid="task-form-relations"]') as HTMLElement
    expect([...relations.children]).toHaveLength(2)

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
    }))
  })
})
