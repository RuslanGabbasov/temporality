// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import Storage from './Storage'
import { I18nProvider } from './i18n'
import type { StoragePolicies, StorageSnapshot, StorageSweepBody, StorageSweepResult } from './kernelApi'

// Stale worktree retention in the UI (docs/sandbox-storage.md §3.5): the sweep
// dialog gains the «Мёртвые worktree» area, and the policy dialog gains the
// workspace_worktree_ttl_hours field — both wired to the same age-only,
// policy-driven kernel area the Go tests pin down.

class ResizeObserverStub { observe() {} unobserve() {} disconnect() {} }
;(window as unknown as { ResizeObserver: unknown }).ResizeObserver = ResizeObserverStub
;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

const snapshot: StorageSnapshot = {
  generated_at: '2026-12-29T06:00:00Z',
  root: '/srv/temporality/.sandbox',
  disk: { total_bytes: 261_774_872_576, free_bytes: 82_560_995_328 },
  truncated: false,
  projects: [{
    project: 'omni',
    workspace_bytes: 7_161_637_038,
    workspace_files: 411_467,
    cache_bytes: 0,
    scratch_bytes: 0,
    scratch_files: 0,
    scratch_runs: [],
    quota_bytes: 0,
    quota_used: 0,
    top_paths: [],
  }],
}

const overview = vi.fn(async () => snapshot)
const listDir = vi.fn(async () => ({ entries: [] }))

let sweepAnswer: StorageSweepResult
type SweepFn = typeof import('./kernelApi').storageSweep
const sweep = vi.fn<SweepFn>(async () => sweepAnswer)

let policiesAnswer: StoragePolicies
type PoliciesGetFn = typeof import('./kernelApi').storageGetPolicies
const getPolicies = vi.fn<PoliciesGetFn>(async () => policiesAnswer)
type PoliciesPutFn = typeof import('./kernelApi').storagePutPolicies
const putPolicies = vi.fn<PoliciesPutFn>(async (b) => b)

vi.mock('./kernelApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./kernelApi')>()
  return {
    ...actual,
    storageOverview: () => overview(),
    storageListDir: () => listDir(),
    storageDirSizes: async () => ({ sizes: [] }),
    storageSearch: async () => ({ results: [], truncated: false, elapsed_ms: 0 }),
    storageGetPolicies: (...args: Parameters<PoliciesGetFn>) => getPolicies(...args),
    storagePutPolicies: (...args: Parameters<PoliciesPutFn>) => putPolicies(...args),
    storageSweep: (...args: Parameters<SweepFn>) => sweep(...args),
  }
})

let root: Root
let container: HTMLElement

async function settle() {
  for (let i = 0; i < 6; i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })
  }
}

async function mountPage() {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => { root.render(<I18nProvider><Storage project="omni" /></I18nProvider>) })
  await settle()
}

const text = () => container.textContent ?? ''

async function clickButton(re: RegExp, what: string) {
  const button = [...container.querySelectorAll('button')].find((b) =>
    re.test(`${b.getAttribute('title') ?? ''} ${b.getAttribute('aria-label') ?? ''} ${b.textContent ?? ''}`.trim()))
  expect(button, `a «${what}» button must be present`).toBeTruthy()
  await act(async () => { button!.click() })
  await settle()
}

/** The sweep dialog's area checkboxes carry ids, so click through the input
 *  bound to the id. */
async function clickCheckbox(id: string, what: string) {
  const box = container.querySelector(`#${id}`)
  expect(box, `the «${what}» checkbox must be present`).toBeTruthy()
  await act(async () => { (box as HTMLInputElement).click() })
  await settle()
}

beforeEach(() => {
  document.body.innerHTML = ''
  localStorage.setItem('temporality_locale', 'ru')
  sweepAnswer = { removed: 0, freed_bytes: 0, dry_run: true, plan: [] }
  policiesAnswer = { enabled: false, cache_ttl_hours: 168, workspace_stale_hours: 0, scratch_ttl_hours: 72, workspace_artifact_ttl_hours: 0, workspace_worktree_ttl_hours: 0, quota_bytes: 0 }
})

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
  overview.mockClear()
  listDir.mockClear()
  sweep.mockClear()
  getPolicies.mockClear()
  putPolicies.mockClear()
})

describe('storage page stale worktrees', () => {
  it('offers the worktrees area in the sweep dialog and sends it on the plan', async () => {
    sweepAnswer = { removed: 2, freed_bytes: 51_000_000_000, dry_run: true, plan: [
      { path: 'projects/omni/superapp-90520', bytes: 46_000_000_000 },
      { path: 'projects/omni/bug90520/wt-fix', bytes: 5_000_000_000 },
    ] }
    await mountPage()
    await clickButton(/^Очистить…$/, 'the sweep button')
    await clickCheckbox('storage-sweep-worktrees', 'the worktrees area')
    expect(text()).toContain('Чекауты с каталогом .git не трогаются никогда')

    await clickButton(/^Показать план$/, 'the plan button')
    expect(sweep).toHaveBeenCalledTimes(1)
    const body = sweep.mock.calls[0][1] as StorageSweepBody
    expect(body.dry_run).toBe(true)
    // cache stays pre-checked; worktrees joins it.
    expect(body.areas).toEqual(['cache', 'worktrees'])
    expect(text()).toContain('projects/omni/superapp-90520')
  })

  it('runs the real sweep over the planned worktrees', async () => {
    sweepAnswer = { removed: 2, freed_bytes: 51_000_000_000, dry_run: true, plan: [
      { path: 'projects/omni/superapp-90520', bytes: 46_000_000_000 },
    ] }
    await mountPage()
    await clickButton(/^Очистить…$/, 'the sweep button')
    await clickCheckbox('storage-sweep-worktrees', 'the worktrees area')
    // The age selector defaults to 30d; the worktree area is age-driven like
    // the artifacts one, so the same selector serves both.
    await clickButton(/^Показать план$/, 'the plan button')
    sweepAnswer = { removed: 2, freed_bytes: 51_000_000_000, dry_run: false, async: true }
    await clickButton(/^Удалить по плану$/, 'the apply button')

    const real = sweep.mock.calls[1][1] as StorageSweepBody
    expect(real.dry_run).toBe(false)
    expect(real.areas).toEqual(['cache', 'worktrees'])
    expect(text()).toContain('Очистка выполняется в фоне')
  })

  it('exposes the retention field in the policy dialog', async () => {
    await mountPage()
    // The policies button is icon-only and renders without title/aria-label in
    // jsdom — walk forward from the sweep button through any tooltip wrappers
    // until the next button: that is the settings/policies one.
    const buttons = [...container.querySelectorAll('button')]
    const sweepIdx = buttons.findIndex((b) => (b.textContent ?? '').trim() === 'Очистить…')
    expect(sweepIdx >= 0, 'the sweep button must be present').toBeTruthy()
    const policiesBtn = buttons.slice(sweepIdx + 1).find((b) => (b.textContent ?? '').trim() === '' && b.querySelector('svg'))
    expect(policiesBtn, 'the policies button must follow the sweep button').toBeTruthy()
    await act(async () => { (policiesBtn as HTMLElement).click() })
    await settle()
    expect(text()).toContain('Мёртвые worktree агентов, ч')
    expect(text()).toContain('0 = выкл (по умолчанию)')

    const input = [...container.querySelectorAll('input[type="number"]')]
      .find((i) => (i.closest('label')?.textContent ?? '').includes('Мёртвые worktree'))
    expect(input, 'the worktree TTL input must be present').toBeTruthy()
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value')!.set!
      setter.call(input, '336')
      input!.dispatchEvent(new Event('input', { bubbles: true }))
    })
    await settle()
    await clickButton(/^Сохранить$/, 'the save button')

    expect(putPolicies).toHaveBeenCalledTimes(1)
    const body = putPolicies.mock.calls[0][0] as StoragePolicies
    expect(body.workspace_worktree_ttl_hours).toBe(336)
  })
})
