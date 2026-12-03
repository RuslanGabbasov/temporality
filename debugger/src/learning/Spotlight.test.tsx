// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeAll, describe, expect, it } from 'vitest'
import { Spotlight } from './Spotlight'
import { LearningTarget } from './LearningTarget'
import { getLearningElement, learningTargetRect } from './registry'
import { sectionPathFor } from '../Layout'

// The mentor's highlight must follow conditional UI: the «На согласование»
// button exists only for a selected draft, the delegation toggle only under
// its form tab. A single lookup at mount pinned such steps to «элемент не
// найден» for the rest of the step — the spotlight keeps looking instead.

const LABELS: Record<string, string> = {
  'nav.dashboard': 'Дашборд',
  'nav.workspace': 'Главная',
  'nav.settings': 'Настройки',
  'nav.group_infra': 'Инфраструктура',
  'nav.providers': 'Провайдеры',
  'nav.group_agents': 'Агенты и автоматизация',
  'nav.agents': 'Агенты',
  'dashboard.tab_work': 'Работа',
}
const t = (key: string) => LABELS[key] ?? key

describe('Spotlight follows a late target', () => {
  let host: HTMLDivElement
  let root: Root
  const raf = () => new Promise<void>((resolve) => window.requestAnimationFrame(() => resolve()))

  beforeAll(() => {
    // jsdom has no layout: give every element a fixed box so «rendered» is
    // decidable (a literal object — calling another element's rect here would
    // re-enter this same mock).
    const box = { width: 120, height: 32, top: 100, left: 100, right: 220, bottom: 132, x: 100, y: 100, toJSON: () => ({}) } as DOMRect
    window.HTMLElement.prototype.getBoundingClientRect = () => box
    window.HTMLElement.prototype.scrollIntoView = () => {}
  })

  afterEach(async () => {
    await act(async () => root.unmount())
    host.remove()
    document.body.querySelectorAll('[data-learn]').forEach((n) => n.remove())
  })

  const mount = async (node: React.ReactNode) => {
    await act(async () => {
      host = document.createElement('div')
      document.body.appendChild(host)
      root = createRoot(host)
      root.render(node)
    })
  }

  it('starts as a centered card and highlights once the target mounts', async () => {
    await mount(
      <Spotlight plan={{ targetId: 'artifact.approval.rules', explanation: 'Кнопка у выбранного черновика', mode: 'guided' }} onClose={() => {}} />,
    )
    // No border box yet — only the explanation card.
    const borders = () => [...document.body.querySelectorAll('div')].filter((d) => d.style.border?.startsWith('2px solid'))
    expect(borders()).toHaveLength(0)
    expect(document.body.textContent).toContain('элемент появится после действия')

    // The user selects a draft: the button mounts AFTER the spotlight did.
    await act(async () => {
      const btn = document.createElement('button')
      btn.setAttribute('data-learn', 'artifact.approval.rules')
      btn.textContent = 'На согласование'
      host.appendChild(btn)
    })
    await act(raf)
    await act(raf)
    expect(borders()).toHaveLength(1)
    expect(document.body.textContent).not.toContain('элемент появится после действия')
  })

  it('resolves a display:contents wrapper to its child box', async () => {
    await mount(
      <LearningTarget id="agent.delegation.configuration">
        <button>Delegate to other agents</button>
      </LearningTarget>,
    )
    const el = getLearningElement('agent.delegation.configuration')
    expect(el?.tagName).toBe('BUTTON')
    expect(learningTargetRect('agent.delegation.configuration')?.width).toBe(120)
  })
})

describe('sectionPathFor names the menu path a lesson step leads by', () => {
  it('primary nav, settings dropdown and dashboard tabs', () => {
    expect(sectionPathFor('/workspace', '', t)).toEqual(['Главная'])
    expect(sectionPathFor('/providers', '?project=omni', t)).toEqual(['Настройки', 'Инфраструктура', 'Провайдеры'])
    expect(sectionPathFor('/dashboard', '?tab=work&project=omni', t)).toEqual(['Дашборд', 'Работа'])
    expect(sectionPathFor('/dashboard', '', t)).toEqual(['Дашборд'])
    // The Settings group label is not an agent-config label: a page under a
    // group is reached THROUGH the group.
    expect(sectionPathFor('/agent-config', '', t)).toEqual(['Настройки', 'Агенты и автоматизация', 'Агенты'])
    expect(sectionPathFor('/unknown', '', t)).toEqual([])
  })
})
