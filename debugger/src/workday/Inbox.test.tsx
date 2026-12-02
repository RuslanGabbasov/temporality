// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import Inbox from './Inbox'
import { I18nProvider } from '../i18n'
import type { InboxItem, InboxProposal } from '../kernelApi'
import { acceptWorkInbox, clarifyWorkInbox, retryWorkInbox, workInbox } from '../kernelApi'

// Inbox (ТЗ §3.3): the proposal card must show the suggested attributes with
// their provenance, accept must send the inline user overrides, clarify must
// answer the supervisor's question, failed items must be retryable.

vi.mock('../kernelApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../kernelApi')>()
  return {
    ...actual,
    workInbox: vi.fn(async () => ({ items: [] })),
    acceptWorkInbox: vi.fn(async () => ({ item: {}, task: {} })),
    clarifyWorkInbox: vi.fn(async () => ({ item: {} })),
    retryWorkInbox: vi.fn(async () => ({ item: {} })),
    workTasks: vi.fn(async () => ({ tasks: [], total: 0 })),
  }
})

const proposal: InboxProposal = {
  task: {
    title: 'Разобрать производительность базы знаний',
    priority: 'high',
    deadline: '2026-12-05T18:00:00Z',
    deadline_type: 'target',
    estimated_minutes: 120,
    tags: ['perf'],
    project_id: 'proj-kb',
  },
  fields: [
    { field: 'deadline', value: '2026-12-05', source: 'user', confidence: 'high', justification: 'срок назван пользователем', needs_confirmation: false },
  ],
  links: {
    project_id: 'proj-kb', project_reason: 'тег perf совпал с проектом',
    saga_id: '', saga_reason: '',
    duplicates: [{ task_id: 'task-9', title: 'Старая задача про БЗ', reason: 'похожий заголовок' }],
    participants: [{ user_id: 'u2', name: 'Мария', role: 'contributor', reason: 'упомянута в тексте', confidence: 'medium' }],
  },
  question: '',
  clarifications: [],
}

function makeItem(id: string, patch: Partial<InboxItem>): InboxItem {
  return {
    id, user_id: 'u1', text: 'до пятницы разобраться с производительностью базы знаний',
    classification: 'task', state: 'proposal_ready',
    source_kind: 'message', source_ref: '', source_title: '', group_key: '',
    proposal, applied_task_id: '', error: '',
    created_at: '2026-12-01T10:00:00Z', updated_at: '2026-12-01T10:00:00Z', decided_at: null,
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

async function mountInbox(items: InboxItem[]) {
  vi.mocked(workInbox).mockResolvedValue({ items })
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => { root.render(<I18nProvider><Inbox /></I18nProvider>) })
  await settle()
}

function findButton(re: RegExp): HTMLButtonElement {
  const button = [...container.querySelectorAll('button')]
    .find((b) => re.test(b.textContent?.trim() ?? '')) as HTMLButtonElement | undefined
  expect(button, `button ${re}`).toBeTruthy()
  return button!
}

async function click(button: HTMLElement) {
  await act(async () => { button.click() })
  await settle()
}

async function typeInto(input: HTMLInputElement, value: string) {
  const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
  await act(async () => {
    setValue.call(input, value)
    input.dispatchEvent(new Event('input', { bubbles: true }))
    input.dispatchEvent(new Event('change', { bubbles: true }))
  })
}

beforeAll(() => {
  class ResizeObserverStub { observe() {} unobserve() {} disconnect() {} }
  ;(window as unknown as { ResizeObserver: unknown }).ResizeObserver = ResizeObserverStub
})

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
  vi.mocked(workInbox).mockClear()
  vi.mocked(acceptWorkInbox).mockClear()
  vi.mocked(clarifyWorkInbox).mockClear()
  vi.mocked(retryWorkInbox).mockClear()
})

describe('inbox proposal rendering', () => {
  it('shows the text, the suggested attributes and their provenance', async () => {
    await mountInbox([makeItem('wi-1', {})])
    const text = container.textContent ?? ''

    // The original text is always visible, alongside classification/state chips.
    expect(text).toContain('до пятницы разобраться с производительностью базы знаний')
    expect(text).toMatch(/(Task|Задача)/)
    expect(text).toMatch(/(proposal ready|предложение готово)/)

    // Suggested attributes…
    expect(text).toContain('Разобрать производительность базы знаний')
    expect(text).toContain('2026-12-05')
    expect(text).toContain('proj-kb')
    // …and the links with their reasons.
    expect(text).toContain('Старая задача про БЗ')
    expect(text).toContain('похожий заголовок')
    expect(text).toContain('Мария')
    expect(text).toContain('упомянута в тексте')

    // Provenance: the user-named deadline is a fact, the rest is AI guesswork.
    const badges = [...container.querySelectorAll('[data-ai]')]
    const fact = badges.find((b) => b.getAttribute('data-ai') === 'user' && (b.textContent ?? '').includes('2026-12-05'))
    expect(fact).toBeTruthy()
    const guess = badges.find((b) => b.getAttribute('data-ai') === 'model' && (b.textContent ?? '').includes('Разобрать производительность'))
    expect(guess).toBeTruthy()
  })
})

describe('inbox actions', () => {
  it('accept sends the inline-edited fields as overrides', async () => {
    await mountInbox([makeItem('wi-1', {})])

    await click(findButton(/^(Edit|Изменить)$/))
    const titleInput = container.querySelector('input') as HTMLInputElement
    await typeInto(titleInput, 'Overridden title')
    await click(findButton(/^(Accept|Принять)$/))

    expect(vi.mocked(acceptWorkInbox)).toHaveBeenCalledWith('wi-1', expect.objectContaining({ title: 'Overridden title' }))
  })

  it('clarify answers the supervisor question', async () => {
    await mountInbox([makeItem('wi-2', {
      state: 'needs_clarification',
      proposal: { ...proposal, question: 'Какой срок критичен?' },
    })])

    const text = container.textContent ?? ''
    expect(text).toContain('Какой срок критичен?')
    const answer = container.querySelector('input[aria-label]') as HTMLInputElement
    expect(answer).toBeTruthy()
    await typeInto(answer, 'завтра утром')
    await click(findButton(/^(Send answer|Ответить)$/))

    expect(vi.mocked(clarifyWorkInbox)).toHaveBeenCalledWith('wi-2', 'завтра утром')
  })

  it('failed items show the error and can retry the parse', async () => {
    await mountInbox([makeItem('wi-3', { state: 'failed', proposal: null, error: 'модель недоступна' })])

    expect(container.textContent ?? '').toContain('модель недоступна')
    await click(findButton(/^(Retry|Повторить)$/))

    expect(vi.mocked(retryWorkInbox)).toHaveBeenCalledWith('wi-3')
  })

  it('processing items render a spinner row, not actions', async () => {
    await mountInbox([makeItem('wi-4', { state: 'processing', proposal: null })])
    expect(container.querySelector('.spinner')).toBeTruthy()
    expect(container.textContent ?? '').toMatch(/(supervisor is parsing|супервайзер разбирает)/i)
    expect([...container.querySelectorAll('button')].some((b) => /^(Accept|Принять)$/.test(b.textContent?.trim() ?? ''))).toBe(false)
  })
})
