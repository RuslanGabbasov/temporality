// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it, vi } from 'vitest'
import Skills from './Skills'
import { I18nProvider } from './i18n'

vi.mock('./orgUnits', () => ({
  useOrgUnits: () => ({ units: [], flat: [], byId: new Map(), isAdmin: false }),
  OrgBadge: () => null,
  OrgUnitSelect: () => null,
}))
vi.mock('./workspaceApi', () => ({
  workspaceApi: {
    listSkills: async () => ({ skills: [
      { id: 'pending', name: 'Pending skill', description: 'deploy', version: '1', pending_drafts: 2 },
      { id: 'settled', name: 'Settled skill', description: 'deploy', version: '1', pending_drafts: 0 },
      { id: 'legacy', name: 'Legacy skill', description: 'review', version: '1' },
    ].map((skill) => ({ ...skill, markdown: '', manifest: {} })) }),
    listMCPTools: async () => ({}),
    listMCPServers: async () => ({}),
    listSkillVersions: async () => ({}),
    listSkillExecutions: async () => ({}),
    listSkillMemory: async () => ({}),
  },
}))

it('combines evolution and text filters, treats missing counts as zero and allows resetting', async () => {
  localStorage.setItem('temporality_locale', 'en')
  const container = document.createElement('div')
  document.body.appendChild(container)
  const root = createRoot(container)
  try {
    await act(async () => { root.render(<I18nProvider><Skills /></I18nProvider>) })
    const select = container.querySelector<HTMLSelectElement>('select[aria-label="Evolution"]')!
    const ids = () => [...container.querySelectorAll('[id^="skill-enabled-"]')].map((el) => el.id).filter((id) => ['skill-enabled-pending', 'skill-enabled-settled', 'skill-enabled-legacy'].includes(id))
    const choose = async (value: string) => {
      await act(async () => { select.value = value; select.dispatchEvent(new Event('change', { bubbles: true })) })
    }
    expect(ids()).toHaveLength(3)
    await choose('pending')
    expect(ids()).toEqual(['skill-enabled-pending'])
    await choose('none')
    expect(ids()).toEqual(['skill-enabled-settled', 'skill-enabled-legacy'])
    const search = container.querySelector<HTMLInputElement>('input[type="search"]')!
    const searchFor = async (value: string) => {
      await act(async () => {
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(search, value)
        search.dispatchEvent(new Event('input', { bubbles: true }))
      })
    }
    await searchFor('DEPLOY')
    expect(ids()).toEqual(['skill-enabled-settled'])
    await searchFor('missing')
    expect(ids()).toEqual([])
    expect(container.textContent).toContain('No skills match the filters.')
    await searchFor('')
    await choose('')
    expect(ids()).toHaveLength(3)
  } finally {
    act(() => root.unmount())
    container.remove()
    localStorage.clear()
  }
})
