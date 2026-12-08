import { useEffect, useRef } from 'react'
import {
  MDXEditor,
  type MDXEditorMethods,
} from '@mdxeditor/editor'
import '@mdxeditor/editor/style.css'
import { useTheme } from './theme'

// Набор плагинов общий для web и desktop (packages/ui-core/src/editor.tsx):
// он же покрыт тестом mdxroundtrip. Реэкспорт держит прежние имена модуля
// для потребителей и тестов.
export { artifactEditorPlugins } from '@temporality/ui-core/editor'
import { artifactEditorPlugins } from '@temporality/ui-core/editor'

/** The artifact document editor: a full-pane WYSIWYG over the raw markdown
 *  (docs/artifact-lifecycle.md — the body is a version's payload and stays
 *  byte-honest markdown). Round-trip fidelity is the hard requirement —
 *  skills and agents read the stored text — so the editor is markdown-native
 *  (MDXEditor), code fences (```presentation / ```mermaid / any language)
 *  stay verbatim CodeMirror blocks, and the markdown source view is one
 *  toggle away for anything exotic. */
export function ArtifactEditor({ markdown, onChange, onReady, readOnly }: {
  markdown: string
  onChange: (value: string) => void
  onReady?: (methods: { getMarkdown: () => string }) => void
  readOnly?: boolean
}) {
  const ref = useRef<MDXEditorMethods | null>(null)
  // MDXEditor's palette is driven by its theme class: the scales (slate/blue/
  // amber/…) flip between the light :root values and the .dark-theme values.
  // It must follow the APP theme, not a hardcoded dark — a hardcoded dark
 //  left half the control invisible on the light theme.
  const { resolved } = useTheme()
  // The editor is uncontrolled: markdown flows in once per mount (a key on
  // the parent side remounts it per version switch), edits flow out.
  useEffect(() => { if (onReady && ref.current) onReady({ getMarkdown: () => ref.current!.getMarkdown() }) }, [onReady])
  return (
    <div className="artifact-editor">
      <MDXEditor
        ref={ref}
        className={resolved === 'light' ? 'light-theme' : 'dark-theme'}
        markdown={markdown}
        onChange={onChange}
        readOnly={readOnly}
        plugins={artifactEditorPlugins()}
      />
    </div>
  )
}
