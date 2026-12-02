// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, describe, expect, it } from 'vitest'
import AiBadge from './AiBadge'
import { I18nProvider } from '../i18n'

// The AI visual language (ТЗ §12.4): a model suggestion is always visually
// distinct from a user fact, and its confidence + justification are one hover
// away. This is an acceptance criterion — pin the mechanics here.

let root: Root
let container: HTMLElement

function mount(node: React.ReactNode) {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => { root.render(<I18nProvider>{node}</I18nProvider>) })
}

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
})

describe('AiBadge', () => {
  it('marks AI values differently from facts and shows confidence', () => {
    mount(
      <div>
        <AiBadge source="user" justification="срок назван пользователем">2026-12-05</AiBadge>
        <AiBadge source="model" confidence="low" justification="похоже на срок из текста">2026-12-05</AiBadge>
      </div>,
    )

    const fact = container.querySelector('[data-ai="user"]') as HTMLElement
    const guess = container.querySelector('[data-ai="model"]') as HTMLElement
    expect(fact).toBeTruthy()
    expect(guess).toBeTruthy()

    // Facts are plain: no AI confidence marker, no icon.
    expect(fact.getAttribute('data-confidence')).toBeNull()
    expect(fact.querySelector('svg')).toBeNull()

    // AI guesses carry the confidence and the sparkle icon.
    expect(guess.getAttribute('data-confidence')).toBe('low')
    expect(guess.querySelector('svg')).toBeTruthy()

    // The tooltip explains what the marker means (confidence + justification).
    const tip = guess.getAttribute('title') ?? ''
    expect(tip).toMatch(/(confidence|уверенность)/)
    expect(tip).toMatch(/low|низкая/)
    expect(tip).toContain('похоже на срок из текста')
    const factTip = fact.getAttribute('title') ?? ''
    expect(factTip).toMatch(/(fact|факт)/)
  })

  it('renders provenance-from-context as its own marker', () => {
    mount(<AiBadge source="context" justification="встреча в календаре">Встреча</AiBadge>)
    const context = container.querySelector('[data-ai="context"]') as HTMLElement
    expect(context).toBeTruthy()
    expect(context.querySelector('svg')).toBeTruthy()
    expect(context.getAttribute('title')).toMatch(/(from context|из контекста)/)
  })
})
