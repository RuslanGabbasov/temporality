// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import PersonalBrief from './PersonalBrief'
import { I18nProvider } from '../i18n'
import { dashboardBrief } from '../kernelApi'

// «Мой день»: ONE heading. The brief's own line (date · source label ·
// «Обновить») used to stack on top of WorkDay's header (date · load · …) —
// a double heading. Now the source label and the refresh button are passed
// into WorkDay as `headerExtra`, and the fact sections (approvals, runs,
// learning, spend) sit in one auto-fitting row instead of a 2×2 grid.

vi.mock('../kernelApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../kernelApi')>()
  return {
    ...actual,
    dashboardBrief: vi.fn(async () => ({
      brief: {
        day: '2026-12-02',
        source: 'model',
        summary: ['Сводка: три важных дела'],
        approvals: [{ review_id: 'r1', artifact_id: 'a1', artifact_title: 'Смета', requested_at: '2026-12-02T09:00:00Z', origin_user: 'Иван', mode: 'review' }],
        running: [{ run_id: 'run-1', project: 'omni', status: 'running', at: '2026-12-02T09:30:00Z' }],
        failed: [],
        recent: [],
        learning: { active: false, done: 0, total: 0 },
        metrics: { month: '2026-12', runs: 12, failed_runs: 1, tokens: 1000, cost_usd: 0.5 },
      },
    })),
  }
})

// WorkDay is covered by its own tests; here only the header contract matters.
vi.mock('../workday/WorkDay', () => ({
  default: ({ summary, headerExtra }: { summary?: string[]; headerExtra?: React.ReactNode }) => (
    <header data-testid="workday-header">
      <span data-testid="workday-date">среда, 2 декабря</span>
      <span data-testid="workday-extra">{headerExtra}</span>
      <ul data-testid="workday-summary">{(summary ?? []).map((s) => <li key={s}>{s}</li>)}</ul>
    </header>
  ),
}))

let root: Root
let container: HTMLElement

async function settle() {
  for (let i = 0; i < 5; i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })
  }
}

async function mount() {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root.render(
      <I18nProvider>
        <PersonalBrief />
      </I18nProvider>,
    )
  })
  await settle()
}

beforeAll(() => { localStorage.setItem('temporality_locale', 'en') })

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
  vi.mocked(dashboardBrief).mockClear()
})

describe('PersonalBrief', () => {
  it('renders the day heading exactly once: the brief line is folded into the WorkDay header', async () => {
    await mount()
    // Only WorkDay draws the date; PersonalBrief no longer draws its own.
    expect(container.querySelectorAll('[data-testid="workday-date"]')).toHaveLength(1)
    expect(container.textContent?.match(/среда, 2 декабря/g)?.length).toBe(1)
    // The source label and «Refresh» live inside that same header row.
    const extra = container.querySelector('[data-testid="workday-extra"]') as HTMLElement
    expect(extra.textContent).toContain('supervisor summary')
    expect(extra.textContent).toContain('Refresh')
    // And the narrative bullets still feed Фокус дня through `summary`.
    expect(container.querySelector('[data-testid="workday-summary"]')?.textContent).toContain('Сводка')
  })

  it('the fact sections share one auto-fitting grid: approvals next to runs, learning next to spend', async () => {
    await mount()
    const facts = container.querySelector('[data-testid="myday-facts"]') as HTMLElement
    expect(facts).toBeTruthy()
    expect(facts.style.gridTemplateColumns).toBe('repeat(auto-fit, minmax(17rem, 1fr))')
    const titles = [...facts.querySelectorAll(':scope > section')].map((s) => s.querySelector('div')?.textContent?.trim())
    expect(titles[0]).toContain('Approvals')
    expect(titles[1]).toContain('Runs')
    expect(titles[2]).toContain('Learning')
    expect(titles[3]).toContain('For 2026-12')
    // Four siblings, one grid — not two columns of two stacked cards.
    expect(facts.querySelectorAll(':scope > section')).toHaveLength(4)
    expect(facts.querySelectorAll(':scope > div')).toHaveLength(0)
  })

  it('«Обновить» refreshes the brief through the header button', async () => {
    await mount()
    const refresh = [...container.querySelectorAll('button')].find((b) => b.textContent?.includes('Refresh'))!
    expect(refresh).toBeTruthy()
    expect(dashboardBrief).toHaveBeenCalledTimes(1)
    await act(async () => { refresh.click() })
    await settle()
    expect(dashboardBrief).toHaveBeenLastCalledWith(true)
  })
})
