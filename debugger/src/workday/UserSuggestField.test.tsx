// @vitest-environment jsdom
import { act, useState } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import UserSuggestField from './UserSuggestField'
import { I18nProvider } from '../i18n'

// UserSuggestField: a participant picked by NAME. A native <select> over the
// whole directory cannot be searched, so the field is a combobox over the
// already-loaded users; a pick emits the user_id, an unknown word never
// becomes a bogus participant.

const users = [
  { id: 'u1', name: 'Анна' },
  { id: 'u2', name: 'Bob' },
  { id: 'u3', name: 'Мария Иванова' },
]

let root: Root
let container: HTMLElement

async function settle() {
  for (let i = 0; i < 5; i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })
  }
}

// The harness keeps value='' — the «add» mode of the task's participant table:
// every pick is an emission, the field must clear itself for the next person.
// `mountControlled` instead holds the pick in state, like a form that shows
// the chosen person in place.
function mount(props: { value?: string; excludeIDs?: string[] } = {}) {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  const onChange = vi.fn()
  act(() => {
    root.render(
      <I18nProvider>
        <UserSuggestField users={users} value={props.value ?? ''} onChange={onChange} excludeIDs={props.excludeIDs} testId="user" />
      </I18nProvider>,
    )
  })
  return { onChange }
}

function mountControlled(initial = '') {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  const onChange = vi.fn()
  function Host() {
    const [value, setValue] = useState(initial)
    return <UserSuggestField users={users} value={value} onChange={(id) => { onChange(id); setValue(id) }} testId="user" />
  }
  act(() => {
    root.render(<I18nProvider><Host /></I18nProvider>)
  })
  return { onChange }
}

const input = () => container.querySelector('[data-testid="user"]') as HTMLInputElement
const options = () => [...container.querySelectorAll<HTMLButtonElement>('[data-testid="user-option"]')]

async function type(value: string) {
  const el = input()
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
  await act(async () => {
    setter.call(el, value)
    el.dispatchEvent(new Event('input', { bubbles: true }))
  })
  await settle()
}

async function focus() {
  await act(async () => { input().dispatchEvent(new FocusEvent('focusin', { bubbles: true })) })
  await settle()
}

async function blur() {
  await act(async () => { input().dispatchEvent(new FocusEvent('focusout', { bubbles: true })) })
  await settle()
}

async function key(name: string) {
  await act(async () => { input().dispatchEvent(new KeyboardEvent('keydown', { key: name, bubbles: true, cancelable: true })) })
  await settle()
}

beforeAll(() => { localStorage.setItem('temporality_locale', 'en') })

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
})

describe('UserSuggestField', () => {
  it('shows the picked name, not the id', () => {
    mount({ value: 'u2' })
    expect(input().value).toBe('Bob')
  })

  it('filters by name substring and picks by click — and clears itself for the next pick', async () => {
    const { onChange } = mount()
    await focus()
    const texts = options().map((o) => o.textContent ?? '')
    expect(texts.some((t) => t.includes('Анна'))).toBe(true)
    await type('мар')
    expect(options()).toHaveLength(1)
    expect(options()[0].textContent).toContain('Мария Иванова')
    await act(async () => { options()[0].click() })
    await settle()
    expect(onChange).toHaveBeenCalledWith('u3')
    // An «add» row (value stays '') must not keep showing the person it just
    // emitted — that row is now in the table above, this one is for the next.
    expect(input().value).toBe('')
    expect(container.querySelector('[role="listbox"]')).toBeNull()
  })

  // The other mode: the form keeps the pick as its value and shows the
  // person in place — the name is restored after the self-clear.
  it('a controlled pick shows the picked name once the form takes it as the value', async () => {
    const { onChange } = mountControlled('u1')
    expect(input().value).toBe('Анна')
    await focus()
    await type('мар')
    expect(options()).toHaveLength(1)
    await act(async () => { options()[0].click() })
    await settle()
    expect(onChange).toHaveBeenCalledWith('u3')
    // The self-clear is followed by the name of the NEW pick, not the old one.
    expect(input().value).toBe('Мария Иванова')
  })

  it('re-picking the current value keeps the name on screen', async () => {
    mountControlled('u1')
    await focus()
    await type('Анна')
    await act(async () => { options()[0].click() })
    await settle()
    expect(input().value).toBe('Анна')
  })

  it('matches by id as well as by name', async () => {
    const { onChange } = mount()
    await focus()
    await type('u2')
    expect(options()).toHaveLength(1)
    await act(async () => { options()[0].click() })
    await settle()
    expect(onChange).toHaveBeenCalledWith('u2')
  })

  it('picks with the keyboard: ArrowDown + Enter', async () => {
    const { onChange } = mount()
    await focus()
    await type('а')
    await key('ArrowDown')
    await key('Enter')
    expect(onChange).toHaveBeenCalledTimes(1)
    expect(['u1', 'u3']).toContain(onChange.mock.calls[0][0])
  })

  it('hides already-added participants from the list', async () => {
    mount({ excludeIDs: ['u1', 'u2'] })
    await focus()
    const texts = options().map((o) => o.textContent ?? '')
    expect(texts.some((t) => t.includes('Анна'))).toBe(false)
    expect(texts.some((t) => t.includes('Bob'))).toBe(false)
    expect(texts.some((t) => t.includes('Мария'))).toBe(true)
  })

  it('an unknown word is not a pick: blur clears it and emits no id', async () => {
    const { onChange } = mount()
    await focus()
    await type('призрак')
    expect(options()).toHaveLength(0)
    await blur()
    expect(onChange).not.toHaveBeenCalledWith(expect.stringMatching(/./))
    expect(input().value).toBe('')
  })

  it('a fully typed exact name is accepted on blur — and the add-row is left empty', async () => {
    const { onChange } = mount()
    await focus()
    await type('Bob')
    await blur()
    expect(onChange).toHaveBeenCalledWith('u2')
    expect(input().value).toBe('')
  })

  it('Escape closes the list and restores the picked name', async () => {
    const { onChange } = mount({ value: 'u2' })
    await focus()
    await type('Ан')
    await key('Escape')
    expect(container.querySelector('[role="listbox"]')).toBeNull()
    expect(input().value).toBe('Bob')
    expect(onChange).not.toHaveBeenCalled()
  })
})
