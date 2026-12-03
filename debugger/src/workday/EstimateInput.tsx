import { useEffect, useMemo, useState } from 'react'
import { useI18n } from '../i18n'
import { formatEstimate, parseEstimate, suggestEstimates } from './estimate'
import { formatHM } from './helpers'
import { mutedStyle, tinyInputStyle } from './styles'

// EstimateInput reads what a human types — «90», «90м», «1ч 30м», «1:30» —
// instead of a spinner nobody will click (the «стрелочки» complaint). The
// stored value stays minutes; while typing, the parse commits live and a
// quiet «≈ 1:30» shows how the field understood it. On focus a short
// suggestion list offers the typed value plus the common durations — one
// click commits either.

export default function EstimateInput({ minutes, onChangeMinutes, testId, ariaLabel }: {
  /** The stored value in minutes (0 = unset). */
  minutes: number
  onChangeMinutes: (minutes: number) => void
  testId?: string
  ariaLabel?: string
}) {
  const { t } = useI18n()
  const [text, setText] = useState(() => formatEstimate(minutes))
  const [focused, setFocused] = useState(false)
  const parsed = useMemo(() => parseEstimate(text), [text])
  const invalid = text.trim() !== '' && parsed == null

  // Follow the parent's value when it changes elsewhere (a suggestion chip
  // dropped, «Очистить») — but never fight what the user is typing: the text
  // is only reset when it no longer parses to the current value.
  useEffect(() => {
    setText((current) => (parseEstimate(current) === minutes ? current : formatEstimate(minutes)))
  }, [minutes])

  const commit = (value: number) => {
    setText(formatEstimate(value))
    onChangeMinutes(value)
  }

  const suggestions = focused ? suggestEstimates(text) : []

  return (
    <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.35rem', position: 'relative' }}>
      <input
        type="text"
        data-testid={testId}
        data-invalid={invalid || undefined}
        aria-label={ariaLabel}
        aria-invalid={invalid || undefined}
        value={text}
        placeholder={t('workday.form_estimate_ph')}
        onChange={(e) => {
          const next = e.target.value
          setText(next)
          const p = parseEstimate(next)
          if (p == null && next.trim() !== '') return
          onChangeMinutes(p ?? 0)
        }}
        onFocus={() => setFocused(true)}
        onBlur={() => {
          setFocused(false)
          setText(formatEstimate(minutes))
        }}
        onKeyDown={(e) => { if (e.key === 'Enter') e.currentTarget.blur() }}
        spellCheck={false}
        autoComplete="off"
        style={{ ...tinyInputStyle, width: '6rem', ...(invalid ? { borderColor: 'var(--tm-danger)' } : {}) }}
      />
      {minutes > 0 && <span style={{ ...mutedStyle, whiteSpace: 'nowrap' }}>≈ {formatHM(minutes)}</span>}
      {suggestions.length > 0 && (
        <span
          role="listbox"
          aria-label={t('workday.detail_estimate')}
          style={{
            position: 'absolute', top: '100%', left: 0, zIndex: 900, marginTop: '0.2rem',
            minWidth: '7.5rem', padding: '0.25rem', border: '1px solid var(--tm-border)', borderRadius: 8,
            background: 'var(--tm-surface)', boxShadow: '0 8px 24px rgba(0,0,0,0.28)', fontSize: '0.78rem',
            display: 'flex', flexDirection: 'column',
          }}
        >
          {suggestions.map((s) => (
            <button
              key={s}
              type="button"
              role="option"
              aria-selected={s === minutes}
              // preventDefault keeps the input focused — the list must not
              // steal the click's blur before the pick commits.
              onMouseDown={(e) => e.preventDefault()}
              onClick={() => commit(s)}
              style={{
                display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: '0.5rem',
                width: '100%', padding: '0.22rem 0.45rem', border: 'none', borderRadius: 6, textAlign: 'left',
                background: s === minutes ? 'var(--tm-elevated)' : 'transparent',
                color: 'var(--tm-text)', cursor: 'pointer', fontSize: '0.78rem',
              }}
            >
              <span>{formatEstimate(s)}</span>
              <span style={mutedStyle}>{formatHM(s)}</span>
            </button>
          ))}
        </span>
      )}
    </span>
  )
}
