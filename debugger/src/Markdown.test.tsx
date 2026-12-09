// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it, vi, beforeEach } from 'vitest'
import Markdown, { linkifyWorkspacePaths, splitMermaidSegments } from './Markdown'
import { workspaceFileExists, type FileExistence } from './fileExistence'

vi.mock('./fileExistence', () => ({
  workspaceFileExists: vi.fn(() => Promise.resolve('unknown' as FileExistence)),
}))

const mockExists = (result: FileExistence) => {
  (workspaceFileExists as ReturnType<typeof vi.fn>).mockResolvedValue(result)
}

// React act() support flag for the jsdom environment.
;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

const URL_FOR = (projectId: string, path: string) =>
  `/kernel-api/v1/workspace/projects/${encodeURIComponent(projectId)}/files?path=${encodeURIComponent(path)}`

describe('splitMermaidSegments', () => {
  it('splits ```mermaid blocks from the markdown between them', () => {
    const segments = splitMermaidSegments('# Intro\n\n```mermaid\nerDiagram\n  A ||--o{ B : has\n```\n\n## Next')
    expect(segments).toEqual([
      { kind: 'markdown', text: '# Intro\n\n' },
      { kind: 'mermaid', chart: 'erDiagram\n  A ||--o{ B : has\n' },
      { kind: 'markdown', text: '\n\n## Next' },
    ])
  })

  it('returns one markdown segment when no diagram is present', () => {
    expect(splitMermaidSegments('```js\nconst x = 1\n```')).toEqual([
      { kind: 'markdown', text: '```js\nconst x = 1\n```' },
    ])
  })
})

describe('Markdown (mermaid content)', () => {
  // renderToStaticMarkup of the async diagram component yields the
  // placeholder container; the chart itself renders client-side.
  it('renders a mermaid placeholder, not a code block', () => {
    const html = renderToStaticMarkup(<Markdown content={'```mermaid\nerDiagram\n  A ||--o{ B : has\n```'} />)
    expect(html).toContain('mermaid-diagram')
    expect(html).not.toContain('language-mermaid')
  })

  it('leaves plain markdown untouched', () => {
    const html = renderToStaticMarkup(<Markdown content={'# Just text'} />)
    expect(html).toContain('Just text')
    expect(html).not.toContain('mermaid-diagram')
  })
})

describe('Markdown', () => {
  it('renders common Markdown and GFM tables', () => {
    const html = renderToStaticMarkup(<Markdown content={'## Summary\n\n| Check | Result |\n| --- | --- |\n| build | **passed** |'} />)
    expect(html).toContain('<h2>Summary</h2>')
    expect(html).toContain('<table>')
    expect(html).toContain('<strong>passed</strong>')
  })

  it('scrolls wide tables inside the shared wrap instead of spilling out', () => {
    const html = renderToStaticMarkup(<Markdown content={'| Check | Result |\n| --- | --- |\n| build | passed |'} />)
    // Общая обёртка (MarkdownTable, ui-core) — таблица внутри, не наруже.
    expect(html).toContain('class="artifact-table-wrap"')
    expect(html.indexOf('artifact-table-wrap')).toBeLessThan(html.indexOf('<table>'))
  })

  // The ref-ui-ux-guidelines-web-p1 defect: a blockquote line glued to the
  // table header folded the whole table into one giant quote. The renderer
  // normalizes the missing blank line so the table renders as a table.
  it('separates a blockquote glued to a table so the table renders', () => {
    const content = '> Источник: ui-ux-pro-max-skill\n| Category | Do | Don\'t |\n|---|---|---|\n| Nav | smooth | none |'
    const html = renderToStaticMarkup(<Markdown content={content} />)
    expect(html).toContain('<table>')
    expect(html).toContain('<th>Category</th>')
    expect(html).toContain('<blockquote>')
  })

  it('does not touch tables already separated from blockquotes', () => {
    const content = '> note\n\n| A | B |\n|---|---|\n| 1 | 2 |'
    const html = renderToStaticMarkup(<Markdown content={content} />)
    expect(html).toContain('<table>')
    const quoteCount = (html.match(/<blockquote>/g) ?? []).length
    expect(quoteCount).toBe(1)
  })

  it('does not split a quote whose next line continues the quote text', () => {
    const content = '> line one\n> line two\n\n| A | B |\n|---|---|\n| 1 | 2 |'
    const html = renderToStaticMarkup(<Markdown content={content} />)
    expect(html).toContain('<table>')
  })

  it('does not render embedded raw HTML', () => {
    const html = renderToStaticMarkup(<Markdown content={'<script>alert("x")</script>\n\n[docs](https://example.com)'} />)
    expect(html).not.toContain('<script>')
    expect(html).toContain('target="_blank"')
    expect(html).toContain('rel="noopener noreferrer"')
  })
})

describe('Markdown images', () => {
  it('renders http(s) images as real <img> tags', () => {
    const html = renderToStaticMarkup(<Markdown content={'![logo](https://example.com/logo.png)'} />)
    expect(html).toContain('<img src="https://example.com/logo.png" alt="logo"')
    expect(html).not.toContain('markdown-image-link')
  })

  // Regression: workspace images rendered as bare links to /workspace/...,
  // which 404s on the debugger origin. The fallback link must target the
  // storage file endpoint — the same URL the image is fetched from.
  it('points the fallback link at the storage endpoint when a project is known', () => {
    const html = renderToStaticMarkup(
      <Markdown content={'![Настройки пользователя](/workspace/design-mockups/us2-profile-settings.png)'} project="omni" />,
    )
    expect(html).toContain('markdown-image-link')
    expect(html).toContain('href="/kernel-api/v1/workspace/storage/projects/omni/file?area=workspace&amp;path=design-mockups%2Fus2-profile-settings.png"')
    expect(html).not.toContain('href="/workspace/')
  })

  it('keeps the link fallback for in-app paths without a project', () => {
    const html = renderToStaticMarkup(<Markdown content={'![x](/workspace/a.png)'} />)
    expect(html).toContain('markdown-image-link')
    expect(html).not.toContain('<img')
  })

  it('normalizes bare relative image paths as workspace paths', () => {
    const html = renderToStaticMarkup(<Markdown content={'![x](design-mockups/a.png)'} project="omni" />)
    expect(html).toContain('href="/kernel-api/v1/workspace/storage/projects/omni/file?area=workspace&amp;path=design-mockups%2Fa.png"')
  })

  it('renders an <img> once the workspace file is fetched from the storage endpoint', async () => {
    const urls: string[] = []
    const originalFetch = globalThis.fetch
    globalThis.fetch = ((input: RequestInfo | URL) => {
      urls.push(String(input))
      return Promise.resolve({ ok: true, blob: () => Promise.resolve(new Blob(['img'])) } as Response)
    }) as typeof fetch
    const createObjectURL = URL.createObjectURL
    const revokeObjectURL = URL.revokeObjectURL
    URL.createObjectURL = (() => 'blob:mock-image') as typeof URL.createObjectURL
    URL.revokeObjectURL = (() => {}) as typeof URL.revokeObjectURL

    let root: Root | undefined
    const container = document.createElement('div')
    document.body.appendChild(container)
    try {
      root = createRoot(container)
      await act(async () => {
        root!.render(<Markdown content={'![shot](/workspace/design-mockups/mount-test.png)'} project="omni" />)
      })
      // Let the fetch → blob → object URL chain settle.
      await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)) })
      expect(container.querySelector('img')?.getAttribute('src')).toBe('blob:mock-image')
      expect(urls).toEqual(['/kernel-api/v1/workspace/storage/projects/omni/file?area=workspace&path=design-mockups%2Fmount-test.png'])
    } finally {
      if (root) await act(async () => { root!.unmount() })
      container.remove()
      globalThis.fetch = originalFetch
      URL.createObjectURL = createObjectURL
      URL.revokeObjectURL = revokeObjectURL
    }
  })
})

describe('workspace file links (existence-gated)', () => {
  const FILE_LINK = `see [docs/plan.md](${URL_FOR('p1', 'docs/plan.md')})`

  beforeEach(() => mockExists('unknown'))

  const renderLink = async (): Promise<HTMLDivElement> => {
    const container = document.createElement('div')
    document.body.appendChild(container)
    let root: Root | undefined
    await act(async () => {
      root = createRoot(container)
      root!.render(<Markdown content={FILE_LINK} project="p1" onFile={() => {}} />)
    })
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)) })
    // Leaked roots are fine here: the file-local container keeps assertions
    // simple, jsdom tears down with the test file.
    return container
  }

  it('keeps the link clickable while the existence check is undecided', async () => {
    mockExists('unknown')
    const container = await renderLink()
    expect(container.querySelector('a.workspace-file-link')).not.toBeNull()
  })

  it('keeps the link clickable when the file exists in the workspace', async () => {
    mockExists('exists')
    const container = await renderLink()
    expect(container.querySelector('a.workspace-file-link')).not.toBeNull()
  })

  it('downgrades the link to plain text when the file does not exist', async () => {
    // Hallucinated paths used to render as confident links that dead-ended
    // in a download-error toast.
    mockExists('missing')
    const container = await renderLink()
    expect(container.querySelector('a.workspace-file-link')).toBeNull()
    const span = container.querySelector('span[title]')
    expect(span?.getAttribute('title')).toContain('docs/plan.md')
    expect(span?.textContent).toBe('docs/plan.md')
  })

  it('does not gate links without a project — nothing to verify against', async () => {
    const container = document.createElement('div')
    document.body.appendChild(container)
    await act(async () => {
      createRoot(container).render(<Markdown content={FILE_LINK} onFile={() => {}} />)
    })
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)) })
    expect(container.querySelector('a.workspace-file-link')).not.toBeNull()
    expect(workspaceFileExists).not.toHaveBeenCalled()
  })
})

describe('linkifyWorkspacePaths', () => {
  it('links absolute and relative workspace paths', () => {
    expect(linkifyWorkspacePaths('see /workspace/out/report.md', 'p1'))
      .toBe(`see [${'/workspace/out/report.md'}](${URL_FOR('p1', 'out/report.md')})`)
    // The bare "workspace/…" form is normalized too: the file API strips only
    // the leading-slash variant, so as-is this link used to 404.
    expect(linkifyWorkspacePaths('saved to workspace/inbox/file.zip', 'p1'))
      .toBe(`saved to [${'workspace/inbox/file.zip'}](${URL_FOR('p1', 'inbox/file.zip')})`)
  })

  it('links a bare relative file path inside the workspace', () => {
    expect(linkifyWorkspacePaths('тот же токен отдаёт scripts/fetch-mcp-secrets.mjs', 'p1'))
      .toBe(`тот же токен отдаёт [scripts/fetch-mcp-secrets.mjs](${URL_FOR('p1', 'scripts/fetch-mcp-secrets.mjs')})`)
    expect(linkifyWorkspacePaths('см. docs/tasks/plan.md и src/index.ts', 'p1'))
      .toBe(`см. [docs/tasks/plan.md](${URL_FOR('p1', 'docs/tasks/plan.md')}) и [src/index.ts](${URL_FOR('p1', 'src/index.ts')})`)
    expect(linkifyWorkspacePaths('в файле «scripts/x.mjs»', 'p1'))
      .toBe(`в файле «[scripts/x.mjs](${URL_FOR('p1', 'scripts/x.mjs')})»`)
  })

  it('leaves prose that only looks like a path', () => {
    const prose = 'версия v1.2.3, файл /etc/hosts, and/or, github.com/org/repo.md, e.g./i.e.'
    expect(linkifyWorkspacePaths(prose, 'p1')).toBe(prose)
  })

  // Root-absolute paths inside the workspace («/docs/client-vulns-inventory.md»)
  // — live-reported: the file existed in the workspace, but the leading slash
  // was neither a boundary nor the /workspace form, so nothing linked. The
  // api-like paths (/etc/hosts, /api/v1/events) stay untouched: no extension.
  it('links root-absolute workspace paths', () => {
    expect(linkifyWorkspacePaths('см. /docs/client-vulns-inventory.md', 'p1'))
      .toBe(`см. [${'/docs/client-vulns-inventory.md'}](${URL_FOR('p1', 'docs/client-vulns-inventory.md')})`)
    expect(linkifyWorkspacePaths('документ `/docs/client-vulns-inventory.md` в коде', 'p1'))
      .toBe(`документ [${'/docs/client-vulns-inventory.md'}](${URL_FOR('p1', 'docs/client-vulns-inventory.md')}) в коде`)
    expect(linkifyWorkspacePaths('эндпоинт /api/v1/events и файл /etc/hosts', 'p1'))
      .toBe('эндпоинт /api/v1/events и файл /etc/hosts')
  })

  // Markdown emphasis around a file name is the most common shape in agent
  // answers and artifact bodies («**docs/spec.md** — главный документ»): the
  // emphasis characters are boundaries, so the path inside linkifies while
  // the markers stay outside the link.
  it('linkifies paths inside markdown emphasis', () => {
    expect(linkifyWorkspacePaths('**docs/spec.md** — главный документ', 'p1'))
      .toBe(`**[${'docs/spec.md'}](${URL_FOR('p1', 'docs/spec.md')})** — главный документ`)
    expect(linkifyWorkspacePaths('*docs/spec.md*', 'p1'))
      .toBe(`*[${'docs/spec.md'}](${URL_FOR('p1', 'docs/spec.md')})*`)
    expect(linkifyWorkspacePaths('~~docs/other.md~~ и *docs/spec.md*', 'p1'))
      .toBe(`~~[${'docs/other.md'}](${URL_FOR('p1', 'docs/other.md')})~~ и *[${'docs/spec.md'}](${URL_FOR('p1', 'docs/spec.md')})*`)
    // An underscore is a PATH character first: _docs/spec.md matches as a file
    // whose name starts with the underscore (a legal name) — the italic
    // _emphasis_ form loses here, and that is the honest trade-off: real
    // files with leading underscores are common, italic file names are not.
    expect(linkifyWorkspacePaths('_docs/spec.md остаётся целым', 'p1'))
      .toBe(`[_docs/spec.md](${URL_FOR('p1', '_docs/spec.md')}) остаётся целым`)
    // A snake_case path must not split mid-name at its underscores.
    expect(linkifyWorkspacePaths('snake_case/file.md остаётся целым', 'p1'))
      .toBe(`[snake_case/file.md](${URL_FOR('p1', 'snake_case/file.md')}) остаётся целым`)
  })

  it('leaves trailing punctuation outside the link', () => {
    expect(linkifyWorkspacePaths('done: /workspace/out/report.md.', 'p1'))
      .toBe(`done: [${'/workspace/out/report.md'}](${URL_FOR('p1', 'out/report.md')}).`)
    expect(linkifyWorkspacePaths('(/workspace/a.zip),', 'p1'))
      .toBe(`([${'/workspace/a.zip'}](${URL_FOR('p1', 'a.zip')})),`)
  })

  it('does not touch fenced code blocks', () => {
    const fenced = '```\n/workspace/out/report.md\n```'
    expect(linkifyWorkspacePaths(fenced, 'p1')).toBe(fenced)
  })

  // Inline code is exactly how people point at files («как код оформил»):
  // a span holding a FILE path unwraps into a working link; a span with a
  // directory or a command stays code.
  it('unwraps inline code spans that hold a file path', () => {
    expect(linkifyWorkspacePaths('документ `docs/client-vulns-inventory.md` в воркспейсе', 'p1'))
      .toBe(`документ [${'docs/client-vulns-inventory.md'}](${URL_FOR('p1', 'docs/client-vulns-inventory.md')}) в воркспейсе`)
    expect(linkifyWorkspacePaths('run `ls /workspace/out` first', 'p1'))
      .toBe('run `ls /workspace/out` first')
  })

  it('linkifies prose around code segments', () => {
    const input = 'report at /workspace/out/report.md:\n```\ncat /workspace/out/report.md\n```'
    const fence = '```'
    const expected = 'report at [' + '/workspace/out/report.md' + '](' + URL_FOR('p1', 'out/report.md') + '):\n' + fence + '\ncat /workspace/out/report.md\n' + fence
    expect(linkifyWorkspacePaths(input, 'p1')).toBe(expected)
  })

  it('ignores plain prose without workspace paths', () => {
    expect(linkifyWorkspacePaths('the file /etc/hosts and /tmp/x', 'p1'))
      .toBe('the file /etc/hosts and /tmp/x')
  })

  // The artifacts regression: an image markdown is already a link — wrapping
  // its path nested one markdown link inside the parentheses, the renderer
  // then showed a literal `[…](…)` string instead of the picture.
  it('leaves markdown images and links intact, linkifying the prose around them', () => {
    const image = '![Настройки уведомлений при DND](/workspace/design-mockups/us6-notification-settings.png)'
    expect(linkifyWorkspacePaths(image, 'p1')).toBe(image)
    const link = '[Чеклист](docs/checklists/us6.md) готов'
    expect(linkifyWorkspacePaths(link, 'p1')).toBe(link)
    const mixed = 'Смотри ![макет](/workspace/design-mockups/us6.png) и описано в docs/tasks/plan.md.'
    expect(linkifyWorkspacePaths(mixed, 'p1'))
      .toBe(`Смотри ![макет](/workspace/design-mockups/us6.png) и описано в [docs/tasks/plan.md](${URL_FOR('p1', 'docs/tasks/plan.md')}).`)
  })
})
