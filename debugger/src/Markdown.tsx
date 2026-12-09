import { memo, useEffect, useState, type ReactNode } from 'react'
import ReactMarkdown, { defaultUrlTransform } from 'react-markdown'
import remarkGfm from 'remark-gfm'
import remarkBreaks from 'remark-breaks'
import MermaidDiagram from './MermaidDiagram'
import { isInternalHref, normalizeBlockquoteTable, parseArtifactRef, splitMermaidSegments } from '@temporality/ui-core'
// Общая логика документов живёт в @temporality/ui-core; реэкспорт держит
// прежние имена модуля для потребителей и тестов.
export { normalizeBlockquoteTable, splitMermaidSegments }
export { linkifyWorkspacePaths } from '@temporality/ui-core'
import { MarkdownBody, MarkdownTable, type MarkdownBodySlots, type MarkdownTextProps } from '@temporality/ui-core/document/markdown'
import { pathFromFilesUrl } from '@temporality/ui-core'
import { IN_APP_STORAGE_PATH, resolveImageSource, useResolvedImage } from './imageResolution'
import { workspaceFileExists, type FileExistence } from './fileExistence'

// The platform end of the shared files-URL convention (ui-core
// document/links.ts): the href carries ?path=<area-relative path>, the click
// routes to the file preview instead of a download.

// Cross-artifact links: [Runbook](artifact:a1). The artifacts page opens the
// referenced document in place; react-markdown's default URL transform
// strips unknown schemes, so the artifact: scheme is allow-listed here.
export function artifactUrlTransform(url: string): string {
  if (parseArtifactRef(url) !== null) return url
  return defaultUrlTransform(url)
}

// Memoized: the chat re-renders on every token delta, stream line and the
// 1Hz metrics ticker — without memo, EVERY bubble's markdown re-parses on
// each of those (a long streaming answer re-parsing dozens of times per
// second is the main source of the streaming bubble's jitter). content is
// the full parse input, so comparing it is exact; onFile and project
// participate too — Workspace passes a useCallback-stabilized handler and a
// stable project id.
export default memo(MarkdownBase, (prev, next) => prev.content === next.content && prev.onFile === next.onFile && prev.project === next.project)

// The segmentation/mermaid-split render of the body pipeline lives in
// @temporality/ui-core (document/markdown.tsx — эталон общий с десктопом);
// здесь — стек отрисовки markdown (react-markdown) и его платформенные
// адаптеры ссылок/картинок.
function MarkdownBase({ content, onFile, project }: { content: string; onFile?: (path: string) => void; project?: string }) {
  return <MarkdownBody content={content} project={project} onFile={onFile} slots={MARKDOWN_SLOTS} />
}

// A markdown image. In-app references (`/workspace/<rel>`, `/cache/<rel>`) sit
// behind the kernel storage API, which wants the auth header — a bare <img>
// 404s on this origin — so they are fetched through useResolvedImage and shown
// from a blob URL (the same pattern the presentation engine uses, PresentationView
// ImageView). Until the fetch settles — and after a failed one — the old link
// fallback stays, pointing at the real storage endpoint instead of the raw
// sandbox path. http(s) images render as plain <img>.
function MarkdownImage({ src = '', alt, project }: { src?: string; alt?: string; project?: string }) {
  // A bare relative src ("design-mockups/x.png") is a sandbox workspace path,
  // same convention linkifyWorkspacePaths uses — normalize it so it resolves
  // through the storage API instead of 404-ing on the debugger origin.
  const normalized = !src ? '' : /^(?:[a-z][a-z0-9+.-]*:|\/\/|\/)/i.test(src) ? src : `/workspace/${src}`
  const ref = resolveImageSource(normalized, project)
  const resolved = useResolvedImage(normalized, project)
  if (!src) return null
  const label = alt || src
  if (ref.storage) {
    if (!resolved || resolved === ref.src) {
      return <a className="markdown-image-link" href={ref.storage.url} target="_blank" rel="noopener noreferrer">Image: {label}</a>
    }
    return <img src={resolved} alt={label} loading="lazy" />
  }
  if (IN_APP_STORAGE_PATH.test(normalized)) {
    // In-app path but no project to resolve it against — a plain <img> would
    // 404 here, keep the link.
    return <a className="markdown-image-link" href={normalized} target="_blank" rel="noopener noreferrer">Image: {label}</a>
  }
  return <img src={normalized} alt={label} loading="lazy" />
}

// A workspace-path link is only clickable when the file is actually THERE:
// agents invent paths, and a dead link that ends in a download-error toast
// is noise, not navigation. 'missing' downgrades to plain text (muted, with
// the path on hover for diagnostics); 'unknown' (listing failed, empty dir,
// check still running) fail-opens as a link. One delayed recheck covers the
// race where an agent references a file it is still writing.
const MISSING_RECHECK_MS = 10_000

function useWorkspaceFileExists(project: string | undefined, filePath: string): FileExistence {
  const [state, setState] = useState<FileExistence>('unknown')
  useEffect(() => {
    if (!project) return
    let alive = true
    let timer = 0
    const verify = (withRecheck: boolean) => {
      workspaceFileExists(project, filePath).then((result) => {
        if (!alive) return
        setState(result)
        if (withRecheck && result === 'missing') {
          timer = window.setTimeout(() => { if (alive) verify(false) }, MISSING_RECHECK_MS)
        }
      })
    }
    verify(true)
    return () => { alive = false; window.clearTimeout(timer) }
  }, [project, filePath])
  // No project — nothing to verify against; fail-open.
  return project ? state : 'exists'
}

function WorkspaceFileLink({ href, filePath, project, onFile, children }: {
  href?: string
  filePath: string
  project?: string
  onFile: (path: string) => void
  children: ReactNode
}) {
  const existence = useWorkspaceFileExists(project, filePath)
  if (existence === 'missing') {
    return <span style={{ color: 'var(--tm-text-3)', borderBottom: '1px dashed var(--tm-border-strong)', cursor: 'default' }} title={`${filePath} — файла нет в хранилище`}>{children}</span>
  }
  return (
    <a
      href={href}
      className="workspace-file-link"
      title={filePath}
      onClick={(e) => { e.preventDefault(); onFile(filePath) }}
    >{children}</a>
  )
}

const MarkdownSegment = memo(function MarkdownSegment({ content, onFile, project }: MarkdownTextProps) {
  return <ReactMarkdown
    remarkPlugins={[remarkGfm, remarkBreaks]}
    urlTransform={artifactUrlTransform}
    components={{
      a: ({ node: _node, href, children, ...rest }) => {
        const filePath = href ? pathFromFilesUrl(href) : null
        if (filePath && onFile) {
          return (
            <WorkspaceFileLink href={href} filePath={filePath} project={project} onFile={onFile}>{children}</WorkspaceFileLink>
          )
        }
        // Anchors (#section, footnote refs/backrefs) and artifact: links open
        // in place — a new tab there would orphan the reader mid-document.
        // The rest keep the rest-props: footnote refs carry ids and
        // data-footnote-ref that the native footnote UX relies on.
        if (isInternalHref(href) || (href && href.startsWith('artifact:'))) {
          return <a href={href} {...rest}>{children}</a>
        }
        return <a href={href} target="_blank" rel="noopener noreferrer" {...rest}>{children}</a>
      },
      img: ({ src, alt }) => <MarkdownImage src={src} alt={alt} project={project} />,
      // Широкие таблицы листаются внутри общей обёртки (artifact-table-wrap),
      // а не выпирают из тела (общий MarkdownTable, эталон — веб).
      table: ({ node: _node, ...props }) => <MarkdownTable {...props} />,
    }}
  >{content}</ReactMarkdown>
})

// Слоты стека отрисовки для общей сегментации тела (объявлены после
// MarkdownSegment — константа ссылается на него).
const MARKDOWN_SLOTS: MarkdownBodySlots = { Text: MarkdownSegment, Mermaid: MermaidDiagram }
