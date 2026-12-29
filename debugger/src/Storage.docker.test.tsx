// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import Storage from './Storage'
import { I18nProvider } from './i18n'
import type { DockerPruneResult, DockerStoreInfo, StorageSnapshot } from './kernelApi'

// The docker store section (docs/sandbox-storage.md §3.5): honest numbers for
// the stores outside the sandbox root, and the prune flow — dry-run plan with
// the TTLs sent to the kernel, then the async real run.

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
    workspace_bytes: 17_095_227_794,
    workspace_files: 2_101_878,
    cache_bytes: 820_337,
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

const dockerInfoBase: DockerStoreInfo = {
  available: true,
  rows: [
    { type: 'Images', count: 11, size_bytes: 11_096_000_000, reclaimable_bytes: 2_810_000_000 },
    { type: 'Containers', count: 24, size_bytes: 68_900_000_000, reclaimable_bytes: 40_200_000_000 },
    { type: 'Local Volumes', count: 3, size_bytes: 0, reclaimable_bytes: 0 },
    { type: 'Build Cache', count: 148, size_bytes: 85_300_000_000, reclaimable_bytes: 85_300_000_000 },
  ],
  containers: [
    { name: 'temporality-sandbox-live', image: 'temporality-sandbox:latest', state: 'running', status: 'Up 2 hours', size_rw_bytes: 40_000_000 },
    { name: 'temporality-sandbox-dead', image: 'temporality-sandbox:latest', state: 'exited', status: 'Exited (0) 27 days ago', finished_at: '2026-12-02T08:30:00Z', size_rw_bytes: 1_500_000_000 },
  ],
  generated_at: '2026-12-29T06:00:00Z',
}
let dockerInfo = dockerInfoBase

let pruneAnswer: DockerPruneResult
// Typed after the real dockerPrune so mock.calls stays a proper tuple — the
// build type-checks tests (tsconfig.app.json includes all of src).
type DockerPruneFn = typeof import('./kernelApi').dockerPrune
const prune = vi.fn<DockerPruneFn>(async () => pruneAnswer)

vi.mock('./kernelApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./kernelApi')>()
  return {
    ...actual,
    storageOverview: () => overview(),
    storageListDir: () => listDir(),
    storageDirSizes: async () => ({ sizes: [] }),
    storageSearch: async () => ({ results: [], truncated: false, elapsed_ms: 0 }),
    storageGetPolicies: async () => ({
      enabled: false, cache_ttl_hours: 168, workspace_stale_hours: 0,
      scratch_ttl_hours: 72, workspace_artifact_ttl_hours: 0, quota_bytes: 0,
    }),
    dockerStore: async () => dockerInfo,
    dockerPrune: (...args: Parameters<DockerPruneFn>) => prune(...args),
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

/** Clicks a button by its label; matches textContent and the title attribute
 *  (the section toggle is an icon-less button with a tooltip-style title). */
async function clickButton(re: RegExp, what: string) {
  const button = [...container.querySelectorAll('button')].find((b) => re.test(`${b.getAttribute('title') ?? ''} ${b.textContent ?? ''}`.trim()))
  expect(button, `a «${what}» button must be present`).toBeTruthy()
  await act(async () => { button!.click() })
  await settle()
}

beforeEach(() => {
  document.body.innerHTML = ''
  localStorage.setItem('temporality_locale', 'ru')
  dockerInfo = dockerInfoBase
  pruneAnswer = { removed: 0, freed_bytes: 0, dry_run: true, plan: [] }
})

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
  overview.mockClear()
  listDir.mockClear()
  prune.mockClear()
})

describe('storage page docker store', () => {
  it('shows the store summary and opens the per-store breakdown', async () => {
    await mountPage()
    await clickButton(/docker-хранилищ[еy]/, 'the docker section toggle')

    expect(text()).toContain('образы: 10.3 GiB')
    expect(text()).toContain('Кэш сборки')
    expect(text()).toContain('можно освободить 79.4 GiB')
    expect(text()).toContain('temporality-sandbox-dead')
    expect(text()).toContain('temporality-sandbox-live')
  })

  it('sends both targets with the TTLs on the dry-run plan', async () => {
    pruneAnswer = { removed: 2, freed_bytes: 86_800_000_000, dry_run: true, plan: [
      { kind: 'container', name: 'temporality-sandbox-dead', bytes: 1_500_000_000 },
      { kind: 'build_cache', name: 'build cache', bytes: 85_300_000_000 },
    ] }
    await mountPage()
    await clickButton(/docker-хранилищ[еy]/, 'the docker section toggle')
    await clickButton(/^Очистить Docker…$/, 'the docker prune button')
    await clickButton(/^Показать план$/, 'the plan button')

    expect(prune).toHaveBeenCalledTimes(1)
    const body = prune.mock.calls[0][0]
    expect(body.dry_run).toBe(true)
    expect(body.containers).toBe(true)
    expect(body.build_cache).toBe(true)
    expect(body.container_ttl_hours).toBe(24)
    expect(body.build_cache_ttl_hours).toBe(168)
    expect(text()).toContain('temporality-sandbox-dead')
    expect(text()).toContain('оценка')
  })

  it('renders the async real run as background state and hides the done copy', async () => {
    pruneAnswer = { removed: 2, freed_bytes: 86_800_000_000, dry_run: true, plan: [
      { kind: 'container', name: 'temporality-sandbox-dead', bytes: 1_500_000_000 },
      { kind: 'build_cache', name: 'build cache', bytes: 85_300_000_000 },
    ] }
    await mountPage()
    await clickButton(/docker-хранилищ[еy]/, 'the docker section toggle')
    await clickButton(/^Очистить Docker…$/, 'the docker prune button')
    await clickButton(/^Показать план$/, 'the plan button')

    pruneAnswer = { removed: 2, freed_bytes: 86_800_000_000, dry_run: false, async: true }
    await clickButton(/^Удалить по плану$/, 'the apply button')

    expect(text()).toContain('Очистка Docker выполняется в фоне')
    expect(text()).toContain('Запланировано к удалению: 2 объектов, 80.8 GiB')
    expect(text()).not.toContain('Очистка Docker завершена')
  })

  it('hides the prune entry point when docker is unreachable', async () => {
    dockerInfo = { ...dockerInfoBase, available: false, error: 'daemon down', rows: [], containers: [] }
    await mountPage()
    await clickButton(/docker-хранилищ[еy]/, 'the docker section toggle')

    expect(text()).toContain('Docker недоступен')
    expect(text()).not.toContain('Очистить Docker…')
  })
})
