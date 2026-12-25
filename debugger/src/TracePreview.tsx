import { useEffect, useMemo, useState } from 'react'
import { useT } from './i18n'
import { storageFileContent, runTraceImage, type TraceImageRef } from './kernelApi'
import { highlightCode, languageForFile } from './syntax'
import MediaViewer, { type MediaViewerPayload } from './MediaViewer'

/** Inline trace previews (the «what did the agent actually see» layer):
 *  - trace images (the `images` array on tool.completed events): the
 *    persisted ORIGINAL of a vision block — browser screenshots, fetched
 *    images, view_image attachments. The agent may have received only a text
 *    inspection (describe-only mode); the human reading the trace sees the
 *    pixels. Click → the fullscreen zoom/pan viewer.
 *  - image tools (view_image / inspect_image) without persisted refs (older
 *    events): a workspace file thumbnail; click → the fullscreen viewer.
 *  - file tools (write_file / edit_file): the content fragment as a compact
 *    monospace block; click → the fullscreen text viewer.
 *
 *  Trace images ride the run-scoped trace-image endpoint (project-scoped
 *  reader auth); path-based image previews ride the storage file API
 *  (area=workspace, the same /workspace the tool's path addresses) with
 *  header auth → object URL. */
function TracePreviewInner({ project, request }: {
  project: string
  request: TracePreviewRequest
}) {
  const t = useT()
  const [url, setUrl] = useState<string | null>(null)
  const [error, setError] = useState('')
  const [viewer, setViewer] = useState<MediaViewerPayload | null>(null)

  const imageSource = request.kind === 'trace-image' ? request.images[0]?.name
    : request.kind === 'image' ? request.path : null
  const imageRun = request.kind === 'trace-image' ? request.run : ''

  useEffect(() => {
    if (request.kind === 'file' || !imageSource) return
    let objectURL: string | null = null
    let alive = true
    const fetchImage = request.kind === 'trace-image'
      ? runTraceImage(project, imageRun, imageSource)
      : storageFileContent(project, 'workspace', imageSource)
    fetchImage
      .then((response) => response.blob())
      .then((blob) => {
        if (!alive) return
        objectURL = URL.createObjectURL(blob)
        setUrl(objectURL)
      })
      .catch((e) => { if (alive) setError(e instanceof Error ? e.message : String(e)) })
    return () => { alive = false; if (objectURL) URL.revokeObjectURL(objectURL) }
  }, [project, request.kind, imageSource, imageRun])

  if (request.kind === 'image' || request.kind === 'trace-image') {
    const title = request.kind === 'trace-image' ? (imageSource ?? 'image') : request.path
    return (
      <div style={{ marginTop: '0.35rem' }}>
        {url ? (
          <img
            src={url}
            alt={title}
            onClick={() => setViewer({ kind: 'image', src: url, title })}
            style={{ maxHeight: '160px', maxWidth: '100%', borderRadius: '4px', border: '1px solid var(--tm-border)', cursor: 'zoom-in', display: 'block' }}
          />
        ) : error ? (
          <span style={{ fontSize: '0.7rem', color: 'var(--tm-text-3)' }}>
            {t('trace.preview_image_failed', { error }) ?? `image unavailable (${error})`}
          </span>
        ) : (
          <span style={{ fontSize: '0.7rem', color: 'var(--tm-text-3)' }}>{t('trace.preview_loading') ?? 'loading…'}</span>
        )}
        {viewer && <MediaViewer payload={viewer} onClose={() => setViewer(null)} project={project} />}
      </div>
    )
  }

  // File fragment: a bounded monospace block; the click opens the full text.
  const preview = request.content ?? ''
  const shown = preview.length > 600 ? preview.slice(0, 600) : preview
  const html = useMemo(
    () => (preview.trim() ? highlightCode(shown, languageForFile(request.path)) : ''),
    [shown, request.path, preview],
  )
  if (!preview.trim()) return null
  return (
    <div style={{ marginTop: '0.35rem' }}>
      <pre
        className="code-preview hljs"
        onClick={() => setViewer({ kind: 'text', src: preview, title: request.path })}
        style={{ margin: 0, padding: '0.45rem 0.55rem', background: 'var(--tm-raised)', border: '1px solid var(--tm-border)', borderRadius: '4px', color: 'var(--tm-text)', fontSize: '0.68rem', lineHeight: 1.45, fontFamily: '"SFMono-Regular", Consolas, monospace', maxHeight: '140px', overflow: 'hidden', cursor: 'zoom-in', whiteSpace: 'pre-wrap', overflowWrap: 'anywhere', position: 'relative' }}
        dangerouslySetInnerHTML={{ __html: preview.length > 600 ? `${html}\n…` : html }}
      />
      {preview.length > 600 && (
        <button onClick={() => setViewer({ kind: 'text', src: preview, title: request.path })} style={{ background: 'none', border: 'none', color: 'var(--tm-teal)', cursor: 'pointer', fontSize: '0.68rem', padding: '0.15rem 0' }}>
          {t('trace.preview_open_full') ?? 'open fully…'}
        </button>
      )}
      {viewer && <MediaViewer payload={viewer} onClose={() => setViewer(null)} />}
    </div>
  )
}

/** What an event row can preview inline. `trace-image` wins when the event
 *  carries persisted originals (all image tools on current kernels);
 *  `image` (workspace path) is the fallback for older view_image events;
 *  `file` covers write_file/edit_file content fragments. */
export type TracePreviewRequest =
  | { kind: 'trace-image'; run: string; images: TraceImageRef[] }
  | { kind: 'image'; path: string }
  | { kind: 'file'; path: string; content?: string }

/** Maps a tool.started/tool.completed event onto a preview request: persisted
 *  trace images first (tool.completed `images` array + the event's run id),
 *  then image tools by their path argument, then file tools by their content
 *  argument. Returns null when the event carries nothing previewable. */
export function tracePreviewOf(event: { type: string; data?: Record<string, unknown>; context?: { run?: string } }): TracePreviewRequest | null {
  if (event.type !== 'tool.started' && event.type !== 'tool.completed') return null
  // Persisted originals of vision blocks (kernel/agent traceimages.go): the
  // event names the run, the refs name the files — describe-only mode's only
  // visual record of what the agent actually saw.
  const images = event.data?.images
  const run = typeof event.context?.run === 'string' ? event.context.run : ''
  if (event.type === 'tool.completed' && run && Array.isArray(images) && images.length > 0) {
    const refs = images.filter((ref): ref is TraceImageRef =>
      !!ref && typeof ref === 'object' && typeof (ref as TraceImageRef).name === 'string' && (ref as TraceImageRef).name !== '')
    if (refs.length > 0) return { kind: 'trace-image', run, images: refs }
  }
  const tool = typeof event.data?.tool === 'string' ? event.data.tool : ''
  let args: Record<string, unknown> | null = null
  if (typeof event.data?.arguments === 'string' && event.data.arguments.trim().startsWith('{')) {
    try { args = JSON.parse(event.data.arguments) } catch { /* bounded fragment — not parseable */ }
  } else if (event.data?.arguments && typeof event.data.arguments === 'object') {
    args = event.data.arguments as Record<string, unknown>
  }
  if (!args) return null
  if (tool === 'view_image' || tool === 'inspect_image') {
    const path = typeof args.path === 'string' ? args.path.trim() : ''
    if (!path) return null
    return { kind: 'image', path: path.replace(/^\/workspace\//, '').replace(/^\//, '') }
  }
  if (tool === 'write_file' || tool === 'edit_file') {
    const path = typeof args.path === 'string' ? args.path.trim() : ''
    const content = typeof args.content === 'string' ? args.content
      : typeof args.new_string === 'string' ? args.new_string
        : ''
    if (!content) return null
    return { kind: 'file', path: path || 'untitled', content }
  }
  return null
}

export default function TracePreview({ project, request }: { project: string; request: TracePreviewRequest }) {
  // Remount per request identity: blob URLs and error states belong to one path.
  const key = request.kind === 'trace-image' ? `trace-image:${request.run}:${request.images[0]?.name ?? ''}`
    : `${request.kind}:${request.path}`
  return <TracePreviewInner key={key} project={project} request={request} />
}
