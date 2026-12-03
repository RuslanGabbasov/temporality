import { useCallback, useState } from 'react'
import type { WorkdayDayView } from '../kernelApi'
import { useI18n } from '../i18n'
import { formatHM } from './helpers'
import { BLOCK_COLOR, decodeDrag, type DragPayload } from './blocks'
import { busyEventsMissingFromBlocks } from './calendarView'
import { Chip } from './Chips'
import { linkStyle, mutedStyle } from './styles'

// Недельный вид (ТЗ §3.2/§7.3): 7 columns Mon..Sun — each with a compact load
// bar (committed vs capacity, overloaded state), day totals and the day's
// blocks as small stacked bars. Clicking a column switches the day view to
// that date; dropping a dragged task/block schedules it that day.

const WEEKDAY_KEYS = ['mon', 'tue', 'wed', 'thu', 'fri', 'sat', 'sun']

export default function WeekView({ days, selectedDate, onSelectDate, onDropDay }: {
  days: WorkdayDayView[]
  selectedDate: string
  onSelectDate: (date: string) => void
  onDropDay?: (date: string, payload: DragPayload) => void
}) {
  const { t, locale } = useI18n()
  const [dragOver, setDragOver] = useState('')

  const drop = useCallback((date: string, e: React.DragEvent) => {
    e.preventDefault()
    setDragOver('')
    const payload = decodeDrag(e.dataTransfer.getData('text/plain'))
    if (payload) onDropDay?.(date, payload)
  }, [onDropDay])

  return (
    <div data-testid="week-view" style={{ display: 'flex', gap: '0.35rem', alignItems: 'stretch' }}>
      {days.map((day, i) => {
        const load = day.load
        const pct = load.capacity_minutes > 0 ? Math.min(100, Math.round((100 * load.committed_minutes) / load.capacity_minutes)) : 0
        const selected = day.date === selectedDate
        const dayLabel = (() => {
          const d = new Date(`${day.date}T00:00:00Z`)
          return Number.isNaN(d.getTime()) ? day.date : new Intl.DateTimeFormat(locale, { day: 'numeric', month: 'short', timeZone: 'UTC' }).format(d)
        })()
        return (
          <div
            key={day.date || i}
            data-testid={`week-col-${day.date}`}
            onDragOver={(e) => { e.preventDefault(); setDragOver(day.date) }}
            onDragLeave={() => setDragOver('')}
            onDrop={(e) => drop(day.date, e)}
            style={{
              flex: 1, minWidth: 0,
              border: `1px solid ${dragOver === day.date ? 'var(--tm-teal, #4fbdba)' : selected ? 'var(--tm-text-3)' : 'var(--tm-border)'}`,
              borderRadius: 6,
              background: selected ? 'var(--tm-raised)' : 'var(--tm-surface)',
              padding: '0.35rem 0.3rem',
              display: 'flex', flexDirection: 'column', gap: '0.3rem',
            }}
          >
            <button
              type="button"
              data-testid={`week-day-${day.date}`}
              onClick={() => onSelectDate(day.date)}
              style={{ ...linkStyle, color: selected ? 'var(--tm-teal, #4fbdba)' : 'var(--tm-text)', display: 'flex', flexDirection: 'column', alignItems: 'flex-start', gap: '0.1rem' }}
              title={t('workday.week_open_day')}
            >
              <span style={{ fontSize: '0.66rem', textTransform: 'uppercase', letterSpacing: '0.04em', color: 'var(--tm-text-3)' }}>
                {t(`workday.weekday_${WEEKDAY_KEYS[i] ?? 'mon'}`)}
              </span>
              <span style={{ fontSize: '0.78rem' }}>{dayLabel}</span>
            </button>

            {/* Compact load: committed vs capacity, red when overloaded. */}
            <div data-testid={`week-load-${day.date}`} title={t('workday.load_hint', {
              scheduled: String(load.scheduled_minutes),
              estimated: String(load.estimated_minutes),
              committed: String(load.committed_minutes),
            })}>
              <div style={{ height: 4, borderRadius: 999, background: 'var(--tm-raised)', overflow: 'hidden' }}>
                <div style={{ height: '100%', width: `${pct}%`, borderRadius: 999, background: load.overloaded ? 'var(--tm-danger)' : 'var(--tm-teal, #4fbdba)' }} />
              </div>
              <div style={{ display: 'flex', alignItems: 'center', gap: '0.25rem', flexWrap: 'wrap', marginTop: '0.15rem' }}>
                <span style={{ fontSize: '0.62rem', color: load.overloaded ? 'var(--tm-danger)' : 'var(--tm-text-3)' }}>
                  {formatHM(load.committed_minutes)}/{formatHM(load.capacity_minutes)}
                </span>
                {load.overloaded && <Chip tone="danger" style={{ fontSize: '0.58rem', padding: '0 0.35rem' }}>{t('workday.load_overloaded')}</Chip>}
              </div>
            </div>

            {/* Day totals + the day's blocks as small stacked bars. */}
            <div style={{ ...mutedStyle, fontSize: '0.62rem' }}>
              {t('workday.week_day_total', { planned: formatHM(load.scheduled_minutes), actual: formatHM(load.actual_minutes ?? null) })}
            </div>
            <div data-testid={`week-blocks-${day.date}`} style={{ display: 'flex', flexDirection: 'column', gap: 2, minHeight: '2.2rem' }}>
              {(day.blocks ?? []).map((block, bi) => {
                const minutes = Math.max(0, (new Date(block.end).getTime() - new Date(block.start).getTime()) / 60000)
                return (
                  <div
                    key={block.id || `${block.task_id}-${bi}`}
                    title={`${block.title} · ${formatHM(minutes)}`}
                    style={{
                      height: Math.max(4, Math.min(14, Math.round(minutes / 30) + 3)),
                      borderRadius: 3,
                      background: BLOCK_COLOR[block.kind] ?? 'var(--tm-info)',
                      opacity: 0.85,
                    }}
                  />
                )
              })}
              {/* Busy meetings the aggregate did not mirror as blocks (§8.4):
                  bars in the day column, meeting color. */}
              {busyEventsMissingFromBlocks(day.blocks ?? [], day.calendar ?? []).map((ev) => {
                const minutes = Math.max(0, (new Date(ev.end).getTime() - new Date(ev.start).getTime()) / 60000)
                return (
                  <div
                    key={`cal-${ev.id}`}
                    data-testid={`week-meeting-${ev.id}`}
                    title={`${ev.title} · ${formatHM(minutes)}`}
                    style={{
                      height: Math.max(4, Math.min(14, Math.round(minutes / 30) + 3)),
                      borderRadius: 3,
                      background: BLOCK_COLOR.meeting,
                      opacity: 0.85,
                    }}
                  />
                )
              })}
              {(day.blocks ?? []).length === 0 && busyEventsMissingFromBlocks(day.blocks ?? [], day.calendar ?? []).length === 0 && (
                <div style={{ fontSize: '0.62rem', color: 'var(--tm-text-3)' }}>{t('workday.week_no_blocks')}</div>
              )}
            </div>
          </div>
        )
      })}
    </div>
  )
}
