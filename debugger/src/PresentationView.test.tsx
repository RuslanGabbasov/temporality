// PresentationView tests (docs/presentation-engine.md §18.1): the web
// renderer maps every MVP component onto real DOM, degrades unknown/missing
// blocks to visible placeholders, and never emits raw HTML from the IR
// (the sanitized Markdown component handles markdown; text is text).

import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import PresentationView, { PresentationBlock, erMermaid, mindmapMermaid, resolveImageSource, translitId, type PresentationDocument } from './PresentationView'

const sample: PresentationDocument = {
  version: '1.0',
  type: 'presentation',
  id: 'presentation-123',
  title: 'Test execution report',
  content: [
    { type: 'text', content: 'Тестирование завершено.' },
    { type: 'heading', content: 'Итоги', props: { level: 2 } },
    {
      type: 'kpi',
      items: [
        { label: 'Passed', value: 942, status: 'success' },
        { label: 'Failed', value: 31, status: 'danger', delta: '+4' },
      ],
    },
    {
      type: 'chart',
      chartType: 'pie',
      data: { labels: ['Passed', 'Failed', 'Skipped'], values: [942, 31, 27] },
    },
    {
      type: 'table',
      data: {
        columns: [{ key: 'suite', title: 'Suite' }, { key: 'result', title: 'Result', kind: 'status' }],
        rows: [{ suite: 'auth', result: { text: 'pass', status: 'success' } }],
      },
    },
    { type: 'alert', content: 'billing suite needs attention', props: { severity: 'warning', title: 'Check' } },
    { type: 'markdown', content: '**Жирный** и <script>alert(1)</script>' },
    {
      type: 'progress',
      items: [{ label: 'coverage', value: 40, max: 100, status: 'info' }],
    },
    {
      type: 'timeline',
      items: [
        { label: 'Run started', at: '10:00', status: 'info' },
        { label: 'Failure found', at: '10:07', status: 'danger', description: 'billing timeout' },
      ],
    },
  ],
}

describe('PresentationView', () => {
  const html = renderToStaticMarkup(<PresentationView document={sample} />)

  it('renders the title and every MVP component kind', () => {
    expect(html).toContain('Test execution report')
    expect(html).toContain('Тестирование завершено.')
    expect(html).toContain('Итоги')
    expect(html).toContain('Passed')
    expect(html).toContain('942')
    expect(html).toContain('presentation-kpi')
    // The pie chart renders as svg wedges with the legend.
    expect(html).toContain('presentation-chart-pie')
    expect(html).toContain('Passed · ')
    expect(html).toContain('presentation-table')
    expect(html).toContain('auth')
    expect(html).toContain('presentation-progress-fill')
    expect(html).toContain('coverage')
    expect(html).toContain('presentation-timeline')
    expect(html).toContain('Failure found')
  })

  it('never leaks raw HTML from markdown content', () => {
    expect(html).not.toContain('<script>alert(1)</script>')
    expect(html).toContain('&lt;script&gt;')
  })

  it('renders nothing for an empty or broken document', () => {
    expect(renderToStaticMarkup(<PresentationView document={null} />)).toBe('')
    expect(renderToStaticMarkup(<PresentationView document={{ content: [] }} />)).toBe('')
    expect(renderToStaticMarkup(<PresentationView document={'not an object'} />)).toBe('')
  })

  it('degrades unknown component types to a visible placeholder', () => {
    const out = renderToStaticMarkup(<PresentationBlock component={{ type: 'holocard' }} />)
    expect(out).toContain('presentation-placeholder')
    expect(out).toContain('holocard')
  })

  it('refuses javascript: URLs at render time too', () => {
    const out = renderToStaticMarkup(<PresentationBlock component={{ type: 'link', content: 'x', props: { href: 'javascript:alert(1)' } }} />)
    expect(out).toContain('presentation-placeholder')
    expect(out).not.toContain('javascript:alert(1)')
    const image = renderToStaticMarkup(<PresentationBlock component={{ type: 'image', props: { src: 'javascript:alert(1)' } }} />)
    expect(image).not.toContain('javascript:')
  })

  it('renders the flowchart IR as a mermaid placeholder container', () => {
    const flow = renderToStaticMarkup(
      <PresentationBlock
        component={{
          type: 'flowchart',
          data: {
            nodes: [{ id: 'a', label: 'Build' }, { id: 'b', label: 'Test' }],
            edges: [{ from: 'a', to: 'b' }],
          },
        }}
      />,
    )
    expect(flow).toContain('mermaid-diagram')
  })

  it('renders the gauge as an svg arc with the value', () => {
    const out = renderToStaticMarkup(<PresentationBlock component={{ type: 'gauge', data: { value: 72, label: 'загрузка', unit: '%' } }} />)
    expect(out).toContain('presentation-chart-gauge')
    expect(out).toContain('72 %')
    expect(out).toContain('загрузка')
  })

  it('keeps the gauge value arc within the half-donut above 50%', () => {
    // Regression: share > 0.5 flipped large-arc to 1, so every gauge above
    // 50% drew its value the long way around (72% wrapped under the bottom,
    // past the grey track) — the crooked presentation chart in artifacts.
    const out = renderToStaticMarkup(<PresentationBlock component={{ type: 'gauge', data: { value: 72, label: 'Готовность', unit: '%' } }} />)
    expect(out).not.toContain('A 64 64 0 1 1')
    expect(out).toContain('A 64 64 0 0 1')
  })

  it('starts the y axis at zero for non-negative chart values', () => {
    // Regression: the domain was the exact data extent, so [87..93] rendered
    // an axis from 87 — bars became relative slivers of each other. From a
    // zero baseline the 87 bar is ~93.5% of the 93 bar, not 0%.
    const out = renderToStaticMarkup(
      <PresentationBlock
        component={{ type: 'chart', chartType: 'bar', data: { labels: ['a', 'b'], values: [87, 93] } }}
      />,
    )
    const axis = [...out.matchAll(/class="presentation-chart-axis"[^>]*>([^<]+)<\/text>/g)].map((m) => m[1])
    expect(axis).toContain('0')
    const heights = [...out.matchAll(/<rect [^>]*height="([\d.]+)"/g)].map((m) => Number(m[1]))
    expect(heights.length).toBeGreaterThanOrEqual(2)
    const ratio = Math.min(...heights) / Math.max(...heights)
    expect(ratio).toBeGreaterThan(0.9)
  })

  it('keeps the mixed-sign chart domain intact (0 is inside it)', () => {
    // profit/loss data spans both signs: zero is already in [min,max] — no
    // distortion, the axis labels still cover both directions.
    const out = renderToStaticMarkup(
      <PresentationBlock
        component={{ type: 'chart', chartType: 'bar', data: { labels: ['profit', 'loss'], values: [500, -120] } }}
      />,
    )
    const axis = [...out.matchAll(/class="presentation-chart-axis"[^>]*>([^<]+)<\/text>/g)].map((m) => Number(m[1]))
    expect(axis.some((v) => v > 0)).toBe(true)
    expect(axis.some((v) => v < 0)).toBe(true)
  })

  it('zooms a line chart into close large values instead of forcing zero', () => {
    // 87..93 on a zero-based axis compresses into the top 6% of the plot —
    // unreadable. Lines encode by position, so they zoom into the spread;
    // bars (the test above) stay zero-based.
    const out = renderToStaticMarkup(
      <PresentationBlock
        component={{ type: 'chart', chartType: 'line', data: { labels: ['a', 'b'], values: [87, 93] } }}
      />,
    )
    const axis = [...out.matchAll(/class="presentation-chart-axis"[^>]*>([^<]+)<\/text>/g)].map((m) => m[1])
    expect(axis).not.toContain('0')
    expect(axis.some((v) => Number(v) > 80 && Number(v) < 100)).toBe(true)
  })

  it('keeps the zero baseline for a line with a wide relative spread', () => {
    const out = renderToStaticMarkup(
      <PresentationBlock
        component={{ type: 'chart', chartType: 'line', data: { labels: ['a', 'b'], values: [10, 1000] } }}
      />,
    )
    const axis = [...out.matchAll(/class="presentation-chart-axis"[^>]*>([^<]+)<\/text>/g)].map((m) => m[1])
    expect(axis).toContain('0')
  })

  it('renders gantt bars with a grid', () => {
    const out = renderToStaticMarkup(
      <PresentationBlock
        component={{
          type: 'gantt',
          props: { title: 'План' },
          data: {
            tasks: [
              { id: 't1', label: 'Design', start: '2026-03-01', end: '2026-03-05', status: 'success' },
              { id: 't2', label: 'Implement', start: '2026-03-05', end: '2026-03-12' },
            ],
          },
        }}
      />,
    )
    expect(out).toContain('presentation-chart-gantt')
    expect(out).toContain('Design')
    expect(out).toContain('План')
  })

  it('refuses gantt tasks without dates', () => {
    const out = renderToStaticMarkup(<PresentationBlock component={{ type: 'gantt', data: { tasks: [{ label: 'no dates' }] } }} />)
    expect(out).toContain('presentation-placeholder')
  })

  it('renders mindmap/state/er/class via the mermaid container', () => {
    const mindmap = renderToStaticMarkup(
      <PresentationBlock component={{ type: 'mindmap', data: { root: { label: 'root', children: [{ label: 'child' }] } } }} />,
    )
    expect(mindmap).toContain('mermaid-diagram')
    const state = renderToStaticMarkup(
      <PresentationBlock component={{ type: 'state-diagram', data: { states: [{ id: 'a', label: 'Draft' }, { id: 'b', label: 'Done' }], transitions: [{ from: 'a', to: 'b', label: 'finish' }] } }} />,
    )
    expect(state).toContain('mermaid-diagram')
    const er = renderToStaticMarkup(
      <PresentationBlock component={{ type: 'er-diagram', data: { entities: [{ name: 'User', attributes: ['string id'] }], relations: [{ from: 'User', to: 'Order', cardinality: '1:N', label: 'places' }] } }} />,
    )
    expect(er).toContain('mermaid-diagram')
    const cls = renderToStaticMarkup(
      <PresentationBlock component={{ type: 'class-diagram', data: { classes: [{ name: 'Animal', attributes: ['String name'] }], relations: [{ from: 'Animal', to: 'Dog', kind: 'inheritance' }] } }} />,
    )
    expect(cls).toContain('mermaid-diagram')
  })

  it('never emits a bare `mindmap` node line (the keyword breaks the mindmap lexer)', () => {
    // Regression: mermaid's mindmap lexer treats a bare line as a shapeless
    // node and fails to parse when that line is exactly the `mindmap` keyword
    // (`mindmap\n  root((X))\n    mindmap` breaks; `flowchart` is fine).
    // Nodes go out in the rounded `(label)` form — the xmind look — and
    // fragile ones fall back to the quoted `["label"]` form.
    const source = mindmapMermaid({ label: 'X', children: [{ label: 'mindmap' }, { label: 'MiNdMaP' }, { label: 'flowchart' }] })
    expect(source).toBe('mindmap\n  root((X))\n      ["mindmap"]\n      ["MiNdMaP"]\n      (flowchart)')
    // The diagram header is the only line that is the bare keyword.
    expect(source!.split('\n').filter((line) => /^\s*mindmap$/i.test(line))).toEqual(['mindmap'])
  })

  it('quotes mindmap child labels carrying grammar-hostile characters', () => {
    const source = mindmapMermaid({ label: 'R', children: [{ label: 'a (b) #1' }] })
    expect(source).toContain('      ["a (b) #1"]')
  })

  it('strips grammar-hostile characters from the root label (the quoted-square root does not parse)', () => {
    const source = mindmapMermaid({ label: 'a (b)', children: [{ label: 'ok' }] })
    expect(source!.split('\n')[1]).toBe('  root((a b))')
    expect(source).toContain('      (ok)')
  })

describe('translitId', () => {
  it('transliterates cyrillic into readable latin identifiers', () => {
    expect(translitId('наименование', 'field')).toBe('naimenovanie')
    expect(translitId('Поток ценности', 'entity')).toBe('Potok_tsennosti')
    expect(translitId('Обязательство', 'entity')).toBe('Obyazatelstvo')
    expect(translitId('хищный щегол', 'x')).toBe('khishchnyy_shchegol')
    expect(translitId('объект-субъект', 'x')).toBe('obekt_subekt')
  })

  it('keeps ascii word chars, folds the rest to _, requires a letter first', () => {
    expect(translitId('LLM-агент v2.0', 'x')).toBe('LLM_agent_v2_0')
    expect(translitId('2 фасада', 'x')).toBe('x2_fasada')
    expect(translitId('___', 'relates_to')).toBe('relates_to')
    expect(translitId('', 'field')).toBe('field')
    expect(translitId('   ', 'entity')).toBe('entity')
  })
})

describe('erMermaid', () => {
  it('transliterates names, quotes labels verbatim, keeps cyrillic in the comment column', () => {
    const source = erMermaid({
      entities: [
        { name: 'ValueStream', attributes: ['UUID id', 'наименование потока string'] },
        { name: 'Обязательство', attributes: ['срок исполнения date', 'статус string'] },
      ],
      relations: [
        { from: 'ValueStream', to: 'Обязательство', label: 'порождает', cardinality: '1:N' },
        { from: 'Поток ценности', to: 'Обязательство' },
      ],
    })
    expect(source).toContain('    ValueStream {')
    expect(source).toContain('        UUID id')
    expect(source).toContain('        naimenovanie potoka_string "наименование потока string"')
    expect(source).toContain('    Obyazatelstvo {')
    expect(source).toContain('        srok ispolneniya_date "срок исполнения date"')
    expect(source).toContain('        status string "статус string"')
    expect(source).toContain('    ValueStream ||--o{ Obyazatelstvo : "порождает"')
    expect(source).toContain('    Potok_tsennosti ||--o{ Obyazatelstvo : "relates_to"')
    expect(source).not.toMatch(/_{3,}/)
  })

  it('skips entities without a name or attributes', () => {
    expect(erMermaid({
      entities: [
        { name: '', attributes: ['a b'] },
        { name: 'Empty', attributes: [] },
        { name: 'Ok', attributes: ['int id'] },
      ],
      relations: [],
    })).toBe('erDiagram\n    Ok {\n        int id\n    }')
  })

  it('strips quotes and folds newlines in labels and comments', () => {
    const source = erMermaid({
      entities: [{ name: 'A', attributes: ['int "id"'] }],
      relations: [{ from: 'A', to: 'A', label: 'самосвязь \n вторая строка' }],
    })
    expect(source).toContain('        int id "int \'id\'"')
    expect(source).toContain('    A ||--o{ A : "самосвязь вторая строка"')
  })
})

  it('renders a button as a static chip when no interaction handler is given', () => {
    const out = renderToStaticMarkup(
      <PresentationBlock component={{ type: 'button', id: 'b1', content: 'Approve', actions: [{ type: 'submit', target: 'ask-1' }] }} />,
    )
    expect(out).toContain('presentation-button-static')
    expect(out).toContain('Approve')
  })

  it('renders the form read-only through HumanForm when no handler is given', () => {
    const out = renderToStaticMarkup(
      <PresentationBlock
        component={{
          type: 'form',
          id: 'f1',
          content: 'Review',
          props: { schema: { type: 'object', properties: { name: { type: 'string' } }, required: ['name'] }, submit: 'Send' },
          actions: [{ type: 'submit', target: 'ask-2' }],
        }}
      />,
    )
    expect(out).toContain('presentation-form-static')
  })
})

describe('resolveImageSource', () => {
  it('passes http(s) and plain origin paths through untouched', () => {
    expect(resolveImageSource('https://example.com/a.png', 'proj')).toEqual({ src: 'https://example.com/a.png' })
    expect(resolveImageSource('/artifacts/deep-link', 'proj')).toEqual({ src: '/artifacts/deep-link' })
    expect(resolveImageSource('//evil.example/x.png', 'proj')).toEqual({ src: '//evil.example/x.png' })
  })

  it('maps /workspace/<rel> onto the storage URL of the given project', () => {
    const ref = resolveImageSource('/workspace/reports/chart.png', 'proj')
    expect(ref.storage).toEqual({
      project: 'proj',
      area: 'workspace',
      path: 'reports/chart.png',
      url: '/kernel-api/v1/workspace/storage/projects/proj/file?area=workspace&path=reports%2Fchart.png',
    })
  })

  it('maps /cache/<rel> onto the cache area', () => {
    const ref = resolveImageSource('/cache/tmp/shot.png', 'proj')
    expect(ref.storage?.area).toBe('cache')
    expect(ref.storage?.path).toBe('tmp/shot.png')
    expect(ref.storage?.url).toBe('/kernel-api/v1/workspace/storage/projects/proj/file?area=cache&path=tmp%2Fshot.png')
  })

  it('falls back to the raw path when no project is known', () => {
    expect(resolveImageSource('/workspace/reports/chart.png')).toEqual({ src: '/workspace/reports/chart.png' })
    expect(resolveImageSource('/workspace/reports/chart.png', '')).toEqual({ src: '/workspace/reports/chart.png' })
  })
})
