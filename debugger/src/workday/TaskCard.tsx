import { useCallback, useEffect, useState } from 'react'
import { Checkmark, ChevronDown, ChevronRight } from '@carbon/icons-react'
import {
  updateWorkTask, WORK_TASK_PRIORITIES, WORK_TASK_STATUSES,
  type WorkTask, type WorkTaskPatch,
} from '../kernelApi'
import { useT } from '../i18n'
import { isDoneStatus, normalizePriority, normalizeStatus, shiftDeadline } from './helpers'
import { BlockedChip, DeadlineChip, DelegatedChip, PriorityChip, StatusChip } from './Chips'
import TaskDetail from './TaskDetail'
import { checkboxStyle, tinyInputStyle } from './styles'

// TaskCard (ТЗ §12.2/§12.3): a compact row — title, chips and the quick ops
// (complete, status, priority, deadline, «+1 день», «+1 неделя») — everything
// without an edit page. Clicking the title expands the full inline editor
// (TaskDetail); notification deep links expand it via autoExpand.

export default function TaskCard({ task, projects, today, onUpdated, onDeleted, autoExpand }: {
  task: WorkTask
  projects: { id: string; name: string }[]
  today: string
  onUpdated: (task: WorkTask) => void
  onDeleted: (id: string) => void
  /** Deep-link expansion (notification / conflict links). */
  autoExpand?: boolean
}) {
  const t = useT()
  const [expanded, setExpanded] = useState(false)
  const [busy, setBusy] = useState(false)
  const done = isDoneStatus(task.status)

  useEffect(() => {
    if (autoExpand) setExpanded(true)
  }, [autoExpand])

  const patch = useCallback(async (body: WorkTaskPatch) => {
    setBusy(true)
    try {
      const { task: next } = await updateWorkTask(task.id, body)
      onUpdated(next)
    } catch {
      // The row keeps the old values; retry is a new click.
    } finally {
      setBusy(false)
    }
  }, [task.id, onUpdated])

  return (
    <div data-testid="task-card" id={`task-${task.id}`} style={{ borderBottom: '1px solid var(--tm-border)', padding: '0.35rem 0' }}>
      <div style={{ display: 'flex', alignItems: 'center', gap: '0.45rem', fontSize: '0.82rem', flexWrap: 'wrap' }}>
        <button
          type="button"
          style={checkboxStyle(done)}
          title={done ? t('workday.task_reopen') : t('workday.task_complete')}
          onClick={() => void patch({ status: done ? 'ready' : 'done' })}
        >
          {done && <Checkmark size={12} />}
        </button>
        <button
          type="button"
          onClick={() => setExpanded((prev) => !prev)}
          title={expanded ? t('workday.task_collapse') : t('workday.task_expand')}
          style={{ background: 'none', border: 'none', padding: 0, cursor: 'pointer', color: done ? 'var(--tm-text-3)' : 'var(--tm-text)', textDecoration: done ? 'line-through' : undefined, textAlign: 'left', flex: 1, minWidth: '8rem', fontSize: '0.82rem', display: 'inline-flex', alignItems: 'center', gap: '0.3rem' }}
        >
          {expanded ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
          <span style={{ overflow: 'hidden', textOverflow: 'ellipsis' }}>{task.title}</span>
        </button>
        <StatusChip status={task.status} />
        <PriorityChip priority={task.priority} />
        <DeadlineChip deadline={task.deadline} deadlineType={task.deadline_type} done={done} today={today} />
        {task.project_id && <span style={{ fontSize: '0.66rem', color: 'var(--tm-text-2)', background: 'var(--tm-raised)', borderRadius: 999, padding: '0.05rem 0.5rem' }}>{task.project_id}</span>}
        {(task.tags ?? []).map((tag) => (
          <span key={tag} style={{ fontSize: '0.66rem', color: 'var(--tm-text-3)', border: '1px solid var(--tm-border)', borderRadius: 999, padding: '0.02rem 0.45rem' }}>#{tag}</span>
        ))}
        {task.delegation && <DelegatedChip />}
        {normalizeStatus(task.status) === 'blocked' && <BlockedChip />}

        {/* Quick ops (§12.3) — no navigation, no edit page. */}
        <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.3rem', marginLeft: 'auto' }}>
          <select
            value={normalizeStatus(task.status)}
            disabled={busy}
            title={t('workday.field_status')}
            onChange={(e) => void patch({ status: e.target.value as WorkTaskPatch['status'] })}
            style={tinyInputStyle}
          >
            {WORK_TASK_STATUSES.map((s) => <option key={s} value={s}>{t(`workday.status_${s}`)}</option>)}
          </select>
          <select
            value={normalizePriority(task.priority)}
            disabled={busy}
            title={t('workday.field_priority')}
            onChange={(e) => void patch({ priority: e.target.value as WorkTaskPatch['priority'] })}
            style={tinyInputStyle}
          >
            {WORK_TASK_PRIORITIES.map((p) => <option key={p} value={p}>{t(`workday.priority_${p}`)}</option>)}
          </select>
          <input
            type="date"
            value={(task.deadline ?? '').slice(0, 10)}
            disabled={busy}
            title={t('workday.field_deadline')}
            onChange={(e) => {
              const value = e.target.value
              const hadType = task.deadline_type
              void patch({
                deadline: value ? `${value}T18:00:00Z` : null,
                // A user-set date is a commitment («target»), never silently
                // «hard»; clearing the date drops the type to «none».
                deadline_type: !value ? 'none' : (hadType === 'none' || hadType === 'suggested') ? 'target' : hadType,
              })
            }}
            style={{ ...tinyInputStyle, width: '7.2rem' }}
          />
          <button
            type="button"
            disabled={busy || !task.deadline}
            title={t('workday.task_postpone')}
            onClick={() => {
              const next = shiftDeadline(task.deadline)
              if (next) void patch({ deadline: next })
            }}
            style={{ background: 'none', border: '1px solid var(--tm-border)', borderRadius: 6, color: 'var(--tm-text-2)', cursor: task.deadline ? 'pointer' : 'not-allowed', fontSize: '0.72rem', padding: '0.12rem 0.4rem' }}
          >
            +1 {t('workday.task_day')}
          </button>
          <button
            type="button"
            data-testid={`postpone-week-${task.id}`}
            disabled={busy}
            title={t('workday.postpone_week_hint')}
            onClick={() => {
              // Перенос «+1 неделя»: deadline and the scheduled mirror move together.
              const body: WorkTaskPatch = {}
              const nextDeadline = shiftDeadline(task.deadline, 7) ?? null
              body.deadline = nextDeadline
              if (nextDeadline && (task.deadline_type === 'none' || task.deadline_type === 'suggested')) body.deadline_type = 'target'
              if (task.scheduled_start && task.scheduled_end) {
                body.scheduled_start = shiftDeadline(task.scheduled_start, 7)
                body.scheduled_end = shiftDeadline(task.scheduled_end, 7)
              }
              void patch(body)
            }}
            style={{ background: 'none', border: '1px solid var(--tm-border)', borderRadius: 6, color: 'var(--tm-text-2)', cursor: 'pointer', fontSize: '0.72rem', padding: '0.12rem 0.4rem' }}
          >
            +1 {t('workday.task_week')}
          </button>
        </span>
      </div>

      {expanded && (
        <TaskDetail task={task} projects={projects} onUpdated={onUpdated} onDeleted={onDeleted} />
      )}
    </div>
  )
}
