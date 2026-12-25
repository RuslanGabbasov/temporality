// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import BrowserHandoffPanel from './BrowserHandoffPanel'
import { I18nProvider } from './i18n'
import { browserLiveView, browserLiveInput, browserLiveFields } from './kernelApi'

vi.mock('./kernelApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./kernelApi')>()
  return {
    ...actual,
    browserLiveView: vi.fn(async () => ({
      project: 'omni', run_id: 'run-1', url: 'https://example.com/login', title: 'Login',
      css_width: 800, css_height: 600, image: 'data:image/png;base64,AAAA',
    })),
    browserLiveInput: vi.fn(async () => ({ ok: true })),
    browserLiveFields: vi.fn(async () => ({
      project: 'omni', run_id: 'run-1', url: 'https://example.com/login', title: 'Login',
      fields: [
        { index: 0, kind: 'input' as const, input_type: 'text', name: 'code', label: 'Код из письма' },
        { index: 1, kind: 'input' as const, input_type: 'password', name: 'password', label: 'Пароль' },
      ],
      buttons: [{ index: 0, kind: 'button' as const, value: 'Войти' }],
    })),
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
  vi.mocked(browserLiveFields).mockClear()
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

  // Fields mode: the unstyled-page escape hatch. The labeled list renders,
  // filling a field addresses it by index (not by pixels), pressing a button
  // does too.
  it('lists form fields with labels and fills them by index', async () => {
    await mount()
    const fieldsToggle = [...container!.querySelectorAll('button')].find((b) => b.textContent === 'Form fields')!
    await act(async () => { fieldsToggle.click() })
    await settle()
    expect(browserLiveFields).toHaveBeenCalledWith('omni', 'run-1')
    const text = container!.textContent ?? ''
    expect(text).toContain('Код из письма')
    expect(text).toContain('Войти')

    const codeInput = container!.querySelector('input[aria-label="Код из письма"]') as HTMLInputElement
    expect(codeInput).toBeTruthy()
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value')!.set!
      setter.call(codeInput, '1234')
      codeInput.dispatchEvent(new Event('input', { bubbles: true }))
    })
    const fillButton = [...container!.querySelectorAll('button')].find((b) => b.textContent === 'Fill')!
    await act(async () => { fillButton.click() })
    await settle()
    expect(browserLiveInput).toHaveBeenCalledWith('omni', 'run-1', { type: 'fill_field', index: 0, text: '1234' })
  })

  it('presses a listed button by index', async () => {
    await mount()
    const fieldsToggle = [...container!.querySelectorAll('button')].find((b) => b.textContent === 'Form fields')!
    await act(async () => { fieldsToggle.click() })
    await settle()
    const loginButton = [...container!.querySelectorAll('button')].find((b) => b.textContent === 'Войти')!
    expect(loginButton).toBeTruthy()
    await act(async () => { loginButton.click() })
    await settle()
    expect(browserLiveInput).toHaveBeenCalledWith('omni', 'run-1', { type: 'click_element', index: 0 })
  })

  // The wheel listener must be native and non-passive: React's synthetic
  // onWheel is registered passive, preventDefault is a no-op and the feed
  // behind the card scrolled along (the reported bug).
  it('scrolls the tab without letting the wheel reach the page behind', async () => {
    await mount()
    const viewport = container!.querySelector('[data-testid="browser-handoff-panel"] > div:nth-of-type(2)') as HTMLElement
    // The live view container carries the native wheel listener; dispatch a
    // cancelable wheel event and assert it was consumed + forwarded.
    const img = container!.querySelector('img')!
    const target = img.parentElement!
    const wheel = new WheelEvent('wheel', { deltaY: 120, bubbles: true, cancelable: true })
    const prevented = !target.dispatchEvent(wheel)
    expect(prevented).toBe(true)
    expect(browserLiveInput).toHaveBeenCalledWith('omni', 'run-1', { type: 'scroll', x: 400, y: 300, delta_y: 120 })
    expect(viewport).toBeTruthy()
  })
})
