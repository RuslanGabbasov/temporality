// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import TagEditor from './TagEditor'
import { I18nProvider } from '../i18n'
import { workTaskTags } from '../kernelApi'
import { workspaceApi } from '../workspaceApi'

// Метки (§7.1): the artifact-style tag editor commits tags through the
// caller's task PATCH; suggestions merge the task catalog and the artifact
// catalog (deduped, most-used first — mergeTagCatalogs).

vi.mock('../kernelApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../kernelApi')>()
  return {
    ...actual,
    workTaskTags: vi.fn(async () => ({ tags: [] })),
  }
})

vi.mock('../workspaceApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../workspaceApi')>()
  return {
    ...actual,
    workspaceApi: {
      ...actual.workspaceApi,
      artifactTags: vi.fn(async () => ({ tags: [] })),
    },
  }
})

let root: Root
let container: HTMLElement
const onCommit = vi.fn()

async function settle() {
  for (let i = 0; i < 5; i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })
  }
}

async function mountEditor(value: string[] = ['perf']) {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root.render(
      <I18nProvider>
        <TagEditor value={value} onCommit={onCommit} />
      </I18nProvider>,
    )
  })
  await settle()
}

async function typeInto(input: HTMLInputElement, value: string) {
  const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
  await act(async () => {
    setValue.call(input, value)
    input.dispatchEvent(new Event('input', { bubbles: true }))
    input.dispatchEvent(new Event('change', { bubbles: true }))
  })
  await settle()
}

beforeAll(() => {
  class ResizeObserverStub { observe() {} unobserve() {} disconnect() {} }
  ;(window as unknown as { ResizeObserver: unknown }).ResizeObserver = ResizeObserverStub
})

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
  onCommit.mockClear()
  vi.mocked(workTaskTags).mockClear()
  vi.mocked(workspaceApi.artifactTags).mockClear()
})

describe('TagEditor', () => {
  it('commits a typed tag with the existing chips', async () => {
    await mountEditor(['perf'])
    const input = container.querySelector('input') as HTMLInputElement
    await typeInto(input, 'kb')
    await act(async () => {
      input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    })
    await settle()
    expect(onCommit).toHaveBeenCalledWith(['perf', 'kb'])
  })

  it('removes a chip through its ✕ button', async () => {
    await mountEditor(['perf', 'kb'])
    const removeButtons = [...container.querySelectorAll('button[aria-label="×"]')]
    expect(removeButtons.length).toBe(2)
    await act(async () => { (removeButtons[0] as HTMLButtonElement).click() })
    await settle()
    expect(onCommit).toHaveBeenCalledWith(['kb'])
  })

  it('merges both catalogs lazily as suggestions', async () => {
    vi.mocked(workTaskTags).mockResolvedValue({ tags: [{ tag: 'perf', count: 3 }] })
    vi.mocked(workspaceApi.artifactTags).mockResolvedValue({ tags: [{ tag: 'perf', count: 1 }, { tag: 'kb', count: 9 }] })
    await mountEditor([])
    // Nothing fetched before the user reaches for the editor.
    expect(vi.mocked(workTaskTags)).not.toHaveBeenCalled()

    const input = container.querySelector('input') as HTMLInputElement
    await act(async () => { input.focus() })
    await settle()
    expect(vi.mocked(workTaskTags)).toHaveBeenCalledTimes(1)
    expect(vi.mocked(workspaceApi.artifactTags)).toHaveBeenCalledTimes(1)

    // Suggestions (most-used first): «kb» then «perf».
    await typeInto(input, '')
    await act(async () => { input.focus() })
    await settle()
    const text = container.textContent ?? ''
    expect(text.indexOf('kb')).toBeLessThan(text.indexOf('perf'))
  })
})
