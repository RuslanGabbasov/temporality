// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import DayPlan from './DayPlan'
import { I18nProvider } from '../i18n'
import type { WorkConflict, WorkdayBlock, WorkdayCalendarEvent, WorkdayFree, WorkdayLoad } from '../kernelApi'

// Meetings on the timeline (ТЗ §8.4): busy calendar events render as read-only
// meeting blocks (no drag / resize / delete), busy:false events as hatched
// free markers (not occupancy), all-day events as a banner above the timeline,
// and kind «meeting» conflicts with their task links.

const blocks: WorkdayBlock[] = [
  { id: 'b1', task_id: 't-1', title: 'Глубокая работа', start: '2026-12-02T09:00:00Z', end: '2026-12-02T10:00:00Z', kind: 'task' },
  { id: 'cal-ev-1', task_id: '', title: 'Синхрон', start: '2026-12-02T11:00:00Z', end: '2026-12-02T11:30:00Z', kind: 'meeting' },
]

const events: WorkdayCalendarEvent[] = [
  // Mirrored as the «cal-ev-1» meeting block above — must not double-render.
  { id: 'ev-1', calendar_id: 'c1', title: 'Синхрон', start: '2026-12-02T11:00:00Z', end: '2026-12-02T11:30:00Z', all_day: false, busy: true, location: 'Room 4' },
  // Busy with no block yet — rendered read-only from the event.
  { id: 'ev-2', calendar_id: 'c1', title: 'Планирование спринта', start: '2026-12-02T14:00:00Z', end: '2026-12-02T15:00:00Z', all_day: false, busy: true },
  // Free (busy: false) — a hatched marker, never occupancy.
  { id: 'ev-3', calendar_id: 'c1', title: 'Окно для созвонов', start: '2026-12-02T16:00:00Z', end: '2026-12-02T17:00:00Z', all_day: false, busy: false },
  // All-day — the banner row above the timeline.
  { id: 'ev-4', calendar_id: 'c1', title: 'День рождения', start: '2026-12-02T00:00:00Z', end: '2026-12-03T00:00:00Z', all_day: true, busy: true },
]

const free: WorkdayFree[] = []
const unscheduled: never[] = []
const load: WorkdayLoad = {
  capacity_minutes: 480, scheduled_minutes: 90, estimated_minutes: 90,
  committed_minutes: 90, overloaded: false, meeting_minutes: 90,
}

let root: Root
let container: HTMLElement

async function settle() {
  for (let i = 0; i < 5; i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })
  }
}

async function mountPlan(conflicts: WorkConflict[] = [], onOpenTask = vi.fn()) {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root.render(
      <I18nProvider>
        <DayPlan
          date="2026-12-02"
          blocks={blocks}
          free={free}
          unscheduled={unscheduled}
          load={load}
          conflicts={conflicts}
          calendar={events}
          onChanged={() => {}}
          onOpenTask={onOpenTask}
        />
      </I18nProvider>,
    )
  })
  await settle()
  return { onOpenTask }
}

function byTestID(id: string): HTMLElement {
  const el = container.querySelector(`[data-testid="${id}"]`) as HTMLElement
  expect(el, id).toBeTruthy()
  return el
}

beforeAll(() => {
  class ResizeObserverStub { observe() {} unobserve() {} disconnect() {} }
  ;(window as unknown as { ResizeObserver: unknown }).ResizeObserver = ResizeObserverStub
})

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
})

describe('meeting blocks are read-only', () => {
  it('have no drag/resize affordances and show the «встреча» chip + location', async () => {
    await mountPlan()

    const meeting = byTestID('timeline-block-1')
    expect(meeting.getAttribute('data-meeting')).toBe('true')
    expect(meeting.getAttribute('draggable')).toBeNull()
    expect(meeting.querySelectorAll('[data-testid="resize-handle"]').length).toBe(0)
    expect(meeting.textContent).toMatch(/(meeting|встреча)/)
    expect(meeting.textContent).toContain('Room 4')

    // Task blocks keep the full affordances (control case).
    const task = byTestID('timeline-block-0')
    expect(task.getAttribute('draggable')).toBe('true')
    expect(task.querySelectorAll('[data-testid="resize-handle"]').length).toBe(2)

    // Clicking a meeting opens no block quick actions (no delete either).
    await act(async () => { meeting.click() })
    await settle()
    expect(container.querySelector('[data-testid="block-actions"]')).toBeNull()
  })

  it('busy events without a meeting block render read-only, mirrored ones do not double', async () => {
    await mountPlan()

    const extra = byTestID('timeline-meeting-ev-2')
    expect(extra.getAttribute('data-meeting')).toBe('true')
    expect(extra.getAttribute('draggable')).toBeNull()
    expect(extra.textContent).toContain('Планирование спринта')
    expect(extra.textContent).toMatch(/(meeting|встреча)/)

    // ev-1 is mirrored as the «cal-ev-1» block — no second bar.
    expect(container.querySelector('[data-testid="timeline-meeting-ev-1"]')).toBeNull()
    expect(byTestID('timeline-block-1').textContent).toContain('Синхрон')
  })
})

describe('non-busy and all-day events', () => {
  it('busy:false events render as hatched free markers, never as occupancy', async () => {
    await mountPlan()

    const marker = byTestID('free-event-0')
    expect(marker.getAttribute('data-free-event')).toBe('true')
    expect(marker.textContent).toContain('Окно для созвонов')
    expect(marker.style.background).toContain('repeating-linear-gradient')

    // No solid block/bar anywhere carries the free event's title.
    const occupancy = [...container.querySelectorAll('[data-testid^="timeline-block-"], [data-testid^="timeline-meeting-"]')]
    expect(occupancy.some((el) => el.textContent?.includes('Окно для созвонов'))).toBe(false)
  })

  it('all-day events render as a slim banner above the timeline', async () => {
    await mountPlan()

    const banner = byTestID('all-day-banner')
    expect(banner.textContent).toMatch(/(All day|Весь день)/)
    expect(banner.textContent).toContain('День рождения')

    // The banner precedes the timeline and stays out of its blocks.
    const timeline = byTestID('day-timeline')
    expect(!!(banner.compareDocumentPosition(timeline) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true)
    const occupancy = [...container.querySelectorAll('[data-testid^="timeline-block-"], [data-testid^="timeline-meeting-"]')]
    expect(occupancy.some((el) => el.textContent?.includes('День рождения'))).toBe(false)
  })
})

describe('meeting conflicts', () => {
  it('render with the calendar icon vocabulary and clickable task links', async () => {
    const { onOpenTask } = await mountPlan([
      { kind: 'meeting', message: 'Задача перекрывает встречу', task_ids: ['t-1'] },
    ])
    const row = byTestID('conflict-row')
    expect(row.textContent).toMatch(/(task over meeting|задача поверх встречи)/)
    expect(row.textContent).toContain('Задача перекрывает встречу')

    const link = row.querySelector('button') as HTMLButtonElement
    expect(link).toBeTruthy()
    await act(async () => { link.click() })
    await settle()
    expect(onOpenTask).toHaveBeenCalledWith('t-1')
  })
})
