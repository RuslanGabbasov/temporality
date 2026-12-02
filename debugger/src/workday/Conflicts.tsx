import { Calendar, Scales, Time, Warning } from '@carbon/icons-react'
import type { ReactNode } from 'react'
import type { WorkConflict } from '../kernelApi'
import { useT } from '../i18n'
import { Chip } from './Chips'
import { cardStyle, linkStyle, mutedStyle } from './styles'

// Конфликты дня (ТЗ §7.3/§8.4): a warning card above the timeline — kind icon
// (including «meeting»: a task block over a busy calendar slot), the server
// message and links to the affected tasks (which the caller can scroll to /
// expand in the task list).

const KIND_ICON: Record<string, ReactNode> = {
  overlap: <Warning size={15} />,
  deadline: <Time size={15} />,
  capacity: <Scales size={15} />,
  meeting: <Calendar size={15} />,
}

const KIND_TONE: Record<string, 'danger' | 'warn' | 'neutral'> = {
  overlap: 'danger',
  deadline: 'warn',
  capacity: 'warn',
  meeting: 'warn',
}

function conflictLabelKey(kind: string): string {
  return `workday.conflict_${kind}`
}

export default function Conflicts({ conflicts, onOpenTask, titleOf }: {
  conflicts: WorkConflict[]
  onOpenTask?: (taskID: string) => void
  /** Optional task_id → title map so links show real titles. */
  titleOf?: (taskID: string) => string | undefined
}) {
  const t = useT()
  if (!conflicts || conflicts.length === 0) return null

  return (
    <div data-testid="conflicts-card" style={{ ...cardStyle, borderColor: 'var(--tm-warning)', padding: '0.65rem 0.85rem', marginBottom: '0.6rem' }}>
      {conflicts.map((conflict, i) => (
        <div key={i} data-testid="conflict-row" style={{ display: 'flex', alignItems: 'flex-start', gap: '0.5rem', padding: '0.22rem 0', fontSize: '0.82rem' }}>
          <span style={{ color: 'var(--tm-warning)', flexShrink: 0, marginTop: '0.1rem' }} title={t(conflictLabelKey(conflict.kind))}>
            {KIND_ICON[conflict.kind] ?? <Warning size={15} />}
          </span>
          <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.35rem', flexWrap: 'wrap', flex: 1, minWidth: 0 }}>
            <Chip tone={KIND_TONE[conflict.kind] ?? 'neutral'}>{t(conflictLabelKey(conflict.kind))}</Chip>
            <span>{conflict.message}</span>
          </span>
          <span style={{ display: 'inline-flex', gap: '0.35rem', alignItems: 'center', flexWrap: 'wrap' }}>
            {(conflict.task_ids ?? []).map((taskID) => {
              const title = titleOf?.(taskID) || taskID
              return (
                <button
                  key={taskID}
                  type="button"
                  title={t('workday.conflict_open_task')}
                  onClick={() => onOpenTask?.(taskID)}
                  style={{ ...linkStyle, color: 'var(--tm-text-2)', textDecoration: 'underline' }}
                >
                  {title}
                </button>
              )
            })}
          </span>
        </div>
      ))}
      <div style={{ ...mutedStyle, marginTop: '0.25rem' }}>{t('workday.conflicts_hint')}</div>
    </div>
  )
}
