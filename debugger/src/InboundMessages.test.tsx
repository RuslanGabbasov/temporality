// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterAll, afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import InboundMessages from './InboundMessages'
import { I18nProvider } from './i18n'
import { workspaceApi, type UnifiedInboxRow } from './workspaceApi'

// The «Входящие» tab stalled at 11/28: recognized senders bypass the intake
// state machine (workspace_inbound_message) and land in conversations — the
// old tab only rendered the intake rows plus raw matrix diagnostics. The
// unified feed must show both paths: channel → sender → what was requested →
// what it produced, with delivery diagnostics demoted to a collapsed section.

// Carbon measures itself with ResizeObserver, which jsdom lacks.
class ResizeObserverStub { observe() {} unobserve() {} disconnect() {} }
;(window as unknown as { ResizeObserver: unknown }).ResizeObserver = ResizeObserverStub

const listInbox = vi.fn((..._args: Parameters<typeof workspaceApi.listInbox>) => Promise.resolve({ rows: inboxRows, counts: inboxCounts }))
const listMatrixInbox = vi.fn((..._args: Parameters<typeof workspaceApi.listMatrixInbox>) => Promise.resolve(matrixRows))
const listUsers = vi.fn(async () => ({ users: [{ id: 'user-1', name: 'Alice', active: true }, { id: 'user-2', name: 'Bob', active: true }] }))

let inboxRows: UnifiedInboxRow[] = []
let inboxCounts: Record<string, number> = {}
let matrixRows: Awaited<ReturnType<typeof workspaceApi.listMatrixInbox>> = []

vi.mock('./workspaceApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./workspaceApi')>()
  return {
    ...actual,
    workspaceApi: {
      ...actual.workspaceApi,
      listInbox: (...args: Parameters<typeof workspaceApi.listInbox>) => listInbox(...args),
      listMatrixInbox: (...args: Parameters<typeof workspaceApi.listMatrixInbox>) => listMatrixInbox(...args),
      listUsers: () => listUsers(),
    },
  }
})

function intakeRow(overrides: Partial<UnifiedInboxRow> = {}): UnifiedInboxRow {
  return {
    id: 'inbound/matrix/ev-1', kind: 'intake', channel: 'matrix',
    created_at: '2026-11-28T10:00:00Z', sender_user_id: 'user-1', sender_raw: '@alice:hs',
    body: 'Подготовь отчёт по инциденту', retired: false, status: 'routed',
    classification: 'task',
    intake_run_id: 'intake-run-1',
    produced: [{ task_id: '', run_id: 'run-1', project_id: 'omni', status: 'routed', created_at: '2026-11-28T10:01:00Z' }],
    ...overrides,
  }
}

function threadRow(overrides: Partial<UnifiedInboxRow> = {}): UnifiedInboxRow {
  return {
    id: 'thread/conv-1', kind: 'thread', channel: 'matrix',
    created_at: '2026-12-01T09:30:00Z', sender_user_id: 'user-2', sender_raw: '@bob:hs',
    body: 'Посмотри замечания к ПР', retired: false, status: 'completed',
    conversation_id: 'conv-1', room: '!room:hs', thread_root: '$root',
    produced: [{ task_id: 'matrix-task-1', run_id: 'run-2', project_id: 'omni', status: 'completed', created_at: '2026-12-01T09:31:00Z' }],
    ...overrides,
  }
}

afterAll(() => { vi.restoreAllMocks() })

let root: Root
let container: HTMLElement

async function settle() {
  for (let i = 0; i < 5; i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })
  }
}

async function mountPage() {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => { root.render(<I18nProvider><InboundMessages /></I18nProvider>) })
  await settle()
}

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
  listInbox.mockClear()
  listMatrixInbox.mockClear()
})

describe('unified inbox feed', () => {
  it('renders both inbound paths with sender, request and produced links', async () => {
    inboxRows = [threadRow(), intakeRow()]
    inboxCounts = { matrix: 478, webchat: 243 }
    matrixRows = []
    await mountPage()

    const text = container.textContent ?? ''
    // Both rows in one feed, newest first: the thread and the intake row.
    expect(text).toContain('Посмотри замечания к ПР')
    expect(text).toContain('Подготовь отчёт по инциденту')
    // Sender names resolve through the user directory.
    expect(text).toContain('Bob')
    expect(text).toContain('Alice')
    // Channel chips carry the counts of the whole feed, not the page.
    expect(text).toContain('Matrix · 478')
    expect(text).toContain('Web chat · 243')
    // Produced work links into the run, intake keeps its audit link.
    const runLink = [...container.querySelectorAll('a')].find((a) => a.getAttribute('href')?.includes('project=omni&run=run-2'))
    expect(runLink).toBeTruthy()
    const intakeLink = [...container.querySelectorAll('a')].find((a) => a.getAttribute('href')?.includes('run=intake-run-1'))
    expect(intakeLink).toBeTruthy()
    // Matrix threads link back to the source room.
    const matrixLink = [...container.querySelectorAll('a')].find((a) => a.getAttribute('href')?.startsWith('https://matrix.to/'))
    expect(matrixLink).toBeTruthy()
  })

  it('filters by channel through the chips', async () => {
    inboxRows = []
    inboxCounts = { matrix: 478, webchat: 243 }
    matrixRows = []
    await mountPage()

    const chip = [...container.querySelectorAll('button')].find((b) => b.textContent === 'Matrix · 478')
    expect(chip).toBeTruthy()
    await act(async () => { chip!.click() })
    await settle()

    const last = listInbox.mock.calls.at(-1)?.[0] ?? {}
    expect(last).toMatchObject({ channel: 'matrix' })
  })

  it('shows the retention notice and keeps diagnostics collapsed at the bottom', async () => {
    inboxRows = [threadRow({ body: '', retired: true })]
    inboxCounts = { matrix: 1 }
    matrixRows = [{
      conversation_id: 'conv-9', room_id: '!room2:hs', root_event_id: '$root2',
      updated_at: '2026-12-01T10:00:00Z', task_id: null, run_id: null, project_id: null,
      deliveries: [],
    }]
    await mountPage()

    expect(container.textContent ?? '').toMatch(/retention policy|политики хранения/)
    // The diagnostics section exists but is demoted to a collapsed block at
    // the bottom — no raw conversation ids in the main feed.
    const details = container.querySelector('details')
    expect(details).toBeTruthy()
    expect(details!.querySelector('summary')?.textContent).toContain('Matrix delivery issues')
    expect(details!.querySelector('summary')?.textContent).not.toContain('conv-9')
    // ...and it offers nothing to retry while deliveries are healthy.
    expect([...container.querySelectorAll('button')].some((b) => b.textContent?.includes('Retry delivery'))).toBe(false)
  })
})
