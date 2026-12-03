// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import Inbox from './Inbox'
import { I18nProvider } from '../i18n'
import type { InboxItem, InboxProposal } from '../kernelApi'
import { acceptWorkInbox, clarifyWorkInbox, retryWorkInbox, workInbox, workProjects } from '../kernelApi'

// Inbox (ТЗ §3.3, redesign §4.4): the proposal renders as a heading plus a
// chip row with provenance — no attribute grid, no edit form; accept sends
// the chip edits as overrides and the kept participants; a split group shows
// the original message once; clarify answers the supervisor's question.

vi.mock('../kernelApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../kernelApi')>()
  return {
    ...actual,
    workInbox: vi.fn(async () => ({ items: [] })),
    acceptWorkInbox: vi.fn(async () => ({ item: {}, task: {} })),
    clarifyWorkInbox: vi.fn(async () => ({ item: {} })),
    retryWorkInbox: vi.fn(async () => ({ item: {} })),
    workProjects: vi.fn(async () => ({ projects: [] })),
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
    { field: 'estimated_minutes', value: '120', source: 'model', confidence: 'low', justification: 'похожая задача заняла два часа', needs_confirmation: true },
  ],
  links: {
    project_id: 'proj-kb', project_reason: 'тег perf совпал с проектом',
    saga_id: '', saga_reason: '',
    duplicates: [{ task_id: 'task-9', title: 'Старая задача про БЗ', reason: 'похожий заголовок' }],
    participants: [
      { user_id: 'u2', name: 'Мария', role: 'contributor', reason: 'упомянута в тексте', confidence: 'medium' },
      { user_id: 'u3', name: 'Пётр', role: 'reviewer', reason: 'может быть проверяющим', confidence: 'low' },
    ],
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

function chip(testId: string): HTMLElement {
  const el = container.querySelector(`[data-testid="${testId}"]`) as HTMLElement | null
  expect(el, `chip ${testId}`).toBeTruthy()
  return el!
}

beforeAll(() => {
  class ResizeObserverStub { observe() {} unobserve() {} disconnect() {} }
  ;(window as unknown as { ResizeObserver: unknown }).ResizeObserver = ResizeObserverStub
  ;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT: boolean }).IS_REACT_ACT_ENVIRONMENT = true
  // Pin the UI culture: the deadline chip formats the date with Intl.
  localStorage.setItem('temporality_locale', 'en')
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
  it('renders the title as a heading and every attribute as a chip with provenance', async () => {
    // The deadline chip labels near dates naturally («in 2 days») — freeze the
    // clock so the Dec 5 fixture is never «near» the run date (the test used to
    // go red on every run dated Dec 3–6).
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(new Date('2026-11-01T12:00:00Z'))
    try {
      await mountInbox([makeItem('wi-1', {})])
    const text = container.textContent ?? ''

    // The original text is always visible, alongside classification/state chips.
    expect(text).toContain('до пятницы разобраться с производительностью базы знаний')
    expect(text).toMatch(/(Task|Задача)/)
    expect(text).toMatch(/(proposal ready|предложение готово)/)

    // The proposed title is the heading of the proposal card.
    const heading = container.querySelector('[data-testid="proposal"] > div')!
    expect(heading.textContent).toContain('Разобрать производительность базы знаний')

    // Every suggested attribute is a chip; nothing renders as a label:value grid.
    // The deadline chip shows the date in the UI culture (jsdom → en: «Dec 5»),
    // not the raw ISO key.
    expect(chip('chip-project-trigger').textContent).toContain('proj-kb')
    expect(chip('chip-deadline-trigger').textContent).toContain('Dec 5')
    expect(chip('chip-estimate-trigger').textContent).toBeTruthy()
    expect(chip('chip-priority-trigger').textContent).toBeTruthy()
    expect(container.querySelectorAll('[data-testid="chip-tag"]')).toHaveLength(1)
    expect(container.querySelectorAll('[data-testid="chip-participant-trigger"]')).toHaveLength(2)

    // Duplicates are advice, not an attribute.
    expect(container.querySelector('[data-testid="proposal-duplicate"]')?.textContent).toContain('Старая задача про БЗ')

    // Provenance: the user-named deadline is a fact, the rest is AI guesswork.
    const badges = [...container.querySelectorAll('[data-ai]')]
    const fact = badges.find((b) => b.getAttribute('data-ai') === 'user' && (b.textContent ?? '').includes('Dec 5'))
    expect(fact, 'deadline provenance badge').toBeTruthy()
    const guess = badges.find((b) => b.getAttribute('data-ai') === 'model' && (b.textContent ?? '').includes('Разобрать производительность'))
    expect(guess, 'title provenance badge').toBeTruthy()

    // Low-confidence values are visually distinct so the user knows where to look.
    expect(chip('chip-estimate-trigger').getAttribute('data-chip-low')).toBe('true')
    const participants = [...container.querySelectorAll('[data-testid="chip-participant-trigger"]')]
    expect(participants.find((p) => p.textContent?.includes('Пётр'))?.getAttribute('data-chip-low')).toBe('true')
    expect(participants.find((p) => p.textContent?.includes('Мария'))?.getAttribute('data-chip-low')).toBeNull()

    // No edit form: the old «Изменить» toggle is gone.
    expect([...container.querySelectorAll('button')].some((b) => /^(Edit|Изменить)$/.test(b.textContent?.trim() ?? ''))).toBe(false)
    } finally {
      vi.useRealTimers()
    }
  })

  it('a chip opens a popover with the justification and the alternatives', async () => {
    await mountInbox([makeItem('wi-1', {})])
    await click(chip('chip-project-trigger'))
    const pop = document.querySelector('[data-testid="chip-project"]')!
    expect(pop).toBeTruthy()
    expect(pop.textContent).toContain('тег perf совпал с проектом')
    expect(pop.querySelector('select')).toBeTruthy()
  })
})

describe('cheap empty state', () => {
  it('an empty inbox is ONE compact line — no tall card, no icon, refresh stays reachable', async () => {
    await mountInbox([])
    const line = container.querySelector('[data-testid="inbox-empty"]') as HTMLElement
    expect(line).toBeTruthy()
    expect(line.textContent).toContain('Inbox is empty')
    expect(container.querySelectorAll('[data-testid="inbox-item"]')).toHaveLength(0)
    // One line: the card chrome shrinks to a single row instead of a padded box.
    expect(container.querySelectorAll('section')).toHaveLength(1)
    expect(line.style.padding).toBe('0.42rem 1rem')
    expect(line.querySelector('svg')).toBeNull()
    expect([...line.querySelectorAll('button')].some((b) => /refresh|обнов/i.test(b.textContent ?? ''))).toBe(true)
  })
})

describe('inbox actions', () => {
  it('accept sends the chip edits as overrides', async () => {
    await mountInbox([makeItem('wi-1', {})])

    // Rename through the heading popover.
    await click(findButton(/^(rename|переименовать)$/))
    const titleInput = document.querySelector('[data-testid="title-edit"] input') as HTMLInputElement
    await typeInto(titleInput, 'Overridden title')
    await click(findButton(/^(Done|Готово)$/))

    // Drop the estimate chip.
    await click(container.querySelector('[data-testid="chip-estimate-trigger-remove"]') as HTMLElement)

    // Change the priority via its popover.
    await click(chip('chip-priority-trigger'))
    const options = [...document.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')]
    const low = options.find((b) => /низкий|low/i.test(b.textContent ?? ''))!
    await click(low)

    await click(findButton(/^(Accept|Принять)$/))

    expect(vi.mocked(acceptWorkInbox)).toHaveBeenCalledWith('wi-1', expect.objectContaining({
      title: 'Overridden title',
      priority: 'low',
    }), expect.not.objectContaining({ estimated_minutes: expect.anything() }))
    expect(vi.mocked(acceptWorkInbox)).toHaveBeenCalledWith('wi-1', expect.not.objectContaining({ estimated_minutes: expect.anything() }), expect.anything())
  })

  it('accept adds a low-confidence participant only once the user confirmed it', async () => {
    await mountInbox([makeItem('wi-1', {})])

    // The confident participant is applied on its own; the low one is not sent.
    await click(findButton(/^(Accept|Принять)$/))
    expect(vi.mocked(acceptWorkInbox)).toHaveBeenCalledWith('wi-1', {}, [])

    // Confirm the low-confidence one as a reviewer.
    vi.mocked(acceptWorkInbox).mockClear()
    const pyotr = [...container.querySelectorAll<HTMLElement>('[data-testid="chip-participant-trigger"]')].find((p) => p.textContent?.includes('Пётр'))!
    await click(pyotr)
    const roles = [...document.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')]
    await click(roles.find((b) => /проверяющ|reviewer/i.test(b.textContent ?? ''))!)
    await click(findButton(/^(Accept|Принять)$/))
    expect(vi.mocked(acceptWorkInbox)).toHaveBeenCalledWith('wi-1', {}, [{ user_id: 'u3', role: 'reviewer' }])

    // ✕ on the confident participant drops her; the confirmed Пётр stays.
    vi.mocked(acceptWorkInbox).mockClear()
    const maria = [...container.querySelectorAll<HTMLElement>('[data-testid="chip-participant-trigger"]')].find((p) => p.textContent?.includes('Мария'))!
    await click(maria.querySelector('button') as HTMLElement)
    expect([...container.querySelectorAll('[data-testid="chip-participant-trigger"]')].some((p) => p.textContent?.includes('Мария'))).toBe(false)
    await click(findButton(/^(Accept|Принять)$/))
    expect(vi.mocked(acceptWorkInbox)).toHaveBeenCalledWith('wi-1', {}, [{ user_id: 'u3', role: 'reviewer' }])
  })

  it('surfaces an accept error instead of swallowing it', async () => {
    vi.mocked(acceptWorkInbox).mockRejectedValueOnce(new Error('конфликт: задача уже применена'))
    await mountInbox([makeItem('wi-1', {})])
    await click(findButton(/^(Accept|Принять)$/))
    expect(container.querySelector('[role="alert"]')?.textContent).toContain('конфликт')
  })

  it('a split group shows the original message once and every proposal as a row', async () => {
    const text = 'закончить концепцию, продолжить Omni, попросить Эльдара проверить архитектуру'
    const rootItem = makeItem('wi-root', {
      text, group_key: 'split:wi-root',
      proposal: { ...proposal, task: { ...proposal.task, title: 'Закончить концепцию Personal Work OS' } },
    })
    const sibling = (id: string, title: string): InboxItem => makeItem(id, {
      text, group_key: 'split:wi-root', source_kind: 'split', source_ref: 'wi-root', source_title: title,
      proposal: { ...proposal, task: { ...proposal.task, title }, links: { ...proposal.links, participants: [], duplicates: [] } },
    })
    await mountInbox([rootItem, sibling('wi-s1', 'Продолжить работу над Omni'), sibling('wi-s2', 'Попросить Эльдара проверить архитектуру')])

    const group = container.querySelector('[data-testid="inbox-split"]')!
    expect(group).toBeTruthy()
    expect(group.textContent).toMatch(/(Split into|Разобрано на) 3/)
    // The original message appears exactly once (in the header), not per row.
    // (the header's original text and that one proposal's title — case-insensitive)
    expect((group.textContent?.match(/попросить Эльдара проверить архитектуру/gi) ?? []).length).toBe(2)
    expect([...group.querySelectorAll('[data-testid="inbox-item"]')]).toHaveLength(3)
    expect([...group.querySelectorAll('[data-testid="proposal"]')].map((p) => p.textContent)).toEqual([
      expect.stringContaining('Закончить концепцию Personal Work OS'),
      expect.stringContaining('Продолжить работу над Omni'),
      expect.stringContaining('Попросить Эльдара проверить архитектуру'),
    ])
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
