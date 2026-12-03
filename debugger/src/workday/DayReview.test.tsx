// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import DayReview from './DayReview'
import { I18nProvider } from '../i18n'
import type { ReviewDigest } from '../kernelApi'
import { workdayReview } from '../kernelApi'

// Обзор дня (§9.4/§7.3): six fact sections with counts + the model narrative
// summary on top — the summary is the AI-written part and carries the AiBadge.

vi.mock('../kernelApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../kernelApi')>()
  return {
    ...actual,
    workdayReview: vi.fn(async () => ({ date: '2026-12-02', summary: [] })),
  }
})

// Pin the zone so the API call assertion does not depend on the host machine.
vi.mock('./timezones', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./timezones')>()
  return { ...actual, browserTimeZone: () => 'Asia/Yekaterinburg' }
})

const digest: ReviewDigest = {
  date: '2026-12-02',
  done: [{ task_id: 't-1', title: 'Разобрать отчёт', status: 'done' }],
  remaining: [{ task_id: 't-2', title: 'Дописать спецификацию' }, { task_id: 't-3', title: 'Созвон' }],
  to_move: [{ task_id: 't-4', title: 'Перенести ревью' }],
  new_commitments: [{ task_id: 't-5', title: 'Согласовать бюджет' }],
  needs_confirmation: [
    { kind: 'inbox', id: 'wi-1', title: 'Новое обязательство', text: 'до пятницы' },
    { kind: 'review', id: 't-6', title: 'Результат агента', text: 'проверить выводы' },
  ],
  changed: [
    { kind: 'task.status_changed', count: 4 },
    { kind: 'task.deadline_changed', count: 1 },
  ],
  summary: ['День сошёлся: два переноса и одно новое обязательство.'],
}

let root: Root
let container: HTMLElement

async function settle() {
  for (let i = 0; i < 5; i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })
  }
}

async function mountReview(onOpenTask = vi.fn(), onOpenItem = vi.fn()) {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root.render(
      <I18nProvider>
        <DayReview date="2026-12-02" onOpenTask={onOpenTask} onOpenItem={onOpenItem} />
      </I18nProvider>,
    )
  })
  await settle()
  return { onOpenTask, onOpenItem }
}

beforeAll(() => {
  class ResizeObserverStub { observe() {} unobserve() {} disconnect() {} }
  ;(window as unknown as { ResizeObserver: unknown }).ResizeObserver = ResizeObserverStub
})

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
  vi.mocked(workdayReview).mockClear()
})

describe('DayReview panel', () => {
  it('renders all six sections from the digest', async () => {
    vi.mocked(workdayReview).mockResolvedValue(digest)
    await mountReview()
    expect(vi.mocked(workdayReview)).toHaveBeenCalledWith('2026-12-02', 'Asia/Yekaterinburg')

    for (const key of ['done', 'remaining', 'to_move', 'new_commitments', 'needs_confirmation', 'changed']) {
      expect(container.querySelector(`[data-testid="review-section-${key}"]`), key).toBeTruthy()
    }
    const text = container.textContent ?? ''
    expect(text).toContain('Разобрать отчёт')
    expect(text).toContain('Дописать спецификацию')
    expect(text).toContain('Перенести ревью')
    expect(text).toContain('Согласовать бюджет')
    expect(text).toContain('Новое обязательство')
    expect(text).toContain('task.status_changed')

    // Counts: section chips show the row counts.
    expect(container.querySelector('[data-testid="review-section-done"]')!.textContent).toContain('1')
    expect(container.querySelector('[data-testid="review-section-remaining"]')!.textContent).toContain('2')
    expect(container.querySelector('[data-testid="review-changed-task.status_changed"]')!.textContent).toContain('4')
  })

  it('marks the narrative summary as AI-suggested', async () => {
    vi.mocked(workdayReview).mockResolvedValue(digest)
    await mountReview()
    const summary = container.querySelector('[data-testid="review-summary"]')!
    expect(summary.textContent).toContain('День сошёлся')
    expect(summary.querySelector('[data-ai="model"]')).toBeTruthy()
    // The fact rows carry no AI marker.
    expect(container.querySelector('[data-testid="review-section-done"] [data-ai="model"]')).toBeNull()
  })

  it('navigates from «Требуют подтверждения» rows', async () => {
    vi.mocked(workdayReview).mockResolvedValue(digest)
    const { onOpenTask, onOpenItem } = await mountReview()
    const section = container.querySelector('[data-testid="review-section-needs_confirmation"]')!
    const buttons = [...section.querySelectorAll('button')]
    await act(async () => { buttons[0].click() })
    await settle()
    expect(onOpenItem).toHaveBeenCalledWith('wi-1')
    await act(async () => { buttons[1].click() })
    await settle()
    expect(onOpenTask).toHaveBeenCalledWith('t-6')
  })

  it('hides zero-count sections — only non-empty ones render', async () => {
    vi.mocked(workdayReview).mockResolvedValue({
      date: '2026-12-02',
      done: [{ task_id: 't-1', title: 'Разобрать отчёт', status: 'done' }],
      remaining: [], to_move: [], new_commitments: [],
      needs_confirmation: [],
      changed: [
        { kind: 'task.status_changed', count: 0 },
        { kind: 'task.deadline_changed', count: 2 },
      ],
      summary: [],
    })
    await mountReview()

    expect(container.querySelector('[data-testid="review-section-done"]')).toBeTruthy()
    for (const key of ['remaining', 'to_move', 'new_commitments', 'needs_confirmation']) {
      expect(container.querySelector(`[data-testid="review-section-${key}"]`), key).toBeNull()
    }
    // «Изменения» hides its zero-count rows too.
    expect(container.querySelector('[data-testid="review-section-changed"]')).toBeTruthy()
    expect(container.querySelector('[data-testid="review-changed-task.status_changed"]')).toBeNull()
    expect(container.querySelector('[data-testid="review-changed-task.deadline_changed"]')).toBeTruthy()
  })

  it('a count-only section renders just its count badge, no empty rows', async () => {
    vi.mocked(workdayReview).mockResolvedValue({
      date: '2026-12-02',
      remaining: 3,
      done: [], to_move: [], new_commitments: [], needs_confirmation: [], changed: [],
      summary: [],
    } as never)
    await mountReview()

    const section = container.querySelector('[data-testid="review-section-remaining"]')!
    expect(section).toBeTruthy()
    expect(section.textContent).toContain('3')
    // Only the label row (with the badge) — no row lines under it.
    expect(section.querySelectorAll(':scope > div')).toHaveLength(1)
  })
})
