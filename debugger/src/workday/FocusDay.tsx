import { useCallback, useState } from 'react'
import { Checkmark, Target, Warning } from '@carbon/icons-react'
import { updateWorkTask, type WorkTaskStatus, type WorkdayFocusItem, type WorkdayLoad } from '../kernelApi'
import { useI18n } from '../i18n'
import { formatHM, isDoneStatus } from './helpers'
import { Chip, DeadlineChip } from './Chips'
import TaskMenu, { PriorityDot } from './TaskMenu'
import { cardStyle, checkboxStyle, emptyLineCardStyle, emptyLineLabelStyle, errorStyle, mutedStyle, rowCompactStyle, rowTitleStyle, sectionHeadStyle, sectionIconStyle } from './styles'

// Фокус дня (ТЗ §3.1): the brief narrative bullets (passed in), then the 3–5
// focus items — each a compact row (complete, title, deadline, «⋯» menu) with
// its deterministic reason underneath. The date header and load chip moved to
// the «Мой день» header; the overload warning stays with the list.
// With no focus and no bullets the whole card collapses to ONE muted line —
// an empty section must not eat the viewport.

export default function FocusDay({ date, summary, focus, load, onChanged }: {
  date: string
  summary?: string[]
  focus: WorkdayFocusItem[]
  load: WorkdayLoad
  onChanged?: () => void
}) {
  const { t } = useI18n()
  const [busy, setBusy] = useState('')
  const [error, setError] = useState('')

  const patchStatus = useCallback(async (taskID: string, status: WorkTaskStatus) => {
    if (!taskID || busy) return
    setBusy(taskID)
    setError('')
    try {
      await updateWorkTask(taskID, { status })
      onChanged?.()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }, [busy, onChanged])

  const bullets = summary && summary.length > 0 ? summary : []
  const empty = focus.length === 0 && bullets.length === 0

  const overload = load.overloaded && (
    <div style={{ ...mutedStyle, color: 'var(--tm-danger)', marginTop: '0.35rem', display: 'flex', alignItems: 'center', gap: '0.3rem' }}>
      <Warning size={13} />
      {t('workday.load_overloaded_hint', { used: formatHM(load.committed_minutes), cap: t('workday.hours', { h: String(Math.round(load.capacity_minutes / 60)) }) })}
    </div>
  )

  return (
    <>
      {empty ? (
        <div style={{ marginBottom: '1rem' }}>
          <section style={{ ...emptyLineCardStyle, marginBottom: 0 }} data-testid="focus-day">
            <span style={emptyLineLabelStyle}>{t('workday.focus_title')}</span>
            <span style={mutedStyle}>{t('workday.focus_empty')}</span>
          </section>
          {overload}
        </div>
      ) : (
        <section style={cardStyle} data-testid="focus-day">
          <div style={sectionHeadStyle}>
            <Target size={15} style={sectionIconStyle} />
            {t('workday.focus_title')}
          </div>

          {bullets.length > 0 && (
            <ul style={{ margin: '0 0 0.8rem', padding: 0, listStyle: 'none', fontSize: '0.84rem', lineHeight: 1.5, color: 'var(--tm-text)' }}>
              {bullets.map((line, i) => (
                <li key={i} style={{ display: 'flex', gap: '0.5rem', marginBottom: '0.25rem' }}>
                  <span style={{ color: 'var(--tm-text-3)', flexShrink: 0, lineHeight: 'inherit' }}>•</span>
                  <span>{line}</span>
                </li>
              ))}
            </ul>
          )}

          {focus.length === 0 && <div style={mutedStyle}>{t('workday.focus_empty')}</div>}
          {focus.map((item) => {
            const done = isDoneStatus(item.status)
            const asTask = {
              id: item.task_id, title: item.title, status: item.status, priority: item.priority,
              deadline: item.deadline, deadline_type: 'target',
            } as unknown as Parameters<typeof TaskMenu>[0]['task']
            return (
              <div key={item.task_id || item.title}>
                <div style={rowCompactStyle}>
                  <button
                    type="button"
                    disabled={busy === item.task_id}
                    style={checkboxStyle(done)}
                    title={done ? t('workday.task_reopen') : t('workday.task_complete')}
                    onClick={() => void patchStatus(item.task_id, done ? 'ready' : 'done')}
                  >
                    {done && <Checkmark size={12} />}
                  </button>
                  <PriorityDot priority={item.priority} />
                  <span
                    style={{
                      ...rowTitleStyle, cursor: 'default',
                      color: done ? 'var(--tm-text-3)' : 'var(--tm-text)',
                      textDecoration: done ? 'line-through' : undefined,
                      display: 'inline-flex', alignItems: 'center', gap: '0.35rem',
                    }}
                  >
                    {item.title}
                    {item.estimated_minutes != null && <Chip tone="muted">{formatHM(item.estimated_minutes)}</Chip>}
                  </span>
                  {item.deadline && (
                    <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.2rem' }}>
                      <DeadlineChip deadline={item.deadline} done={done} today={date} />
                    </span>
                  )}
                  <TaskMenu task={asTask} today={date} onUpdated={() => onChanged?.()} />
                </div>
                {item.reason && <div style={{ ...mutedStyle, padding: '0 0 0.25rem 1.5rem', marginTop: '-0.1rem' }}>{item.reason}</div>}
              </div>
            )
          })}

          {error && <div style={errorStyle}>{error}</div>}
          {overload}
        </section>
      )}
    </>
  )
}
