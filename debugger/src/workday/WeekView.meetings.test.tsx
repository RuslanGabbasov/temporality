// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import WeekView from './WeekView'
import { I18nProvider } from '../i18n'
import type { WorkdayDayView } from '../kernelApi'
import { BLOCK_COLOR } from './blocks'

// WeekView meetings (ТЗ §8.4): meeting blocks and unmirrored busy events
// render as bars in the day column with the meeting color; free and all-day
// events never become bars.

function makeDay(date: string, patch: Partial<WorkdayDayView> = {}): WorkdayDayView {
  return {
    date,
    today: [], unscheduled: [], overdue: [], expectations: [],
    blocks: [], free: [],
    load: {
      capacity_minutes: 480, scheduled_minutes: 120, estimated_minutes: 180,
      committed_minutes: 120, overloaded: false, actual_minutes: 60, meeting_minutes: 60,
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
      { id: 'cal-ev-1', task_id: '', title: 'Синхрон', start: '2026-12-02T11:00:00Z', end: '2026-12-02T11:30:00Z', kind: 'meeting' },
    ],
    calendar: [
      { id: 'ev-1', calendar_id: 'c1', title: 'Синхрон', start: '2026-12-02T11:00:00Z', end: '2026-12-02T11:30:00Z', all_day: false, busy: true },
      { id: 'ev-2', calendar_id: 'c1', title: 'Планирование спринта', start: '2026-12-02T14:00:00Z', end: '2026-12-02T15:00:00Z', all_day: false, busy: true },
      { id: 'ev-3', calendar_id: 'c1', title: 'Окно для созвонов', start: '2026-12-02T16:00:00Z', end: '2026-12-02T17:00:00Z', all_day: false, busy: false },
      { id: 'ev-4', calendar_id: 'c1', title: 'День рождения', start: '2026-12-02T00:00:00Z', end: '2026-12-03T00:00:00Z', all_day: true, busy: true },
    ],
  }),
  makeDay('2026-12-03'),
  makeDay('2026-12-04'),
  makeDay('2026-12-05'),
  makeDay('2026-12-06'),
]

let root: Root
let container: HTMLElement

async function settle() {
  for (let i = 0; i < 5; i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })
  }
}

beforeAll(() => {
  class ResizeObserverStub { observe() {} unobserve() {} disconnect() {} }
  ;(window as unknown as { ResizeObserver: unknown }).ResizeObserver = ResizeObserverStub
})

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
})

describe('WeekView meeting bars', () => {
  it('renders unmirrored busy events as meeting bars and skips free/all-day ones', async () => {
    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)
    act(() => {
      root.render(
        <I18nProvider>
          <WeekView days={days} selectedDate="2026-12-02" onSelectDate={vi.fn()} />
        </I18nProvider>,
      )
    })
    await settle()

    // The unmirrored busy event gets a bar in the meeting color.
    const bar = container.querySelector('[data-testid="week-meeting-ev-2"]') as HTMLElement
    expect(bar).toBeTruthy()
    expect(bar.style.background).toBe(BLOCK_COLOR.meeting)
    expect(bar.getAttribute('title')).toContain('Планирование спринта')

    // Mirrored meeting blocks keep one bar (no double from the calendar).
    expect(container.querySelector('[data-testid="week-meeting-ev-1"]')).toBeNull()
    const column = container.querySelector('[data-testid="week-blocks-2026-12-02"]')!
    const titled = [...column.querySelectorAll('[title]')]
    expect(titled.length).toBe(3) // task block + meeting block + ev-2 bar
    expect(titled.some((el) => el.getAttribute('title')?.includes('Синхрон'))).toBe(true)

    // Free and all-day events never become occupancy bars.
    expect(container.querySelector('[data-testid="week-meeting-ev-3"]')).toBeNull()
    expect(container.querySelector('[data-testid="week-meeting-ev-4"]')).toBeNull()
    expect([...column.querySelectorAll('[title]')].some((el) => el.getAttribute('title')?.includes('Окно для созвонов'))).toBe(false)
    expect([...column.querySelectorAll('[title]')].some((el) => el.getAttribute('title')?.includes('День рождения'))).toBe(false)
  })
})
