// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import DayPlan from './DayPlan'
import { I18nProvider } from '../i18n'
import type { ReplanProposal, WorkTask, WorkdayBlock, WorkdayFree, WorkdayLoad } from '../kernelApi'
import { workdayReplan, workdayReplanApply } from '../kernelApi'

// DayPlan (ТЗ §3.2/§6.3): the timeline renders blocks and free intervals; the
// replan flow collects the chosen proposals and applies them in one call.

vi.mock('../kernelApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../kernelApi')>()
  return {
    ...actual,
    workdayReplan: vi.fn(async () => ({ proposals: [] })),
    workdayReplanApply: vi.fn(async () => ({ updated: [] })),
    updateWorkTask: vi.fn(async () => ({ task: {} })),
    workTasks: vi.fn(async () => ({ tasks: [], total: 0 })),
    workday: vi.fn(async () => ({ date: '2026-12-02', span: 'week', days: [] })),
  }
})

const blocks: WorkdayBlock[] = [
  { task_id: 't-1', title: 'Глубокая работа', start: '2026-12-02T09:00:00Z', end: '2026-12-02T11:00:00Z', kind: 'focus' },
  { task_id: 't-2', title: 'Синхрон с командой', start: '2026-12-02T11:00:00Z', end: '2026-12-02T11:30:00Z', kind: 'meeting' },
]
const free: WorkdayFree[] = [
  { start: '2026-12-02T11:30:00Z', end: '2026-12-02T12:30:00Z' },
]
const unscheduled: WorkTask[] = [
  {
    id: 't-3', title: 'Написать отчёт', description: '', intent: '', status: 'ready', priority: 'medium',
    owner_id: 'u1', created_by: 'u1', deadline: null, deadline_type: 'none',
    scheduled_start: null, scheduled_end: null, estimated_minutes: 45, actual_minutes: null,
    project_id: '', saga_id: '', parent_task_id: '', tags: [], context_refs: [], source_refs: [],
    expectation: null, delegation: null, sort: 0,
    created_at: '2026-12-01T10:00:00Z', updated_at: '2026-12-01T10:00:00Z', completed_at: null,
  },
]
const load: WorkdayLoad = {
  capacity_minutes: 480, scheduled_minutes: 150, estimated_minutes: 195, committed_minutes: 0, overloaded: false,
}

const proposals: ReplanProposal[] = [
  { id: 'rp-1', task_id: 't-2', title: 'Сдвинуть синхрон', action: 'move', to_date: '2026-12-03', to_start: '10:00', to_end: '10:30', reason: 'конфликт с фокусом' },
  { id: 'rp-2', task_id: 't-3', title: 'Отложить отчёт', action: 'defer', to_date: '2026-12-04', to_start: '', to_end: '', reason: 'перегрузка дня' },
]

let root: Root
let container: HTMLElement

async function settle() {
  for (let i = 0; i < 5; i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })
  }
}

async function mountPlan() {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root.render(
      <I18nProvider>
        <DayPlan date="2026-12-02" blocks={blocks} free={free} unscheduled={unscheduled} load={load} onChanged={() => {}} />
      </I18nProvider>,
    )
  })
  await settle()
}

/** Mount with overridden day data (an empty day, a specific calendar, …). */
async function mountPlanWith(props: Partial<Parameters<typeof DayPlan>[0]>) {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root.render(
      <I18nProvider>
        <DayPlan date="2026-12-02" blocks={[]} free={[]} unscheduled={[]} load={load} onChanged={() => {}} {...props} />
      </I18nProvider>,
    )
  })
  await settle()
}

function findButton(re: RegExp): HTMLButtonElement {
  const button = [...container.querySelectorAll('button')]
    .find((b) => re.test(b.textContent?.trim() ?? '')) as HTMLButtonElement | undefined
  expect(button, `button ${re}`).toBeTruthy()
  return button!
}

beforeAll(() => {
  class ResizeObserverStub { observe() {} unobserve() {} disconnect() {} }
  ;(window as unknown as { ResizeObserver: unknown }).ResizeObserver = ResizeObserverStub
})

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
  vi.mocked(workdayReplan).mockClear()
  vi.mocked(workdayReplanApply).mockClear()
})

describe('DayPlan timeline', () => {
  it('renders the blocks and the free intervals', async () => {
    await mountPlan()
    const text = container.textContent ?? ''
    expect(text).toContain('Глубокая работа')
    expect(text).toContain('Синхрон с командой')
    expect(text).toContain('Написать отчёт')

    // Free intervals render as labeled gaps («free …» / «свободно …»).
    const freeSlot = [...container.querySelectorAll('[title]')]
      .find((el) => /^(free|свободно) /.test(el.getAttribute('title') ?? ''))
    expect(freeSlot).toBeTruthy()
    expect(freeSlot!.getAttribute('title')).toContain('11:30')
  })

  it('shows the day load bar', async () => {
    await mountPlan()
    expect(container.textContent ?? '').toMatch(/(day load|загрузка дня)/)
  })
})

describe('DayPlan replan flow', () => {
  it('applies only the chosen proposals', async () => {
    vi.mocked(workdayReplan).mockResolvedValue({ proposals })
    await mountPlan()

    // «Перепланировать» is an icon button in the header now.
    const run = container.querySelector('[data-testid="replan-run"]') as HTMLButtonElement
    expect(run).toBeTruthy()
    await act(async () => { run.click() })
    await settle()

    const text = container.textContent ?? ''
    expect(text).toContain('Сдвинуть синхрон')
    expect(text).toContain('Отложить отчёт')
    expect(text).toContain('конфликт с фокусом')

    // Uncheck the second proposal («Отложить отчёт»), then apply all chosen.
    const checkboxes = [...container.querySelectorAll('button')]
      .filter((b) => /^(Select proposal|Выбрать предложение)$/.test(b.getAttribute('title') ?? ''))
    expect(checkboxes.length).toBe(2)
    await act(async () => { checkboxes[1].click() })
    await settle()

    await act(async () => { findButton(/^(Apply all|Применить все)$/).click() })
    await settle()

    expect(vi.mocked(workdayReplanApply)).toHaveBeenCalledTimes(1)
    const applied = vi.mocked(workdayReplanApply).mock.calls[0][0]
    expect(applied.map((p) => p.id)).toEqual(['rp-1'])
  })

  it('applies a single proposal from its row', async () => {
    vi.mocked(workdayReplan).mockResolvedValue({ proposals })
    await mountPlan()
    const run = container.querySelector('[data-testid="replan-run"]') as HTMLButtonElement
    expect(run).toBeTruthy()
    await act(async () => { run.click() })
    await settle()

    const applyOne = [...container.querySelectorAll('button')]
      .filter((b) => /^(Apply|Применить)$/.test(b.textContent?.trim() ?? ''))
    expect(applyOne.length).toBe(2)
    await act(async () => { applyOne[0].click() })
    await settle()

    expect(vi.mocked(workdayReplanApply)).toHaveBeenCalledTimes(1)
    expect(vi.mocked(workdayReplanApply).mock.calls[0][0].map((p) => p.id)).toEqual(['rp-1'])
  })
})

describe('DayPlan span default & empty day', () => {
  it('opens on «День», not the empty week grid', async () => {
    await mountPlan()
    // The day timeline is the default span; the week grid only mounts on click.
    expect(container.querySelector('[data-testid="day-timeline"]')).toBeTruthy()
    expect(container.querySelector('[data-testid="week-view"]')).toBeNull()
    await act(async () => { (container.querySelector('[data-testid="span-week"]') as HTMLButtonElement).click() })
    await settle()
    expect(container.querySelector('[data-testid="week-view"]')).toBeTruthy()
  })

  it('an empty day swaps the timeline for one compact line and keeps replan reachable', async () => {
    vi.mocked(workdayReplan).mockResolvedValue({ proposals })
    await mountPlanWith({ unscheduled })

    // No 09:00–18:00 timeline and no zeroed load bar — one cheap line.
    expect(container.querySelector('[data-testid="day-timeline"]')).toBeNull()
    expect(container.textContent ?? '').not.toMatch(/(загрузка дня|day load)/)
    const line = container.querySelector('[data-testid="plan-empty"]') as HTMLElement
    expect(line).toBeTruthy()
    expect(line.textContent).toMatch(/(План пуст|The plan is empty)/)
    expect(line.style.padding).toBe('0.42rem 0.6rem')

    // «Не распределено» keeps the drag source (and inline scheduling) around.
    expect(container.textContent).toContain('Написать отчёт')

    // «Перепланировать» runs right from the empty line.
    await act(async () => { (container.querySelector('[data-testid="replan-empty"]') as HTMLButtonElement).click() })
    await settle()
    expect(vi.mocked(workdayReplan)).toHaveBeenCalledWith('2026-12-02', 'UTC')
    expect(container.textContent).toContain('Сдвинуть синхрон')
  })
})

describe('DayPlan now line', () => {
  it('renders the «now» line with the UTC clock chip inside the working window', async () => {
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(new Date('2026-12-02T11:30:00Z'))
    try {
      await mountPlan()
      const line = container.querySelector('[data-testid="now-line"]') as HTMLElement
      expect(line).toBeTruthy()
      // 11:30 UTC = 90 min into the 540-min window → 27.78%.
      expect(line.style.top).toBe('27.78%')
      expect(line.textContent).toBe('11:30')
    } finally {
      vi.useRealTimers()
    }
  })

  it('hides the «now» line outside the window and on another day', async () => {
    vi.useFakeTimers({ toFake: ['Date'] })
    try {
      vi.setSystemTime(new Date('2026-12-02T07:30:00Z'))
      await mountPlan()
      expect(container.querySelector('[data-testid="now-line"]')).toBeNull()

      act(() => root.unmount())
      container.remove()
      vi.setSystemTime(new Date('2026-12-03T12:00:00Z'))
      await mountPlan()
      expect(container.querySelector('[data-testid="now-line"]')).toBeNull()
    } finally {
      vi.useRealTimers()
    }
  })
})
