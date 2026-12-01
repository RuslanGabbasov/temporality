// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it, vi } from 'vitest'
import AppModal from './Modal'

it('closes on an overlay click but keeps the dialog open after dragging from the panel', () => {
  const container = document.createElement('div')
  document.body.appendChild(container)
  const root = createRoot(container)
  const close = vi.fn()
  try {
    act(() => root.render(<AppModal onClose={close}><textarea defaultValue="Select this text" /></AppModal>))
    const overlay = container.querySelector('.modal-overlay')!
    const field = container.querySelector('textarea')!
    act(() => {
      field.dispatchEvent(new Event('pointerdown', { bubbles: true }))
      overlay.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    expect(close).not.toHaveBeenCalled()
    act(() => {
      overlay.dispatchEvent(new Event('pointerdown', { bubbles: true }))
      overlay.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    expect(close).toHaveBeenCalledTimes(1)
    act(() => {
      overlay.dispatchEvent(new Event('pointerdown', { bubbles: true }))
      overlay.dispatchEvent(new Event('pointercancel', { bubbles: true }))
      overlay.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    expect(close).toHaveBeenCalledTimes(1)
  } finally {
    act(() => root.unmount())
    container.remove()
  }
})
