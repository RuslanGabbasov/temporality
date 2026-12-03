import { useCallback, useEffect, useState } from 'react'
import { Checkmark, ChevronDown, ChevronRight } from '@carbon/icons-react'
import { updateWorkTask, type WorkTask, type WorkTaskPatch } from '../kernelApi'
import { useT } from '../i18n'
import { isDoneStatus, normalizeStatus } from './helpers'
import { BlockedChip, DeadlineChip, DelegatedChip, StatusChip } from './Chips'
import TaskDetail from './TaskDetail'
import TaskMenu from './TaskMenu'
import { checkboxStyle, rowCompactStyle, rowTitleStyle } from './styles'

// TaskCard (ТЗ §12.2/§12.3): a compact row — checkbox, title, a couple of
// chips and ONE «⋯» menu (TaskMenu: status / priority / deadline / переносы).
// Clicking the title expands the full inline editor (TaskDetail); notification
// deep links expand it via autoExpand. The quick-op selects and buttons that
// used to sit on every row live in the menu now.

export default function TaskCard({ task, projects, defaultProjectID, today, onUpdated, onDeleted, autoExpand, onExpandChange }: {
  task: WorkTask
  projects: { id: string; name: string }[]
  /** The list's project filter — passed down so the editor's Контекст
   *  defaults to the project the user is looking at. */
  defaultProjectID?: string
  today: string
  onUpdated: (task: WorkTask) => void
  onDeleted: (id: string) => void
  /** Deep-link expansion (notification / conflict links). */
  autoExpand?: boolean
  /** Tells the list that an inline editor is open so it can stop clipping
   *  the body (the full-size TaskDetail must not be squeezed into the list's
   *  scroll box). */
  onExpandChange?: (taskID: string, expanded: boolean) => void
}) {
  const t = useT()
  const [expanded, setExpanded] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const done = isDoneStatus(task.status)

  useEffect(() => {
    if (autoExpand) setExpanded(true)
  }, [autoExpand])

  useEffect(() => {
    onExpandChange?.(task.id, expanded)
    return () => { onExpandChange?.(task.id, false) }
  }, [expanded, task.id, onExpandChange])

  const patch = useCallback(async (body: WorkTaskPatch) => {
    setBusy(true)
    setError('')
    try {
      const { task: next } = await updateWorkTask(task.id, body)
      onUpdated(next)
    } catch (e) {
      // The row keeps the old values; the error is shown under it.
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }, [task.id, onUpdated])

  return (
    <div data-testid="task-card" id={`task-${task.id}`}>
      <div style={rowCompactStyle}>
        <button
          type="button"
          disabled={busy}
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
          style={{ ...rowTitleStyle, color: done ? 'var(--tm-text-3)' : 'var(--tm-text)', textDecoration: done ? 'line-through' : undefined, display: 'inline-flex', alignItems: 'center', gap: '0.3rem' }}
        >
          {expanded ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
          <span style={{ overflow: 'hidden', textOverflow: 'ellipsis' }}>{task.title}</span>
        </button>
        {normalizeStatus(task.status) === 'blocked' && <BlockedChip />}
        {normalizeStatus(task.status) !== 'ready' && normalizeStatus(task.status) !== 'blocked' && <StatusChip status={task.status} />}
        <DeadlineChip deadline={task.deadline} deadlineType={task.deadline_type} done={done} today={today} />
        {task.delegation && <DelegatedChip />}
        <TaskMenu task={task} today={today} onUpdated={onUpdated} />
      </div>
      {error && <div style={{ color: 'var(--tm-danger)', fontSize: '0.74rem', padding: '0.1rem 0 0.25rem 1.6rem' }}>{error}</div>}

      {expanded && (
        <TaskDetail task={task} projects={projects} defaultProjectID={defaultProjectID} onUpdated={onUpdated} onDeleted={onDeleted} onClose={() => setExpanded(false)} />
      )}
    </div>
  )
}
