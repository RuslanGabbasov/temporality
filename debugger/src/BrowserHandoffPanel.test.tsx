// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import BrowserHandoffPanel from './BrowserHandoffPanel'
import { I18nProvider } from './i18n'
import { browserLiveView, browserLiveInput } from './kernelApi'

vi.mock('./kernelApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./kernelApi')>()
  return {
    ...actual,
    browserLiveView: vi.fn(async () => ({
      project: 'omni', run_id: 'run-1', url: 'https://example.com/login', title: 'Login',
      css_width: 800, css_height: 600, image: 'data:image/png;base64,AAAA',
    })),
    browserLiveInput: vi.fn(async () => ({ ok: true })),
  }
})

let root: Root | undefined
let container: HTMLElement | undefined

async function mount(onDone = vi.fn()) {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root!.render(
      <I18nProvider>
        <BrowserHandoffPanel project="omni" runId="run-1" onDone={onDone} />
      </I18nProvider>,
    )
  })
  await settle()
  return onDone
}

async function settle() {
  for (let i = 0; i < 5; i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })
  }
}

beforeAll(() => {
  ;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true
  localStorage.setItem('temporality_locale', 'en')
})

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
  vi.mocked(browserLiveView).mockClear()
  vi.mocked(browserLiveInput).mockClear()
  vi.useRealTimers()
})

describe('BrowserHandoffPanel', () => {
  it('shows the live view with the current page URL', async () => {
    await mount()
    expect(browserLiveView).toHaveBeenCalledWith('omni', 'run-1')
    const text = container!.textContent ?? ''
    expect(text).toContain('https://example.com/login')
    const img = container!.querySelector('img')
    expect(img?.getAttribute('src')).toBe('data:image/png;base64,AAAA')
  })

  it('forwards typed text into the tab without echoing it anywhere', async () => {
    await mount()
    const input = container!.querySelector('input[aria-label*="Type into"]') as HTMLInputElement
    expect(input).toBeTruthy()
    await act(async () => {
      // React-controlled input: set value through the native setter + event.
      const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value')!.set!
      setter.call(input, 'hunter2-secret')
      input.dispatchEvent(new Event('input', { bubbles: true }))
    })
    const typeButton = [...container!.querySelectorAll('button')].find((b) => b.textContent === 'Type')!
    await act(async () => { typeButton.click() })
    await settle()
    expect(browserLiveInput).toHaveBeenCalledWith('omni', 'run-1', { type: 'text', text: 'hunter2-secret' })
    // The typed password must not appear anywhere in the rendered DOM.
    expect(container!.textContent).not.toContain('hunter2-secret')
  })

  it('forwards special keys offered by the panel', async () => {
    await mount()
    const enterButton = [...container!.querySelectorAll('button')].find((b) => b.textContent === 'Enter')!
    await act(async () => { enterButton.click() })
    await settle()
    expect(browserLiveInput).toHaveBeenCalledWith('omni', 'run-1', { type: 'key', key: 'Enter' })
  })

  it('answers the question with the note when the human is done', async () => {
    const onDone = await mount()
    const note = container!.querySelector('input[aria-label*="Note for the agent"]') as HTMLInputElement
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value')!.set!
      setter.call(note, 'залогинился')
      note.dispatchEvent(new Event('input', { bubbles: true }))
    })
    const doneButton = [...container!.querySelectorAll('button')].find((b) => b.textContent?.includes('Done'))!
    await act(async () => { doneButton.click() })
    expect(onDone).toHaveBeenCalledWith('залогинился')
  })
})
