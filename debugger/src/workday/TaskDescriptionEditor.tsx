import { useRef, useState } from 'react'
import { MDXEditor, type MDXEditorMethods } from '@mdxeditor/editor'
import { artifactEditorPlugins } from '../ArtifactEditor'
import { useI18n } from '../i18n'
import { useTheme } from '../theme'

// The hero's description field: a quiet Notion-like markdown editor, not two
// stacked textareas. It is the artifact editor's engine with the toolbar
// stripped — markdown shortcuts (`` ` ``, «- », «> ») do the formatting —
// and the same full plugin set, so a description holding a table or a quote
// round-trips byte-honest. MDXEditor is uncontrolled: markdown flows in once
// per mount (the parent remounts via `key` on «Очистить»), edits flow out.

export default function TaskDescriptionEditor({ markdown, onChange, testId, ariaLabel }: {
  /** Initial description; later parent changes require a remount (key). */
  markdown: string
  onChange: (markdown: string) => void
  testId?: string
  ariaLabel?: string
}) {
  const { t } = useI18n()
  const [initial] = useState(markdown)
  const { resolved } = useTheme()
  const ref = useRef<MDXEditorMethods | null>(null)
  return (
    <div className="task-md-editor" data-testid={testId} aria-label={ariaLabel}>
      <MDXEditor
        ref={ref}
        className={resolved === 'light' ? 'light-theme' : 'dark-theme'}
        markdown={initial}
        onChange={onChange}
        placeholder={t('workday.form_description_ph')}
        plugins={artifactEditorPlugins(false)}
      />
    </div>
  )
}
