// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import DateInput, { dateInputText, formatDateInputValue, parseDateInput } from './DateInput'
import { I18nProvider } from '../i18n'

// DateInput replaces the browser-locale <input type="date">: the format follows
// the app locale (ru: ДД.ММ.ГГГГ, en: DD/MM/YYYY), the preview shows how the
// text was understood, and the value contract stays «YYYY-MM-DD» /
// «YYYY-MM-DDTHH:MM» for the callers.

describe('parseDateInput', () => {
  it('ru is day-first, en is month-first', () => {
    expect(parseDateInput('05.12.2026', 'ru', false)).toEqual({ day: '2026-12-05', time: null })
    expect(parseDateInput('05/12/2026', 'en', false)).toEqual({ day: '2026-05-12', time: null })
    expect(parseDateInput('12/05/2026', 'en', false)).toEqual({ day: '2026-12-05', time: null })
  })

  it('accepts ISO in either locale and both separators', () => {
    expect(parseDateInput('2026-12-05', 'ru', false).day).toBe('2026-12-05')
    expect(parseDateInput('2026-12-05', 'en', false).day).toBe('2026-12-05')
    expect(parseDateInput('05-12-2026', 'ru', false).day).toBe('2026-12-05')
    expect(parseDateInput('05/12/2026', 'ru', false).day).toBe('2026-12-05')
  })

  it('reads an unambiguous first number > 12 as the day even in en', () => {
    expect(parseDateInput('25/12/2026', 'en', false).day).toBe('2026-12-25')
  })

  it('two-digit year and no year: this year', () => {
    expect(parseDateInput('05.12.26', 'ru', false).day).toBe('2026-12-05')
    expect(parseDateInput('05.12', 'ru', false).day?.slice(0, 4)).toBe(String(new Date().getUTCFullYear()))
  })

  it('rejects impossible dates and garbage (never spills into next year)', () => {
    expect(parseDateInput('32.13.2026', 'ru', false).day).toBeNull()
    expect(parseDateInput('31.02.2026', 'ru', false).day).toBeNull()
    expect(parseDateInput('00.00.2026', 'ru', false).day).toBeNull()
    expect(parseDateInput('foo', 'ru', false).day).toBeNull()
    expect(parseDateInput('12.2026', 'ru', false).day).toBeNull()
    expect(parseDateInput('', 'ru', false)).toEqual({ day: null, time: null })
  })

  it('natural words parse for plain dates (завтра / friday)', () => {
    expect(parseDateInput('завтра', 'ru', false).day).toBeTruthy()
    expect(parseDateInput('сегодня', 'ru', false).day?.slice(0, 4)).toBe(String(new Date().getUTCFullYear()))
    expect(parseDateInput('friday', 'en', false).day).toBeTruthy()
  })

  it('withTime extracts the clock and keeps the datetime-local contract', () => {
    expect(parseDateInput('05.12.2026 15:30', 'ru', true)).toEqual({ day: '2026-12-05', time: '15:30' })
    expect(parseDateInput('05.12.2026T15:30', 'ru', true)).toEqual({ day: '2026-12-05', time: '15:30' })
    expect(parseDateInput('05/12/2026 9:05', 'en', true)).toEqual({ day: '2026-05-12', time: '09:05' })
    expect(parseDateInput('2026-12-05T15:30', 'ru', true)).toEqual({ day: '2026-12-05', time: '15:30' })
    expect(parseDateInput('05.12.2026', 'ru', true)).toEqual({ day: '2026-12-05', time: null })
  })

  it('withTime rejects an impossible clock and never reads a bare clock as a day', () => {
    expect(parseDateInput('05.12.2026 25:00', 'ru', true).day).toBeNull()
    expect(parseDateInput('15:00', 'ru', true).day).toBeNull()
    // Words are for plain dates only — a date-time field keeps to numbers.
    expect(parseDateInput('завтра', 'ru', true).day).toBeNull()
  })
})

describe('dateInputText / formatDateInputValue', () => {
  it('renders the canonical value in the locale convention', () => {
    expect(dateInputText('2026-12-05', 'ru', false)).toBe('05.12.2026')
    expect(dateInputText('2026-12-05', 'en', false)).toBe('05/12/2026')
    expect(dateInputText('2026-12-05T15:30', 'ru', true)).toBe('05.12.2026 15:30')
    expect(dateInputText('2026-12-05T15:30', 'en', true)).toBe('05/12/2026 15:30')
    expect(dateInputText('', 'ru', false)).toBe('')
  })

  it('round-trips text → value → text', () => {
    const text = dateInputText('2026-12-05T15:30', 'ru', true)
    expect(formatDateInputValue(parseDateInput(text, 'ru', true), true)).toBe('2026-12-05T15:30')
  })
})

let root: Root
let container: HTMLElement

function mount(locale: 'ru' | 'en', props: Partial<React.ComponentProps<typeof DateInput>> = {}) {
  localStorage.setItem('temporality_locale', locale)
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  const onChange = vi.fn()
  const onCommit = vi.fn()
  act(() => {
    root.render(
      <I18nProvider>
        <DateInput value="" onChange={onChange} onCommit={onCommit} testId="date" {...props} />
      </I18nProvider>,
    )
  })
  return { onChange, onCommit }
}

async function type(input: HTMLInputElement, value: string) {
  const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
  await act(async () => {
    setValue.call(input, value)
    input.dispatchEvent(new Event('input', { bubbles: true }))
  })
}

async function key(input: HTMLInputElement, keyName: string) {
  await act(async () => {
    input.dispatchEvent(new KeyboardEvent('keydown', { key: keyName, bubbles: true }))
  })
}

describe('DateInput', () => {
  beforeEach(() => { localStorage.clear() })
  afterEach(() => {
    act(() => root?.unmount())
    container?.remove()
  })

  it('placeholder and preview follow the UI locale, not the browser', async () => {
    // The preview labels near dates naturally («послезавтра») — freeze the
    // clock so the fixture day is never «near» the run date (the test used to
    // go red on every run dated Dec 3–6 for its Dec 5 fixture).
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(new Date('2026-11-01T12:00:00Z'))
    try {
      const { onChange } = mount('ru')
      const input = container.querySelector('input') as HTMLInputElement
      expect(input.type).toBe('text')
      expect(input.placeholder).toBe('ДД.ММ.ГГГГ')
      await type(input, '05.12.2026')
      expect(onChange).toHaveBeenLastCalledWith('2026-12-05')
      expect(input.getAttribute('data-invalid')).toBeNull()
      // The preview (referenced by aria-describedby) shows how the text was
      // understood, in Russian.
      const previewId = input.getAttribute('aria-describedby')
      expect(previewId).toBeTruthy()
      expect(document.getElementById(previewId!)?.textContent).toMatch(/дек/)
    } finally {
      vi.useRealTimers()
    }
  })

  it('en locale uses DD/MM/YYYY (month first)', async () => {
    const { onChange } = mount('en')
    const input = container.querySelector('input') as HTMLInputElement
    expect(input.placeholder).toBe('DD/MM/YYYY')
    await type(input, '12/05/2026')
    expect(onChange).toHaveBeenLastCalledWith('2026-12-05')
  })

  it('does not fire onChange for an unparsed text and flags it once touched', async () => {
    const { onChange, onCommit } = mount('ru')
    const input = container.querySelector('input') as HTMLInputElement
    await type(input, '32.13')
    expect(onChange).not.toHaveBeenCalled()
    expect(input.getAttribute('data-invalid')).toBeNull()
    await key(input, 'Enter')
    expect(onCommit).not.toHaveBeenCalled()
    expect(input.getAttribute('data-invalid')).toBe('true')
    expect(input.getAttribute('aria-invalid')).toBe('true')
  })

  it('empty text clears the value', async () => {
    const { onChange } = mount('ru')
    const input = container.querySelector('input') as HTMLInputElement
    await type(input, '05.12.2026')
    await type(input, '')
    expect(onChange).toHaveBeenLastCalledWith('')
  })

  it('Enter and blur commit the canonical value', async () => {
    const { onCommit } = mount('ru')
    const input = container.querySelector('input') as HTMLInputElement
    await type(input, 'завтра')
    await key(input, 'Enter')
    expect(onCommit).toHaveBeenCalledTimes(1)
    await act(async () => { input.dispatchEvent(new FocusEvent('focusout', { bubbles: true })) })
    expect(onCommit).toHaveBeenCalledTimes(2)
  })

  it('follows an external value change', async () => {
    const { onChange } = mount('ru')
    const input = container.querySelector('input') as HTMLInputElement
    await type(input, '05.12.2026')
    act(() => {
      root.render(
        <I18nProvider>
          <DateInput value="2027-01-15" onChange={onChange} testId="date" />
        </I18nProvider>,
      )
    })
    expect((container.querySelector('input') as HTMLInputElement).value).toBe('15.01.2027')
  })

  it('withTime: shows the clock and emits YYYY-MM-DDTHH:MM', async () => {
    const { onChange } = mount('ru', { withTime: true })
    const input = container.querySelector('input') as HTMLInputElement
    expect(input.placeholder).toBe('ДД.ММ.ГГГГ ЧЧ:ММ')
    await type(input, '05.12.2026 15:30')
    expect(onChange).toHaveBeenLastCalledWith('2026-12-05T15:30')
  })
})

describe('DateInput picker', () => {
  beforeEach(() => { localStorage.clear() })
  afterEach(() => {
    act(() => root?.unmount())
    container?.remove()
  })

  const textInput = () => container.querySelector('input[type="text"]') as HTMLInputElement
  const nativeInput = () => container.querySelector('input:not([type="text"])') as HTMLInputElement
  const pickerButton = () => container.querySelector('[data-testid="date-picker"]') as HTMLButtonElement

  // jsdom has no showPicker: install a spy on the instance the way a browser
  // exposes it (HTMLInputElement.prototype), then restore.
  function installShowPicker() {
    const spy = vi.fn()
    Object.defineProperty(HTMLInputElement.prototype, 'showPicker', { configurable: true, writable: true, value: spy })
    return spy
  }
  function removeShowPicker() {
    delete (HTMLInputElement.prototype as { showPicker?: unknown }).showPicker
  }

  it('the calendar button opens the platform picker on a hidden native input of the matching type', async () => {
    const spy = installShowPicker()
    mount('ru')
    expect(nativeInput().type).toBe('date')
    expect(nativeInput().tabIndex).toBe(-1)
    await act(async () => { pickerButton().click() })
    expect(spy).toHaveBeenCalledTimes(1)
    expect(spy.mock.instances[0]).toBe(nativeInput())
    removeShowPicker()

    act(() => root.unmount())
    mount('ru', { withTime: true })
    expect(nativeInput().type).toBe('datetime-local')
    removeShowPicker()
  })

  it('the button does not steal focus from the text field (no premature blur-commit)', async () => {
    const { onCommit } = mount('ru')
    const input = textInput()
    await type(input, '05.12.2026')
    expect(onCommit).not.toHaveBeenCalled()
    // mousedown on the button is prevented, like on a native date control's
    // icon — only the click reaches the handler.
    const btnDown = new MouseEvent('mousedown', { bubbles: true, cancelable: true })
    pickerButton().dispatchEvent(btnDown)
    expect(btnDown.defaultPrevented).toBe(true)
    await act(async () => { pickerButton().click() })
    expect(onCommit).not.toHaveBeenCalled()
  })

  it('a pick in the native popup lands in the text field in the app locale and commits at once', async () => {
    installShowPicker()
    const { onChange, onCommit } = mount('ru')
    const native = nativeInput()
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
      setter.call(native, '2026-12-05')
      native.dispatchEvent(new Event('change', { bubbles: true }))
    })
    expect(textInput().value).toBe('05.12.2026')
    expect(onChange).toHaveBeenLastCalledWith('2026-12-05')
    expect(onCommit).toHaveBeenLastCalledWith('2026-12-05')
    // The preview shows how it was understood.
    const previewId = textInput().getAttribute('aria-describedby')
    expect(previewId).toBeTruthy()
    removeShowPicker()
  })

  it('withTime: the pick carries the clock (datetime-local contract)', async () => {
    installShowPicker()
    const { onChange } = mount('en', { withTime: true })
    const native = nativeInput()
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
      setter.call(native, '2026-12-05T15:30')
      native.dispatchEvent(new Event('change', { bubbles: true }))
    })
    expect(textInput().value).toBe('05/12/2026 15:30')
    expect(onChange).toHaveBeenLastCalledWith('2026-12-05T15:30')
    removeShowPicker()
  })

  it('without showPicker the button still works (focus fallback, no throw)', async () => {
    removeShowPicker()
    mount('ru')
    const native = nativeInput()
    const focus = vi.spyOn(native, 'focus')
    await act(async () => { pickerButton().click() })
    expect(focus).toHaveBeenCalled()
    expect(textInput().value).toBe('')
  })

  it('showPicker throwing (NotAllowedError) falls back to focus instead of crashing', async () => {
    Object.defineProperty(HTMLInputElement.prototype, 'showPicker', {
      configurable: true, writable: true,
      value: function (this: HTMLInputElement) { throw new DOMException('not allowed', 'NotAllowedError') },
    })
    mount('ru')
    const focus = vi.spyOn(nativeInput(), 'focus')
    await act(async () => { pickerButton().click() })
    expect(focus).toHaveBeenCalledTimes(1)
    removeShowPicker()
  })

  it('the native input mirrors the parsed text so the picker opens on the typed day', async () => {
    mount('ru')
    await type(textInput(), '05.12.2026')
    expect(nativeInput().value).toBe('2026-12-05')
  })

  it('disabled: the button is disabled and opens nothing', async () => {
    const spy = installShowPicker()
    mount('ru', { disabled: true })
    expect(pickerButton().disabled).toBe(true)
    await act(async () => { pickerButton().click() })
    expect(spy).not.toHaveBeenCalled()
    removeShowPicker()
  })
})
