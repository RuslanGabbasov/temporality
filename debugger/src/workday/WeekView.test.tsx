// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import WeekView from './WeekView'
import { I18nProvider } from '../i18n'
import type { WorkdayDayView } from '../kernelApi'

// Недельный вид (ТЗ §3.2/§7.3): 7 Mon..Sun columns, each with a compact load
// bar + day totals + stacked block bars; clicking a day switches the day view.

function makeDay(date: string, patch: Partial<WorkdayDayView> = {}): WorkdayDayView {
  return {
    date,
    today: [], unscheduled: [], overdue: [], expectations: [],
    blocks: [],
    free: [],
    load: {
      capacity_minutes: 480, scheduled_minutes: 120, estimated_minutes: 180,
      committed_minutes: 120, overloaded: false, actual_minutes: 60,
    },
    ...patch,
  }
}

const days: WorkdayDayView[] = [
  makeDay('2026-11-30'),
  makeDay('2026-12-01'),
  makeDay('2026-12-02', {
    blocks: [
      { id: 'b1', task_id: 't-1', title: 'Глубокая работа', start: '2026-12-02T09:00:00Z', end: '2026-12-02T11:00:00Z', kind: 'focus' },
      { id: 'b2', task_id: 't-2', title: 'Синхрон', start: '2026-12-02T11:00:00Z', end: '2026-12-02T11:30:00Z', kind: 'meeting' },
    ],
  }),
  makeDay('2026-12-03', {
    load: {
      capacity_minutes: 480, scheduled_minutes: 600, estimated_minutes: 600,
      committed_minutes: 600, overloaded: true, actual_minutes: 0,
    },
  }),
  makeDay('2026-12-04'),
  makeDay('2026-12-05'),
  makeDay('2026-12-06'),
]

let root: Root
let container: HTMLElement
const onSelectDate = vi.fn()

async function settle() {
  for (let i = 0; i < 5; i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })
  }
}

async function mountWeek() {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root.render(
      <I18nProvider>
        <WeekView days={days} selectedDate="2026-12-02" onSelectDate={onSelectDate} />
      </I18nProvider>,
    )
  })
  await settle()
}

beforeAll(() => {
  class ResizeObserverStub { observe() {} unobserve() {} disconnect() {} }
  ;(window as unknown as { ResizeObserver: unknown }).ResizeObserver = ResizeObserverStub
})

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
  onSelectDate.mockClear()
})

describe('WeekView', () => {
  it('renders 7 day columns with loads and day totals', async () => {
    await mountWeek()
    for (const day of days) {
      expect(container.querySelector(`[data-testid="week-col-${day.date}"]`), day.date).toBeTruthy()
      expect(container.querySelector(`[data-testid="week-load-${day.date}"]`), day.date).toBeTruthy()
      const total = container.querySelector(`[data-testid="week-col-${day.date}"]`)!
      expect(total.textContent).toMatch(/(?:план|plan) \d+:\d+/)
    }
    // A calm day: committed 2:00 of the 8:00 capacity.
    expect(container.querySelector('[data-testid="week-load-2026-11-30"]')!.textContent).toContain('2:00/8:00')
    // The stacked block bars of the busy day.
    const blocks = container.querySelector('[data-testid="week-blocks-2026-12-02"]')!
    const bars = [...blocks.querySelectorAll('[title]')]
    expect(bars.length).toBe(2)
    expect(bars[0].getAttribute('title')).toContain('Глубокая работа')
  })

  it('marks the overloaded day', async () => {
    await mountWeek()
    const overloaded = container.querySelector('[data-testid="week-load-2026-12-03"]')!
    expect(overloaded.textContent).toMatch(/(overloaded|перегрузка)/)
    expect(overloaded.textContent).toContain('10:00/8:00') // 600 min committed over the 480 capacity
  })

  it('switches the day view when a column is clicked', async () => {
    await mountWeek()
    const button = container.querySelector('[data-testid="week-day-2026-12-04"]') as HTMLButtonElement
    await act(async () => { button.click() })
    await settle()
    expect(onSelectDate).toHaveBeenCalledWith('2026-12-04')
  })
})
