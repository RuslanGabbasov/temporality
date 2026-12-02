// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import WorkDay from './WorkDay'
import { I18nProvider } from '../i18n'

// «Мой день» layout (the «мутный» re-layout): blocks are ordered by importance
// — header, QuickAdd (capture first), then two columns: LEFT the plan
// (Фокус дня → План дня → Задачи) and RIGHT the context (Входящие → Ожидания →
// the fact cards via `aside`). Обзор дня is the end-of-day ritual: collapsed by
// default and full-width at the very bottom. Children render as markers here —
// the real behaviour lives in their own tests.

vi.mock('../kernelApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../kernelApi')>()
  return {
    ...actual,
    workday: vi.fn(async () => ({
      date: '2026-12-02',
      load: { capacity_minutes: 480, scheduled_minutes: 60, estimated_minutes: 60, committed_minutes: 0, overloaded: false },
      focus: [], blocks: [], free: [], unscheduled: [], expectations: [], conflicts: [], calendar: [],
    })),
  }
})

vi.mock('./QuickAdd', () => ({ default: () => <div data-testid="quickadd" /> }))
vi.mock('./FocusDay', () => ({ default: () => <div data-testid="focus-day" /> }))
vi.mock('./DayPlan', () => ({ default: () => <div data-testid="day-plan" /> }))
vi.mock('./TaskList', () => ({ default: () => <div data-testid="task-list" /> }))
vi.mock('./Inbox', () => ({ default: () => <div data-testid="inbox" /> }))
vi.mock('./Expectations', () => ({ default: () => <div data-testid="expectations" /> }))
vi.mock('./DayReview', () => ({ default: () => <div data-testid="day-review" /> }))
vi.mock('./NotificationsBell', () => ({ default: () => <div data-testid="notifications-bell" /> }))
vi.mock('./CalendarPanel', () => ({ default: () => <div data-testid="calendar-panel" /> }))

let root: Root
let container: HTMLElement

async function settle() {
  for (let i = 0; i < 5; i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })
  }
}

async function mount(node: React.ReactNode) {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => { root.render(<I18nProvider>{node}</I18nProvider>) })
  await settle()
}

function el(testId: string): HTMLElement {
  const node = container.querySelector(`[data-testid="${testId}"]`)
  expect(node, testId).toBeTruthy()
  return node as HTMLElement
}

/** Asserts that the `a` marker comes before the `b` marker in the document. */
function orderBefore(a: string, b: string) {
  expect(el(a).compareDocumentPosition(el(b)) & Node.DOCUMENT_POSITION_FOLLOWING, `${a} before ${b}`).toBeTruthy()
}

beforeAll(() => {
  class ResizeObserverStub { observe() {} unobserve() {} disconnect() {} }
  ;(window as unknown as { ResizeObserver: unknown }).ResizeObserver = ResizeObserverStub
  localStorage.setItem('temporality_locale', 'en')
})

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
})

describe('«Мой день» two-column layout', () => {
  it('orders the blocks by importance and hosts them in the right columns', async () => {
    await mount(<WorkDay aside={<div data-testid="facts-rail" />} />)

    // Header → QuickAdd (capture first) → the columns.
    orderBefore('quickadd', 'focus-day')

    // LEFT (the long column): Фокус дня → Задачи → План дня (the calendar).
    orderBefore('focus-day', 'task-list')
    orderBefore('task-list', 'day-plan')

    // RIGHT: Входящие → Ожидания → the fact cards (aside).
    orderBefore('inbox', 'expectations')
    orderBefore('expectations', 'facts-rail')

    // The task list belongs to the left column; the facts to the right rail.
    expect(el('task-list').parentElement).toBe(el('focus-day').parentElement)
    expect(el('facts-rail').parentElement).toBe(el('inbox').parentElement)
    expect(el('task-list').parentElement).not.toBe(el('inbox').parentElement)
  })

  it('renders the `aside` fact cards in the right column', async () => {
    await mount(<WorkDay aside={<div data-testid="facts-rail" />} />)
    expect(el('facts-rail').parentElement).toBe(el('expectations').parentElement)
  })
})

describe('Обзор дня (DayReview)', () => {
  it('is collapsed by default and opens full-width at the very bottom', async () => {
    await mount(<WorkDay aside={<div data-testid="facts-rail" />} />)

    // Collapsed by default — the end-of-day ritual does not eat the viewport.
    expect(container.querySelector('[data-testid="day-review"]')).toBeNull()

    // The header toggle opens it — at the very bottom, after both columns.
    await act(async () => { (el('workday-review-toggle') as HTMLButtonElement).click() })
    await settle()
    orderBefore('task-list', 'day-review')
    orderBefore('facts-rail', 'day-review')
    expect(el('work-day').lastElementChild).toBe(el('day-review'))

    // And closes it again.
    await act(async () => { (el('workday-review-toggle') as HTMLButtonElement).click() })
    await settle()
    expect(container.querySelector('[data-testid="day-review"]')).toBeNull()
  })
})
