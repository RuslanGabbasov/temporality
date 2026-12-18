// @vitest-environment jsdom
/**
 * Среды исполнения в Web (web-desktop-parity-v2 §9.3 «Следующий этап»):
 * общий реестр общих ресурсов (серверы/VM/контейнеры) и секция «Мой
 * компьютер». Состояния регистрации, связи и доступности не смешиваются,
 * доступность меняется только после подтверждения сервером, видимость
 * настраивается по оргструктуре.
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
  owner_id: 'alice',
  name: 'ноутбук/darwin',
  type: 'workstation',
  adapter: 'desktop-connector',
  enabled: true,
  node_id: 'node-1',
  registered_at: '2026-12-17T10:00:00Z',
  updated_at: '2026-12-17T11:00:00Z',
  connection_state: 'online',
  workspaces_count: 1,
}

const stand = {
  id: 'target-4c839a89c40b10f4',
  owner_id: 'alice',
  name: 'Стенд 99',
  type: 'vm',
  adapter: 'ssh',
  trust_level: 'standard',
  enabled: true,
  registered_at: '2026-12-17T10:23:00Z',
  updated_at: '2026-12-17T10:23:00Z',
  connection_state: 'online',
  workspaces_count: 1,
}

const foreign = {
  id: 'target-foreign',
  owner_id: 'bob',
  name: 'Ферма сборки',
  type: 'server',
  adapter: 'ssh',
  trust_level: 'standard',
  enabled: true,
  registered_at: '2026-12-17T09:00:00Z',
  updated_at: '2026-12-17T09:00:00Z',
  connection_state: 'online',
  workspaces_count: 1,
}

let root: Root
let container: HTMLElement
let patchBodies: Array<Record<string, unknown>>
let postBodies: Array<Record<string, unknown>>
let wsPostBodies: Array<Record<string, unknown>>
let bindingCalls: Array<{ url: string; body: Record<string, unknown> }>

function respond(data: unknown): Response {
  return new Response(JSON.stringify(data), { status: 200 })
}

function fill(id: string, value: string) {
  const input = container.querySelector(id)
  if (!(input instanceof HTMLInputElement)) {
    throw new Error(`fill(${id}): элемент не найден, найдено: ${input?.outerHTML?.slice(0, 120) ?? 'null'}`)
  }
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
  setter.call(input, value)
  input.dispatchEvent(new Event('input', { bubbles: true }))
}

function selectOption(id: string, value: string) {
  const select = container.querySelector<HTMLSelectElement>(id)!
  const setter = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value')!.set!
  setter.call(select, value)
  select.dispatchEvent(new Event('change', { bubbles: true }))
}

beforeEach(() => {
  patchBodies = []
  postBodies = []
  wsPostBodies = []
  bindingCalls = []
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

function stubFetch(options: { shared?: unknown[]; mine?: unknown[]; detail?: Record<string, unknown>; card?: Record<string, unknown>; sessions?: unknown[]; role?: string }) {
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    const method = init?.method ?? 'GET'
    if (method === 'PATCH') {
      patchBodies.push(JSON.parse(String(init?.body)))
      return respond({ target: { ...workstation, enabled: (patchBodies[0]?.availability as string) === 'enabled', updated_at: '2026-12-17T12:00:00Z' } })
    }
    if (method === 'POST' && url.includes('/workspaces')) {
      wsPostBodies.push(JSON.parse(String(init?.body)))
      return respond({ workspace: { id: 'exws-new', target_id: stand.id, name: 'Основная', kind: 'directory', root_path: '/srv/app', connection: { host: '10.0.0.9', user: 'deploy', credential_ref: 'ssh-srv99', host_key_fingerprint: 'SHA256:abc' } } })
    }
    if (method === 'POST' && url === LIST_URL) {
      postBodies.push(JSON.parse(String(init?.body)))
      return respond({ target: stand })
    }
    if (method === 'PUT' && url.includes('/v1/org/resources/')) {
      bindingCalls.push({ url, body: JSON.parse(String(init?.body)) })
      return respond({ ok: true })
    }
    if (url.includes('/v1/agent/whoami')) return respond({ subject: 'alice', role: options.role ?? 'admin', projects: ['*'], auth_enabled: false })
    if (url.includes('/v1/org/units')) return respond({ units: [{ id: 'unit-ops', name: 'Эксплуатация' }] })
    if (url.includes('/v1/workspace/secrets')) return respond({ secrets: [{ id: 'sec-1', name: 'ssh-srv99', provider: 'builtin', has_value: true }], count: 1 })
    if (url.includes('/v1/desktop/sessions')) return respond({ sessions: options.sessions ?? [] })
    if (url.startsWith(`${LIST_URL}?scope=shared`)) return respond({ targets: options.shared ?? [] })
    if (url.startsWith(`${LIST_URL}/ws-node-1`)) return respond(options.detail ?? { target: workstation, last_seen_at: '2026-12-17T11:30:00Z' })
    if (url.startsWith(`${LIST_URL}/target-`)) return respond(options.card ?? { target: stand, workspaces: [] })
    if (url.startsWith(LIST_URL)) return respond({ targets: options.mine ?? [] })
    throw new Error(`unexpected fetch: ${url}`)
  }))
}

describe('ExecutionTargets', () => {
  it('показывает общий реестр сред и «Мой компьютер» раздельно (§9.3)', async () => {
    stubFetch({ shared: [stand, foreign], mine: [workstation] })
    await act(async () => {
      root.render(
        <I18nProvider>
          <ExecutionTargets />
        </I18nProvider>,
      )
    })
    // Общие ресурсы — в сетке карточек, включая чужие (видимые по оргструктуре).
    expect(container.textContent).toContain('Стенд 99')
    expect(container.textContent).toContain('Ферма сборки')
    // Персональная машина — отдельная секция, не в общем реестре.
    expect(container.textContent).toContain('Мой компьютер')
    expect(container.textContent).toContain('персональная машина')
    expect(container.textContent).toContain('ноутбук/darwin')
    // У чужой среды тумблера доступности нет — только у своей.
    expect(container.querySelector('#target-availability-target-4c839a89c40b10f4')).not.toBeNull()
    expect(container.querySelector('#target-availability-target-foreign')).toBeNull()
  })

  it('показывает «Мой компьютер» с разделёнными состояниями (§9.3)', async () => {
    stubFetch({ shared: [], mine: [workstation] })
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
    stubFetch({ shared: [], mine: [workstation] })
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

  it('меняет видимость общей среды через binding endpoint (§39)', async () => {
    stubFetch({ shared: [stand], mine: [] })
    await act(async () => {
      root.render(
        <I18nProvider>
          <ExecutionTargets />
        </I18nProvider>,
      )
    })
    const select = container.querySelector<HTMLSelectElement>('#target-org-target-4c839a89c40b10f4')!
    expect(select).not.toBeNull()
    await act(async () => {
      select.value = 'unit-ops'
      select.dispatchEvent(new Event('change', { bubbles: true }))
    })
    // Привязка уходит на общий binding endpoint и подтверждается сервером.
    expect(bindingCalls).toHaveLength(1)
    expect(bindingCalls[0].url).toContain('/v1/org/resources/execution_target/target-4c839a89c40b10f4/binding')
    expect(bindingCalls[0].body.org_unit_id).toBe('unit-ops')
  })

  it('регистрирует общую среду с ssh-настройками и без секретов (§3.1, §9)', async () => {
    stubFetch({ shared: [], mine: [] })
    await act(async () => {
      root.render(
        <I18nProvider>
          <ExecutionTargets />
        </I18nProvider>,
      )
    })
    const addButton = Array.from(container.querySelectorAll('button')).find((b) => b.textContent?.includes('Добавить среду'))!
    await act(async () => {
      addButton.click()
    })
    expect(container.textContent).toContain('Подключение SSH')
    // Пустая ssh-форма не отправляется: нужны host/credential_ref/fingerprint.
    await act(async () => {
      fill('#target-create-name', 'Стенд 99')
    })
    const create = Array.from(container.querySelectorAll('button')).find((b) => b.textContent?.trim() === 'Создать')!
    await act(async () => {
      create.click()
    })
    expect(postBodies).toHaveLength(0)
    expect(container.textContent).toContain('Для SSH нужны хост')

    await act(async () => {
      fill('#target-create-host', '10.0.0.9')
      selectOption('#target-create-credential', 'ssh-srv99')
      fill('#target-create-fingerprint', 'SHA256:abc')
    })
    await act(async () => {
      create.click()
    })
    expect(postBodies).toHaveLength(1)
    expect(postBodies[0].name).toBe('Стенд 99')
    expect(postBodies[0].type).toBe('server')
    expect(postBodies[0].adapter).toBe('ssh')
    expect((postBodies[0].settings as Record<string, unknown>).host).toBe('10.0.0.9')
    expect((postBodies[0].settings as Record<string, unknown>).credential_ref).toBe('ssh-srv99')
    expect((postBodies[0].settings as Record<string, unknown>).host_key_fingerprint).toBe('SHA256:abc')
    // Секретов в настройках нет — только ссылка (§9).
    expect(JSON.stringify(postBodies[0].settings)).not.toContain('password')
    expect(JSON.stringify(postBodies[0].settings)).not.toContain('private_key')
  })

  it('открывает карточку среды: сессии, рабочие области и редактирование (§3.4, §15.3)', async () => {
    stubFetch({
      shared: [stand],
      mine: [],
      sessions: [
        {
          id: 'sess-1', target_id: stand.id, run_id: 'run-42', adapter: 'ssh', state: 'connected',
          opened_at: '2026-12-17T11:00:00Z', last_active: '2026-12-17T11:05:00Z', closed: false,
        },
        {
          id: 'sess-2', target_id: stand.id, state: 'disconnected',
          opened_at: '2026-12-17T10:00:00Z', last_active: '2026-12-17T10:30:00Z',
          closed: true, close_reason: 'closed_by_user',
        },
      ],
      card: {
        target: stand,
        workspaces: [{
          id: 'exws-1', name: 'Основная', kind: 'directory', root_path: '/srv/app',
          connection: { host: '10.0.0.9', port: 22, user: 'deploy', credential_ref: 'ssh-srv99', host_key_fingerprint: 'SHA256:abc' },
        }],
      },
    })
    await act(async () => {
      root.render(
        <I18nProvider>
          <ExecutionTargets />
        </I18nProvider>,
      )
    })
    // Клик по карточке открывает её (как у триггеров — с кнопкой Edit).
    const name = Array.from(container.querySelectorAll('strong')).find((el) => el.textContent === 'Стенд 99')!
    await act(async () => {
      name.click()
    })
    // Сессии (§15.3): состояния, ран, причина закрытия.
    expect(container.textContent).toContain('Сессии')
    expect(container.textContent).toContain('sess-1')
    expect(container.textContent).toContain('run-42')
    expect(container.textContent).toContain('closed_by_user')
    // Рабочие области владельца (§2.2) с метаданными подключения (§9: без секретов).
    expect(container.textContent).toContain('Основная')
    expect(container.textContent).toContain('deploy@10.0.0.9:22')
    expect(container.textContent).toContain('ssh-srv99')
    expect(container.textContent).toContain('SHA256:abc')
    // Редактирование (§3.5): имя/доверие, сохранение — через сервер.
    expect(container.querySelector('#target-edit-name')).not.toBeNull()
    await act(async () => {
      fill('#target-edit-name', 'Стенд 99 (prod)')
    })
    const save = Array.from(container.querySelectorAll('button')).find((b) => b.textContent?.trim() === 'Сохранить')!
    await act(async () => {
      save.click()
    })
    expect(patchBodies).toHaveLength(1)
    expect(patchBodies[0].name).toBe('Стенд 99 (prod)')
    expect(patchBodies[0].trust_level).toBe('standard')
  })

  it('чужая карточка открывается без редактирования (§16.2)', async () => {
    stubFetch({ shared: [foreign], mine: [], sessions: [] })
    await act(async () => {
      root.render(
        <I18nProvider>
          <ExecutionTargets />
        </I18nProvider>,
      )
    })
    const name = Array.from(container.querySelectorAll('strong')).find((el) => el.textContent === 'Ферма сборки')!
    await act(async () => {
      name.click()
    })
    expect(container.textContent).toContain('Сессии')
    expect(container.textContent).toContain('Сессий пока нет')
    expect(container.querySelector('#target-edit-name')).toBeNull()
  })

  it('настраивает подключение ssh-среды из карточки: добавление конфигурации (§2.2)', async () => {
    stubFetch({
      shared: [{ ...stand, workspaces_count: 0 }],
      mine: [],
      sessions: [],
      card: { target: { ...stand, workspaces_count: 0 }, workspaces: [] },
    })
    await act(async () => {
      root.render(
        <I18nProvider>
          <ExecutionTargets />
        </I18nProvider>,
      )
    })
    // Ненастроенная ssh-среда видна сразу (§2.2), без погружения в карточку.
    expect(container.textContent).toContain('подключение не настроено')
    const name = Array.from(container.querySelectorAll('strong')).find((el) => el.textContent === 'Стенд 99')!
    await act(async () => {
      name.click()
    })
    // Форма открывается по кнопке — без постоянной «мешанины».
    expect(container.querySelector('#target-ws-name')).toBeNull()
    const openForm = Array.from(container.querySelectorAll('button')).find((b) => b.textContent?.trim() === 'Добавить конфигурацию')!
    await act(async () => {
      openForm.click()
    })
    // Карточка честно объясняет тупик агента и даёт форму настройки.
    expect(container.textContent).toContain('агенты не смогут выполнять команды')
    await act(async () => {
      fill('#target-ws-name', 'Основная')
      fill('#target-ws-root', '/srv/app')
      fill('#target-ws-host', '10.0.0.9')
      fill('#target-ws-user', 'deploy')
      selectOption('#target-ws-credential', 'ssh-srv99')
      fill('#target-ws-fingerprint', 'SHA256:abc')
    })
    const add = Array.from(container.querySelectorAll('button')).find((b) => b.textContent?.trim() === 'Добавить конфигурацию')!
    await act(async () => {
      add.click()
    })
    // POST уходит с настройками подключения — без секретов (§9).
    expect(wsPostBodies).toHaveLength(1)
    expect(wsPostBodies[0].name).toBe('Основная')
    expect(wsPostBodies[0].kind).toBe('directory')
    expect(wsPostBodies[0].root_path).toBe('/srv/app')
    const settings = wsPostBodies[0].settings as Record<string, unknown>
    expect(settings.host).toBe('10.0.0.9')
    expect(settings.user).toBe('deploy')
    expect(settings.credential_ref).toBe('ssh-srv99')
    expect(settings.host_key_fingerprint).toBe('SHA256:abc')
    expect(JSON.stringify(settings)).not.toContain('password')
  })

  it('форма конфигурации кратка: подключение наследуется от базовой (§2.2)', async () => {
    stubFetch({
      shared: [stand],
      mine: [],
      sessions: [],
      card: {
        target: stand,
        workspaces: [{
          id: 'exws-1', name: 'Основная', kind: 'directory', root_path: '/srv/app',
          connection: { host: '10.0.0.9', port: 22, user: 'deploy', credential_ref: 'ssh-srv99', host_key_fingerprint: 'SHA256:abc' },
        }],
      },
    })
    await act(async () => {
      root.render(
        <I18nProvider>
          <ExecutionTargets />
        </I18nProvider>,
      )
    })
    const name = Array.from(container.querySelectorAll('strong')).find((el) => el.textContent === 'Стенд 99')!
    await act(async () => {
      name.click()
    })
    // Форма открывается по кнопке; при настроенном подключении — без
    // длинных ssh-полей, только подсказка о наследовании.
    const openForm = Array.from(container.querySelectorAll('button')).find((b) => b.textContent?.trim() === 'Добавить конфигурацию')!
    await act(async () => {
      openForm.click()
    })
    expect(container.querySelector('#target-ws-host')).toBeNull()
    expect(container.textContent).toContain('Подключение наследуется')
    await act(async () => {
      fill('#target-ws-name', 'Логи')
      fill('#target-ws-root', '/srv/logs')
    })
    const add = Array.from(container.querySelectorAll('button')).find((b) => b.textContent?.trim() === 'Добавить конфигурацию')!
    await act(async () => {
      add.click()
    })
    // Конфигурация создаётся без настроек — подключение наследуется (§2.2).
    expect(wsPostBodies).toHaveLength(1)
    expect(wsPostBodies[0].name).toBe('Логи')
    expect(wsPostBodies[0].root_path).toBe('/srv/logs')
    expect(wsPostBodies[0].settings).toBeUndefined()
  })

  it('честно показывает отсутствие машины (§9.3)', async () => {
    stubFetch({ shared: [], mine: [] })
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
