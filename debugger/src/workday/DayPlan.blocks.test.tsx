// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import DayPlan from './DayPlan'
import { I18nProvider } from '../i18n'
import type { WorkConflict, WorkTask, WorkdayBlock, WorkdayLoad } from '../kernelApi'
import {
  createWorkTaskBlock, deleteWorkTaskBlock, updateWorkTask, updateWorkTaskBlock,
  workdayReplan, workdayReplanApply,
} from '../kernelApi'

// Block quick actions (§7.2): «Разделить» = PATCH first half + POST second,
// «Объединить» = PATCH one + DELETE other, «Убрать» = DELETE (task mirror for
// synthetic blocks), duration edit = PATCH end. Conflicts (§7.3) render as a
// warning card with links to the affected tasks.

vi.mock('../kernelApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../kernelApi')>()
  return {
    ...actual,
    updateWorkTask: vi.fn(async () => ({ task: {} })),
    updateWorkTaskBlock: vi.fn(async () => ({ block: {} })),
    createWorkTaskBlock: vi.fn(async () => ({ block: {} })),
    deleteWorkTaskBlock: vi.fn(async () => ({ deleted: true })),
    workdayReplan: vi.fn(async () => ({ proposals: [] })),
    workdayReplanApply: vi.fn(async () => ({ updated: [] })),
    workTasks: vi.fn(async () => ({ tasks: [], total: 0 })),
    workday: vi.fn(async () => ({ date: '2026-12-02', span: 'week', days: [] })),
  }
})

const blocks: WorkdayBlock[] = [
  { id: 'b1', task_id: 't-1', title: 'Глубокая работа', start: '2026-12-02T09:00:00Z', end: '2026-12-02T11:00:00Z', kind: 'focus' },
  { id: 'b2', task_id: 't-1', title: 'Доработка', start: '2026-12-02T11:00:00Z', end: '2026-12-02T12:00:00Z', kind: 'task' },
  { task_id: 't-3', title: 'Синтетический', start: '2026-12-02T14:00:00Z', end: '2026-12-02T15:00:00Z', kind: 'task' },
]

const load: WorkdayLoad = {
  capacity_minutes: 480, scheduled_minutes: 180, estimated_minutes: 180,
  committed_minutes: 180, overloaded: false, actual_minutes: 30,
}

const unscheduled: WorkTask[] = []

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
          free={[]}
          unscheduled={unscheduled}
          load={load}
          conflicts={conflicts}
          onChanged={() => {}}
          onOpenTask={onOpenTask}
        />
      </I18nProvider>,
    )
  })
  await settle()
  return { onOpenTask }
}

async function click(el: Element | null | undefined) {
  expect(el).toBeTruthy()
  await act(async () => { (el as HTMLElement).click() })
  await settle()
}

function button(testid: string): HTMLButtonElement {
  return container.querySelector(`[data-testid="${testid}"]`) as HTMLButtonElement
}

beforeAll(() => {
  class ResizeObserverStub { observe() {} unobserve() {} disconnect() {} }
  ;(window as unknown as { ResizeObserver: unknown }).ResizeObserver = ResizeObserverStub
})

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
  vi.mocked(updateWorkTask).mockClear()
  vi.mocked(updateWorkTaskBlock).mockClear()
  vi.mocked(createWorkTaskBlock).mockClear()
  vi.mocked(deleteWorkTaskBlock).mockClear()
})

describe('block quick actions', () => {
  it('«Разделить» PATCHes the first half and POSTs the second', async () => {
    await mountPlan()
    await click(container.querySelector('[data-testid="timeline-block-0"]'))
    expect(button('block-split').disabled).toBe(false)
    await click(button('block-split'))

    expect(vi.mocked(updateWorkTaskBlock)).toHaveBeenCalledWith('b1', {
      start: '2026-12-02T09:00:00Z', end: '2026-12-02T10:00:00Z',
    })
    expect(vi.mocked(createWorkTaskBlock)).toHaveBeenCalledWith('t-1', expect.objectContaining({
      start: '2026-12-02T10:00:00Z', end: '2026-12-02T11:00:00Z', kind: 'focus',
    }))
    expect(vi.mocked(deleteWorkTaskBlock)).not.toHaveBeenCalled()
  })

  it('«Объединить» merges with the next block of the task — PATCH one + DELETE other', async () => {
    await mountPlan()
    await click(container.querySelector('[data-testid="timeline-block-0"]'))
    expect(button('block-merge').disabled).toBe(false)
    await click(button('block-merge'))

    expect(vi.mocked(updateWorkTaskBlock)).toHaveBeenCalledWith('b1', {
      start: '2026-12-02T09:00:00Z', end: '2026-12-02T12:00:00Z',
    })
    expect(vi.mocked(deleteWorkTaskBlock)).toHaveBeenCalledWith('b2')
    expect(vi.mocked(createWorkTaskBlock)).not.toHaveBeenCalled()
  })

  it('«Убрать» DELETEs a real block and clears the mirror of a synthetic one', async () => {
    await mountPlan()
    await click(container.querySelector('[data-testid="timeline-block-0"]'))
    await click(button('block-remove'))
    expect(vi.mocked(deleteWorkTaskBlock)).toHaveBeenCalledWith('b1')

    await click(container.querySelector('[data-testid="timeline-block-2"]'))
    await click(button('block-remove'))
    expect(vi.mocked(updateWorkTask)).toHaveBeenCalledWith('t-3', { scheduled_start: null, scheduled_end: null })
  })

  it('the duration edit PATCHes the block end', async () => {
    await mountPlan()
    await click(container.querySelector('[data-testid="timeline-block-0"]'))
    const input = container.querySelector('[data-testid="block-actions"] input[type="number"]') as HTMLInputElement
    const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
    await act(async () => {
      setValue.call(input, '30')
      input.dispatchEvent(new Event('input', { bubbles: true }))
    })
    await settle()
    await click(button('block-duration'))

    expect(vi.mocked(updateWorkTaskBlock)).toHaveBeenCalledWith('b1', { end: '2026-12-02T09:30:00.000Z' })
  })

  it('переносы shift the block dates', async () => {
    await mountPlan()
    await click(container.querySelector('[data-testid="timeline-block-0"]'))
    // The postpones sit behind the calendar toggle; the popover closes after a pick.
    await click(button('block-postpone-toggle'))
    await click(button('block-tomorrow'))
    expect(vi.mocked(updateWorkTaskBlock)).toHaveBeenCalledWith('b1', {
      start: '2026-12-03T09:00:00.000Z', end: '2026-12-03T11:00:00.000Z',
    })

    await click(container.querySelector('[data-testid="timeline-block-0"]'))
    await click(button('block-postpone-toggle'))
    await click(button('block-next-week'))
    expect(vi.mocked(updateWorkTaskBlock)).toHaveBeenCalledWith('b1', {
      start: '2026-12-09T09:00:00.000Z', end: '2026-12-09T11:00:00.000Z',
    })
  })
})

describe('conflicts card', () => {
  const conflicts: WorkConflict[] = [
    { kind: 'overlap', message: 'Блоки пересекаются', task_ids: ['t-1'] },
    { kind: 'capacity', message: 'План больше приёмки', task_ids: ['t-1', 't-3'] },
  ]

  it('renders kind icons, messages and affected task links', async () => {
    const { onOpenTask } = await mountPlan(conflicts)
    const card = container.querySelector('[data-testid="conflicts-card"]')!
    expect(card).toBeTruthy()
    const rows = container.querySelectorAll('[data-testid="conflict-row"]')
    expect(rows.length).toBe(2)
    expect(rows[0].textContent).toContain('Блоки пересекаются')
    expect(rows[0].textContent).toMatch(/(block overlap|пересечение блоков)/)
    expect(rows[1].textContent).toMatch(/(day overloaded|перегрузка дня)/)

    // Affected task links open the task card in the list (the row also has
    // the «Игнорировать» action — not counted here).
    const links = rows[1].querySelectorAll('[data-testid="conflict-task-link"]')
    expect(links.length).toBe(2)
    await click(links[0])
    expect(onOpenTask).toHaveBeenCalledWith('t-1')
  })

  it('stays hidden without conflicts', async () => {
    await mountPlan([])
    expect(container.querySelector('[data-testid="conflicts-card"]')).toBeNull()
  })
})
