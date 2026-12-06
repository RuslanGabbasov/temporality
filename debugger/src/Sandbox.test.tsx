// @vitest-environment jsdom
import { act } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import Sandbox from './Sandbox'
import { I18nProvider } from './i18n'
import { en } from './locales/en'
import { ru } from './locales/ru'
import { workspaceApi, type SandboxProfile } from './workspaceApi'

// The runtime-mode selector (docs/sysbox-sandbox.md §3.2): the form offers
// standard Docker vs Sysbox, warns about the Sysbox admin rights, and warns
// that a mode flip recreates the sandbox with its temporary state lost.

vi.mock('./kernelApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./kernelApi')>()
  return {
    ...actual,
    whoami: vi.fn(async () => ({ subject: 'tester', role: 'admin', projects: [], auth_enabled: false })),
    buildSandboxStatus: vi.fn(async () => ({ running: false })),
  }
})

vi.mock('./workspaceApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./workspaceApi')>()
  return {
    ...actual,
    workspaceApi: {
      ...actual.workspaceApi,
      listSandboxProfiles: vi.fn(async () => ({ profiles: [] })),
    },
  }
})

function stubLocalStorage() {
  vi.stubGlobal('localStorage', {
    getItem: () => null,
    setItem: () => {},
    removeItem: () => {},
  })
}

// Carbon's inputs measure themselves with ResizeObserver, which jsdom lacks.
class ResizeObserverStub { observe() {} unobserve() {} disconnect() {} }
beforeAll(() => {
  ;(window as unknown as { ResizeObserver: unknown }).ResizeObserver = ResizeObserverStub
  ;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true
})

let root: Root | null = null
let container: HTMLElement | null = null

async function settle() {
  for (let i = 0; i < 5; i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })
  }
}

const profile = (overrides: Partial<SandboxProfile> = {}): SandboxProfile => ({
  id: 'qa-tools',
  name: 'QA tools',
  base: 'python',
  builtin: false,
  created_at: '2026-12-01T00:00:00Z',
  updated_at: '2026-12-01T00:00:00Z',
  ...overrides,
})

async function mountSandbox(profiles: SandboxProfile[]) {
  vi.mocked(workspaceApi.listSandboxProfiles).mockResolvedValue({ profiles })
  container = document.createElement('div')
  document.body.appendChild(container)
  const instance = createRoot(container)
  root = instance
  act(() => {
    instance.render(
      <I18nProvider>
        <Sandbox />
      </I18nProvider>,
    )
  })
  await settle()
}

async function openEdit() {
  const edit = [...container!.querySelectorAll('button')].find((b) => b.textContent?.trim() === en['sandbox.edit'])
  expect(edit, 'the Edit button').toBeTruthy()
  await act(async () => { edit!.click() })
  await settle()
}

async function pickRuntimeMode(value: 'standard' | 'sysbox') {
  const radio = container!.querySelector<HTMLInputElement>(`input[type="radio"][value="${value}"]`)
  expect(radio, `the ${value} radio`).toBeTruthy()
  await act(async () => { radio!.click() })
  await settle()
}

const text = () => container!.textContent ?? ''

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
  root = null
  container = null
  vi.unstubAllGlobals()
  vi.mocked(workspaceApi.listSandboxProfiles).mockClear()
})

describe('Sandbox profiles page', () => {
  it('renders the registry shell without crashing', () => {
    stubLocalStorage()
    const html = renderToStaticMarkup(
      <I18nProvider>
        <Sandbox />
      </I18nProvider>,
    )
    expect(html).toContain('Sandbox profiles')
    // The «Custom profile» button is writer-gated (whoami never resolves in
    // static markup), so the shell asserts on title and empty state only.
    expect(html).toContain('Nothing found.')
  })
})

describe('recipe-mode locale keys (AC-8)', () => {
  it('define every new sandbox recipe key in both locales', () => {
    const keys = [
      'sandbox.recipe_mode_legend',
      'sandbox.mode_base',
      'sandbox.mode_dockerfile',
      'sandbox.field_dockerfile',
      'sandbox.dockerfile_hint',
      'sandbox.dockerfile_checking',
      'sandbox.dockerfile_valid',
      'sandbox.dockerfile_invalid',
      'sandbox.dockerfile_save_hint',
      'sandbox.override_tag',
    ]
    for (const key of keys) {
      expect(ru[key], `ru ${key}`).toBeTruthy()
      expect(en[key], `en ${key}`).toBeTruthy()
    }
    expect(ru['sandbox.mode_base']).toBe('Собирать из базы')
    expect(ru['sandbox.mode_dockerfile']).toBe('Свой Dockerfile')
  })
})

describe('runtime-mode locale keys (docs/sysbox-sandbox.md §3.2)', () => {
  it('define every runtime-mode key in both locales', () => {
    const keys = [
      'sandbox.runtime_mode_legend',
      'sandbox.runtime_standard',
      'sandbox.runtime_sysbox',
      'sandbox.runtime_standard_desc',
      'sandbox.runtime_sysbox_desc',
      'sandbox.runtime_sysbox_warning',
      'sandbox.runtime_change_warning',
      'sandbox.runtime_tag_standard',
      'sandbox.runtime_tag_sysbox',
    ]
    for (const key of keys) {
      expect(ru[key], `ru ${key}`).toBeTruthy()
      expect(en[key], `en ${key}`).toBeTruthy()
    }
    expect(ru['sandbox.runtime_mode_legend']).toBe('Режим исполнения')
    expect(ru['sandbox.runtime_standard']).toBe('Стандартный Docker')
    expect(ru['sandbox.runtime_sysbox']).toBe('Sysbox (вложенный Docker)')
    expect(en['sandbox.runtime_standard']).toBe('Standard Docker')
    expect(en['sandbox.runtime_sysbox']).toBe('Sysbox (nested Docker)')
  })
})

describe('runtime-mode selector (docs/sysbox-sandbox.md §3.2)', () => {
  it('offers both modes in the profile form', async () => {
    await mountSandbox([profile()])
    await openEdit()
    expect(text()).toContain(en['sandbox.runtime_mode_legend'])
    expect(text()).toContain(en['sandbox.runtime_standard'])
    expect(text()).toContain(en['sandbox.runtime_sysbox'])
    expect(text()).toContain(en['sandbox.runtime_standard_desc'])
  })

  it('shows the Sysbox admin-rights warning when Sysbox is selected', async () => {
    await mountSandbox([profile()])
    await openEdit()
    expect(text()).not.toContain(en['sandbox.runtime_sysbox_warning'])
    await pickRuntimeMode('sysbox')
    expect(text()).toContain(en['sandbox.runtime_sysbox_desc'])
    expect(text()).toContain(en['sandbox.runtime_sysbox_warning'])
  })

  it('warns that a mode change recreates the sandbox', async () => {
    await mountSandbox([profile()])
    await openEdit()
    // The stored mode is standard — picking it back keeps the form quiet.
    expect(text()).not.toContain(en['sandbox.runtime_change_warning'])
    await pickRuntimeMode('sysbox')
    expect(text()).toContain(en['sandbox.runtime_change_warning'])
  })

  it('warns on the sysbox → standard flip too, and stays quiet without a flip', async () => {
    await mountSandbox([profile({ runtime_mode: 'sysbox' })])
    await openEdit()
    // Opening the edit preselects the stored mode: no change warning yet.
    expect(text()).not.toContain(en['sandbox.runtime_change_warning'])
    await pickRuntimeMode('standard')
    expect(text()).toContain(en['sandbox.runtime_change_warning'])
    expect(text()).not.toContain(en['sandbox.runtime_sysbox_warning'])
  })

  it('shows the mode badge on the profile card', async () => {
    await mountSandbox([profile({ runtime_mode: 'sysbox' })])
    expect(text()).toContain(en['sandbox.runtime_tag_sysbox'])
    // The card badge alone never triggers the recreation warning.
    expect(text()).not.toContain(en['sandbox.runtime_change_warning'])
  })

  it('defaults a profile without the field to the standard badge', async () => {
    await mountSandbox([profile()])
    expect(text()).toContain(en['sandbox.runtime_tag_standard'])
    expect(text()).not.toContain(en['sandbox.runtime_tag_sysbox'])
  })
})
