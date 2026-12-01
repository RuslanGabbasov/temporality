// @vitest-environment jsdom
import { act, useState } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it } from 'vitest'
import AppModal from './Modal'
import { I18nProvider } from './i18n'
import { useUnsavedChanges } from './useUnsavedChanges'

function Editor() {
  const [open, setOpen] = useState(true)
  const [text, setText] = useState('original')
  const { requestClose, dialog } = useUnsavedChanges(open, { text }, () => setOpen(false))
  return <>
    <button onClick={() => { setText('new baseline'); setOpen(true) }}>Reopen</button>
    {open && <AppModal onClose={() => void requestClose()}>
      <input value={text} onChange={(e) => setText(e.target.value)} />
      <button onClick={() => void requestClose()}>Cancel form</button>
      <button onClick={() => setOpen(false)}>Save form</button>
    </AppModal>}
    {dialog}
  </>
}

it.each(['escape', 'overlay', 'cancel'])('protects changes on %s and lets the user keep editing or discard', async (method) => {
  localStorage.setItem('temporality_locale', 'en')
  const container = document.createElement('div')
  document.body.appendChild(container)
  const root = createRoot(container)
  const clickButton = async (label: string) => {
    const button = [...container.querySelectorAll('button')].find((node) => node.textContent === label)!
    expect(button).toBeTruthy()
    await act(async () => button.click())
  }
  const edit = async (value: string) => {
    const input = container.querySelector('input')!
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(input, value)
      input.dispatchEvent(new Event('input', { bubbles: true }))
    })
  }
  const close = async () => {
    await act(async () => {
      if (method === 'escape') window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
      else if (method === 'overlay') {
        const overlay = container.querySelector('.modal-overlay')!
        overlay.dispatchEvent(new Event('pointerdown', { bubbles: true }))
        overlay.dispatchEvent(new MouseEvent('click', { bubbles: true }))
      } else [...container.querySelectorAll('button')].find((node) => node.textContent === 'Cancel form')!.click()
    })
  }
  try {
    await act(async () => root.render(<I18nProvider><Editor /></I18nProvider>))
    await edit('changed')
    await close()
    expect(container.querySelectorAll('.modal-overlay')).toHaveLength(2)
    await clickButton('Keep editing')
    expect(container.querySelector('input')!.value).toBe('changed')
    await close()
    await act(async () => window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' })))
    expect(container.querySelectorAll('.modal-overlay')).toHaveLength(1)
    expect(container.querySelector('input')!.value).toBe('changed')
    await close()
    await clickButton('Discard changes')
    expect(container.querySelector('.modal-overlay')).toBeNull()
    await clickButton('Reopen')
    await edit('changed again')
    await edit('new baseline')
    await close()
    expect(container.querySelector('.modal-overlay')).toBeNull()
    await clickButton('Reopen')
    await edit('saved')
    await clickButton('Save form')
    expect(container.querySelector('.modal-overlay')).toBeNull()
  } finally {
    act(() => root.unmount())
    container.remove()
    localStorage.clear()
  }
})
