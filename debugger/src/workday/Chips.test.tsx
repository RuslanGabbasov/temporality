// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, describe, expect, it } from 'vitest'
import { LoadBar, LoadChip } from './Chips'
import { I18nProvider } from '../i18n'
import type { WorkdayLoad } from './types'

// LoadBar (ТЗ §8.4): the meeting segment + the meeting_minutes label —
// meetings count toward the overload alongside scheduled + estimated.

let root: Root
let container: HTMLElement

async function settle() {
  for (let i = 0; i < 5; i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })
  }
}

async function mountBar(load: WorkdayLoad) {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root.render(
      <I18nProvider>
        <LoadBar load={load} />
      </I18nProvider>,
    )
  })
  await settle()
}

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
})

// The load headline («загрузка дня: X / 8ч») must show the COMMITTED minutes —
// sessions + busy meetings + due-work estimates. A meetings-only day rendered
// «0:00 / 8ч» everywhere while the timeline was full of Exchange slots
// (2026-12-02).
describe('load headline', () => {
  const load: WorkdayLoad = {
    capacity_minutes: 480, scheduled_minutes: 60, estimated_minutes: 30,
    committed_minutes: 210, meeting_minutes: 150, overloaded: false, actual_minutes: null,
  }

  it('renders the day load from committed minutes, not just scheduled', async () => {
    await mountBar(load)
    const headline = container.querySelector('[data-testid="load-headline"]') as HTMLElement
    expect(headline).toBeTruthy()
    expect(headline.textContent).toContain('3:30')
  })

  it('shows the same committed number on the compact chip', async () => {
    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)
    act(() => {
      root.render(
        <I18nProvider>
          <LoadChip load={load} />
        </I18nProvider>,
      )
    })
    await settle()
    const chip = container.querySelector('[data-load-overloaded]') as HTMLElement
    expect(chip).toBeTruthy()
    expect(chip.textContent).toContain('3:30')
  })
})

describe('LoadBar meeting segment', () => {
  it('shows the meeting minutes label and the meeting segment', async () => {
    await mountBar({
      capacity_minutes: 480, scheduled_minutes: 240, estimated_minutes: 300,
      committed_minutes: 330, overloaded: false, actual_minutes: null, meeting_minutes: 90,
    })
    const label = container.querySelector('[data-testid="load-meetings"]') as HTMLElement
    expect(label).toBeTruthy()
    expect(label.textContent).toMatch(/(meetings|встречи)/)
    expect(label.textContent).toContain('1:30')

    const segment = container.querySelector('[data-testid="load-meetings-segment"]') as HTMLElement
    expect(segment).toBeTruthy()
    // 90 of the 480-minute capacity.
    expect(segment.style.width).toBe('19%')
  })

  it('degrades to «0:00» and no segment without meeting minutes', async () => {
    await mountBar({
      capacity_minutes: 480, scheduled_minutes: 120, estimated_minutes: 120,
      committed_minutes: 120, overloaded: false,
    })
    const label = container.querySelector('[data-testid="load-meetings"]') as HTMLElement
    expect(label.textContent).toContain('0:00')
    expect(container.querySelector('[data-testid="load-meetings-segment"]')).toBeNull()
  })
})
