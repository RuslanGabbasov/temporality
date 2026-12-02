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
