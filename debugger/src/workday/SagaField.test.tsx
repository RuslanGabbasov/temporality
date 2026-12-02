// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import SagaField from './SagaField'
import { I18nProvider } from '../i18n'
import { listSagas } from '../kernelApi'

// SagaField: a task's saga picked by TITLE. The id is a slug-hash nobody
// types, so the field is a combobox over the live sagas of the task's project;
// a pick emits the saga_id, an unknown word never becomes a bogus link.

vi.mock('../kernelApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../kernelApi')>()
  return {
    ...actual,
    listSagas: vi.fn(async (project: string) => ({
      project,
      sagas: project === 'omni'
        ? [
          { saga_id: 'saga-intake-refactoring-4f2a9c', title: 'Intake Refactoring', goal: 'убрать дубли' },
          { saga_id: 'saga-knowledge-map-91ab7e', title: 'Карта знаний', goal: 'semantic tier' },
          { saga_id: 'saga-billing-7c01dd', title: 'Billing' },
        ]
        : [],
    })),
  }
})

let root: Root
let container: HTMLElement

async function settle() {
  for (let i = 0; i < 5; i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })
  }
}

function mount(props: { value?: string; project?: string } = {}) {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  const onChange = vi.fn()
  act(() => {
    root.render(
      <I18nProvider>
        <SagaField value={props.value ?? ''} project={props.project ?? 'omni'} onChange={onChange} testId="saga" />
      </I18nProvider>,
    )
  })
  return { onChange }
}

const input = () => container.querySelector('[data-testid="saga"]') as HTMLInputElement
const options = () => [...container.querySelectorAll<HTMLButtonElement>('[data-testid="saga-option"]')]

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
  vi.mocked(listSagas).mockClear()
})

describe('SagaField', () => {
  it('shows the saga TITLE for a bound saga id, not the slug-hash, and keeps the id in title', async () => {
    mount({ value: 'saga-intake-refactoring-4f2a9c' })
    // The list is fetched on focus; until then the raw id is what we have.
    expect(input().value).toBe('saga-intake-refactoring-4f2a9c')
    await focus()
    expect(input().value).toBe('Intake Refactoring')
    expect(input().getAttribute('title')).toBe('saga-intake-refactoring-4f2a9c')
  })

  it('fetches the project sagas lazily on focus, once per project', async () => {
    mount()
    expect(listSagas).not.toHaveBeenCalled()
    await focus()
    expect(listSagas).toHaveBeenCalledTimes(1)
    expect(listSagas).toHaveBeenCalledWith('omni')
    await blur()
    await focus()
    expect(listSagas).toHaveBeenCalledTimes(1)
    expect(options().map((o) => o.textContent)).toEqual(['Intake Refactoring· убрать дубли', 'Карта знаний· semantic tier', 'Billing'])
  })

  it('typing filters by title / goal (case-insensitive)', async () => {
    mount()
    await type('карта')
    expect(options().map((o) => o.textContent)).toEqual(['Карта знаний· semantic tier'])
    await type('SEMANTIC')
    expect(options().map((o) => o.textContent)).toEqual(['Карта знаний· semantic tier'])
    await type('billing')
    expect(options().map((o) => o.textContent)).toEqual(['Billing'])
  })

  it('a pick emits the saga_id and shows the title', async () => {
    const { onChange } = mount()
    await type('intake')
    await act(async () => { options()[0].click() })
    await settle()
    expect(onChange).toHaveBeenCalledWith('saga-intake-refactoring-4f2a9c')
    expect(input().value).toBe('Intake Refactoring')
    expect(container.querySelector('[role="listbox"]')).toBeNull()
  })

  it('ArrowDown + Enter picks the highlighted option', async () => {
    const { onChange } = mount()
    await focus()
    await key('ArrowDown')
    await key('ArrowDown')
    await key('Enter')
    expect(onChange).toHaveBeenCalledWith('saga-knowledge-map-91ab7e')
  })

  it('clearing the field detaches (onChange "")', async () => {
    const { onChange } = mount({ value: 'saga-billing-7c01dd' })
    await focus()
    await type('')
    await blur()
    expect(onChange).toHaveBeenLastCalledWith('')
  })

  it('an unknown word is NOT written into saga_id — blur restores the current saga', async () => {
    const { onChange } = mount({ value: 'saga-billing-7c01dd' })
    await focus()
    await type('something not a saga')
    expect(container.querySelector('[role="listbox"]')?.textContent).toContain('No match')
    await blur()
    expect(onChange).not.toHaveBeenCalledWith('something not a saga')
    expect(input().value).toBe('Billing')
  })

  it('a verbatim saga id is accepted for the rare case it is meant', async () => {
    const { onChange } = mount()
    await focus()
    await type('saga-knowledge-map-91ab7e')
    await blur()
    expect(onChange).toHaveBeenLastCalledWith('saga-knowledge-map-91ab7e')
    expect(input().value).toBe('Карта знаний')
  })

  it('an exact title typed in full is accepted on Enter', async () => {
    const { onChange } = mount()
    await focus()
    await type('billing')
    await key('Enter')
    expect(onChange).toHaveBeenLastCalledWith('saga-billing-7c01dd')
  })

  it('Escape closes the list and restores the current saga', async () => {
    const { onChange } = mount({ value: 'saga-billing-7c01dd' })
    await focus()
    await type('intake')
    await key('Escape')
    expect(container.querySelector('[role="listbox"]')).toBeNull()
    expect(input().value).toBe('Billing')
    expect(onChange).not.toHaveBeenCalled()
  })

  it('without a project: no fetch, a hint placeholder, no list', async () => {
    mount({ project: '' })
    expect(input().getAttribute('placeholder')).toBe('pick a project first')
    await focus()
    expect(listSagas).not.toHaveBeenCalled()
    expect(container.querySelector('[role="listbox"]')).toBeNull()
  })

  it('a project with no sagas says so instead of an empty box', async () => {
    mount({ project: 'empty' })
    await focus()
    expect(container.querySelector('[role="listbox"]')?.textContent).toContain('no Sagas yet')
  })

  it('the list closes on an outside click', async () => {
    mount()
    await focus()
    expect(container.querySelector('[role="listbox"]')).toBeTruthy()
    await act(async () => { document.body.dispatchEvent(new MouseEvent('mousedown', { bubbles: true })) })
    await settle()
    expect(container.querySelector('[role="listbox"]')).toBeNull()
  })
})
