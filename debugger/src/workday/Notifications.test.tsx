// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import NotificationsBell from './NotificationsBell'
import { I18nProvider } from '../i18n'
import type { WorkNotification } from '../kernelApi'
import { workNotifications } from '../kernelApi'

// Уведомления (§7.5): the bell shows the unseen count as a badge (session-level
// seen ids — the feed has no server read-state), the dropdown lists the feed
// and clicking a row navigates to its task / inbox item.

vi.mock('../kernelApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../kernelApi')>()
  return {
    ...actual,
    workNotifications: vi.fn(async () => ({ notifications: [] })),
  }
})

const notifications: WorkNotification[] = [
  { id: 'n1', kind: 'delegation_offer', title: 'Вам передали задачу', text: 'Проверить отчёт', task_id: 't-1', created_at: '2026-12-02T10:00:00Z' },
  { id: 'n2', kind: 'review_ready', title: 'Результат агента готов', text: 'Выводы по базе знаний', item_id: 'wi-9', created_at: '2026-12-02T11:00:00Z' },
  { id: 'n3', kind: 'overdue', title: 'Просрочен срок', text: 'Спецификация', task_id: 't-2', created_at: '2026-12-01T09:00:00Z' },
]

let root: Root
let container: HTMLElement

async function settle() {
  for (let i = 0; i < 5; i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })
  }
}

async function mountBell(onOpenTask = vi.fn(), onOpenItem = vi.fn()) {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root.render(
      <I18nProvider>
        <NotificationsBell onOpenTask={onOpenTask} onOpenItem={onOpenItem} />
      </I18nProvider>,
    )
  })
  await settle()
  return { onOpenTask, onOpenItem }
}

beforeAll(() => {
  class ResizeObserverStub { observe() {} unobserve() {} disconnect() {} }
  ;(window as unknown as { ResizeObserver: unknown }).ResizeObserver = ResizeObserverStub
})

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
  vi.mocked(workNotifications).mockClear()
})

describe('NotificationsBell', () => {
  it('badges the unseen count and lists the feed', async () => {
    vi.mocked(workNotifications).mockResolvedValue({ notifications })
    await mountBell()

    const badge = container.querySelector('[data-testid="notif-badge"]')!
    expect(badge.textContent).toBe('3')

    // The list opens from the bell and marks everything seen.
    await act(async () => { (container.querySelector('[data-testid="notif-bell"]') as HTMLButtonElement).click() })
    await settle()

    const list = container.querySelector('[data-testid="notif-list"]')!
    const rows = list.querySelectorAll('[data-testid="notif-row"]')
    expect(rows.length).toBe(3)
    expect(rows[0].textContent).toContain('Вам передали задачу')
    expect(rows[0].textContent).toMatch(/(delegation|делегирование)/)
    expect(container.querySelector('[data-testid="notif-badge"]')).toBeNull()
  })

  it('navigates to the task on row click', async () => {
    vi.mocked(workNotifications).mockResolvedValue({ notifications })
    const { onOpenTask, onOpenItem } = await mountBell()
    await act(async () => { (container.querySelector('[data-testid="notif-bell"]') as HTMLButtonElement).click() })
    await settle()

    const rows = [...container.querySelectorAll('[data-testid="notif-row"]')]
    await act(async () => { (rows[0] as HTMLElement).click() })
    await settle()
    expect(onOpenTask).toHaveBeenCalledWith('t-1')

    await act(async () => { (container.querySelector('[data-testid="notif-bell"]') as HTMLButtonElement).click() })
    await settle()
    const rows2 = [...container.querySelectorAll('[data-testid="notif-row"]')]
    await act(async () => { (rows2[1] as HTMLElement).click() })
    await settle()
    expect(onOpenItem).toHaveBeenCalledWith('wi-9')
  })

  it('stays quiet on an empty feed', async () => {
    vi.mocked(workNotifications).mockResolvedValue({ notifications: [] })
    await mountBell()
    expect(container.querySelector('[data-testid="notif-badge"]')).toBeNull()
  })
})
