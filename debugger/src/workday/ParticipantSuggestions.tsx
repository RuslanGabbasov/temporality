import { useCallback, useState, type ReactNode } from 'react'
import { Add, CheckmarkOutline, UserFollow } from '@carbon/icons-react'
import { suggestParticipants, type ProposalParticipant } from '../kernelApi'
import { useT } from '../i18n'
import AiBadge from './AiBadge'
import { Chip } from './Chips'
import { linkStyle, mutedStyle } from './styles'

// Предложить участников (ТЗ §7.1, audit §7.4): the supervisor suggestion —
// person, role, reason and confidence through AiBadge (§12.4) — applied per
// row («Добавить») or all at once («Принять всех»). A pick only REPORTS to the
// form: participants are written by «Сохранить» in the same body as the task,
// so a direct write here would be overwritten (or would overwrite the chip row).
//
// A hook, not a component: the trigger lives in the block header and the result
// list under the table, and they must share ONE state — mounting the component
// twice would give two unrelated suggestion sets.

export function useParticipantSuggestions({ taskID, onAdded, onAssignOwner }: {
  taskID: string
  /** A participant row the user picked — the form adds it to its local set. */
  onAdded?: (row: ProposalParticipant) => void
  /** An owner suggestion — the form sets owner_id in its draft. */
  onAssignOwner?: (userID: string) => void
}): { trigger: ReactNode; list: ReactNode } {
  const t = useT()
  const [suggestions, setSuggestions] = useState<ProposalParticipant[] | null>(null)
  const [busy, setBusy] = useState('')
  const [added, setAdded] = useState<Set<string>>(new Set())

  const suggest = useCallback(async () => {
    setBusy('suggest')
    try {
      const { proposal } = await suggestParticipants(taskID)
      setSuggestions(proposal?.participants ?? [])
      setAdded(new Set())
    } catch {
      setSuggestions([])
    } finally {
      setBusy('')
    }
  }, [taskID])

  const add = useCallback((rows: ProposalParticipant[]) => {
    if (rows.length === 0) return
    for (const row of rows) {
      onAdded?.(row)
    }
    setAdded((prev) => {
      const next = new Set(prev)
      for (const row of rows) next.add(row.user_id)
      return next
    })
  }, [onAdded])

  // Unified responsibility scheme (§4.3): an owner suggestion assigns the
  // task's owner_id — it never lands as a participant row (the backend folds
  // that role away, the suggestion's intent must not be lost).
  const assignOwner = useCallback((rows: ProposalParticipant[]) => {
    if (rows.length === 0) return
    for (const row of rows) {
      onAssignOwner?.(row.user_id)
    }
    setAdded((prev) => {
      const next = new Set(prev)
      for (const row of rows) next.add(row.user_id)
      return next
    })
  }, [onAssignOwner])

  const trigger = (
    <button
      type="button"
      data-testid="participant-suggest-trigger"
      disabled={busy !== ''}
      onClick={() => void suggest()}
      style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem', fontWeight: 400 }}
    >
      {busy === 'suggest' ? <span className="spinner spinner-sm" /> : <UserFollow size={13} />}
      {t('workday.suggest_participants')}
    </button>
  )

  const list = suggestions === null ? null : (
    <div data-testid="participant-suggestions" style={{ marginTop: '0.2rem' }}>
      {suggestions.length === 0 && <div style={{ ...mutedStyle, padding: '0.15rem 0' }}>{t('workday.suggest_participants_empty')}</div>}
      {suggestions.length > 0 && (
        <div>
          {suggestions.map((row) => {
            const isAdded = added.has(row.user_id)
            return (
              <div key={row.user_id} style={{ display: 'flex', alignItems: 'center', gap: '0.35rem', padding: '0.12rem 0', fontSize: '0.78rem', flexWrap: 'wrap' }}>
                <AiBadge source="model" confidence={row.confidence} justification={row.reason || undefined}>
                  {row.name || row.user_id}
                </AiBadge>
                <Chip tone="muted">{t(`workday.role_${row.role}`)}</Chip>
                {row.reason && <span style={mutedStyle}>{row.reason}</span>}
                <span style={{ flex: 1 }} />
                {isAdded ? (
                  <Chip tone="teal">{t('workday.suggest_added')}</Chip>
                ) : row.role === 'owner' ? (
                  <button
                    type="button"
                    disabled={busy !== ''}
                    onClick={() => assignOwner([row])}
                    style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.2rem' }}
                  >
                    <UserFollow size={12} />
                    {t('workday.suggest_assign_owner')}
                  </button>
                ) : (
                  <button
                    type="button"
                    disabled={busy !== ''}
                    onClick={() => add([row])}
                    style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.2rem' }}
                  >
                    <Add size={12} /> {t('workday.suggest_add')}
                  </button>
                )}
              </div>
            )
          })}
          <button
            type="button"
            disabled={busy !== '' || suggestions.every((row) => added.has(row.user_id))}
            onClick={() => {
              const rest = suggestions.filter((row) => !added.has(row.user_id))
              add(rest.filter((row) => row.role !== 'owner'))
              assignOwner(rest.filter((row) => row.role === 'owner'))
            }}
            style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem', marginTop: '0.25rem' }}
          >
            <CheckmarkOutline size={13} />
            {t('workday.suggest_add_all')}
          </button>
        </div>
      )}
    </div>
  )

  return { trigger, list }
}

/** Stateless view kept for callers that want both parts in one place. */
export default function ParticipantSuggestions(props: {
  taskID: string
  onAdded?: (row: ProposalParticipant) => void
  onAssignOwner?: (userID: string) => void
}) {
  const { trigger, list } = useParticipantSuggestions(props)
  return (
    <div data-testid="participant-suggestions-root">
      {trigger}
      {list}
    </div>
  )
}
