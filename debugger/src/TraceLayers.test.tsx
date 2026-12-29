// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { afterEach, describe, expect, it, vi } from 'vitest'
import TraceLayers, { TraceEventRow } from './TraceLayers'
import { timelineRow } from './eventPresentation'
import { I18nProvider } from './i18n'
import { ru } from './locales/ru'
import type { ObservationEvent } from './observationApi'

function stubLocalStorage() {
  vi.stubGlobal('localStorage', {
    getItem: () => null,
    setItem: () => {},
    removeItem: () => {},
  })
}

const mounted: Array<{ root: Root; container: HTMLElement }> = []

afterEach(async () => {
  for (const { root, container } of mounted.splice(0)) {
    await act(async () => { root.unmount() })
    container.remove()
  }
  vi.unstubAllGlobals()
})

const t = (key: string, vars?: Record<string, string>) => {
  let text = ru[key] ?? key
  if (vars) {
    for (const [name, value] of Object.entries(vars)) text = text.replace(`{{${name}}}`, value)
  }
  return text
}

let seq = 0
const ev = (type: string, data: Record<string, unknown> = {}, second = 0): ObservationEvent => {
  seq += 1
  return {
    schema: 'temporality/observation/event/v1',
    event_id: `e${seq}`,
    occurred_at: `2026-10-22T10:00:${String(second).padStart(2, '0')}Z`,
    received_at: `2026-10-22T10:00:${String(second).padStart(2, '0')}Z`,
    source: { id: 'kernel' },
    context: { run: 'r1', project: 'p' },
    type,
    data,
  } as ObservationEvent
}

const renderLayers = (events: ObservationEvent[], props: Record<string, unknown> = {}) => {
  stubLocalStorage()
  return renderToStaticMarkup(
    <I18nProvider>
      <TraceLayers events={events} locale="ru" t={t} project="p" {...props} />
    </I18nProvider>,
  )
}

/** Mount ONE row for real (jsdom) and open its details layer: the shared
 *  tool-output block only exists inside an expanded row, so static markup
 *  cannot reach it. The row is unmounted by the file-level afterEach. */
async function mountRow(event: ObservationEvent, props: Record<string, unknown> = {}): Promise<HTMLElement> {
  stubLocalStorage()
  ;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true
  const container = document.createElement('div')
  document.body.appendChild(container)
  const root = createRoot(container)
  mounted.push({ root, container })
  await act(async () => {
    root.render(
      <I18nProvider>
        <TraceEventRow event={event} locale="ru" t={t} project="p" {...props} />
      </I18nProvider>,
    )
  })
  const toggle = container.querySelector('button[aria-label^="Показать детали"]')
  expect(toggle, 'the details discloser must render for this event').toBeTruthy()
  await act(async () => { (toggle as HTMLButtonElement).click() })
  return container
}

describe('TraceLayers (three layers, §4)', () => {
  it('локальное исполнение (§5.2) читается оранжевой кромкой опасности и ⚠ — не как ошибка', () => {
    const local = timelineRow(ev('tool.started', { tool: 'local_shell', arguments: JSON.stringify({ command: ['cargo', 'test'] }) }), 'ru', t)
    expect(local.color).toBe('#ff9e64')
    expect(local.icon).toBe('⚠')
    const localCompleted = timelineRow(ev('tool.completed', { tool: 'local_files', arguments: '{}', exit_code: 0 }), 'ru', t)
    // Успешный локальный вызов — не ошибка: кромка опасности оранжевая,
    // исход показывает зелёная статус-точка (красный — только отказам).
    expect(localCompleted.color).toBe('#ff9e64')
    expect(localCompleted.color).not.toBe('#f7768e')
    expect(localCompleted.icon).toBe('⚠')
    expect(localCompleted.status).toBe('ok')
    // Отказ локального вызова остаётся ошибкой: статус error, факт с exit.
    const localFailed = timelineRow(ev('tool.completed', { tool: 'local_shell', arguments: '{}', exit_code: 2 }), 'ru', t)
    expect(localFailed.status).toBe('error')
    expect(localFailed.fact).toContain('exit 2')
    // Обычные тулы — нейтральный янтарь категории tools.
    const remote = timelineRow(ev('tool.started', { tool: 'run_command', arguments: JSON.stringify({ command: ['ls'] }) }), 'ru', t)
    expect(remote.color).not.toBe('#ff9e64')
    expect(remote.icon).not.toBe('⚠')
    // Строка в трейсе реально несёт оранжевую кромку.
    const html = renderLayers([ev('tool.started', { tool: 'local_shell', arguments: '{}' }, 1)])
    expect(html).toContain('border-left:3px solid #ff9e64')
  })

  it('renders the timeline row: human title, fact, duration, status — no type names (§4.1)', () => {
    const html = renderLayers([
      ev('tool.completed', { tool: 'run_command', arguments: JSON.stringify({ command: ['go', 'test'] }), exit_code: 0, latency_ms: 9200 }, 1),
    ])
    expect(html).toContain('run_command')
    expect(html).toContain('go test')
    expect(html).toContain('exit 0')
    expect(html).toContain('9.2s')
    expect(html).not.toContain('tool.completed')
  })

  it('renders turns as tree nodes — the header is visible, the interior folded (§5.1 reworked)', () => {
    const html = renderLayers([
      ev('turn.started', { turn: 1 }, 1),
      ev('tool.completed', { tool: 'run_command', exit_code: 0 }, 2),
      ev('turn.completed', { turn: 1 }, 3),
    ])
    expect(html).toContain('Ход 1')
    // The interior stays folded: the tool row renders only when the node is
    // expanded.
    expect(html).not.toContain('run_command')
    expect(html).toContain('aria-expanded="false"')
  })

  it('renders the hint aggregate «6 подсказок, 2 использовано» (§5.6)', () => {
    const html = renderLayers([
      ev('hint.offered', { hint_id: 'h1' }, 1),
      ev('hint.offered', { hint_id: 'h2' }, 2),
      ev('hint.used', { hint_id: 'h1' }, 3),
    ])
    expect(html).toContain('Знания и подсказки')
    // «подсказки» = предложения (offered): два предложения, одно взято в работу
    expect(html).toContain('подсказок 2 (использовано 1)')
  })

  it('the knowledge node merges learning, extraction and hints into one aggregate (§5.6 reworked)', () => {
    const html = renderLayers([
      ev('knowledge.extraction.started', { extraction_id: 'ex-1' }, 1),
      ev('knowledge.proposed', { proposition: 'Тесты обязаны чистить KERNEL_FAULT_AFTER_EFFECT' }, 2),
      ev('knowledge.extraction.completed', { candidates_count: 7 }, 3),
      ev('hint.used', { hint_id: 'h1' }, 4),
    ])
    expect(html).toContain('Знания и подсказки')
    expect(html).toContain('изучено 1')
    expect(html).toContain('извлечено 7')
    expect(html).toContain('подсказок 1 (использовано 1)')
  })

  it('renders the approval pair as one row with the decision (§5.5)', () => {
    const html = renderLayers([
      ev('approval.requested', { operation_id: 'op-1', action: 'run_command' }, 1),
      ev('approval.granted', { operation_id: 'op-1', approver: 'ruslan' }, 2),
    ])
    expect(html).toContain('Согласование: ')
    expect(html).toContain('Подтверждено')
    expect(html).not.toContain('approval.granted')
  })

  it('renders the ops noise group folded (§5.7)', () => {
    const html = renderLayers([ev('storage.snapshot', {}, 1), ev('notification.sent', {}, 2)])
    expect(html).toContain('Служебные события')
    expect(html).not.toContain('Уведомление')
  })

  it('the raw layer is an icon; the raw JSON is absent from the markup until opened (§4.3, K-1)', () => {
    const html = renderLayers([ev('run.completed', { turns: 3 }, 1)])
    // The {} icon carries the raw disclosure label, the payload itself stays
    // out of the markup until the icon is clicked.
    expect(html).toContain('Сырое событие')
    expect(html).not.toContain('"turns":3')
  })

  it('P-2: secret values never render; the row says name/status only (DoD-2)', () => {
    const html = renderLayers([ev('secret.value_set', { secret: 'API_TOKEN', value: 'hunter2' }, 1)])
    expect(html).toContain('API_TOKEN')
    expect(html).toContain('значение задано')
    expect(html).not.toContain('hunter2')
  })

  it('streaming types do not render as rows (§5.2)', () => {
    const html = renderLayers([ev('model.text_delta', { text: 'chunk', turn: 1 }, 1)])
    expect(html).not.toContain('chunk')
  })

  it('chips render as toggle buttons with aria-pressed (§8, DoD-9)', () => {
    const html = renderLayers([ev('tool.completed', { tool: 'read_file', exit_code: 0 }, 1)])
    expect(html).toContain('aria-pressed="false"')
    expect(html).toContain('Только ошибки')
    expect(html).toContain('Только инструменты')
    expect(html).toContain('Только решения человека')
  })

  it('a11y: row and raw disclosers carry aria-expanded and aria-labels (DoD-9)', () => {
    const { renderToStaticMarkup: render } = { renderToStaticMarkup }
    stubLocalStorage()
    // TraceEventRow is exported so the a11y contract is pinnable without
    // folding: the discloser lives in the row body.
    const html = render(
      <I18nProvider>
        <TraceEventRow event={ev('run.failed', { error: 'boom' }, 1)} locale="ru" t={t} project="p" />
      </I18nProvider>,
    )
    expect(html).toContain('aria-expanded="false"')
    expect(html).toContain('aria-label="Показать детали события: Запуск завершился ошибкой"')
    expect(html).toContain('type="button"')
  })

  it('the empty window shows the empty hint (§4.1)', () => {
    const html = renderLayers([])
    expect(html).toContain('Трасса пуста')
  })

  it('agent.behavior renders a real row, not the generic shell (deep-link regression)', () => {
    // The type has no catalog meta — before its override existed, foldTrace
    // dropped the row entirely and the supervisor's traceType deep link
    // always landed on an empty list.
    const html = renderLayers([
      ev('agent.behavior', { kind: 'danger_content', pattern: 'rm_root', detail: 'rm -rf /', tool: 'write_file' }, 1),
      ev('agent.behavior', { kind: 'canary', detail: 'ловушка сработала' }, 2),
    ])
    expect(html).toContain('Деструктивная конструкция в артефакте')
    expect(html).toContain('☢️')
    expect(html).toContain('rm -rf /')
    expect(html).toContain('Сработала секрет-ловушка')
    expect(html).toContain('🚨')
    expect(html).not.toContain('Событие:')
  })

  it('run_command rows carry the details discloser; secret rows carry none (P-2 surface)', () => {
    const withDetails = renderLayers([
      ev('tool.started', { tool: 'run_command', operation_id: 'op-1', arguments: '{"command":["ls"]}' }, 1),
    ])
    expect(withDetails).toContain('aria-label="Показать детали события: run_command"')
    const secret = renderLayers([ev('secret.issued', { secret: 'API_TOKEN' }, 1)])
    expect(secret).not.toContain('aria-label="Показать детали события')
  })

  it('an active filter with zero matches says so and offers the reset', () => {
    // Dims, not the query: the query is a results-panel overlay on top of the
    // dim-filtered list — only a dim filter (a stale deep link's traceType,
    // here) can empty the rendered list itself.
    const html = renderLayers([ev('run.started', {}, 1)], {
      filterState: { filter: { category: '', type: 'agent.behavior', status: '', participant: '', minMs: 0 }, query: '', chips: new Set() },
      onFilterState: () => {},
    })
    expect(html).toContain('Ничего не найдено под текущие фильтры')
    expect(html).toContain('Сбросить фильтры')
  })

  it('the flat filtered list caps its render and says how much is hidden', () => {
    const many: ObservationEvent[] = []
    for (let i = 0; i < 450; i += 1) many.push(ev('model.completed', { turn: i + 1 }, 1))
    const html = renderLayers(many, {
      filterState: { filter: { category: '', type: 'model.completed', status: '', participant: '', minMs: 0 }, query: '', chips: new Set() },
      onFilterState: () => {},
    })
    expect(html).toContain('Скрыто ещё 50')
  })
})

// Regression (2026-10-27): the pending-tool block keyed on `pendingTool &&`
// alone, so every EXPANDED turn rendered the streaming step — «⚙ write_file
// формируется…» duplicated across turns 19, 20 and everything else open.
// The block belongs to the turn the stream belongs to: liveModelTurn.
describe('TraceLayers pendingTool placement', () => {
  const twoTurns = [
    ev('turn.started', { turn: 19 }, 1),
    ev('model.started', { turn: 19 }, 2),
    ev('model.completed', { turn: 19 }, 3),
    ev('tool.completed', { tool: 'read_file', exit_code: 0 }, 4),
    ev('turn.completed', { turn: 19, tool_calls: 1 }, 5),
    ev('turn.started', { turn: 20 }, 6),
    ev('model.started', { turn: 20 }, 7),
  ]

  it('renders the pending tool only in the liveModelTurn (20), not in expanded 19', () => {
    const html = renderLayers(twoTurns, {
      live: true,
      pendingTool: { tool: 'write_file', argsTail: '...content...' },
      liveModelTurn: 20,
    })
    expect(html).toContain('write_file')
    // Count occurrences: exactly one pending-tool hint in the markup.
    const hits = html.split('формируется').length - 1
    expect(hits).toBe(1)
  })

  it('falls back to the still-running turn when liveModelTurn is undefined', () => {
    const html = renderLayers(twoTurns, {
      live: true,
      pendingTool: { tool: 'write_file' },
    })
    const hits = html.split('формируется').length - 1
    expect(hits).toBe(1)
  })
})

// The tool body in the web trace is the SHARED ToolOutputView
// (@temporality/ui-core): one block classifies JSON / markdown / console and
// draws the header, instead of the old bare pre-wrap div.
describe('TraceLayers tool output block (shared ToolOutputView)', () => {
  it('renders a tool.completed result as the shared .tool-output block', async () => {
    const container = await mountRow(ev('tool.completed', { tool: 'read_file', exit_code: 0, output: '\u001b[31mfail\u001b[0m ok\nexit_code=0' }, 1))
    const block = container.querySelector('.tool-output')
    expect(block).toBeTruthy()
    expect(container.querySelectorAll('.tool-output')).toHaveLength(1)
    // The console header and the exit-code badge come from the ru locale.
    expect(container.textContent).toContain('Вывод консоли')
    expect(container.textContent).toContain('код выхода 0')
    // Inside the block ANSI escapes become styled segments — raw «[31m» must
    // not reach the reader as garbage.
    expect(block!.textContent).toContain('fail ok')
    expect(block!.textContent).not.toContain('[31m')
  })

  it('does not duplicate the block when run_command already shows its console panel', async () => {
    // A 404 tail keeps ConsoleOutput in its waiting state — no second fetch,
    // no journal recovery (no runId), the panel itself still renders.
    vi.stubGlobal('fetch', vi.fn(() => Promise.resolve(new Response('not found', { status: 404 }))))
    const container = await mountRow(ev('tool.completed', { tool: 'run_command', operation_id: 'op-7', exit_code: 0, output: 'alpha\nexit_code=0' }, 1))
    // The console panel owns the output here; a second block would show the
    // same bytes twice.
    expect(container.querySelector('[role="log"]')).toBeTruthy()
    expect(container.querySelectorAll('.tool-output')).toHaveLength(0)
  })
})
