import { useMemo, useState } from 'react'
import { Calendar, ChevronLeft, ChevronRight } from '@carbon/icons-react'
import { useI18n } from '../i18n'
import { todayKey } from './helpers'
import Popover from './Popover'
import { dayLabel, monthLabel, monthMatrix, rangeLabel, shiftMonth, weekdayLabels } from './rangeCalendar'
import { iconButtonStyle, linkStyle, mutedStyle, tinyInputStyle } from './styles'

// RangePicker replaces the two side-by-side datetime fields («жуть какая-то
// из двух датапикеров»): one trigger chip shows the picked range, the panel
// is a month grid where the first click sets the start, the second completes
// the range (an earlier click swaps), hover previews the span while the end
// is open. Times stay as two small HH:MM fields — the calendar picks days,
// the clock is typed. The value contract is unchanged: «YYYY-MM-DDTHH:MM»,
// so the timeline's UTC clock math keeps working.

const TIME_RE = /^([01]?\d|2[0-3]):[0-5]\d$/
const DEFAULT_START_TIME = '09:00'
const DEFAULT_END_TIME = '10:00'

export default function RangePicker({ start, end, onChange, testId, ariaLabel }: {
  /** «YYYY-MM-DDTHH:MM» or '' — the draft's scheduled contract. */
  start: string
  end: string
  onChange: (start: string, end: string) => void
  testId?: string
  ariaLabel?: string
}) {
  const { t, locale } = useI18n()
  const lang: 'ru' | 'en' = locale === 'ru' ? 'ru' : 'en'
  const today = useMemo(() => todayKey(), [])
  const [view, setView] = useState(() => {
    const from = start || today
    const initial = shiftMonth(Number(from.slice(0, 4)), Number(from.slice(5, 7)), 0)
    return initial
  })
  const [hover, setHover] = useState<string | null>(null)

  const cells = useMemo(() => monthMatrix(view.year, view.month), [view])
  const weekdays = useMemo(() => weekdayLabels(lang), [lang])
  const startDay = start.slice(0, 10)
  const endDay = end ? end.slice(0, 10) : ''
  // While the end is open, the hovered day previews the span.
  const effEnd = endDay || (startDay && hover && hover >= startDay ? hover : '')
  const chip = rangeLabel(start, end, lang)
  const startTime = start.slice(11, 16)
  const endTime = end.slice(11, 16)

  const pickDay = (day: string) => {
    if (!startDay || endDay) {
      // Nothing picked yet, or the range is complete — start a new one.
      onChange(`${day}T${DEFAULT_START_TIME}`, '')
    } else if (day < startDay) {
      // An earlier day swaps in as the start; the old start (with its clock)
      // becomes the end, so a picked time survives.
      onChange(`${day}T${DEFAULT_START_TIME}`, start)
    } else {
      onChange(start, `${day}T${DEFAULT_END_TIME}`)
    }
    setHover(null)
  }

  const setTime = (which: 'start' | 'end', time: string) => {
    if (!TIME_RE.test(time)) return
    if (which === 'start' && startDay) onChange(`${startDay}T${time}`, end)
    if (which === 'end' && endDay) onChange(start, `${endDay}T${time}`)
  }

  return (
    <Popover
      testId={testId ? `${testId}-panel` : undefined}
      trigger={(props) => (
        <button
          {...props}
          type="button"
          data-testid={testId}
          aria-label={ariaLabel}
          style={{
            display: 'inline-flex', alignItems: 'center', gap: '0.4rem', cursor: 'pointer',
            border: '1px solid var(--tm-border)', borderRadius: 6, background: 'var(--tm-raised)',
            padding: '0.18rem 0.5rem', fontSize: '0.8rem', color: chip ? 'var(--tm-text)' : 'var(--tm-text-3)',
          }}
        >
          <Calendar size={13} style={{ color: 'var(--tm-text-3)', flexShrink: 0 }} />
          <span style={chip ? { whiteSpace: 'nowrap' } : undefined}>{chip || t('workday.form_range_ph')}</span>
        </button>
      )}
    >
      {(close) => (
        <div style={{ display: 'flex', flexDirection: 'column', gap: '0.4rem' }} onMouseLeave={() => setHover(null)}>
          <div style={{ display: 'flex', alignItems: 'center', gap: '0.25rem' }}>
            <button
              type="button" aria-label={t('workday.range_prev')}
              onClick={() => setView((v) => shiftMonth(v.year, v.month, -1))}
              style={{ ...iconButtonStyle, display: 'inline-flex' }}
            >
              <ChevronLeft size={14} />
            </button>
            <span style={{ flex: 1, textAlign: 'center', fontSize: '0.82rem', fontWeight: 600, color: 'var(--tm-text)' }}>
              {monthLabel(view.year, view.month, lang)}
            </span>
            <button
              type="button" aria-label={t('workday.range_next')}
              onClick={() => setView((v) => shiftMonth(v.year, v.month, 1))}
              style={{ ...iconButtonStyle, display: 'inline-flex' }}
            >
              <ChevronRight size={14} />
            </button>
          </div>

          <div style={{ display: 'grid', gridTemplateColumns: 'repeat(7, 1.7rem)', gap: '0.1rem', justifyItems: 'center' }}>
            {weekdays.map((w) => (
              <span key={w} style={{ ...mutedStyle, fontSize: '0.66rem' }}>{w}</span>
            ))}
            {cells.map((cell) => {
              const dayNum = Number(cell.day.slice(8, 10))
              const isEdge = cell.day === startDay || cell.day === endDay
              const inRange = !!startDay && !!effEnd && cell.day > startDay && cell.day < effEnd
              const isToday = cell.day === today
              return (
                <button
                  key={cell.day}
                  type="button"
                  data-testid={`range-day-${cell.day}`}
                  aria-pressed={isEdge}
                  onMouseEnter={() => setHover(cell.day)}
                  onClick={() => pickDay(cell.day)}
                  style={{
                    width: '1.7rem', height: '1.7rem', borderRadius: 6, border: isToday ? '1px solid var(--tm-border)' : '1px solid transparent',
                    background: isEdge ? 'var(--tm-teal, #4fbdba)' : inRange ? 'var(--tm-elevated)' : 'transparent',
                    color: isEdge ? 'var(--tm-white)' : cell.inMonth ? 'var(--tm-text)' : 'var(--tm-text-4)',
                    cursor: 'pointer', fontSize: '0.74rem', padding: 0, lineHeight: 1,
                  }}
                >
                  {dayNum}
                </button>
              )
            })}
          </div>

          <div style={{ display: 'flex', alignItems: 'center', gap: '0.4rem' }}>
            <label style={{ display: 'inline-flex', alignItems: 'center', gap: '0.25rem', fontSize: '0.72rem', color: 'var(--tm-text-3)' }}>
              {t('workday.form_range_start')}
              <input
                type="text" value={startTime} placeholder="09:00" disabled={!startDay}
                data-testid={testId ? `${testId}-start-time` : undefined}
                onChange={(e) => setTime('start', e.target.value.trim())}
                style={{ ...tinyInputStyle, width: '3.2rem' }}
              />
            </label>
            <label style={{ display: 'inline-flex', alignItems: 'center', gap: '0.25rem', fontSize: '0.72rem', color: 'var(--tm-text-3)' }}>
              {t('workday.form_range_end')}
              <input
                type="text" value={endTime} placeholder="10:00" disabled={!endDay}
                data-testid={testId ? `${testId}-end-time` : undefined}
                onChange={(e) => setTime('end', e.target.value.trim())}
                style={{ ...tinyInputStyle, width: '3.2rem' }}
              />
            </label>
          </div>

          <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
            <button type="button" onClick={() => { onChange('', ''); setHover(null) }} style={{ ...linkStyle, color: 'var(--tm-text-2)' }}>
              {t('workday.form_clear')}
            </button>
            <button type="button" onClick={() => close()} data-testid={testId ? `${testId}-done` : undefined} style={{ ...linkStyle }}>
              {t('workday.form_range_done')}
            </button>
          </div>
        </div>
      )}
    </Popover>
  )
}
