// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import PersonalBrief from './PersonalBrief'
import { I18nProvider } from '../i18n'
import { dashboardBrief } from '../kernelApi'

// «Мой день»: ONE heading. The brief's own line (date · source label ·
// «Обновить») is folded into the WorkDay header as `headerExtra`, and the fact
// cards (approvals, runs, learning, spend) ride the WorkDay right rail through
// the `aside` slot — one coherent two-column page, the facts after Входящие and
// Ожидания. The approvals card caps its list at three rows and links to the
// full list («Все N согласований →»).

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

// WorkDay is covered by its own tests; here only the header contract and the
// `aside` slot matter — the mock renders both.
vi.mock('../workday/WorkDay', () => ({
  default: ({ summary, headerExtra, aside }: { summary?: string[]; headerExtra?: React.ReactNode; aside?: React.ReactNode }) => (
    <header data-testid="workday-header">
      <span data-testid="workday-date">среда, 2 декабря</span>
      <span data-testid="workday-extra">{headerExtra}</span>
      <ul data-testid="workday-summary">{(summary ?? []).map((s) => <li key={s}>{s}</li>)}</ul>
      <div data-testid="workday-aside">{aside}</div>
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
  window.history.replaceState(null, '', '/')
  vi.mocked(dashboardBrief).mockClear()
})

describe('PersonalBrief', () => {
  it('renders the day heading exactly once: the brief line is folded into the WorkDay header', async () => {
    await mount()
    // Only WorkDay draws the date; PersonalBrief no longer draws its own.
    expect(container.querySelectorAll('[data-testid="workday-date"]')).toHaveLength(1)
    expect(container.textContent?.match(/среда, 2 декабря/g)?.length).toBe(1)
    // The source label and «Refresh» live inside that same header row —
    // the summary chip rides meta weight, not the faintest tone.
    const extra = container.querySelector('[data-testid="workday-extra"]') as HTMLElement
    expect(extra.textContent).toContain('supervisor summary')
    expect(extra.textContent).toContain('Refresh')
    // The summary chip text rides --tm-text-2, not the faintest tone.
    const label = extra.querySelector('span') as HTMLElement
    expect(label.style.color).toContain('text-2')
    // And the narrative bullets still feed Фокус дня through `summary`.
    expect(container.querySelector('[data-testid="workday-summary"]')?.textContent).toContain('Сводка')
  })

  it('the fact cards ride the WorkDay right rail through `aside`, in importance order', async () => {
    await mount()
    // The facts render inside WorkDay's aside slot (the right rail), not in a
    // grid below the page.
    const aside = container.querySelector('[data-testid="workday-aside"]') as HTMLElement
    expect(aside).toBeTruthy()
    const facts = aside.querySelector('[data-testid="myday-facts"]') as HTMLElement
    expect(facts).toBeTruthy()
    expect(container.querySelector('[data-testid="workday-header"] > [data-testid="myday-facts"]')).toBeNull()

    // Order = importance: Согласования → Запуски → Метрики (сводка за месяц) →
    // Обучение.
    const ids = [...facts.querySelectorAll(':scope > section')].map((s) => s.getAttribute('data-testid'))
    expect(ids).toEqual(['facts-approvals', 'facts-runs', 'facts-metrics', 'facts-learning'])
  })

  it('caps the approvals list at three rows and links to the full list', async () => {
    const approvals = Array.from({ length: 5 }, (_, i) => ({
      review_id: `r${i}`, artifact_id: `a${i}`, artifact_title: `Артефакт ${i}`,
      requested_at: `2026-12-02T0${i}:00:00Z`, origin_user: '', mode: '',
    }))
    vi.mocked(dashboardBrief).mockResolvedValueOnce({
      brief: {
        day: '2026-12-02', source: 'model', summary: [], approvals,
        running: [], failed: [], recent: [], learning: { active: false, done: 0, total: 0 },
        metrics: { month: '2026-12', runs: 0, failed_runs: 0, tokens: 0, cost_usd: 0 },
      },
    } as never)
    await mount()

    const card = container.querySelector('[data-testid="facts-approvals"]')!
    // Newest first as before, but only three rows — and no «+N» overflow line.
    const rows = [...card.querySelectorAll('[data-testid="approval-row"]')]
    expect(rows).toHaveLength(3)
    expect(rows[0].textContent).toContain('Артефакт 0')
    expect(card.textContent).not.toMatch(/\+2/)

    // «Все N согласований →» navigates to /artifacts; the per-row links stay
    // clickable to the artifact, and «Открыть артефакты →» is kept.
    const all = card.querySelector('[data-testid="approvals-all"]') as HTMLButtonElement
    expect(all.textContent).toContain('All 5 approvals')
    await act(async () => { all.click() })
    await settle()
    expect(window.location.pathname).toBe('/artifacts')
    expect(card.textContent).toContain('Open artifacts')

    const firstRowLink = rows[1].querySelector('button') as HTMLButtonElement
    await act(async () => { firstRowLink.click() })
    await settle()
    expect(window.location.pathname).toBe('/artifacts')
    expect(window.location.search).toBe('?id=a1')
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
