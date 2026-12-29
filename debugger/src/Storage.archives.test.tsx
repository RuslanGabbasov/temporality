// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import Storage from './Storage'
import { I18nProvider } from './i18n'
import type { StorageSnapshot } from './kernelApi'

// Folder archives in the file browser (docs/sandbox-storage.md §7.3): a
// directory selection swaps the toolbar to the archive pair — download the
// folder as .tar.gz, upload an archive to extract into it — over the same
// routes the Go tests pin down.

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
const prototypeEntry = { name: 'prototype', path: 'prototype', dir: true, bytes: 0, entries: 2, mod_at: '2026-12-28T10:00:00Z' }
// The dir itself only at the area ROOT: a nested listing returning it again
// would render the row inside itself (the tree recurses per child).
const listDir = vi.fn(async (_project: string, _area: 'workspace' | 'cache', path: string) =>
  path === '' ? { entries: [prototypeEntry] } : { entries: [] })

type DownloadArchiveFn = typeof import('./kernelApi').storageDownloadArchive
const downloadArchive = vi.fn<DownloadArchiveFn>(async () => {})
type UploadArchiveFn = typeof import('./kernelApi').storageUploadArchive
const uploadArchive = vi.fn<UploadArchiveFn>(async () => ({ path: 'prototype', files: 3, dirs: 1, skipped: 0, bytes: 42 }))

vi.mock('./kernelApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./kernelApi')>()
  return {
    ...actual,
    storageOverview: () => overview(),
    storageListDir: (...args: Parameters<typeof actual.storageListDir>) => listDir(...args),
    storageDirSizes: async () => ({ sizes: [] }),
    storageSearch: async () => ({ results: [], truncated: false, elapsed_ms: 0 }),
    storageDownloadArchive: (...args: Parameters<DownloadArchiveFn>) => downloadArchive(...args),
    storageUploadArchive: (...args: Parameters<UploadArchiveFn>) => uploadArchive(...args),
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

/** Select the «prototype» directory row so the toolbar renders the archive pair. */
async function selectPrototypeDir() {
  const row = [...container.querySelectorAll('[role="button"]')].find((d) => (d.textContent ?? '').includes('prototype'))
  expect(row, 'the prototype dir row must be listed').toBeTruthy()
  await act(async () => { (row as HTMLElement).click() })
  await settle()
}

beforeEach(() => {
  document.body.innerHTML = ''
  localStorage.setItem('temporality_locale', 'ru')
})

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
  overview.mockClear()
  listDir.mockClear()
  downloadArchive.mockClear()
  uploadArchive.mockClear()
})

describe('storage page folder archives', () => {
  it('downloads the selected directory as an archive', async () => {
    await mountPage()
    await selectPrototypeDir()
    await clickButton(/Скачать папку архивом/, 'the archive download button')
    expect(downloadArchive).toHaveBeenCalledTimes(1)
    expect(downloadArchive.mock.calls[0]).toEqual(['omni', 'workspace', 'prototype'])
  })

  it('extracts an uploaded archive into the selected directory', async () => {
    await mountPage()
    await selectPrototypeDir()
    // The toolbar button arms the target (the selected dir), then opens the
    // hidden file input — its click is a no-op in jsdom, so the change event
    // is dispatched by hand below.
    await clickButton(/Залить архив в эту папку/, 'the archive upload button')

    const input = container.querySelector('input[type="file"][accept=".tar.gz,.tgz,.tar"]') as HTMLInputElement
    expect(input, 'the hidden archive input must be present').toBeTruthy()
    const file = new File(['tar bytes'], 'proto.tar.gz', { type: 'application/gzip' })
    Object.defineProperty(input, 'files', { value: [file] })
    await act(async () => { input.dispatchEvent(new Event('change', { bubbles: true })) })
    await settle()

    expect(uploadArchive).toHaveBeenCalledTimes(1)
    const args = uploadArchive.mock.calls[0]
    expect(args[0]).toBe('omni')
    expect(args[1]).toBe('workspace')
    expect(args[2]).toBe('prototype')
    // The extracted file count lands in a success note, and the tree reloads.
    expect(text()).toContain('Архив распакован: 3 файлов')
    expect(listDir.mock.calls.some((call) => call[2] === 'prototype')).toBe(true)
  })
})
