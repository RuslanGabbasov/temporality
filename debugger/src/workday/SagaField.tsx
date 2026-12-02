import { useCallback, useEffect, useMemo, useRef, useState, type KeyboardEvent } from 'react'
import { Link } from '@carbon/icons-react'
import { listSagas, type WorkSaga } from '../kernelApi'
import { useI18n } from '../i18n'
import { mutedStyle, tinyInputStyle } from './styles'

// SagaField (ТЗ §5.3 inline edit): a task's saga picked by TITLE. The saga id
// is a slug-hash («saga-intake-refactoring-4f2a9c») — nobody types that by
// hand, so the field is a combobox over the live sagas of the task's project
// (GET /v1/workspace/sagas, fetched lazily on focus and memoized per project).
// Typing filters by title / goal / id; a pick emits the saga_id. An unknown
// text is NOT written into saga_id — on blur the field falls back to the
// current saga (or empty), so a stray word cannot become a bogus link. The
// raw id stays accepted verbatim for the rare case it is meant.

const MAX_OPTIONS = 8

export default function SagaField({ value, project, onChange, style, testId }: {
  /** Current saga_id (or '' when unbound). */
  value: string
  /** The project whose sagas are offered; empty = no list. */
  project: string
  onChange: (sagaID: string) => void
  style?: React.CSSProperties
  testId?: string
}) {
  const { t } = useI18n()
  const [sagas, setSagas] = useState<WorkSaga[]>([])
  const [loadedFor, setLoadedFor] = useState('')
  const [open, setOpen] = useState(false)
  const [text, setText] = useState('')
  // -1 = nothing highlighted; the first ArrowDown highlights the first option.
  const [active, setActive] = useState(-1)
  const wrapRef = useRef<HTMLSpanElement>(null)

  const byID = useMemo(() => new Map(sagas.map((s) => [s.saga_id, s])), [sagas])
  const current = value ? byID.get(value) : undefined

  // The text mirrors the current saga (title when known, raw id otherwise)
  // until the user starts typing.
  useEffect(() => {
    setText(current?.title ?? value ?? '')
  }, [value, current?.title])

  const load = useCallback(() => {
    if (!project || loadedFor === project) return
    listSagas(project)
      .then((page) => { setSagas(page.sagas ?? []); setLoadedFor(project) })
      .catch(() => { setLoadedFor(project) })
  }, [project, loadedFor])

  useEffect(() => {
    if (open) load()
  }, [open, load])

  // Close on an outside click (the dropdown is a child of the wrapper).
  useEffect(() => {
    if (!open) return
    const onDown = (e: MouseEvent) => {
      if (!wrapRef.current?.contains(e.target as Node)) setOpen(false)
    }
    document.addEventListener('mousedown', onDown)
    return () => document.removeEventListener('mousedown', onDown)
  }, [open])

  const query = text.trim().toLowerCase()
  const options = useMemo(() => {
    if (!query) return sagas.slice(0, MAX_OPTIONS)
    const q = query
    return sagas
      .filter((s) => s.title.toLowerCase().includes(q) || (s.goal ?? '').toLowerCase().includes(q) || s.saga_id.toLowerCase().includes(q))
      .slice(0, MAX_OPTIONS)
  }, [sagas, query])

  const pick = (saga: WorkSaga) => {
    setText(saga.title)
    setOpen(false)
    onChange(saga.saga_id)
    // Focus stays in the field (the option's mousedown is prevented); a
    // programmatic focus() here would re-open the list through onFocus.
  }

  const commitText = () => {
    setOpen(false)
    const raw = text.trim()
    if (!raw) { onChange(''); return }
    if (raw === value) return
    // Verbatim id or unique title match — accept; anything else is a word the
    // user has not finished choosing, keep the binding as it was.
    const byId = byID.get(raw)
    if (byId) { setText(byId.title); onChange(raw); return }
    const hit = sagas.find((s) => s.title.toLowerCase() === raw.toLowerCase())
    if (hit) { onChange(hit.saga_id); setText(hit.title); return }
    setText(current?.title ?? value ?? '')
  }

  const onKeyDown = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'ArrowDown') { e.preventDefault(); setOpen(true); setActive((i) => Math.min(i + 1, options.length - 1)); return }
    if (e.key === 'ArrowUp') { e.preventDefault(); setActive((i) => Math.max(i - 1, -1)); return }
    if (e.key === 'Escape') { setOpen(false); setText(current?.title ?? value ?? ''); return }
    if (e.key === 'Enter') {
      if (open && active >= 0 && options[active]) { e.preventDefault(); pick(options[active]); return }
      commitText()
    }
  }

  const showList = open && project !== ''
  const empty = project === ''

  return (
    <span ref={wrapRef} style={{ position: 'relative', display: 'inline-flex', alignItems: 'center', gap: '0.3rem', minWidth: 0, ...style }}>
      <Link size={12} style={{ color: 'var(--tm-text-3)', flexShrink: 0 }} />
      <input
        type="text"
        data-testid={testId}
        value={text}
        spellCheck={false}
        autoComplete="off"
        role="combobox"
        aria-expanded={showList}
        aria-autocomplete="list"
        placeholder={empty ? t('workday.saga_pick_project_first') : t('workday.saga_ph')}
        title={current?.saga_id ?? value}
        onFocus={() => { if (!empty) setOpen(true) }}
        onChange={(e) => { setText(e.target.value); setActive(0); setOpen(true) }}
        onBlur={commitText}
        onKeyDown={onKeyDown}
        style={{ ...tinyInputStyle, width: '100%', minWidth: '7rem', ...(value && !current ? { color: 'var(--tm-text-3)' } : {}) }}
      />
      {showList && (
        <div
          role="listbox"
          data-testid={testId ? `${testId}-options` : 'saga-options'}
          onMouseDown={(e) => e.preventDefault()}
          style={{
            position: 'absolute', top: 'calc(100% + 2px)', left: 0, zIndex: 50, minWidth: '14rem', maxWidth: '22rem',
            border: '1px solid var(--tm-border)', borderRadius: 6, background: 'var(--tm-surface)',
            boxShadow: '0 8px 24px rgba(0,0,0,0.28)', padding: '0.2rem', fontSize: '0.78rem',
          }}
        >
          {options.length === 0 && (
            <div style={{ ...mutedStyle, padding: '0.25rem 0.4rem' }}>
              {sagas.length === 0 ? t('workday.saga_empty') : t('workday.saga_no_match')}
            </div>
          )}
          {options.map((s, i) => (
            <button
              key={s.saga_id}
              type="button"
              role="option"
              aria-selected={s.saga_id === value}
              data-testid={testId ? `${testId}-option` : 'saga-option'}
              onMouseEnter={() => setActive(i)}
              onClick={() => pick(s)}
              style={{
                display: 'flex', alignItems: 'baseline', gap: '0.4rem', width: '100%', textAlign: 'left',
                padding: '0.22rem 0.4rem', border: 'none', borderRadius: 4,
                background: i === active ? 'var(--tm-raised)' : 'transparent',
                color: 'var(--tm-text)', cursor: 'pointer', fontSize: '0.78rem',
              }}
            >
              <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{s.title}</span>
              {s.goal && <span style={{ ...mutedStyle, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', flexShrink: 1 }}>· {s.goal}</span>}
              {s.saga_id === value && <span style={{ ...mutedStyle, marginLeft: 'auto', flexShrink: 0 }}>✓</span>}
            </button>
          ))}
        </div>
      )}
    </span>
  )
}
