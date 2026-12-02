// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, describe, expect, it } from 'vitest'
import { LoadBar } from './Chips'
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
