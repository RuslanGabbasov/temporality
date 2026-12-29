import { useState } from 'react'
import { TracePreviewView, tracePreviewOf, type TracePreviewRequest } from '@temporality/ui-core'
import '@temporality/ui-core/trace/preview.css'
import { useT } from './i18n'
import { storageFileContent, runTraceImage } from './kernelApi'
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
 *  Что показать, решает общий tracePreviewOf (@temporality/ui-core) — тот же
 *  код в десктопе; рендер общий (TracePreviewView), здесь только загрузка и
 *  лампа. Trace images ride the run-scoped trace-image endpoint (project-scoped
 *  reader auth); path-based image previews ride the storage file API
 *  (area=workspace, the same /workspace the tool's path addresses) with
 *  header auth → object URL. */

// Общий маппинг переиспользуется здесь же: TraceLayers зовёт его по этому
// имени, реэкспорт держит старый импорт рабочим (как artifactLinks).
export { tracePreviewOf }

function TracePreviewInner({ project, request }: {
  project: string
  request: TracePreviewRequest
}) {
  const t = useT()
  const [viewer, setViewer] = useState<MediaViewerPayload | null>(null)
  const closeViewer = () => setViewer((current) => {
    if (current?.kind === 'image') URL.revokeObjectURL(current.src)
    return null
  })

  const loadImage = (req: Extract<TracePreviewRequest, { kind: 'trace-image' | 'image' }>): Promise<string> => {
    const source = req.kind === 'trace-image' ? req.images[0]?.name : req.path
    if (!source) return Promise.reject(new Error('no image name'))
    const fetchImage = req.kind === 'trace-image'
      ? runTraceImage(project, req.run, source)
      : storageFileContent(project, 'workspace', source)
    return fetchImage.then((response) => response.blob()).then((blob) => URL.createObjectURL(blob))
  }

  const labels = {
    loading: t('trace.preview_loading') ?? 'loading…',
    failed: (error: string) => t('trace.preview_image_failed', { error }) ?? `image unavailable (${error})`,
    openFull: t('trace.preview_open_full') ?? 'open fully…',
  }

  return (
    <>
      <TracePreviewView
        request={request}
        loadImage={loadImage}
        labels={labels}
        highlightFragment={(content, path) => highlightCode(content, languageForFile(path))}
        onOpenImage={(src, title) => setViewer({ kind: 'image', src, title })}
        onOpenText={(text, title) => setViewer({ kind: 'text', src: text, title })}
      />
      {viewer && <MediaViewer payload={viewer} onClose={closeViewer} project={project} />}
    </>
  )
}

/** What an event row can preview inline. `trace-image` wins when the event
 *  carries persisted originals (all image tools on current kernels);
 *  `image` (workspace path) is the fallback for older view_image events;
 *  `file` covers write_file/edit_file content fragments. */
export type { TracePreviewRequest }

export default function TracePreview({ project, request }: { project: string; request: TracePreviewRequest }) {
  // Remount per request identity: object URLs and error states belong to one
  // path — иначе картинка прошлого вызова висит на новом.
  const key = request.kind === 'trace-image'
    ? `trace-image:${request.run}:${request.images[0]?.name ?? ''}`
    : `${request.kind}:${request.path}`
  return <TracePreviewInner key={key} project={project} request={request} />
}
