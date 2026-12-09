// PresentationView — тонкая обёртка веба над общим рендером Presentation
// Engine (@temporality/ui-core/presentation/view, эталон — веб): вся логика
// отображения Presentation IR (компоненты, диаграммы, деградации) живёт в
// пакете, здесь — Carbon-«кожа», инжектируемая слотами (PresentationSlots):
// Tag/InlineNotification, стек markdown/mermaid, разрешение картинок и
// скачивание файлов через kernel storage API. Реэкспорт держит прежние имена
// модуля для потребителей и тестов.

import { memo } from 'react'
import { InlineNotification, Tag } from '@carbon/react'
import HumanForm, { type FormSchema } from './HumanForm'
import Markdown from './Markdown'
import MermaidDiagram from './MermaidDiagram'
import { storageDownloadFile } from './kernelApi'
import { resolveImageSource, useResolvedImage } from './imageResolution'
import {
  MarkdownWithPresentations as CoreMarkdownWithPresentations,
  PresentationBlock as CorePresentationBlock,
  PresentationView as CorePresentationView,
  SlotsProvider,
  erMermaid,
  mindmapMermaid,
  sanitizeMindmapLabel,
  splitMarkdownBlocks,
  translitId,
  type MindNodeIR,
  type PresentationAction,
  type PresentationComponent,
  type PresentationDocument,
  type PresentationInteract,
  type PresentationSlots,
  type PresentationTagProps,
  type PresentationNotificationProps,
  type PresentationMarkdownProps,
  type PresentationMermaidProps,
  type PresentationImageProps,
  type PresentationFormProps,
} from '@temporality/ui-core/presentation/view'

// Re-exported so existing call sites (and tests) keep importing from here;
// the implementation is shared with Markdown.tsx via imageResolution.ts.
export { resolveImageSource, useResolvedImage }
export type { ResolvedImageRef } from './imageResolution'
export { splitMarkdownBlocks }
export {
  erMermaid,
  mindmapMermaid,
  sanitizeMindmapLabel,
  translitId,
}
export type {
  MindNodeIR,
  PresentationAction,
  PresentationComponent,
  PresentationDocument,
  PresentationInteract,
}

// ---------- Carbon-слоты (PresentationSlots) ───────────────────────────────

const TAG_COLORS: Record<string, string> = {
  neutral: 'gray',
  success: 'green',
  info: 'blue',
  warning: 'warm-gray',
  danger: 'red',
}

/** Carbon Tag: warm-gray для warning (эталонный оттенок веба), цвета
 *  вердиктов — из палитры тегов. */
function WebTag({ tone, children, className }: PresentationTagProps) {
  return <Tag size="sm" type={(tone === 'warning' ? 'warm-gray' : TAG_COLORS[tone]) as 'gray'} className={className}>{children}</Tag>
}

// Carbon InlineNotification: IR severity "danger" — Carbon "error",
// неизвестная severity — "info" (эталон веба).
const NOTIFICATION_KINDS: Record<string, 'info' | 'success' | 'warning' | 'error'> = {
  info: 'info',
  success: 'success',
  warning: 'warning',
  danger: 'error',
}

function WebNotification({ severity, title, subtitle, className }: PresentationNotificationProps) {
  const kind = NOTIFICATION_KINDS[severity] ?? 'info'
  return <InlineNotification kind={kind} title={title} subtitle={subtitle} lowContrast hideCloseButton className={className} />
}

function WebMarkdown({ content, project, onFile }: PresentationMarkdownProps) {
  return <Markdown content={content} project={project} onFile={onFile} />
}

function WebMermaid({ chart }: PresentationMermaidProps) {
  return <MermaidDiagram chart={chart} />
}

// In-app storage refs resolve through the authed blob fetch (useResolvedImage);
// until it settles — and after a failed one — nothing shows, the platform
// keeps the layout hole rather than a broken <img>.
function WebImage({ src, alt, project }: PresentationImageProps) {
  const resolved = useResolvedImage(src, project)
  return resolved ? <img src={resolved} alt={alt} loading="lazy" /> : null
}

function WebForm({ schema, disabled, submitLabel, onValidSubmit }: PresentationFormProps) {
  return <HumanForm schema={schema as FormSchema} disabled={disabled} submitLabel={submitLabel} onValidSubmit={onValidSubmit} />
}

// In-app files download through the storage API (fetch + object URL) so the
// auth header rides along.
function webDownloadFile(href: string, project?: string) {
  const ref = resolveImageSource(href, project)
  if (ref.storage) void storageDownloadFile(ref.storage.project, ref.storage.area, ref.storage.path).catch(() => {})
}

const WEB_SLOTS: PresentationSlots = {
  Tag: WebTag,
  Notification: WebNotification,
  Markdown: WebMarkdown,
  Mermaid: WebMermaid,
  Image: WebImage,
  Form: WebForm,
  downloadFile: webDownloadFile,
}

// ---------- компоненты веба ────────────────────────────────────────────────

// Один блок IR в Carbon-коже: обёртка над общим PresentationBlock с теми же
// пропсами (публичное имя модуля сохранено).
export function PresentationBlock({ component, onFile, onInteract, presentationID, project }: {
  component: PresentationComponent
  onFile?: (path: string) => void
  onInteract?: PresentationInteract
  presentationID?: string
  project?: string
}) {
  return (
    <SlotsProvider components={WEB_SLOTS}>
      <CorePresentationBlock component={component} onFile={onFile} onInteract={onInteract} presentationID={presentationID} project={project} />
    </SlotsProvider>
  )
}

// Memoized: the chat re-renders on every token delta, stream line and the
// 1Hz metrics ticker — without memo, EVERY bubble's presentation re-renders
// on each of those (the main source of the streaming bubble's jitter).
export const PresentationView = memo(function PresentationView({ document: doc, onFile, onInteract, project }: {
  document: unknown
  onFile?: (path: string) => void
  onInteract?: PresentationInteract
  project?: string
}) {
  return (
    <SlotsProvider components={WEB_SLOTS}>
      <CorePresentationView document={doc} onFile={onFile} onInteract={onInteract} project={project} />
    </SlotsProvider>
  )
})

export default PresentationView

// MarkdownWithPresentations renders artifact markdown: presentation fences
// become live PresentationView blocks (the same pattern mermaid fences use in
// Markdown.tsx), everything else goes through the sanitized Markdown
// component. A fence with invalid JSON stays visible as plain text rather
// than disappearing (docs/presentation-engine.md × docs/artifact-registry.md).
// With onFile + project set, workspace paths in the prose («Источник истины
// по содержанию: docs/spec.md») linkify and open the file preview — the same
// convention the chat answers and the trace responses use. Without a project
// the paths stay plain text: the workspace they live in is unknowable.
export function MarkdownWithPresentations({ content, project, onFile }: { content: string; project?: string; onFile?: (path: string) => void }) {
  return (
    <SlotsProvider components={WEB_SLOTS}>
      <CoreMarkdownWithPresentations content={content} project={project} onFile={onFile} />
    </SlotsProvider>
  )
}
