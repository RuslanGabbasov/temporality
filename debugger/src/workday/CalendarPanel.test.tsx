// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import CalendarPanel from './CalendarPanel'
import { I18nProvider } from '../i18n'
import { browserTimeZone } from './timezones'
import type { WorkspaceCalendar } from '../kernelApi'
import {
  createWorkCalendar, deleteWorkCalendar, syncWorkCalendar, testWorkCalendar,
  updateWorkCalendar, workCalendars,
} from '../kernelApi'

// Панель «Календарь» (ТЗ §8.5): the connection list (provider chips, last
// sync, sync errors in danger color), the add/edit dialog with per-provider
// field visibility, «Проверить подключение» results, the delete confirm flow
// and the write-only password semantics on edit.

vi.mock('../kernelApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../kernelApi')>()
  return {
    ...actual,
    workCalendars: vi.fn(async () => ({ calendars: [] })),
    createWorkCalendar: vi.fn(async () => ({ calendar: {} })),
    updateWorkCalendar: vi.fn(async () => ({ calendar: {} })),
    deleteWorkCalendar: vi.fn(async () => ({ deleted: true })),
    testWorkCalendar: vi.fn(async () => ({ ok: true, message: '', sample: 0 })),
    syncWorkCalendar: vi.fn(async () => ({ calendar: {} })),
    // Writer principal: sync/edit/delete/add are writer-gated in the panel;
    // an unmocked whoami would hide the buttons these tests click.
    whoami: vi.fn(async () => ({ subject: 'me', role: 'writer', projects: ['*'], auth_enabled: false, user_id: 'me' })),
  }
})

const calendars: WorkspaceCalendar[] = [
  {
    id: 'c1', name: 'Рабочий iCloud', provider: 'caldav', url: 'https://caldav.example.com/cal/',
    username: 'me', auth_kind: 'basic', timezone: 'UTC', enabled: true,
    sync_interval_minutes: 15, last_sync_at: '2026-12-01T10:00:00Z', last_sync_error: null, has_password: true,
  },
  {
    id: 'c2', name: 'Exchange', provider: 'ews', url: 'https://mail.example.com/EWS/Exchange.asmx',
    username: 'DOM\\me', auth_kind: 'oauth2', oauth_tenant: 'tid', oauth_client_id: 'cid',
    timezone: 'UTC', enabled: false, sync_interval_minutes: 30,
    last_sync_at: null, last_sync_error: '401 unauthorized', has_password: true,
  },
  {
    id: 'c3', name: 'Подписка', provider: 'ics', url: 'https://cal.example.com/secret.ics',
    auth_kind: 'basic', timezone: 'UTC', enabled: true,
    sync_interval_minutes: 60, last_sync_at: '2026-12-01T09:30:00Z', last_sync_error: null, has_password: false,
  },
]

let root: Root
let container: HTMLElement

async function settle() {
  for (let i = 0; i < 5; i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })
  }
}

async function mountPanel(onChanged = vi.fn()) {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root.render(
      <I18nProvider>
        <CalendarPanel onChanged={onChanged} />
      </I18nProvider>,
    )
  })
  await settle()
  // Expand the collapsible section — the list fetches lazily.
  await click('[data-testid="calendar-toggle"]')
  return { onChanged }
}

async function click(selector: string | Element | null | undefined) {
  const el = typeof selector === 'string' ? container.querySelector(selector) : selector
  expect(el, String(selector)).toBeTruthy()
  await act(async () => { (el as HTMLElement).click() })
  await settle()
}

function byTestID(id: string): HTMLElement {
  const el = container.querySelector(`[data-testid="${id}"]`) as HTMLElement
  expect(el, id).toBeTruthy()
  return el
}

function setInput(el: HTMLInputElement, value: string) {
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
  setter.call(el, value)
  el.dispatchEvent(new Event('input', { bubbles: true }))
}

function setSelect(el: HTMLSelectElement, value: string) {
  const setter = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value')!.set!
  setter.call(el, value)
  el.dispatchEvent(new Event('change', { bubbles: true }))
}

function input(id: string): HTMLInputElement {
  return byTestID(id) as HTMLInputElement
}

beforeAll(() => {
  class ResizeObserverStub { observe() {} unobserve() {} disconnect() {} }
  ;(window as unknown as { ResizeObserver: unknown }).ResizeObserver = ResizeObserverStub
})

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
  vi.mocked(workCalendars).mockClear()
  vi.mocked(createWorkCalendar).mockClear()
  vi.mocked(updateWorkCalendar).mockClear()
  vi.mocked(deleteWorkCalendar).mockClear()
  vi.mocked(testWorkCalendar).mockClear()
  vi.mocked(syncWorkCalendar).mockClear()
})

describe('calendar connections list', () => {
  it('renders provider chips, the last sync stamp and sync errors in danger color', async () => {
    vi.mocked(workCalendars).mockResolvedValue({ calendars })
    await mountPanel()

    const text = container.textContent ?? ''
    expect(text).toContain('CalDAV')
    expect(text).toContain('Exchange (EWS)')
    expect(text).toMatch(/(ICS subscription|ICS-подписка)/)

    // Last sync stamps: compact UTC stamp or the «never» fallback.
    const row1 = byTestID('calendar-row-c1')
    expect(row1.textContent).toContain('2026-12-01 10:00')
    const row2 = byTestID('calendar-row-c2')
    expect(row2.textContent).toMatch(/(never|не выполнялась)/)

    const error = byTestID('calendar-error-c2')
    expect(error.textContent).toBe('401 unauthorized')
    expect(error.style.color).toBe('var(--tm-danger)')
  })

  it('«Синхронизировать» calls the sync endpoint and refreshes the row', async () => {
    vi.mocked(workCalendars).mockResolvedValue({ calendars })
    vi.mocked(syncWorkCalendar).mockResolvedValue({
      calendar: { ...calendars[0], last_sync_at: '2026-12-02T08:00:00Z' },
    })
    const { onChanged } = await mountPanel()

    await click('[data-testid="calendar-sync-c1"]')
    expect(vi.mocked(syncWorkCalendar)).toHaveBeenCalledWith('c1')
    expect(byTestID('calendar-row-c1').textContent).toContain('2026-12-02 08:00')
    expect(onChanged).toHaveBeenCalled()
  })
})

describe('add/edit dialog field visibility', () => {
  it('per-provider fields: ews OAuth2 shows tenant fields, ics hides credentials by default', async () => {
    vi.mocked(workCalendars).mockResolvedValue({ calendars: [] })
    await mountPanel()
    await click('[data-testid="calendar-add"]')

    // CalDAV: username + password, no auth-kind select.
    expect(input('cal-name')).toBeTruthy()
    expect(input('cal-url')).toBeTruthy()
    expect(container.querySelector('[data-testid="cal-username"]')).toBeTruthy()
    expect(container.querySelector('[data-testid="cal-password"]')).toBeTruthy()
    expect(container.querySelector('[data-testid="cal-auth-kind"]')).toBeNull()

    // EWS: auth-kind select; OAuth tenant fields only for OAuth2.
    await click('[data-testid="cal-provider-ews"]')
    const authKind = byTestID('cal-auth-kind') as HTMLSelectElement
    expect(authKind.value).toBe('basic')
    expect(container.querySelector('[data-testid="cal-oauth-tenant"]')).toBeNull()
    await act(async () => setSelect(authKind, 'oauth2'))
    await settle()
    expect(container.querySelector('[data-testid="cal-oauth-tenant"]')).toBeTruthy()
    expect(container.querySelector('[data-testid="cal-oauth-client-id"]')).toBeTruthy()

    // ICS: credentials hidden behind the opt-in checkbox.
    await click('[data-testid="cal-provider-ics"]')
    expect(container.querySelector('[data-testid="cal-username"]')).toBeNull()
    expect(container.querySelector('[data-testid="cal-password"]')).toBeNull()
    await click('[data-testid="cal-ics-auth"]')
    expect(container.querySelector('[data-testid="cal-username"]')).toBeTruthy()
    expect(container.querySelector('[data-testid="cal-password"]')).toBeTruthy()

    // Timezone is a select defaulting to the browser zone; the interval stays 15.
    const tz = byTestID('cal-timezone') as HTMLSelectElement
    expect(tz.tagName).toBe('SELECT')
    expect(tz.value).toBe(browserTimeZone())
    expect(input('cal-interval').value).toBe('15')

    // GMT+5 is findable by offset: pick Yekaterinburg and save — the IANA name
    // goes on the wire, never a «GMT+5» literal the Go side cannot resolve.
    await act(async () => setSelect(tz, 'Asia/Yekaterinburg'))
    await settle()
    expect(tz.value).toBe('Asia/Yekaterinburg')
    const opt = [...tz.options].find((o) => o.value === 'Asia/Yekaterinburg')
    expect(opt?.textContent).toContain('UTC+05:00')

    await act(async () => setInput(input('cal-name'), 'Exchange'))
    await settle()
    await act(async () => setInput(input('cal-url'), 'https://mail.example.com/EWS/Exchange.asmx'))
    await settle()
    await click('[data-testid="cal-save"]')
    expect(vi.mocked(createWorkCalendar).mock.calls.at(-1)?.[0].timezone).toBe('Asia/Yekaterinburg')
  })
})

describe('«Проверить подключение»', () => {
  it('renders the ok result with the sample size, then the failure with its message', async () => {
    vi.mocked(workCalendars).mockResolvedValue({ calendars: [] })
    await mountPanel()
    await click('[data-testid="calendar-add"]')

    await act(async () => setInput(input('cal-name'), 'Новый'))
    await settle()
    await act(async () => setInput(input('cal-url'), 'https://caldav.example.com/new/'))
    await settle()

    // Pre-save check: the sentinel id + the dialog fields as the body.
    vi.mocked(testWorkCalendar).mockResolvedValue({ ok: true, message: 'found 3 events', sample: 3 })
    await click('[data-testid="cal-test"]')
    expect(vi.mocked(testWorkCalendar)).toHaveBeenCalledWith('new', expect.objectContaining({
      name: 'Новый', provider: 'caldav', url: 'https://caldav.example.com/new/',
    }))
    const result = byTestID('cal-test-result')
    expect(result.getAttribute('data-ok')).toBe('true')
    expect(result.textContent).toMatch(/(Connection works|Подключение работает)/)
    expect(result.textContent).toContain('found 3 events')
    expect(result.textContent).toMatch(/(Events in sample: 3|Событий в выборке: 3)/)

    vi.mocked(testWorkCalendar).mockResolvedValue({ ok: false, message: 'unauthorized', sample: 0 })
    await click('[data-testid="cal-test"]')
    const failed = byTestID('cal-test-result')
    expect(failed.getAttribute('data-ok')).toBe('false')
    expect(failed.style.color).toBe('var(--tm-danger)')
    expect(failed.textContent).toMatch(/(Connection failed|Не удалось подключиться)/)
    expect(failed.textContent).toContain('unauthorized')
  })
})

describe('delete flow', () => {
  it('asks for confirmation and deletes only on confirm', async () => {
    vi.mocked(workCalendars).mockResolvedValue({ calendars })
    await mountPanel()

    // Cancel path: no delete call.
    await click('[data-testid="calendar-delete-c3"]')
    const panel = document.querySelector('.modal-panel') as HTMLElement
    expect(panel).toBeTruthy()
    const cancel = [...panel.querySelectorAll('button')].find((b) => /^(Cancel|Отмен)/.test(b.textContent?.trim() ?? ''))
    expect(cancel).toBeTruthy()
    await act(async () => { cancel!.click() })
    await settle()
    expect(vi.mocked(deleteWorkCalendar)).not.toHaveBeenCalled()

    // Confirm path.
    await click('[data-testid="calendar-delete-c1"]')
    const confirmPanel = document.querySelector('.modal-panel') as HTMLElement
    expect(confirmPanel.textContent).toContain('Рабочий iCloud')
    const confirm = [...confirmPanel.querySelectorAll('button')].find((b) => /^(Delete|Удалить)$/.test(b.textContent?.trim() ?? ''))
    expect(confirm).toBeTruthy()
    await act(async () => { confirm!.click() })
    await settle()
    expect(vi.mocked(deleteWorkCalendar)).toHaveBeenCalledWith('c1')
    expect(vi.mocked(workCalendars).mock.calls.length).toBeGreaterThanOrEqual(2)
  })
})

describe('edit preserves the write-only password semantics', () => {
  it('omits the untouched password, sends "" on clear and a typed one on replace', async () => {
    vi.mocked(workCalendars).mockResolvedValue({ calendars })
    await mountPanel()

    // Unchanged: prefilled dialog, empty password input = keep the stored one.
    await click('[data-testid="calendar-edit-c1"]')
    expect(input('cal-name').value).toBe('Рабочий iCloud')
    const password = input('cal-password')
    expect(password.type).toBe('password')
    expect(password.placeholder).toMatch(/(password saved|пароль сохранён)/)
    expect(byTestID('cal-password-hint').textContent).toMatch(/(keep the saved password|пароль не меняется)/)
    await click('[data-testid="cal-save"]')
    const [, unchanged] = vi.mocked(updateWorkCalendar).mock.calls.at(-1)!
    expect(unchanged.name).toBe('Рабочий iCloud')
    expect('password' in unchanged).toBe(false)

    // Clear: the «Очистить пароль» checkbox sends password: "".
    await click('[data-testid="calendar-edit-c1"]')
    await click('[data-testid="cal-password-clear"]')
    await click('[data-testid="cal-save"]')
    const [, cleared] = vi.mocked(updateWorkCalendar).mock.calls.at(-1)!
    expect(cleared.password).toBe('')

    // Replace: a typed password is sent verbatim.
    await click('[data-testid="calendar-edit-c1"]')
    await act(async () => setInput(input('cal-password'), 'new-secret'))
    await settle()
    await click('[data-testid="cal-save"]')
    const [id, replaced] = vi.mocked(updateWorkCalendar).mock.calls.at(-1)!
    expect(id).toBe('c1')
    expect(replaced.password).toBe('new-secret')
    expect(vi.mocked(updateWorkCalendar).mock.calls.length).toBe(3)
  })
})
