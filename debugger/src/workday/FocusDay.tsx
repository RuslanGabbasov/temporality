import { useCallback, useState } from 'react'
import { Calendar, Checkmark, Target, Warning } from '@carbon/icons-react'
import { updateWorkTask, WORK_TASK_STATUSES, type WorkTaskStatus, type WorkdayFocusItem, type WorkdayLoad } from '../kernelApi'
import { useI18n } from '../i18n'
import { deadlineState, formatHM, isDoneStatus, normalizeStatus } from './helpers'
import { Chip, DeadlineChip, LoadChip, PriorityChip, StatusChip } from './Chips'
import { cardStyle, checkboxStyle, mutedStyle, sectionHeadStyle, sectionIconStyle, tinyInputStyle } from './styles'

// Фокус дня (ТЗ §3.1): the date header, the brief narrative bullets (passed
// in — they render exactly as the old «Мой день» summary), then the 3–5 focus
// items with their deterministic reasons, plus the load summary chip.

export default function FocusDay({ date, summary, focus, load, onChanged }: {
  date: string
  summary?: string[]
  focus: WorkdayFocusItem[]
  load: WorkdayLoad
  onChanged?: () => void
}) {
  const { t, locale } = useI18n()
  const [busy, setBusy] = useState('')

  const dayTitle = (() => {
    const d = new Date(date + 'T00:00:00Z')
    return Number.isNaN(d.getTime()) ? date : new Intl.DateTimeFormat(locale, { weekday: 'long', day: 'numeric', month: 'long' }).format(d)
  })()

  const patchStatus = useCallback(async (taskID: string, status: WorkTaskStatus) => {
    if (!taskID || busy) return
    setBusy(taskID)
    try {
      await updateWorkTask(taskID, { status })
      onChanged?.()
    } catch {
      // Keep the previous chip; the user can retry.
    } finally {
      setBusy('')
    }
  }, [busy, onChanged])

  return (
    <section style={cardStyle}>
      <div style={{ ...sectionHeadStyle, textTransform: 'none', fontSize: '0.95rem', color: 'var(--tm-text-2)', marginBottom: '0.55rem' }}>
        <Target size={15} style={sectionIconStyle} />
        <span style={{ textTransform: 'capitalize' }}>{dayTitle}</span>
        <span style={{ flex: 1 }} />
        <LoadChip load={load} />
      </div>

      {summary && summary.length > 0 && (
        <ul style={{ margin: '0 0 0.6rem', padding: 0, listStyle: 'none', fontSize: '0.88rem', lineHeight: 1.55 }}>
          {summary.map((line, i) => (
            <li key={i} style={{ display: 'flex', gap: '0.5rem', marginBottom: '0.3rem' }}>
              <span style={{ color: 'var(--tm-teal, #4fbdba)', flexShrink: 0, lineHeight: 'inherit' }}>•</span>
              <span>{line}</span>
            </li>
          ))}
        </ul>
      )}
      {summary && summary.length === 0 && <div style={{ ...mutedStyle, marginBottom: '0.55rem' }}>{t('myday.summary_empty')}</div>}

      {focus.length === 0 && <div style={mutedStyle}>{t('workday.focus_empty')}</div>}
      {focus.map((item) => {
        const done = isDoneStatus(item.status)
        const state = deadlineState(item.deadline, done, date)
        return (
          <div key={item.task_id || item.title} style={{ display: 'flex', alignItems: 'flex-start', gap: '0.45rem', padding: '0.22rem 0', fontSize: '0.82rem' }}>
            <button
              type="button"
              style={{ ...checkboxStyle(done), marginTop: '0.15rem' }}
              title={done ? t('workday.task_reopen') : t('workday.task_complete')}
              onClick={() => void patchStatus(item.task_id, done ? 'ready' : 'done')}
            >
              {done && <Checkmark size={12} />}
            </button>
            <div style={{ flex: 1, minWidth: 0 }}>
              <div style={{ display: 'flex', alignItems: 'center', gap: '0.35rem', flexWrap: 'wrap' }}>
                <span style={{ textDecoration: done ? 'line-through' : undefined, color: done ? 'var(--tm-text-3)' : 'var(--tm-text)' }}>{item.title}</span>
                <StatusChip status={item.status} />
                <PriorityChip priority={item.priority} />
                {item.deadline && (
                  <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.2rem' }}>
                    <Calendar size={11} style={{ color: state === 'overdue' ? 'var(--tm-danger)' : 'var(--tm-text-3)' }} />
                    <DeadlineChip deadline={item.deadline} done={done} today={date} />
                  </span>
                )}
                {item.estimated_minutes != null && <Chip tone="muted">{formatHM(item.estimated_minutes)}</Chip>}
              </div>
              {item.reason && <div style={{ ...mutedStyle, marginTop: '0.1rem' }}>{item.reason}</div>}
            </div>
            <select
              value={normalizeStatus(item.status)}
              disabled={busy === item.task_id}
              title={t('workday.field_status')}
              onChange={(e) => { void patchStatus(item.task_id, e.target.value as WorkTaskStatus) }}
              style={{ ...tinyInputStyle, flexShrink: 0 }}
            >
              {WORK_TASK_STATUSES.map((s) => <option key={s} value={s}>{t(`workday.status_${s}`)}</option>)}
            </select>
          </div>
        )
      })}

      {load.overloaded && (
        <div style={{ ...mutedStyle, color: 'var(--tm-danger)', marginTop: '0.45rem', display: 'flex', alignItems: 'center', gap: '0.3rem' }}>
          <Warning size={13} />
          {t('workday.load_overloaded_hint', { used: formatHM(load.scheduled_minutes), cap: t('workday.hours', { h: String(Math.round(load.capacity_minutes / 60)) }) })}
        </div>
      )}
    </section>
  )
}
