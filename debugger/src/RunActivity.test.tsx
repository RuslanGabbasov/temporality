// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import RunActivity from './RunActivity'
import { I18nProvider } from './i18n'

// Панель Activity UI карточки рана (docs/agent-observability.md §9, §12):
// снапшот и события из /v1/observations/runs/activity*, подписи из i18n и
// обновление по журнал-стриму (кадр «done» будит рефетч сразу).

const SNAPSHOT_URL = '/api/v1/observations/runs/activity?project=proj-1&run=run-1'
const EVENTS_URL = '/api/v1/observations/runs/activity/events?project=proj-1&run=run-1&limit=500'
const FOCUS_URL = '/api/v1/observations/runs/focus?project=proj-1&run=run-1'
const HEALTH_URL = '/api/v1/observations/runs/health?project=proj-1&run=run-1'
const GRAPH_URL = '/api/v1/observations/runs/graph?project=proj-1&run=run-1'
const SUPERVISOR_URL = '/api/v1/observations/runs/supervisor?project=proj-1&run=run-1'
const STREAM_URL = '/kernel-api/v1/workspace/runs/run-1/stream'

let root: Root
let container: HTMLElement
let snapshotFetches: number

const SNAPSHOT = {
  run_id: 'run-1',
  version: 3,
  status: 'running',
  current_activity: {
    id: 'act-1',
    category: 'analysis',
    label: 'Проверяю варианты исправления',
    status: 'running',
  },
  progress: { completed_steps: 1, total_steps: 3, percentage: 33.3 },
  health: { status: 'healthy', issues: 0, warnings: 0 },
  active_agents: ['agent-001'],
  active_targets: [{ type: 'file', id: 'src/auth.ts', operation: 'read', status: 'running' }],
  artifacts: [],
  pending_human_actions: [],
}

const EVENTS = [
  {
    event_id: 'evt-1',
    run_id: 'run-1',
    sequence: 1,
    timestamp: new Date(1700000000000).toISOString(),
    type: 'plan.step.started',
    source: 'harness',
    visibility: 'user',
    data: { step_id: 's1', title: 'Сверка гипотезы' },
  },
  {
    event_id: 'evt-2',
    run_id: 'run-1',
    sequence: 2,
    timestamp: new Date(1700000001000).toISOString(),
    type: 'tool.started',
    source: 'harness',
    visibility: 'user',
    data: { tool: 'local_shell' },
  },
]

const FOCUS = {
  run_id: 'run-1',
  targets: [
    {
      target: { type: 'file', id: 'src/auth.ts', operation: 'read', status: 'running' },
      first_at: new Date(1700000000000).toISOString(),
      last_at: new Date(1700000001000).toISOString(),
      modified: false,
      operations: [],
    },
  ],
};

const HEALTH = {
  run_id: 'run-1',
  status: 'healthy',
  metrics: {
    elapsed_ms: 60000,
    since_progress_ms: 5000,
    errors: 0,
    retries: 0,
    validations_passed: 0,
    unresolved_issues: 0,
    active_agents: 1,
    pending_subtasks: 1,
    tokens: 321,
    cost_usd: 0,
    budget_used_pct: 0,
    human_requests: 0,
  },
  issues: [],
  anomalies: [],
};

const GRAPH = {
  run_id: 'run-1',
  nodes: [
    { id: 'root', type: 'root', title: 'Перезапуск demo-сервера', status: 'running' },
    { id: 's1', parent_id: 'root', type: 'step', title: 'Сверка гипотезы', status: 'completed' },
  ],
  edges: [],
};

const SUPERVISOR = {
  run_id: 'run-1',
  findings: [
    {
      kind: 'plan_deviation',
      severity: 'warning',
      detail: 'провал этапов плана',
      evidence: ['evt-1'],
      at: new Date(1700000000000).toISOString(),
      recommendation: 'request_explanation',
      reason: 'этапы плана завершились ошибкой',
    },
  ],
};

function json(data: unknown): Response {
  return new Response(JSON.stringify(data), { status: 200 })
}

/** SSE-ответ, отдающий блоки по одному и завершающийся. */
function sseResponse(blocks: string[]): Response {
  const encoder = new TextEncoder()
  let sent = 0
  return {
    ok: true,
    status: 200,
    body: {
      getReader: () => ({
        read: async () => {
          await new Promise((resolve) => setTimeout(resolve, 0))
          if (sent < blocks.length) return { done: false, value: encoder.encode(blocks[sent++]) }
          return { done: true, value: undefined }
        },
      }),
    },
  } as unknown as Response
}

beforeEach(() => {
  snapshotFetches = 0
  localStorage.setItem('temporality_locale', 'ru')
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input)
    if (url.startsWith(SNAPSHOT_URL)) {
      snapshotFetches += 1
      return json(SNAPSHOT)
    }
    if (url.startsWith(EVENTS_URL)) return json({ schema: 'temporality/activity/v1', events: EVENTS })
    if (url.startsWith(FOCUS_URL)) return json(FOCUS)
    if (url.startsWith(HEALTH_URL)) return json(HEALTH)
    if (url.startsWith(GRAPH_URL)) return json(GRAPH)
    if (url.startsWith(SUPERVISOR_URL)) return json(SUPERVISOR)
    if (url.startsWith(STREAM_URL)) return sseResponse([])
    throw new Error(`unexpected fetch: ${url}`)
  }))
})

afterEach(async () => {
  await act(async () => {
    root.unmount()
  })
  container.remove()
  vi.unstubAllGlobals()
})

async function renderPanel(live = false, extra: Partial<Parameters<typeof RunActivity>[0]> = {}) {
  await act(async () => {
    root.render(
      <I18nProvider>
        <RunActivity
          project="proj-1"
          runId="run-1"
          live={live}
          title="Перезапуск demo-сервера"
          executor="agent-001"
          duration="2 min 3 s"
          onOpenFull={() => {}}
          {...extra}
        />
      </I18nProvider>,
    )
  })
}

describe('RunActivity', () => {
  it('рендерит Activity UI из снапшота и событий журнала с подписями i18n', async () => {
    await renderPanel(false, { hideFeed: true })
    expect(container.querySelector('.activity-view__title')!.textContent).toBe('Перезапуск demo-сервера')
    expect(container.querySelector('.activity-view__status')!.textContent).toBe('Выполняется')
    expect(container.querySelector('.activity-current__text')!.textContent).toBe('Проверяю варианты исправления')
    expect(container.querySelector('.activity-progress__percent')!.textContent).toBe('33%')
    // Шаги — из плана.
    expect(container.querySelectorAll('.activity-step')).toHaveLength(1)
    expect(container.querySelectorAll('.activity-feed__event')).toHaveLength(0)
    const filters = [...container.querySelectorAll('.activity-feed__filter')].map((el) => el.textContent)
    expect(filters).toEqual([])
    // Лента истории остаётся в Trace (web-desktop-parity-v2 §2.2): панель
    // наблюдения не дублирует историю событий.
    expect(container.querySelector('.activity-feed')).toBeNull()
    // Focus Map и Execution Health (§9.6–§9.7) — зоны на месте.
    expect(container.querySelector('.activity-focus__id')!.textContent).toBe('src/auth.ts')
    expect(container.querySelector('.activity-health__status')!.textContent).toBe('Здоров')
    expect(container.querySelector('.activity-health__human')!.textContent).toContain('запросов человеку: 0')
    // Execution Graph (§6) — дерево этапов.
    expect(container.querySelectorAll('.activity-graph__node')).toHaveLength(2)
    expect(container.querySelector('.activity-graph__title')!.textContent).toContain('Узлы: 2')
    // Supervisor (§17): рекомендация с доказательством и кнопка действия.
    expect(container.querySelector('.activity-supervisor__kind')!.textContent).toBe('Отклонение от плана')
    expect(container.querySelector('.activity-supervisor__event')!.textContent).toBe('evt-1')
    expect(container.querySelector('.activity-supervisor__action')!.textContent).toBe('Потребовать проверку')
  })

  it('страницы событий продолжают сквозной sequence (after_sequence, §3.1)', async () => {
    const eventUrls: string[] = []
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.startsWith(SNAPSHOT_URL)) return json(SNAPSHOT)
      if (url.startsWith(EVENTS_URL)) {
        eventUrls.push(url)
        // Сервер нумерует страницу от after_sequence (NormalizeAllFrom,
        // §12.1) — мок повторяет это поведение.
        const params = new URL(url, 'http://localhost').searchParams
        const after = Number(params.get('after_sequence') ?? '0')
        const item = (id: string, sequence: number) => ({
          event_id: id,
          run_id: 'run-1',
          sequence,
          timestamp: new Date(1700000000000 + sequence * 1000).toISOString(),
          type: 'tool.started',
          source: 'harness',
          visibility: 'user',
          data: { tool: 'local_shell' },
        })
        if (!params.get('cursor')) {
          return json({
            schema: 'temporality/activity/v1',
            events: [item('evt-1', after + 1), item('evt-2', after + 2)],
            next_cursor: 'c1',
          })
        }
        return json({ schema: 'temporality/activity/v1', events: [item('evt-3', after + 1)] })
      }
      if (url.startsWith(FOCUS_URL)) return json(FOCUS)
      if (url.startsWith(HEALTH_URL)) return json(HEALTH)
      if (url.startsWith(GRAPH_URL)) return json(GRAPH)
      if (url.startsWith(SUPERVISOR_URL)) return json(SUPERVISOR)
      if (url.startsWith(STREAM_URL)) return sseResponse([])
      throw new Error(`unexpected fetch: ${url}`)
    }))
    await renderPanel()
    // Клиент передаёт after_sequence от последней полученной страницы — иначе
    // у страниц дублируются sequence (§3.1 «порядковый номер внутри run»).
    expect(eventUrls).toEqual([EVENTS_URL, `${EVENTS_URL}&cursor=c1&after_sequence=2`])
    expect(container.querySelectorAll('.activity-feed__event')).toHaveLength(3)
  })

  it('кадр «done» журнального стрима будит рефетч (переподключение — journalStream)', async () => {
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.startsWith(SNAPSHOT_URL)) {
        snapshotFetches += 1
        return json(SNAPSHOT)
      }
      if (url.startsWith(EVENTS_URL)) return json({ schema: 'temporality/activity/v1', events: EVENTS })
      if (url.startsWith(FOCUS_URL)) return json(FOCUS)
      if (url.startsWith(HEALTH_URL)) return json(HEALTH)
      if (url.startsWith(GRAPH_URL)) return json(GRAPH)
      if (url.startsWith(SUPERVISOR_URL)) return json(SUPERVISOR)
      if (url.startsWith(STREAM_URL)) {
        return sseResponse(['event: model.completed\ndata: {"type":"model.completed","event_id":"evt-9","occurred_at":"2023-11-14T22:14:00Z"}\n\n', 'event: done\ndata: {}\n\n'])
      }
      throw new Error(`unexpected fetch: ${url}`)
    }))
    await renderPanel(true)
    expect(snapshotFetches).toBe(1)
    await vi.waitFor(() => expect(snapshotFetches).toBe(2), { timeout: 3000 })
  })

  it('аннотация модели в ленте отличается от событий и ведёт к событиям-основаниям (§7.5)', async () => {
    const annotation = {
      event_id: 'annotation/run-1/evt-2',
      run_id: 'run-1',
      sequence: 3,
      timestamp: new Date(1700000002000).toISOString(),
      type: 'annotation.progress',
      source: 'harness',
      visibility: 'user',
      data: {
        annotation_id: 'annotation/run-1/evt-2',
        annotation_type: 'progress',
        text: 'Проверка гипотезы завершена, перехожу к правке',
        related_event_ids: ['evt-1', 'evt-2'],
        model: 'test-model',
        prompt_version: 'activity-annotations/v1',
        generation_status: 'ok',
        observation_method: 'model',
        observation_confidence: 'inferred',
      },
    }
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.startsWith(SNAPSHOT_URL)) return json(SNAPSHOT)
      if (url.startsWith(EVENTS_URL)) return json({ schema: 'temporality/activity/v1', events: [...EVENTS, annotation] })
      if (url.startsWith(FOCUS_URL)) return json(FOCUS)
      if (url.startsWith(HEALTH_URL)) return json(HEALTH)
      if (url.startsWith(GRAPH_URL)) return json(GRAPH)
      if (url.startsWith(SUPERVISOR_URL)) return json(SUPERVISOR)
      throw new Error(`unexpected fetch: ${url}`)
    }))
    const opened: string[] = []
    await act(async () => {
      root.render(
        <I18nProvider>
          <RunActivity
            project="proj-1"
            runId="run-1"
            live={false}
            title="Перезапуск demo-сервера"
            onOpenFull={(id?: string) => { if (id) opened.push(id) }}
          />
        </I18nProvider>,
      )
    })
    // Аннотация — бейджем, а не обычной строкой события.
    const annotationRow = container.querySelector('.activity-feed__event--annotation')
    expect(annotationRow).not.toBeNull()
    expect(annotationRow!.querySelector('.activity-feed__annotation-badge')!.textContent).toBe('Аннотация модели')
    expect(annotationRow!.querySelector('.activity-feed__provenance')!.textContent).toBe('выведено моделью')
    // Клик раскрывает события-основания; клик по событию — переход (§7.5).
    await act(async () => {
      annotationRow!.querySelector<HTMLButtonElement>('.activity-feed__head')!.click()
    })
    const related = annotationRow!.querySelectorAll<HTMLButtonElement>('.activity-feed__annotation-event')
    expect([...related].map((el) => el.textContent)).toEqual(['evt-1', 'evt-2'])
    await act(async () => {
      related[0].click()
    })
    expect(opened).toEqual(['evt-1'])
  })
})
