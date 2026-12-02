import { useCallback, useEffect, useId, useMemo, useRef, useState, type CSSProperties, type ChangeEvent, type KeyboardEvent } from 'react'
import { Calendar } from '@carbon/icons-react'
import { useI18n } from '../i18n'
import { todayKey } from './helpers'
import { describeDay, parseNaturalDate } from './smartInput'
import { iconButtonStyle, tinyInputStyle } from './styles'

// DateInput: a locale-aware replacement for <input type="date"> /
// <input type="datetime-local">. The native controls render in the BROWSER's
// locale (mm/dd/yyyy on an English Chrome under a Russian UI) and offer no
// way to follow the app's i18n locale — so the field the user types in is a
// plain text input whose format follows `locale`:
//   ru  «ДД.ММ.ГГГГ»   en  «DD/MM/YYYY»   (ISO «YYYY-MM-DD» is accepted too)
// Natural words («завтра», «friday», «через 3 дня») parse through the same
// smartInput parser the composer uses. Whatever the user typed, a preview
// («пт, 5 дек») shows how the field understood it.
//
// The picker is still the browser's own calendar: the calendar-icon button
// calls showPicker() on a visually hidden native input of the matching type,
// so the popup is the platform one (and its own locale), while the text the
// field shows after a pick stays in the app's locale.
//
// The value contract is unchanged: a date is «YYYY-MM-DD», with `withTime`
// «YYYY-MM-DDTHH:MM» — exactly what datetime-local produced, so the callers
// keep the app's UTC clock contract.

const DAY_RE = /^(\d{4})-(\d{1,2})-(\d{1,2})$/
const NUM_RE = /^(\d{1,2})[./-](\d{1,2})(?:[./-](\d{2}|\d{4}))?$/
const TIME_RE = /[T ](\d{1,2}):(\d{2})$/

export const DATE_PLACEHOLDER: Record<'ru' | 'en', string> = { ru: 'ДД.ММ.ГГГГ', en: 'DD/MM/YYYY' }
export const DATETIME_PLACEHOLDER: Record<'ru' | 'en', string> = { ru: 'ДД.ММ.ГГГГ ЧЧ:ММ', en: 'DD/MM/YYYY HH:MM' }

const pad = (n: number) => String(n).padStart(2, '0')

function validDay(year: number, month: number, day: number): boolean {
  const d = new Date(Date.UTC(year, month - 1, day))
  return !Number.isNaN(d.getTime()) && d.getUTCFullYear() === year && d.getUTCMonth() === month - 1 && d.getUTCDate() === day
}

/** Canonical day key «YYYY-MM-DD» or null. */
function canonicalDay(year: number, month: number, day: number): string | null {
  return validDay(year, month, day) ? `${year}-${pad(month)}-${pad(day)}` : null
}

/** Strict numeric parse in the locale's convention. ru is day-first; en is
 *  month-first but a first number > 12 is read as the day anyway (the user
 *  means the 25th, not the 25th month). */
function parseNumericDay(text: string, locale: 'ru' | 'en'): string | null {
  const m = NUM_RE.exec(text)
  if (!m) return null
  const a = Number(m[1]), b = Number(m[2])
  const year = m[3]
    ? (m[3].length === 2 ? 2000 + Number(m[3]) : Number(m[3]))
    : new Date(`${todayKey()}T00:00:00Z`).getUTCFullYear()
  const dayFirst = locale === 'ru' || a > 12
  const day = dayFirst ? a : b
  const month = dayFirst ? b : a
  return canonicalDay(year, month, day)
}

export interface ParsedDate {
  /** «YYYY-MM-DD» or null when the text is not a date. */
  day: string | null
  /** «HH:MM» when the text carries a clock (only with `withTime`). */
  time: string | null
}

/** Parse typed text into a canonical day (+ optional clock). Pure — unit-tested. */
export function parseDateInput(text: string, locale: 'ru' | 'en', withTime: boolean): ParsedDate {
  const trimmed = text.trim()
  if (!trimmed) return { day: null, time: null }
  let body = trimmed
  let time: string | null = null
  if (withTime) {
    const tm = TIME_RE.exec(trimmed)
    if (tm) {
      const h = Number(tm[1]), min = Number(tm[2])
      if (h > 23 || min > 59) return { day: null, time: null }
      time = `${pad(h)}:${pad(min)}`
      body = trimmed.slice(0, trimmed.length - tm[0].length).trim()
    }
  }
  // ISO first — unambiguous, accepted in either locale.
  const iso = DAY_RE.exec(body)
  if (iso) return { day: canonicalDay(Number(iso[1]), Number(iso[2]), Number(iso[3])), time }
  const numeric = parseNumericDay(body, locale)
  if (numeric) return { day: numeric, time }
  // Words only: «завтра», «friday», «через 3 дня». A numeric text that did
  // not parse above is a wrong date (32.13), not a word — the natural parser
  // is lenient about day overflow and would turn it into next year's date.
  if (!withTime && !/\d/.test(body)) {
    const guess = parseNaturalDate(body, todayKey())
    if (guess) return { day: guess.day, time }
  }
  return { day: null, time: null }
}

/** The canonical control value for a parsed result. */
export function formatDateInputValue(parsed: ParsedDate, withTime: boolean): string {
  if (!parsed.day) return ''
  return withTime ? `${parsed.day}T${parsed.time ?? '00:00'}` : parsed.day
}

/** Text for the field from a canonical value (what the user sees initially). */
export function dateInputText(value: string, locale: 'ru' | 'en', withTime: boolean): string {
  if (!value) return ''
  const m = DAY_RE.exec(value.slice(0, 10))
  if (!m) return value
  const date = locale === 'ru' ? `${m[3]}.${m[2]}.${m[1]}` : `${m[3]}/${m[2]}/${m[1]}`
  const time = withTime && value.length >= 16 ? value.slice(11, 16) : ''
  return time ? `${date} ${time}` : date
}

/** Keeps the native picker input «rendered» (showPicker() refuses a
 *  display:none element) while taking no room and catching no clicks. */
const hiddenNativeStyle: CSSProperties = {
  position: 'absolute', width: 1, height: 1, opacity: 0, padding: 0, margin: 0,
  border: 0, overflow: 'hidden', pointerEvents: 'none',
}

export default function DateInput({ value, onChange, onCommit, withTime = false, disabled, style, testId, ariaLabel, autoFocus }: {
  /** Canonical value: «YYYY-MM-DD» or «YYYY-MM-DDTHH:MM». */
  value: string
  /** Fires with the canonical value as soon as the text parses (or is empty) —
   *  for controlled drafts. Omit it and use `onCommit` for a one-shot edit. */
  onChange?: (value: string) => void
  /** Enter / Tab / blur with a valid value (closes a popover, applies a patch). */
  onCommit?: (value: string) => void
  withTime?: boolean
  disabled?: boolean
  style?: CSSProperties
  testId?: string
  ariaLabel?: string
  autoFocus?: boolean
}) {
  const { locale, t } = useI18n()
  const lang: 'ru' | 'en' = locale === 'ru' ? 'ru' : 'en'
  const [text, setText] = useState(() => dateInputText(value, lang, withTime))
  const [touched, setTouched] = useState(false)
  const previewId = useId()
  const nativeRef = useRef<HTMLInputElement>(null)

  const parsed = useMemo(() => parseDateInput(text, lang, withTime), [text, lang, withTime])
  const canonical = formatDateInputValue(parsed, withTime)
  const invalid = touched && text.trim() !== '' && !parsed.day

  // Follow the parent's value when it changes elsewhere (another field saved,
  // «+1 неделя», a deep link) — but never override what the user is typing:
  // the text is only reset when it no longer represents the current value.
  useEffect(() => {
    setText((current) => {
      const currentParsed = parseDateInput(current, lang, withTime)
      return formatDateInputValue(currentParsed, withTime) === value ? current : dateInputText(value, lang, withTime)
    })
  }, [value, lang, withTime])

  const apply = useCallback((next: string) => {
    setText(next)
    const p = parseDateInput(next, lang, withTime)
    if ((next.trim() === '' || p.day)) onChange?.(formatDateInputValue(p, withTime))
  }, [lang, withTime, onChange])

  const onKeyDown = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key !== 'Enter' && e.key !== 'Tab') return
    setTouched(true)
    if (parsed.day || text.trim() === '') onCommit?.(canonical)
  }

  // The platform calendar popup. showPicker() needs a user gesture and a
  // rendered input; where it is missing (older browsers, jsdom) focusing the
  // native input is the fallback — browsers without showPicker open their
  // picker on focus/click.
  const openPicker = () => {
    const native = nativeRef.current
    if (!native || disabled) return
    const picker = (native as HTMLInputElement & { showPicker?: () => void }).showPicker
    if (typeof picker === 'function') {
      try {
        picker.call(native)
        return
      } catch {
        // NotAllowedError / SecurityError — fall through to focus.
      }
    }
    native.focus()
    native.click?.()
  }

  // A pick in the native popup arrives as the native value (already the
  // canonical form); it is shown in the app's locale and committed at once —
  // the user chose a complete date, there is nothing left to type.
  const onNativeChange = (e: ChangeEvent<HTMLInputElement>) => {
    const next = e.target.value
    setText(dateInputText(next, lang, withTime))
    setTouched(false)
    onChange?.(next)
    onCommit?.(next)
  }

  return (
    <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.3rem', minWidth: 0, position: 'relative', ...style }}>
      <input
        type="text"
        data-testid={testId}
        data-invalid={invalid || undefined}
        aria-label={ariaLabel}
        aria-describedby={parsed.day ? previewId : undefined}
        aria-invalid={invalid || undefined}
        autoFocus={autoFocus}
        disabled={disabled}
        value={text}
        placeholder={withTime ? DATETIME_PLACEHOLDER[lang] : DATE_PLACEHOLDER[lang]}
        onChange={(e) => { setTouched(false); apply(e.target.value) }}
        onBlur={() => { setTouched(true); if (parsed.day || text.trim() === '') onCommit?.(canonical) }}
        onKeyDown={onKeyDown}
        spellCheck={false}
        autoComplete="off"
        style={{ ...tinyInputStyle, width: withTime ? '9.5rem' : '7.2rem', ...(invalid ? { borderColor: 'var(--tm-danger)' } : {}) }}
      />
      <button
        type="button"
        data-testid={testId ? `${testId}-picker` : undefined}
        disabled={disabled}
        onClick={openPicker}
        onMouseDown={(e) => e.preventDefault()}
        title={t('workday.date_pick')}
        aria-label={t('workday.date_pick')}
        style={iconButtonStyle}
      >
        <Calendar size={12} style={{ color: 'var(--tm-text-3)', display: 'block' }} />
      </button>
      {/* The platform picker's own input: rendered (showPicker() refuses a
          display:none element) but invisible, unfocusable by Tab and outside
          the tab order. Last in the DOM so «the input» is the text field. */}
      <input
        type={withTime ? 'datetime-local' : 'date'}
        ref={nativeRef}
        tabIndex={-1}
        aria-hidden="true"
        disabled={disabled}
        value={canonical}
        onChange={onNativeChange}
        style={hiddenNativeStyle}
      />
      {parsed.day && (
        <span id={previewId} title={canonical} style={{ color: 'var(--tm-text-3)', fontSize: '0.72rem', whiteSpace: 'nowrap' }}>
          {describeDay(parsed.day, todayKey(), locale)}
          {parsed.time ? ` ${parsed.time}` : ''}
        </span>
      )}
    </span>
  )
}
