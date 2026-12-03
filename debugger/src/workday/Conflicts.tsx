import { Calendar, Renew, Scales, Time, Warning } from '@carbon/icons-react'
import type { ReactNode } from 'react'
import type { WorkConflict } from '../kernelApi'
import { useT } from '../i18n'
import { Chip } from './Chips'
import { cardStyle, linkStyle, mutedStyle } from './styles'

// Конфликты дня (ТЗ §7.3/§8.4): a warning card above the timeline — kind icon
// (including «meeting»: a task block over a busy calendar slot), the server
// message and links to the affected tasks (which the caller can scroll to /
// expand in the task list). The message line owns the full width; links sit
// on their own line — a long title used to squeeze into a narrow column.
// Optional «Перепланировать» action: the hint mentions replan proposals, the
// button actually fetches them.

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

export default function Conflicts({ conflicts, onOpenTask, titleOf, onReplan, replanBusy }: {
  conflicts: WorkConflict[]
  onOpenTask?: (taskID: string) => void
  /** Optional task_id → title map so links show real titles. */
  titleOf?: (taskID: string) => string | undefined
  /** The replan action: fetches the proposals the hint talks about. */
  onReplan?: () => void
  replanBusy?: boolean
}) {
  const t = useT()
  if (!conflicts || conflicts.length === 0) return null

  return (
    <div data-testid="conflicts-card" style={{ ...cardStyle, borderColor: 'var(--tm-warning)', padding: '0.65rem 0.85rem', marginBottom: '0.6rem' }}>
      {conflicts.map((conflict, i) => {
        // Calendar meeting ids («cal-…») leak into task_ids from older
        // servers: a meeting is read-only and has no task to open — its title
        // already lives in the message. Never render them as task links.
        const taskLinks = (conflict.task_ids ?? []).filter((id) => !id.startsWith('cal-'))
        return (
          <div key={i} data-testid="conflict-row" style={{ display: 'flex', alignItems: 'flex-start', gap: '0.5rem', padding: '0.22rem 0', fontSize: '0.82rem' }}>
            <span style={{ color: 'var(--tm-warning)', flexShrink: 0, marginTop: '0.1rem' }} title={t(conflictLabelKey(conflict.kind))}>
              {KIND_ICON[conflict.kind] ?? <Warning size={15} />}
            </span>
            <span style={{ flex: 1, minWidth: 0, display: 'flex', flexDirection: 'column', gap: '0.3rem' }}>
              <span style={{ display: 'flex', alignItems: 'center', gap: '0.35rem', flexWrap: 'wrap' }}>
                <Chip tone={KIND_TONE[conflict.kind] ?? 'neutral'}>{t(conflictLabelKey(conflict.kind))}</Chip>
                <span style={{ minWidth: 0 }}>{conflict.message}</span>
              </span>
              {taskLinks.length > 0 && (
                <span style={{ display: 'inline-flex', gap: '0.35rem', alignItems: 'center', flexWrap: 'wrap' }}>
                  {taskLinks.map((taskID) => {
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
              )}
            </span>
          </div>
        )
      })}
      <div style={{ ...mutedStyle, marginTop: '0.25rem', display: 'flex', alignItems: 'center', gap: '0.6rem', flexWrap: 'wrap' }}>
        <span style={{ flex: 1, minWidth: 0 }}>{t('workday.conflicts_hint')}</span>
        {onReplan && (
          <button
            type="button"
            data-testid="conflicts-replan"
            disabled={!!replanBusy}
            onClick={() => { onReplan() }}
            style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem', flexShrink: 0 }}
          >
            {replanBusy ? <span className="spinner spinner-sm" /> : <Renew size={14} />}
            {t('workday.replan')}
          </button>
        )}
      </div>
    </div>
  )
}
