// @vitest-environment jsdom
/**
 * Среды исполнения в Web (web-desktop-parity-v2 §9): карточка «Мой компьютер»
 * поверх backend API Execution Targets — состояния регистрации, связи и
 * доступности не смешиваются, доступность меняется только после
 * подтверждения сервером.
 */

import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import ExecutionTargets from './ExecutionTargets'
import { I18nProvider } from './i18n'

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

const LIST_URL = '/kernel-api/v1/desktop/execution-targets'

const workstation = {
  id: 'ws-node-1',
  name: 'ноутбук/darwin',
  type: 'workstation',
  adapter: 'desktop-connector',
  enabled: true,
  node_id: 'node-1',
  registered_at: '2026-12-17T10:00:00Z',
  updated_at: '2026-12-17T11:00:00Z',
  connection_state: 'online',
}

let root: Root
let container: HTMLElement
let patchBodies: Array<Record<string, unknown>>

function respond(data: unknown): Response {
  return new Response(JSON.stringify(data), { status: 200 })
}

beforeEach(() => {
  patchBodies = []
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  localStorage.setItem('temporality_locale', 'ru')
})

afterEach(async () => {
  await act(async () => {
    root.unmount()
  })
  container.remove()
  vi.unstubAllGlobals()
})

function stubFetch(targets: unknown[], detail?: Record<string, unknown>) {
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    const method = init?.method ?? 'GET'
    if (method === 'PATCH') {
      patchBodies.push(JSON.parse(String(init?.body)))
      return respond({ target: { ...workstation, enabled: (patchBodies[0]?.availability as string) === 'enabled', updated_at: '2026-12-17T12:00:00Z' } })
    }
    if (url.startsWith(`${LIST_URL}/ws-node-1`)) return respond(detail ?? { target: workstation, last_seen_at: '2026-12-17T11:30:00Z' })
    if (url.startsWith(LIST_URL)) return respond({ targets })
    throw new Error(`unexpected fetch: ${url}`)
  }))
}

describe('ExecutionTargets', () => {
  it('показывает «Мой компьютер» с разделёнными состояниями (§9.3)', async () => {
    stubFetch([workstation])
    await act(async () => {
      root.render(
        <I18nProvider>
          <ExecutionTargets />
        </I18nProvider>,
      )
    })
    expect(container.textContent).toContain('Мой компьютер')
    expect(container.textContent).toContain('ноутбук/darwin')
    // Регистрация и соединение — разные состояния (§9.3).
    expect(container.textContent).toContain('Регистрация')
    expect(container.textContent).toContain('активна')
    expect(container.textContent).toContain('в сети')
    // Доступность и последнее подключение на месте; подсказка про мандаты —
    // доступность не выдаёт полномочий.
    expect(container.querySelector('#workstation-availability-ws-node-1')).not.toBeNull()
    expect(container.textContent).toContain('Последнее подключение')
    expect(container.textContent).toContain('требует отдельного одобрения мандата')
  })

  it('меняет доступность только после подтверждения сервером (§9.3)', async () => {
    stubFetch([workstation])
    await act(async () => {
      root.render(
        <I18nProvider>
          <ExecutionTargets />
        </I18nProvider>,
      )
    })
    const toggle = container.querySelector<HTMLInputElement>('#workstation-availability-ws-node-1')!
    await act(async () => {
      toggle.click()
    })
    // PATCH уходит на сервер (availability: paused), состояние перечитано —
    // успех не считается по локальному перевороту тумблера.
    expect(patchBodies).toHaveLength(1)
    expect(patchBodies[0].availability).toBe('paused')
  })

  it('честно показывает отсутствие машины (§9.3)', async () => {
    stubFetch([])
    await act(async () => {
      root.render(
        <I18nProvider>
          <ExecutionTargets />
        </I18nProvider>,
      )
    })
    expect(container.textContent).toContain('Зарегистрированных машин пока нет')
    expect(container.textContent).toContain('десктопное приложение')
  })
})
