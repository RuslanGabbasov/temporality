import { useCallback, useState } from 'react'
import { Add, CheckmarkOutline, UserFollow } from '@carbon/icons-react'
import { addWorkTaskParticipant, suggestParticipants, updateWorkTask, type ProposalParticipant } from '../kernelApi'
import { useT } from '../i18n'
import AiBadge from './AiBadge'
import { Chip } from './Chips'
import { linkStyle, mutedStyle } from './styles'

// Предложить участников (ТЗ §7.1, audit §7.4): the supervisor suggestion —
// person, role, reason and confidence through AiBadge (§12.4) — applied per
// row («Добавить») or all at once («Принять всех») via the existing
// POST participants endpoint.

export default function ParticipantSuggestions({ taskID, onAdded }: {
  taskID: string
  onAdded?: () => void
}) {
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

  const add = useCallback(async (rows: ProposalParticipant[]) => {
    if (rows.length === 0) return
    setBusy('add')
    try {
      for (const row of rows) {
        await addWorkTaskParticipant(taskID, { user_id: row.user_id, role: row.role || 'contributor' })
        setAdded((prev) => new Set(prev).add(row.user_id))
      }
      onAdded?.()
    } catch {
      // Applied rows stay marked; the rest can be retried.
    } finally {
      setBusy('')
    }
  }, [taskID, onAdded])

  // Unified responsibility scheme (§4.3): an owner suggestion assigns the
  // task's owner_id — it never lands as a participant row (the backend folds
  // that role away, the suggestion's intent must not be lost).
  const assignOwner = useCallback(async (rows: ProposalParticipant[]) => {
    if (rows.length === 0) return
    setBusy('owner')
    try {
      for (const row of rows) {
        await updateWorkTask(taskID, { owner_id: row.user_id })
        setAdded((prev) => new Set(prev).add(row.user_id))
      }
      onAdded?.()
    } catch {
      // Same retry semantics as add.
    } finally {
      setBusy('')
    }
  }, [taskID, onAdded])

  return (
    <div data-testid="participant-suggestions">
      <button
        type="button"
        disabled={busy !== ''}
        onClick={() => void suggest()}
        style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }}
      >
        {busy === 'suggest' ? <span className="spinner spinner-sm" /> : <UserFollow size={13} />}
        {t('workday.suggest_participants')}
      </button>

      {suggestions && suggestions.length === 0 && <div style={{ ...mutedStyle, marginTop: '0.25rem' }}>{t('workday.suggest_participants_empty')}</div>}

      {suggestions && suggestions.length > 0 && (
        <div style={{ marginTop: '0.3rem' }}>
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
                    onClick={() => void assignOwner([row])}
                    style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.2rem' }}
                  >
                    {busy === 'owner' ? <span className="spinner spinner-sm" /> : <UserFollow size={12} />}
                    {t('workday.suggest_assign_owner')}
                  </button>
                ) : (
                  <button
                    type="button"
                    disabled={busy !== ''}
                    onClick={() => void add([row])}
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
              void add(rest.filter((row) => row.role !== 'owner'))
              void assignOwner(rest.filter((row) => row.role === 'owner'))
            }}
            style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem', marginTop: '0.25rem' }}
          >
            {busy === 'add' ? <span className="spinner spinner-sm" /> : <CheckmarkOutline size={13} />}
            {t('workday.suggest_add_all')}
          </button>
        </div>
      )}
    </div>
  )
}
