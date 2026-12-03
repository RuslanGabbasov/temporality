// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, describe, expect, it, vi } from 'vitest'
import Conflicts from './Conflicts'
import { I18nProvider } from '../i18n'
import type { WorkConflict } from '../kernelApi'

// Conflicts (ТЗ §7.3/§8.4): the meeting conflict names the meeting in the
// message — a «cal-…» id in task_ids must never render as a task link (a
// meeting is read-only and has no task to open); the title links sit on their
// own line; the «Перепланировать» action fetches the proposals the hint
// mentions.

let root: Root
let container: HTMLElement

async function settle() {
  for (let i = 0; i < 5; i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })
  }
}

async function mount(conflicts: WorkConflict[], props: Partial<Parameters<typeof Conflicts>[0]> = {}) {
  if (root) {
    act(() => root.unmount())
    container?.remove()
  }
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root.render(
      <I18nProvider>
        <Conflicts conflicts={conflicts} {...props} />
      </I18nProvider>,
    )
  })
  await settle()
}

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
  localStorage.removeItem('temporality.workday.ignored_conflicts')
})

const meetingConflict: WorkConflict = {
  kind: 'meeting',
  message: '«Доклад по внедрению ИИ в разработке Directum Omni» перекрывает встречу «Обед»',
  task_ids: ['t-report', 'cal-ce-46d8038f81ed0790'],
}

describe('Conflicts card', () => {
  it('renders a cal-… id as nothing — only real tasks become links', async () => {
    await mount([meetingConflict], { titleOf: (id) => (id === 't-report' ? 'Доклад по внедрению ИИ' : undefined) })
    const links = [...container.querySelectorAll('[data-testid="conflict-task-link"]')]
    expect(links.map((b) => b.textContent)).toEqual(['Доклад по внедрению ИИ'])
    expect(container.textContent).not.toContain('cal-ce-')
    // The meeting title lives in the server message.
    expect(container.textContent).toContain('встречу «Обед»')
  })

  it('falls back to the raw id for unknown real tasks', async () => {
    await mount([meetingConflict])
    const links = [...container.querySelectorAll('[data-testid="conflict-task-link"]')]
    expect(links.map((b) => b.textContent)).toEqual(['t-report'])
  })

  it('offers the replan action the hint talks about', async () => {
    const onReplan = vi.fn()
    await mount([meetingConflict], { onReplan })
    const button = container.querySelector('[data-testid="conflicts-replan"]') as HTMLButtonElement
    expect(button).toBeTruthy()
    act(() => { button.click() })
    expect(onReplan).toHaveBeenCalledTimes(1)
  })

  it('renders nothing without conflicts', async () => {
    await mount([])
    expect(container.querySelector('[data-testid="conflicts-card"]')).toBeNull()
  })
})

describe('Conflicts ignore', () => {
  const lunch: WorkConflict = {
    kind: 'meeting',
    message: '«Доклад по внедрению ИИ в разработке Directum Omni» перекрывает встречу «Обед»',
    task_ids: ['t-report'],
  }
  const review: WorkConflict = {
    kind: 'meeting',
    message: '«Доклад по внедрению ИИ в разработке Directum Omni» перекрывает встречу «Агентная разработка в БЕ R&D»',
    task_ids: ['t-report'],
  }

  it('hides only the ignored row and keeps the rest visible', async () => {
    await mount([lunch, review], { date: '2026-12-03' })
    expect(container.querySelectorAll('[data-testid="conflict-row"]').length).toBe(2)
    const firstIgnore = container.querySelectorAll('[data-testid="conflict-ignore"]')[0] as HTMLButtonElement
    act(() => { firstIgnore.click() })
    await settle()
    expect(container.querySelectorAll('[data-testid="conflict-row"]').length).toBe(1)
    expect(container.textContent).toContain('Агентная разработка в БЕ R&D')
    expect(container.textContent).not.toContain('«Обед»')
  })

  it('keeps the dismissal for the same date after a remount, warns again on another day', async () => {
    await mount([lunch], { date: '2026-12-03' })
    act(() => { (container.querySelector('[data-testid="conflict-ignore"]') as HTMLButtonElement).click() })
    await settle()
    expect(container.querySelector('[data-testid="conflicts-card"]')).toBeNull()

    // Same day, fresh mount (page reload): the sacrificed meeting stays ignored.
    await mount([lunch], { date: '2026-12-03' })
    expect(container.querySelector('[data-testid="conflicts-card"]')).toBeNull()

    // A new day re-warns — the decision was about that day's schedule.
    await mount([lunch], { date: '2026-12-04' })
    expect(container.querySelector('[data-testid="conflicts-card"]')).toBeTruthy()
  })

  it('ignores each conflict independently', async () => {
    await mount([lunch, review], { date: '2026-12-03' })
    const buttons = [...container.querySelectorAll('[data-testid="conflict-ignore"]')] as HTMLButtonElement[]
    act(() => { buttons[1].click() })
    await settle()
    expect(container.textContent).toContain('«Обед»')
    expect(container.textContent).not.toContain('Агентная разработка в БЕ R&D')
  })
})
