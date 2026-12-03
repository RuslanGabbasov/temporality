import { useEffect, useMemo, useRef, useState, type KeyboardEvent } from 'react'
import { UserFollow } from '@carbon/icons-react'
import { useI18n } from '../i18n'
import { mutedStyle, tinyInputStyle } from './styles'

// UserSuggestField: a person picked by NAME. A native <select> listing the
// whole directory does not scale to a real org and cannot be searched, so the
// field is a combobox over the already-loaded users (the form fetches them
// once): typing filters by name or id, keyboard navigates, a pick emits the
// user_id. An unknown text is NOT accepted as a pick — the submit stays
// disabled until a suggestion is chosen, so the sent id is always an explicit
// choice (same contract as the delegation dialog's user picker).

const MAX_OPTIONS = 8

export interface UserOption {
  id: string
  name: string
}

export default function UserSuggestField({ users, value, onChange, placeholder, style, testId, excludeIDs = [] }: {
  users: UserOption[]
  /** Currently picked user_id ('' = nothing picked). */
  value: string
  onChange: (userID: string) => void
  placeholder?: string
  style?: React.CSSProperties
  testId?: string
  /** Already-added participants: hidden from the list so they are not added twice. */
  excludeIDs?: string[]
}) {
  const { t } = useI18n()
  const [open, setOpen] = useState(false)
  const [text, setText] = useState('')
  // -1 = nothing highlighted; the first ArrowDown highlights the first option.
  const [active, setActive] = useState(-1)
  const wrapRef = useRef<HTMLSpanElement>(null)

  const byID = useMemo(() => new Map(users.map((u) => [u.id, u])), [users])
  const current = value ? byID.get(value) : undefined

  // The text mirrors the picked name until the user starts typing. A pick
  // CLEARS the field; the effect below restores the name only if the form
  // keeps the pick as its value. An «add» row (value stays '') — the task's
  // participant table — comes out empty and still focused, ready for the next
  // person. (Without the clear the text would stick: the deps don't change
  // when value is '' both before and after the pick.)
  useEffect(() => {
    setText(current?.name ?? '')
  }, [value, current?.name])

  const excluded = useMemo(() => new Set(excludeIDs), [excludeIDs])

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
    const pool = users.filter((u) => !excluded.has(u.id))
    if (!query) return pool.slice(0, MAX_OPTIONS)
    const q = query
    return pool
      .filter((u) => (u.name || u.id).toLowerCase().includes(q) || u.id.toLowerCase().includes(q))
      .slice(0, MAX_OPTIONS)
  }, [users, excluded, query])

  const pick = (u: UserOption) => {
    // Re-picking the current value changes nothing upstream, so the deps stay
    // put and the effect cannot restore the name — keep it here instead.
    setText(u.id === value ? (u.name || u.id) : '')
    setOpen(false)
    onChange(u.id)
  }

  const commitText = () => {
    setOpen(false)
    const raw = text.trim()
    if (!raw) { if (value) onChange(''); return }
    if (current && (current.name === raw || current.id === raw)) return
    // Accept an exact name / id match typed in full; anything else is a word
    // the user has not finished choosing — drop it rather than guess a person.
    const hit = users.find((u) => u.id === raw || (u.name || u.id).toLowerCase() === raw.toLowerCase())
    if (hit) { setText(hit.id === value ? (hit.name || hit.id) : ''); onChange(hit.id); return }
    setText(current?.name ?? '')
    if (value) onChange('')
  }

  const onKeyDown = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'ArrowDown') { e.preventDefault(); setOpen(true); setActive((i) => Math.min(i + 1, options.length - 1)); return }
    if (e.key === 'ArrowUp') { e.preventDefault(); setActive((i) => Math.max(i - 1, -1)); return }
    if (e.key === 'Escape') { setOpen(false); setText(current?.name ?? ''); return }
    if (e.key === 'Enter') {
      if (open && active >= 0 && options[active]) { e.preventDefault(); pick(options[active]); return }
      commitText()
    }
  }

  const showList = open

  return (
    <span ref={wrapRef} style={{ position: 'relative', display: 'inline-flex', alignItems: 'center', gap: '0.3rem', minWidth: 0, flex: 1, ...style }}>
      <UserFollow size={12} style={{ color: 'var(--tm-text-3)', flexShrink: 0 }} />
      <input
        type="text"
        data-testid={testId}
        value={text}
        spellCheck={false}
        autoComplete="off"
        role="combobox"
        aria-expanded={showList}
        aria-autocomplete="list"
        placeholder={placeholder ?? t('workday.detail_user_pick')}
        title={current?.id ?? value}
        onFocus={() => setOpen(true)}
        onChange={(e) => { setText(e.target.value); setActive(0); setOpen(true) }}
        onBlur={commitText}
        onKeyDown={onKeyDown}
        style={{ ...tinyInputStyle, width: '100%', minWidth: '7rem' }}
      />
      {showList && (
        <div
          role="listbox"
          data-testid={testId ? `${testId}-options` : 'user-options'}
          onMouseDown={(e) => e.preventDefault()}
          style={{
            position: 'absolute', top: 'calc(100% + 2px)', left: 0, zIndex: 50, minWidth: '14rem', maxWidth: '22rem',
            border: '1px solid var(--tm-border)', borderRadius: 6, background: 'var(--tm-surface)',
            boxShadow: '0 8px 24px rgba(0,0,0,0.28)', padding: '0.2rem', fontSize: '0.78rem',
          }}
        >
          {options.length === 0 && (
            <div style={{ ...mutedStyle, padding: '0.25rem 0.4rem' }}>
              {users.length === 0 ? t('workday.delegate_user_no_match') : t('workday.participant_no_match')}
            </div>
          )}
          {options.map((u, i) => (
            <button
              key={u.id}
              type="button"
              role="option"
              aria-selected={u.id === value}
              data-testid={testId ? `${testId}-option` : 'user-option'}
              onMouseEnter={() => setActive(i)}
              onClick={() => pick(u)}
              style={{
                display: 'flex', alignItems: 'baseline', gap: '0.4rem', width: '100%', textAlign: 'left',
                padding: '0.22rem 0.4rem', border: 'none', borderRadius: 4,
                background: i === active ? 'var(--tm-raised)' : 'transparent',
                color: 'var(--tm-text)', cursor: 'pointer', fontSize: '0.78rem',
              }}
            >
              <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{u.name || u.id}</span>
              <span style={{ ...mutedStyle, marginLeft: 'auto', fontFamily: 'monospace', fontSize: '0.68rem', flexShrink: 0 }}>{u.id}</span>
            </button>
          ))}
        </div>
      )}
    </span>
  )
}
