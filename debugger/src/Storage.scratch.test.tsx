// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import Storage from './Storage'
import { I18nProvider } from './i18n'
import type { StorageSnapshot } from './kernelApi'

// «в интерфейсе во вкладке хранилище scratch всегда пусто» — the run-scratch
// section read its numbers from the hourly overview snapshot, and the kernel's
// inventory walk shared one deadline between the workspace and the scratch
// trees. On the live install omni's workspace (2.1M files) spent the whole
// budget, so scratch came back as 0 B / 0 runs and the page rendered
// «Скрайтча ранов пока нет» while the disk held gigabytes of it.
//
// The page must now tell the three states apart: really empty, not counted
// (walk ran out of budget) and unreadable (no access to the directory).

class ResizeObserverStub { observe() {} unobserve() {} disconnect() {} }
;(window as unknown as { ResizeObserver: unknown }).ResizeObserver = ResizeObserverStub
;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

let snapshot: StorageSnapshot

const overview = vi.fn(async () => snapshot)
const listDir = vi.fn(async () => ({ entries: [] }))
// Typed after the real storageSweep so mock.calls stays a proper tuple and
// mockImplementation keeps its parameter types — the build type-checks tests
// (tsconfig.app.json includes all of src), an untyped vi.fn would break it.
type StorageSweepFn = typeof import('./kernelApi').storageSweep
const sweep = vi.fn<StorageSweepFn>(async () => ({ removed: 0, freed_bytes: 0, dry_run: true, plan: [] }))
const getPolicies = vi.fn(async () => ({
  enabled: false,
  cache_ttl_hours: 168,
  workspace_stale_hours: 0,
  scratch_ttl_hours: 72,
  workspace_artifact_ttl_hours: 0,
  quota_bytes: 0,
}))

vi.mock('./kernelApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./kernelApi')>()
  return {
    ...actual,
    storageOverview: () => overview(),
    storageListDir: () => listDir(),
    storageDirSizes: async () => ({ sizes: [] }),
    storageSearch: async () => ({ results: [], truncated: false, elapsed_ms: 0 }),
    storageGetPolicies: () => getPolicies(),
    storageSweep: (...args: Parameters<StorageSweepFn>) => sweep(...args),
  }
})

function snapshotWith(row: Partial<StorageSnapshot['projects'][number]>, truncated = true): StorageSnapshot {
  return {
    generated_at: '2026-12-23T06:00:00Z',
    root: '/srv/temporality/.sandbox',
    disk: { total_bytes: 261_774_872_576, free_bytes: 82_560_995_328 },
    truncated,
    projects: [{
      project: 'omni',
      workspace_bytes: 17_095_227_794,
      workspace_files: 2_101_878,
      cache_bytes: 820_337,
      scratch_bytes: 0,
      scratch_files: 0,
      scratch_runs: [],
      quota_bytes: 53_687_091_200,
      quota_used: 0.32,
      top_paths: [],
      ...row,
    }],
  }
}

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

/** Expands the scratch section so its per-run body is rendered too. */
async function openScratch() {
  const toggle = [...container.querySelectorAll('button')].find((b) =>
    /скрыть скрайтч|scratch/i.test(`${b.getAttribute('title') ?? ''} ${b.textContent ?? ''}`),
  )
  expect(toggle, 'the scratch section must be present').toBeTruthy()
  await act(async () => { toggle!.click() })
  await settle()
}

const text = () => container.textContent ?? ''

beforeEach(() => {
  document.body.innerHTML = ''
  // The complaint was written about the Russian UI («в интерфейсе … scratch
  // всегда пусто»); the strings below are asserted in that locale.
  localStorage.setItem('temporality_locale', 'ru')
})

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
  overview.mockClear()
  listDir.mockClear()
  sweep.mockClear()
})

/** Clicks the dialog button by its label (the plan/apply actions are unique on the page). */
async function clickDialogButton(re: RegExp) {
  const button = [...container.querySelectorAll('button')].find((b) => re.test(b.textContent ?? ''))
  expect(button, `a «${re.source}» button must be present`).toBeTruthy()
  await act(async () => { button!.click() })
  await settle()
}

describe('storage page run scratch', () => {
  it('shows «not counted» instead of «empty» when the walk ran out of budget', async () => {
    // Exactly the live answer: zero scratch, flagged truncated by the kernel.
    snapshot = snapshotWith({ scratch_truncated: true })
    await mountPage()
    await openScratch()

    expect(text()).toContain('не посчитано')
    expect(text()).toContain('Скрайтч не посчитан')
    expect(text()).not.toContain('Скрайтча ранов пока нет')
  })

  it('falls back to the snapshot-level truncation flag on an older kernel', async () => {
    // The deployed kernel sends no per-area flags at all — only the whole-
    // snapshot `truncated` — so a zero scratch cannot be trusted either.
    snapshot = snapshotWith({})
    await mountPage()
    await openScratch()

    expect(text()).toContain('не посчитано')
    expect(text()).not.toContain('Скрайтча ранов пока нет')
  })

  it('says the directory could not be read instead of reporting zero', async () => {
    snapshot = snapshotWith({ scratch_unreadable: true }, false)
    await mountPage()
    await openScratch()

    expect(text()).toContain('не прочитано')
    expect(text()).toContain('Каталог скрайтча не прочитан')
    expect(text()).not.toContain('Скрайтча ранов пока нет')
  })

  it('still says «empty» when scratch really is empty and was counted', async () => {
    snapshot = snapshotWith({ scratch_truncated: false, scratch_unreadable: false }, false)
    await mountPage()
    await openScratch()

    expect(text()).toContain('Скрайтча ранов пока нет')
    expect(text()).not.toContain('не посчитано')
  })

  it('lists the runs and their ages when scratch is counted', async () => {
    snapshot = snapshotWith({
      scratch_bytes: 450,
      scratch_files: 3,
      scratch_runs: [
        { run: 'bgtask-live', bytes: 300, files: 2, mod_at: new Date(Date.now() - 60_000).toISOString() },
        { run: 'bgtask-old', bytes: 150, files: 1, mod_at: new Date(Date.now() - 5 * 86_400_000).toISOString() },
      ],
      scratch_truncated: false,
    }, false)
    await mountPage()
    await openScratch()

    expect(text()).toContain('bgtask-live')
    expect(text()).toContain('bgtask-old')
    expect(text()).toContain('ранов: 2')
  })
})

// Regenerable build output as a first-class clean-up target: the sweep dialog
// offers it next to the browsable areas, explains what it may delete, and the
// retention policy carries the new field (off by default).
async function openSweepDialog() {
  const open = [...container.querySelectorAll('button')].find((b) => /Очистить|Clean up/.test(b.textContent ?? ''))
  expect(open, 'the clean-up button must be present').toBeTruthy()
  await act(async () => { open!.click() })
  await settle()
}

describe('storage clean-up of build output', () => {
  it('offers the build-output area with its safety note', async () => {
    snapshot = snapshotWith({ scratch_truncated: false, scratch_unreadable: false }, false)
    await mountPage()
    await openSweepDialog()

    expect(text()).toContain('Сборочный мусор')
    const checkbox = container.querySelector('#storage-sweep-artifacts') as HTMLInputElement | null
    expect(checkbox, 'the artifacts checkbox must be present').toBeTruthy()
    // Selecting it explains exactly what may be deleted and what never is.
    await act(async () => { checkbox!.click() })
    await settle()
    expect(text()).toContain('node_modules')
    expect(text()).toContain('Исходники, отчёты, артефакты и uploads не затрагиваются')
  })

  it('shows the workspace artifact retention in the policies dialog, off by default', async () => {
    snapshot = snapshotWith({}, false)
    await mountPage()
    // Carbon renders an icon button's label into a tooltip node referenced by
    // aria-labelledby, so the accessible name is resolved through that node.
    const gear = [...container.querySelectorAll('button')].find((b) => {
      const tooltipId = b.getAttribute('aria-labelledby')
      const label = tooltipId ? (document.getElementById(tooltipId)?.textContent ?? '') : `${b.getAttribute('title') ?? ''} ${b.textContent ?? ''}`
      return /политик|policies/i.test(label)
    })
    expect(gear, 'the policies button must be present').toBeTruthy()
    await act(async () => { gear!.click() })
    await settle()

    expect(text()).toContain('Сборочный мусор в воркспейсе, ч')
    const input = [...container.querySelectorAll('input[type="number"]')]
    expect(input.length).toBeGreaterThanOrEqual(4)
  })

  // The artifacts checkbox used to be dead UI: the dialog rendered it, but
  // runSweep filtered its hard-coded area list over cache/workspace/scratch
  // only, so «Сборочный мусор» was never sent and a pick of artifacts alone
  // was rejected as «отметьте хотя бы одну область».
  it('sends the artifacts area in the sweep request when checked', async () => {
    snapshot = snapshotWith({ scratch_truncated: false, scratch_unreadable: false }, false)
    await mountPage()
    await openSweepDialog()
    const checkbox = container.querySelector('#storage-sweep-artifacts') as HTMLInputElement
    await act(async () => { checkbox!.click() })
    await settle()
    await clickDialogButton(/^Показать план$/)

    expect(sweep).toHaveBeenCalledTimes(1)
    const [project, body] = sweep.mock.calls[0]
    expect(project).toBe('omni')
    expect(body.areas).toContain('artifacts')
  })

  it('renders a truncated plan with a re-run hint and the async result as background state', async () => {
    snapshot = snapshotWith({ scratch_truncated: false, scratch_unreadable: false }, false)
    sweep.mockImplementation(async (_project, body) => body.dry_run
      ? { removed: 2, freed_bytes: 5000, dry_run: true, plan: [{ path: 'projects/omni/a', bytes: 3000 }], truncated: true }
      : { removed: 2, freed_bytes: 5000, dry_run: false, async: true, truncated: true })
    await mountPage()
    await openSweepDialog()
    await clickDialogButton(/^Показать план$/)

    expect(text()).toContain('План неполный')
    await clickDialogButton(/^Удалить по плану$/)

    expect(text()).toContain('Очистка выполняется в фоне')
    expect(text()).toContain('Запланировано к удалению: 2 объектов, 4.9 KiB')
    expect(text()).toContain('обновите страницу')
    expect(text()).toContain('План неполный')
    // The synchronous «done» copy must not leak into the async state.
    expect(text()).not.toContain('Очистка завершена')
  })
})
