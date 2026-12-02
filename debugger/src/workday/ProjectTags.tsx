import { useCallback, useState } from 'react'
import { Add, Close } from '@carbon/icons-react'
import { updateWorkProject, type WorkProject } from '../kernelApi'
import { useT } from '../i18n'
import { linkStyle, mutedStyle, tinyInputStyle } from './styles'

// Метки проектов (ТЗ §7.1): a compact tag chip row + editor next to the
// project filter — projects share the artifact tag vocabulary (normalized on
// write by the backend). «+» appends, «✕» removes; every change PATCHes the
// project immediately.

export default function ProjectTags({ project, onSaved }: {
  project: WorkProject
  onSaved?: (project: WorkProject) => void
}) {
  const t = useT()
  const [draft, setDraft] = useState('')
  const [busy, setBusy] = useState(false)
  const tags = project.tags ?? []

  const save = useCallback(async (next: string[]) => {
    setBusy(true)
    try {
      const { project: updated } = await updateWorkProject(project.id, { tags: next })
      onSaved?.(updated)
      setDraft('')
    } catch {
      // Keep the draft; the chip set is unchanged on failure.
    } finally {
      setBusy(false)
    }
  }, [project.id, onSaved])

  return (
    <div data-testid="project-tags" style={{ display: 'inline-flex', alignItems: 'center', gap: '0.3rem', flexWrap: 'wrap' }}>
      {tags.map((tag) => (
        <span key={tag} style={{ display: 'inline-flex', alignItems: 'center', gap: '0.2rem', fontSize: '0.66rem', color: 'var(--tm-text-3)', border: '1px solid var(--tm-border)', borderRadius: 999, padding: '0.02rem 0.45rem' }}>
          #{tag}
          <button
            type="button"
            aria-label={t('workday.tags_remove')}
            title={t('workday.tags_remove')}
            disabled={busy}
            onClick={() => void save(tags.filter((x) => x !== tag))}
            style={{ background: 'none', border: 0, cursor: 'pointer', color: 'inherit', padding: 0, lineHeight: 1, fontSize: '0.72rem' }}
          >
            <Close size={10} />
          </button>
        </span>
      ))}
      <input
        value={draft}
        onChange={(e) => setDraft(e.target.value)}
        onKeyDown={(e) => {
          if (e.key === 'Enter' && draft.trim()) void save([...tags, draft.trim()])
        }}
        placeholder={t('workday.tags_add')}
        aria-label={t('workday.tags_add')}
        style={{ ...tinyInputStyle, width: '6.5rem' }}
      />
      <button
        type="button"
        disabled={busy || !draft.trim()}
        title={t('workday.tags_add')}
        onClick={() => void save([...tags, draft.trim()])}
        style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', color: 'var(--tm-text-2)' }}
      >
        <Add size={12} />
      </button>
      {busy && <span className="spinner spinner-sm" />}
      {tags.length === 0 && !draft && <span style={mutedStyle}>{t('workday.tags_none')}</span>}
    </div>
  )
}
