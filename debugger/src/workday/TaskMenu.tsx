import { useState, type ReactNode } from 'react'
import { Calendar, CheckmarkOutline, OverflowMenuVertical, Renew } from '@carbon/icons-react'
import {
  DEADLINE_TYPES, updateWorkTask, WORK_TASK_PRIORITIES, WORK_TASK_STATUSES,
  type WorkTask, type WorkTaskPatch,
} from '../kernelApi'
import { useT } from '../i18n'
import { normalizeDeadlineType, normalizePriority, normalizeStatus, shiftDeadline } from './helpers'
import { tinyInputStyle } from './styles'
import DateInput from './DateInput'
import Popover, { MenuDivider, MenuField, MenuRow } from './Popover'

// TaskMenu (ТЗ §12.3): the ONE per-row affordance. The «⋯» button opens a
// popover with the quick settings — status, priority, deadline and its type,
// «+1 день» / «+1 неделя» — so a row stays a row. Every change is a PATCH;
// a failure is shown inside the popover instead of vanishing (the old rows
// swallowed it and the button «did nothing»).

/** Common deadline patch: shift an existing deadline, or anchor today's
 *  18:00 when the task has none (the list's «today» is passed in). */
export function postponePatch(task: WorkTask, days: number, today: string): WorkTaskPatch {
  const anchor = task.deadline ?? `${today}T18:00:00Z`
  const next = shiftDeadline(anchor, days)
  if (!next) return {}
  const loose = !task.deadline_type || task.deadline_type === 'none' || task.deadline_type === 'suggested'
  const body: WorkTaskPatch = { deadline: next, deadline_type: loose ? 'target' : task.deadline_type }
  // A week also moves the scheduled window with it (the day view follows).
  if (days >= 7 && task.scheduled_start && task.scheduled_end) {
    body.scheduled_start = shiftDeadline(task.scheduled_start, days)
    body.scheduled_end = shiftDeadline(task.scheduled_end, days)
  }
  return body
}

export default function TaskMenu({ task, today, onUpdated, extra }: {
  task: WorkTask
  today: string
  onUpdated: (next: WorkTask) => void
  /** Area-specific rows (schedule / open / delete) rendered after the divider. */
  extra?: (close: () => void, patch: (body: WorkTaskPatch) => Promise<boolean>) => ReactNode
}) {
  const t = useT()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  const patch = async (body: WorkTaskPatch): Promise<boolean> => {
    if (busy) return false
    setBusy(true)
    setError('')
    try {
      const { task: next } = await updateWorkTask(task.id, body)
      onUpdated(next)
      return true
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
      return false
    } finally {
      setBusy(false)
    }
  }

  const done = normalizeStatus(task.status) === 'done' || normalizeStatus(task.status) === 'cancelled' || normalizeStatus(task.status) === 'archived'

  return (
    <Popover
      testId={`task-menu-${task.id}`}
      trigger={({ onClick, 'aria-expanded': expanded }) => (
        <button
          type="button"
          data-testid={`task-menu-${task.id}`}
          aria-label={t('workday.task_settings')}
          aria-expanded={expanded}
          onClick={onClick}
          style={{ background: 'none', border: 'none', padding: '0.1rem 0.25rem', borderRadius: 4, color: 'var(--tm-text-3)', cursor: 'pointer', lineHeight: 1 }}
        >
          <OverflowMenuVertical size={15} />
        </button>
      )}
    >
      {(close) => (
        <div onClick={(e) => e.stopPropagation()} data-testid={`task-menu-body-${task.id}`}>
          {error && <div style={{ color: 'var(--tm-danger)', fontSize: '0.74rem', padding: '0.2rem 0.45rem' }}>{error}</div>}
          {busy && <div style={{ color: 'var(--tm-text-3)', fontSize: '0.74rem', padding: '0.2rem 0.45rem' }}>{t('action.loading')}</div>}
          <MenuField label={t('workday.field_status')}>
            <select
              value={normalizeStatus(task.status)}
              disabled={busy}
              onChange={(e) => void patch({ status: e.target.value as WorkTaskPatch['status'] })}
              style={tinyInputStyle}
            >
              {WORK_TASK_STATUSES.map((s) => <option key={s} value={s}>{t(`workday.status_${s}`)}</option>)}
            </select>
          </MenuField>
          <MenuField label={t('workday.field_priority')}>
            <select
              value={normalizePriority(task.priority)}
              disabled={busy}
              onChange={(e) => void patch({ priority: e.target.value as WorkTaskPatch['priority'] })}
              style={tinyInputStyle}
            >
              {WORK_TASK_PRIORITIES.map((p) => <option key={p} value={p}>{t(`workday.priority_${p}`)}</option>)}
            </select>
          </MenuField>
          <MenuField label={t('workday.field_deadline')}>
            <DateInput
              value={(task.deadline ?? '').slice(0, 10)}
              disabled={busy}
              autoFocus
              ariaLabel={t('workday.field_deadline')}
              testId={`task-menu-deadline-${task.id}`}
              // Commit (Enter / blur), not per keystroke: one PATCH per edit.
              onCommit={(value) => {
                if (value === (task.deadline ?? '').slice(0, 10)) return
                const hadType = task.deadline_type
                // A user-set date is a commitment («target»), never silently
                // «hard»; clearing the date drops the type to «none».
                void patch({
                  deadline: value ? `${value}T18:00:00Z` : null,
                  deadline_type: !value ? 'none' : (hadType === 'none' || hadType === 'suggested') ? 'target' : hadType,
                })
              }}
            />
          </MenuField>
          {task.deadline && (
            <MenuField label={t('workday.field_deadline_type')}>
              <select
                value={normalizeDeadlineType(task.deadline_type)}
                disabled={busy}
                onChange={(e) => void patch({ deadline_type: e.target.value as WorkTaskPatch['deadline_type'] })}
                style={tinyInputStyle}
              >
                {DEADLINE_TYPES.map((d) => <option key={d} value={d}>{t(`workday.deadline_type_${d}`)}</option>)}
              </select>
            </MenuField>
          )}
          <MenuDivider />
          <MenuRow testId={`task-postpone-day-${task.id}`} disabled={busy} onClick={() => void patch(postponePatch(task, 1, today))}>
            <Calendar size={13} /> +1 {t('workday.task_day')}
          </MenuRow>
          <MenuRow testId={`postpone-week-${task.id}`} disabled={busy} onClick={() => void patch(postponePatch(task, 7, today))}>
            <Renew size={13} /> +1 {t('workday.task_week')}
          </MenuRow>
          <MenuRow testId={`task-complete-${task.id}`} disabled={busy || done} onClick={() => void patch({ status: 'done' })}>
            <CheckmarkOutline size={13} /> {t('workday.task_complete')}
          </MenuRow>
          {extra?.(close, patch)}
        </div>
      )}
    </Popover>
  )
}

/** The priority dot used by compact rows (replaces the chip where space is tight). */
export function PriorityDot({ priority }: { priority: string }) {
  const t = useT()
  const p = normalizePriority(priority)
  const color = p === 'critical' ? 'var(--tm-danger)' : p === 'high' ? 'var(--tm-warning)' : p === 'medium' ? 'var(--tm-teal, #4fbdba)' : 'var(--tm-text-3)'
  return <span title={t(`workday.priority_${p}`)} style={{ width: 7, height: 7, borderRadius: 999, background: color, flexShrink: 0, display: 'inline-block' }} />
}
