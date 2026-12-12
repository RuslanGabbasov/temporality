import { useCallback, useEffect, useState, type MouseEvent, type ReactNode } from 'react'
import { Add, Checkmark, ChevronDown, Close, Renew, Warning } from '@carbon/icons-react'
import {
  acceptWorkInbox, clarifyWorkInbox, deferWorkInbox, mergeWorkInbox, projectPickerLabel, rejectWorkInbox, retryWorkInbox, workProjects,
  WORK_TASK_PRIORITIES, type AcceptParticipant, type InboxItem, type InboxProposal, type ProposalField, type WorkProject,
  type WorkTask, type WorkTaskPatch,
} from '../kernelApi'
import { useI18n, useT } from '../i18n'
import { findFieldMeta, formatHM, todayKey } from './helpers'
import { describeDay } from './smartInput'
import AiBadge from './AiBadge'
import { ClassChip, StateChip, priorityLabelKey, deadlineTypeLabelKey } from './Chips'
import TaskPicker from './TaskPicker'
import DateInput from './DateInput'
import Popover, { MenuDivider, MenuField, MenuRow } from './Popover'
import { chipStyle, errorStyle, inputStyle, linkStyle, mutedStyle, tinyInputStyle } from './styles'

// One inbox entry (ТЗ §3.3, audit §4 «Inbox»): the original text is always
// visible; the proposal renders as a TITLE plus a row of chips (redesign
// §4.4) — one chip per suggested attribute, marked by AiBadge provenance
// (факт / из контекста / предположение AI — §12.4), low-confidence ones
// dashed. A chip is a popover: change the value, pick an alternative, drop
// it, or read «почему». No attribute grid, no edit form: what the user
// changes goes into the accept body as overrides; actions run inline per
// state (accept, reject, defer, merge, clarify, retry).

const PARTICIPANT_ROLES = ['contributor', 'reviewer', 'stakeholder', 'requester'] as const
const DAY_KEY_RE = /^\d{4}-\d{2}-\d{2}$/

interface FieldMeta {
  source: string
  confidence?: string
  justification?: string
}

function metaOf(proposal: InboxProposal, key: string): FieldMeta {
  const field: ProposalField | undefined = findFieldMeta(proposal, key)
  return { source: field?.source ?? 'model', confidence: field?.confidence, justification: field?.justification }
}

/** One suggested attribute as a chip. `low` = needs the user's eye (dashed). */
function Chip({ label, value, meta, low, onClick, ariaExpanded, onRemove, children, testId }: {
  label: string
  value: string
  meta: FieldMeta
  low?: boolean
  onClick?: (e: MouseEvent) => void
  ariaExpanded?: boolean
  onRemove?: () => void
  children?: ReactNode
  testId?: string
}) {
  const t = useT()
  const dashed = low || meta.confidence === 'low'
  const tip = [label, t(meta.source === 'user' ? 'workday.ai_fact' : meta.source === 'context' ? 'workday.ai_context' : 'workday.ai_model')]
  if (meta.source === 'model' && meta.confidence) tip.push(t(`workday.ai_conf_${meta.confidence}`))
  if (meta.justification) tip.push(meta.justification)
  return (
    <span
      data-testid={testId}
      data-chip-low={dashed ? 'true' : undefined}
      onClick={onClick}
      role={onClick ? 'button' : undefined}
      tabIndex={onClick ? 0 : undefined}
      aria-expanded={ariaExpanded}
      style={{
        ...chipStyle('neutral'),
        display: 'inline-flex', alignItems: 'center', gap: '0.25rem',
        border: dashed ? '1px dashed var(--tm-teal, #4fbdba)' : '1px solid var(--tm-border)',
        background: 'transparent', fontWeight: 500, cursor: onClick ? 'pointer' : 'default',
      }}
      title={tip.join(' — ')}
    >
      <AiBadge source={meta.source} confidence={meta.confidence} justification={undefined}>{value}</AiBadge>
      {children}
      {onRemove && (
        <button
          type="button"
          aria-label={t('workday.chip_remove')}
          data-testid={testId ? `${testId}-remove` : undefined}
          onClick={(e) => { e.stopPropagation(); onRemove() }}
          style={{ background: 'none', border: 'none', padding: 0, margin: 0, lineHeight: 1, cursor: 'pointer', color: 'var(--tm-text-3)', display: 'inline-flex' }}
        >
          <Close size={11} />
        </button>
      )}
    </span>
  )
}

export default function InboxItemCard({ item, highlight, hideText, onChanged, onTaskCreated, onOpenTask }: {
  item: InboxItem
  /** Deep-link highlight (notification navigation). */
  highlight?: boolean
  /** A split sibling (redesign §4.3): the group header already shows the
   *  original message, so the row starts with its own proposal. */
  hideText?: boolean
  onChanged: () => void
  onTaskCreated?: (task: WorkTask) => void
  onOpenTask?: (taskID: string) => void
}) {
  const t = useT()
  const [busy, setBusy] = useState('')
  const [error, setError] = useState('')
  const [rejecting, setRejecting] = useState(false)
  const [rejectReason, setRejectReason] = useState('')
  const [merging, setMerging] = useState(false)
  const [mergeTaskID, setMergeTaskID] = useState('')
  const [answer, setAnswer] = useState('')

  // Accept overrides (redesign §4.4): every chip edit lands here; the
  // backend's `explicit overrides win` rule applies them on top of the
  // proposal. `removed` remembers what the user dropped so a removed chip
  // disappears and its value is not sent.
  const [overrides, setOverrides] = useState<WorkTaskPatch>({})
  const [removed, setRemoved] = useState<Set<string>>(new Set())
  const [participantRoles, setParticipantRoles] = useState<Record<string, string>>({})
  const [participantRemoved, setParticipantRemoved] = useState<Set<string>>(new Set())
  const [participantsConfirmed, setParticipantsConfirmed] = useState<Set<string>>(new Set())
  const [projects, setProjects] = useState<WorkProject[] | null>(null)

  const proposal = item.proposal
  const task = proposal?.task ?? {}
  const links = proposal?.links ?? { project_id: '', project_reason: '', saga_id: '', saga_reason: '', duplicates: [], participants: [] }
  const editable = item.state === 'proposal_ready'

  const run = useCallback(async (action: string, fn: () => Promise<unknown>) => {
    setBusy(action)
    setError('')
    try {
      await fn()
      onChanged()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }, [onChanged, setBusy, setError])

  const set = useCallback((key: string, value: unknown) => {
    setOverrides((prev) => {
      const next: Record<string, unknown> = { ...prev }
      if (value === undefined || value === '' || value === null || (Array.isArray(value) && value.length === 0)) delete next[key]
      else next[key] = value
      return next as WorkTaskPatch
    })
    setRemoved((prev) => { const n = new Set(prev); n.delete(key); return n })
  }, [])

  const remove = useCallback((key: string) => {
    setRemoved((prev) => new Set(prev).add(key))
    setOverrides((prev) => { const n: Record<string, unknown> = { ...prev }; delete n[key]; return n as WorkTaskPatch })
  }, [])

  const accept = useCallback(() => {
    const participants: AcceptParticipant[] = []
    // Unified responsibility scheme (§4.3): the task row's owner_id is the
    // single source of truth. A participant proposed/overridden with the
    // legacy owner role becomes the owner_id override instead of a participant
    // row — the backend folds owner roles away, the intent must not be lost.
    const patch: WorkTaskPatch = { ...overrides }
    for (const p of links.participants ?? []) {
      if (participantRemoved.has(p.user_id)) continue
      const chosen = participantRoles[p.user_id]
      if (chosen === 'owner' || (!chosen && p.role === 'owner')) {
        patch.owner_id = p.user_id
        continue
      }
      if (chosen) participants.push({ user_id: p.user_id, role: chosen })
      else if (participantsConfirmed.has(p.user_id)) participants.push({ user_id: p.user_id })
    }
    void run('accept', async () => {
      const { task } = await acceptWorkInbox(item.id, patch, participants)
      if (task) onTaskCreated?.(task)
    })
  }, [links.participants, participantRemoved, participantRoles, participantsConfirmed, run, item.id, overrides, onTaskCreated])

  // Project alternatives: loaded on the first project popover, then reused.
  useEffect(() => {
    if (projects !== null || !editable) return
    let cancelled = false
    void workProjects().then((page) => { if (!cancelled) setProjects(page.projects ?? []) }).catch(() => { if (!cancelled) setProjects([]) })
    return () => { cancelled = true }
  }, [projects, editable])

  const state = item.state
  const { locale } = useI18n()
  const deadlineValue = (overrides.deadline ?? task.deadline ?? '').slice(0, 10)
  // The chip shows the date in the UI culture («пт, 5 дек»), not the raw ISO key.
  const deadlineLabel = deadlineValue && DAY_KEY_RE.test(deadlineValue) ? describeDay(deadlineValue, todayKey(), locale) : deadlineValue

  return (
    <div
      data-testid="inbox-item"
      data-inbox-item={item.id}
      style={{ padding: '0.45rem 0', borderBottom: '1px solid var(--tm-border)', outline: highlight ? '2px solid var(--tm-teal, #4fbdba)' : undefined, outlineOffset: 2 }}
    >
      <div style={{ display: 'flex', alignItems: 'flex-start', gap: '0.4rem', fontSize: '0.84rem' }}>
        {!hideText && <span style={{ flex: 1, minWidth: 0 }}>{item.text}</span>}
        {hideText && <span style={{ flex: 1 }} />}
        <ClassChip classification={item.classification} />
        <StateChip state={state} />
        {item.source_title && !hideText && <span style={{ ...mutedStyle, flexShrink: 0 }}>{item.source_title}</span>}
      </div>

      {/* Передача делегирования (§7.4): who / what / expected result / by when —
          the transfer context of a delegation_offer; accept takes the task over,
          reject sends it back (delegation.status via the backend). */}
      {item.classification === 'delegation_offer' && (
        <div data-testid="delegation-offer" style={{ margin: '0.35rem 0', padding: '0.45rem 0.6rem', border: '1px solid var(--tm-border)', borderRadius: 6, background: 'var(--tm-raised)', fontSize: '0.8rem' }}>
          <div style={{ ...mutedStyle, marginBottom: '0.25rem' }}>{t('workday.inbox_delegation_hint')}</div>
          {task.title && (
            <div style={{ display: 'flex', gap: '0.35rem', alignItems: 'baseline' }}>
              <span style={mutedStyle}>{t('workday.inbox_delegation_what')}</span>
              <AiBadge source="model">{task.title}</AiBadge>
            </div>
          )}
          {(proposal?.fields ?? [])
            .filter((f) => ['who', 'delegator', 'from', 'expected_result', 'expected_at', 'by'].includes(f.field))
            .map((f) => (
              <div key={f.field} style={{ display: 'flex', gap: '0.35rem', alignItems: 'baseline' }}>
                <span style={mutedStyle}>{t(`workday.inbox_delegation_${f.field}`)}</span>
                <AiBadge source={f.source} confidence={f.confidence} justification={f.justification || undefined}>{f.value}</AiBadge>
              </div>
            ))}
          {proposal?.dedupe_task_id && (
            <button
              type="button"
              data-testid="delegation-offer-open"
              onClick={() => onOpenTask?.(proposal.dedupe_task_id!)}
              style={{ ...linkStyle, marginTop: '0.25rem', display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }}
            >
              {t('workday.inbox_delegation_open')}
            </button>
          )}
        </div>
      )}

      {state === 'processing' && (
        <div style={{ display: 'flex', alignItems: 'center', gap: '0.4rem', ...mutedStyle, marginTop: '0.25rem' }}>
          <span className="spinner spinner-sm" />
          {t('workday.inbox_processing')}
        </div>
      )}

      {state === 'failed' && (
        <div style={{ marginTop: '0.25rem' }}>
          <div style={{ display: 'flex', alignItems: 'center', gap: '0.35rem', color: 'var(--tm-danger)', fontSize: '0.8rem' }}>
            <Warning size={14} />
            {item.error || t('workday.inbox_failed')}
          </div>
          <button
            type="button"
            disabled={busy !== ''}
            onClick={() => void run('retry', () => retryWorkInbox(item.id))}
            style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem', marginTop: '0.25rem' }}
          >
            {busy === 'retry' ? <span className="spinner spinner-sm" /> : <Renew size={13} />}
            {t('workday.inbox_retry')}
          </button>
        </div>
      )}

      {proposal && state !== 'processing' && state !== 'failed' && (
        <div data-testid="proposal" style={{ margin: '0.35rem 0', padding: '0.45rem 0.6rem', border: '1px solid var(--tm-border)', borderRadius: 6, background: 'var(--tm-raised)' }}>
          {/* Title is the heading; everything else is a chip. */}
          <div style={{ fontSize: '0.86rem', fontWeight: 600, lineHeight: 1.35 }}>
            <AiBadge {...metaOf(proposal, 'title')}>{(overrides.title as string) ?? task.title}</AiBadge>
          </div>
          {task.description && task.description !== task.title && (
            <div style={{ ...mutedStyle, marginTop: '0.15rem', fontSize: '0.82rem', color: 'var(--tm-text)', whiteSpace: 'pre-wrap' }}>{task.description}</div>
          )}

          <div style={{ display: 'flex', flexWrap: 'wrap', gap: '0.3rem', marginTop: '0.4rem', alignItems: 'center' }}>
            {/* Project */}
            {(overrides.project_id as string) ?? links.project_id ? (
              !removed.has('project_id') && (
                <Popover
                  key="project"
                  disabled={!editable}
                  align="start"
                  testId="chip-project"
                  trigger={(props) => (
                    <Chip label={t('workday.field_project')} value={(overrides.project_id as string) ?? links.project_id} meta={metaOf(proposal, 'project_id')} onClick={editable ? props.onClick : undefined} ariaExpanded={props['aria-expanded']} onRemove={editable ? () => remove('project_id') : undefined} testId="chip-project-trigger">
                      <ChevronDown size={11} style={{ opacity: 0.6 }} />
                    </Chip>
                  )}
                >
                  {(close) => (
                    <div>
                      {links.project_reason && <div style={{ ...mutedStyle, padding: '0.2rem 0.45rem', fontSize: '0.76rem' }}>{links.project_reason}</div>}
                      {editable && (
                        <>
                          <MenuDivider />
                          <MenuField label={t('workday.field_project')}>
                            <select
                              value={(overrides.project_id as string) ?? links.project_id}
                              onChange={(e) => { set('project_id', e.target.value); close() }}
                              style={tinyInputStyle}
                            >
                              {(projects ?? []).map((p) => <option key={p.id} value={p.id}>{projectPickerLabel(p)}</option>)}
                            </select>
                          </MenuField>
                        </>
                      )}
                    </div>
                  )}
                </Popover>
              )
            ) : null}

            {/* Saga */}
            {links.saga_id && !removed.has('saga_id') && (
              <Popover
                key="saga"
                disabled={!editable}
                align="start"
                testId="chip-saga"
                trigger={(props) => (
                  <Chip label={t('workday.field_saga')} value={links.saga_id} meta={{ source: 'model', justification: links.saga_reason }} onClick={editable ? props.onClick : undefined} ariaExpanded={props['aria-expanded']} onRemove={editable ? () => remove('saga_id') : undefined} testId="chip-saga-trigger">
                    <ChevronDown size={11} style={{ opacity: 0.6 }} />
                  </Chip>
                )}
              >
                {(close) => (
                  <div>
                    {links.saga_reason && <div style={{ ...mutedStyle, padding: '0.2rem 0.45rem', fontSize: '0.76rem' }}>{links.saga_reason}</div>}
                    {editable && <MenuRow onClick={() => { remove('saga_id'); close() }} danger>{t('workday.chip_unlink_saga')}</MenuRow>}
                  </div>
                )}
              </Popover>
            )}

            {/* Deadline */}
            {deadlineValue && !removed.has('deadline') && (
              <Popover
                key="deadline"
                disabled={!editable}
                align="start"
                testId="chip-deadline"
                trigger={(props) => (
                  <Chip label={t('workday.field_deadline')} value={`${deadlineLabel}${task.deadline_type && task.deadline_type !== 'none' ? ` · ${t(deadlineTypeLabelKey(task.deadline_type))}` : ''}`} meta={metaOf(proposal, 'deadline')} low={metaOf(proposal, 'deadline').confidence === 'low'} onClick={editable ? props.onClick : undefined} ariaExpanded={props['aria-expanded']} onRemove={editable ? () => remove('deadline') : undefined} testId="chip-deadline-trigger">
                    <ChevronDown size={11} style={{ opacity: 0.6 }} />
                  </Chip>
                )}
              >
                {(close) => (
                  <div>
                    {metaOf(proposal, 'deadline').justification && <div style={{ ...mutedStyle, padding: '0.2rem 0.45rem', fontSize: '0.76rem' }}>{metaOf(proposal, 'deadline').justification}</div>}
                    {editable && (
                      <>
                        <MenuDivider />
                        <MenuField label={t('workday.field_deadline')}>
                          <DateInput
                            value={deadlineValue}
                            autoFocus
                            ariaLabel={t('workday.field_deadline')}
                            testId="chip-deadline-input"
                            // Commit on Enter / blur — a per-keystroke patch would
                            // close the popover after the first character.
                            onCommit={(value) => {
                              if (value !== deadlineValue) set('deadline', value ? `${value}T18:00:00Z` : undefined)
                              close()
                            }}
                          />
                        </MenuField>
                      </>
                    )}
                  </div>
                )}
              </Popover>
            )}

            {/* Estimate */}
            {task.estimated_minutes != null && !removed.has('estimated_minutes') && (
              <Popover
                key="estimate"
                disabled={!editable}
                align="start"
                trigger={(props) => (
                  <Chip label={t('workday.field_estimate')} value={formatHM(task.estimated_minutes as number)} meta={metaOf(proposal, 'estimated_minutes')} onClick={editable ? props.onClick : undefined} ariaExpanded={props['aria-expanded']} onRemove={editable ? () => remove('estimated_minutes') : undefined} testId="chip-estimate-trigger">
                    <ChevronDown size={11} style={{ opacity: 0.6 }} />
                  </Chip>
                )}
              >
                {(close) => (
                  <div>
                    {metaOf(proposal, 'estimated_minutes').justification && <div style={{ ...mutedStyle, padding: '0.2rem 0.45rem', fontSize: '0.76rem' }}>{metaOf(proposal, 'estimated_minutes').justification}</div>}
                    {editable && (
                      <MenuField label={t('workday.field_estimate')}>
                        <select value={String(overrides.estimated_minutes ?? task.estimated_minutes)} onChange={(e) => { set('estimated_minutes', Number(e.target.value)); close() }} style={tinyInputStyle}>
                          {[15, 30, 45, 60, 90, 120, 180, 240].map((m) => <option key={m} value={m}>{formatHM(m)}</option>)}
                        </select>
                      </MenuField>
                    )}
                  </div>
                )}
              </Popover>
            )}

            {/* Priority */}
            {task.priority && !removed.has('priority') && (
              <Popover
                key="priority"
                disabled={!editable}
                align="start"
                trigger={(props) => (
                  <Chip label={t('workday.field_priority')} value={t(priorityLabelKey(task.priority as string))} meta={metaOf(proposal, 'priority')} onClick={editable ? props.onClick : undefined} ariaExpanded={props['aria-expanded']} testId="chip-priority-trigger">
                    <ChevronDown size={11} style={{ opacity: 0.6 }} />
                  </Chip>
                )}
              >
                {(close) => (
                  <div>
                    {WORK_TASK_PRIORITIES.map((p) => (
                      <MenuRow key={p} onClick={() => { set('priority', p); close() }}>{t(priorityLabelKey(p))}</MenuRow>
                    ))}
                  </div>
                )}
              </Popover>
            )}

            {/* Tags */}
            {(task.tags ?? []).map((tag) => (
              <Chip
                key={`tag-${tag}`}
                label={t('workday.field_tags')}
                value={`#${tag}`}
                meta={metaOf(proposal, 'tags')}
                onRemove={editable ? () => set('tags', ((overrides.tags as string[] | undefined) ?? task.tags ?? []).filter((x) => x !== tag)) : undefined}
                testId="chip-tag"
              />
            ))}

            {/* Participants */}
            {(links.participants ?? []).map((p) => {
              if (participantRemoved.has(p.user_id)) return null
              const low = p.confidence === 'low' && !participantsConfirmed.has(p.user_id)
              return (
                <Popover
                  key={`participant-${p.user_id}`}
                  disabled={!editable}
                  align="start"
                  testId="chip-participant"
                  trigger={(props) => (
                    <Chip label={t('workday.proposal_participants')} value={`${p.name || p.user_id}${participantRoles[p.user_id] ? ` · ${t(`workday.role_${participantRoles[p.user_id]}`)}` : p.role && p.role !== 'contributor' ? ` · ${t(`workday.role_${p.role}`)}` : ''}`} meta={{ source: 'model', confidence: p.confidence, justification: p.reason }} low={low} onClick={editable ? props.onClick : undefined} ariaExpanded={props['aria-expanded']} onRemove={editable ? () => setParticipantRemoved((prev) => new Set(prev).add(p.user_id)) : undefined} testId="chip-participant-trigger">
                      <ChevronDown size={11} style={{ opacity: 0.6 }} />
                    </Chip>
                  )}
                >
                  {(close) => (
                    <div>
                      {p.reason && <div style={{ ...mutedStyle, padding: '0.2rem 0.45rem', fontSize: '0.76rem' }}>{p.reason}</div>}
                      {editable && (
                        <>
                          <MenuDivider />
                          {low && <MenuRow onClick={() => { setParticipantsConfirmed((prev) => new Set(prev).add(p.user_id)); close() }}>{t('workday.participant_confirm')}</MenuRow>}
                          {/* participant roles carry no owner (the task's owner
                              field is the single source of responsibility) —
                              PARTICIPANT_ROLES already excludes it. */}
                          {PARTICIPANT_ROLES.map((role) => (
                            <MenuRow key={role} onClick={() => { setParticipantRoles((prev) => ({ ...prev, [p.user_id]: role })); setParticipantsConfirmed((prev) => new Set(prev).add(p.user_id)); close() }}>
                              {t(`workday.role_${role}`)}
                            </MenuRow>
                          ))}
                        </>
                      )}
                    </div>
                  )}
                </Popover>
              )
            })}

            {/* Duplicates are advice, not an attribute: a line under the chips. */}
            {(links.duplicates ?? []).map((dup) => (
              <span key={dup.task_id} data-testid="proposal-duplicate" style={{ ...mutedStyle, fontSize: '0.76rem' }}>
                {t('workday.proposal_duplicates')}: <AiBadge source="model" justification={dup.reason || undefined}>{dup.title || dup.task_id}</AiBadge>
              </span>
            ))}
          </div>

          {(proposal.clarifications ?? []).map((qa, i) => (
            <div key={i} style={{ marginTop: '0.35rem', fontSize: '0.82rem', color: 'var(--tm-text)' }}>
              <div><AiBadge source="model">{qa.question}</AiBadge></div>
              <div><AiBadge source="user">{qa.answer}</AiBadge></div>
            </div>
          ))}
        </div>
      )}

      {state === 'needs_clarification' && proposal?.question && (
        <div style={{ margin: '0.35rem 0', padding: '0.45rem 0.6rem', border: '1px solid var(--tm-border)', borderRadius: 6, background: 'var(--tm-raised)', fontSize: '0.82rem' }}>
          <div style={{ marginBottom: '0.35rem' }}><AiBadge source="model">{proposal.question}</AiBadge></div>
          <div style={{ display: 'flex', gap: '0.35rem' }}>
            <input
              value={answer}
              onChange={(e) => setAnswer(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter' && answer.trim()) void run('clarify', () => clarifyWorkInbox(item.id, answer.trim()))
              }}
              placeholder={t('workday.inbox_answer')}
              aria-label={t('workday.inbox_answer')}
              style={{ ...inputStyle, flex: 1, minWidth: 0 }}
            />
            <button
              type="button"
              disabled={busy !== '' || !answer.trim()}
              onClick={() => void run('clarify', () => clarifyWorkInbox(item.id, answer.trim()))}
              style={linkStyle}
            >
              {t('workday.inbox_clarify_send')}
            </button>
          </div>
        </div>
      )}

      {error && <div role="alert" style={{ ...errorStyle, marginTop: '0.3rem' }}>{error}</div>}

      {(state === 'proposal_ready' || state === 'needs_clarification') && (
        <div style={{ display: 'flex', alignItems: 'center', gap: '0.55rem', marginTop: '0.35rem', flexWrap: 'wrap' }}>
          {state === 'proposal_ready' && (
            <button
              type="button"
              disabled={busy !== ''}
              onClick={accept}
              style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }}
            >
              {busy === 'accept' ? <span className="spinner spinner-sm" /> : <Checkmark size={13} />}
              {t('workday.inbox_accept')}
            </button>
          )}
          <button type="button" onClick={() => setRejecting((prev) => !prev)} style={{ ...linkStyle, color: 'var(--tm-danger)' }}>
            {t('workday.inbox_reject')}
          </button>
          {state === 'proposal_ready' && (
            <>
              <button
                type="button"
                disabled={busy !== ''}
                onClick={() => void run('defer', () => deferWorkInbox(item.id))}
                style={{ ...linkStyle, color: 'var(--tm-text-2)' }}
              >
                {t('workday.inbox_defer')}
              </button>
              <button type="button" onClick={() => setMerging((prev) => !prev)} style={{ ...linkStyle, color: 'var(--tm-text-2)' }}>
                {t('workday.inbox_merge')}
              </button>
            </>
          )}
        </div>
      )}

      {/* Title edit: the heading itself — a click on the title opens a
          one-field popover (redesign §5.3 inline editing), not a form. */}
      {editable && proposal && (
        <Popover
          align="start"
          testId="title-edit"
          trigger={(props) => (
            <button type="button" onClick={props.onClick} aria-expanded={props['aria-expanded']} style={{ ...linkStyle, color: 'var(--tm-text-3)', fontSize: '0.74rem', marginTop: '0.2rem' }}>
              {t('workday.inbox_edit_title')}
            </button>
          )}
        >
          {(close) => (
            <div style={{ display: 'flex', gap: '0.35rem', alignItems: 'center' }}>
              <input
                autoFocus
                value={(overrides.title as string) ?? task.title ?? ''}
                onChange={(e) => set('title', e.target.value.trim() ? e.target.value : undefined)}
                placeholder={t('workday.field_title')}
                aria-label={t('workday.field_title')}
                style={{ ...inputStyle, flex: 1, minWidth: '8rem' }}
              />
              <button type="button" onClick={close} style={linkStyle}>{t('workday.inbox_edit_done')}</button>
            </div>
          )}
        </Popover>
      )}

      {rejecting && (
        <div style={{ display: 'flex', gap: '0.35rem', alignItems: 'center', margin: '0.35rem 0' }}>
          <input
            value={rejectReason}
            onChange={(e) => setRejectReason(e.target.value)}
            placeholder={t('workday.inbox_reject_reason')}
            style={{ ...inputStyle, flex: 1, minWidth: 0 }}
          />
          <button
            type="button"
            disabled={busy !== ''}
            onClick={() => void run('reject', () => rejectWorkInbox(item.id, rejectReason.trim()))}
            style={{ ...linkStyle, color: 'var(--tm-danger)', display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }}
          >
            {busy === 'reject' ? <span className="spinner spinner-sm" /> : <Close size={13} />}
            {t('workday.inbox_reject_confirm')}
          </button>
        </div>
      )}

      {merging && (
        <div style={{ display: 'flex', gap: '0.35rem', alignItems: 'center', margin: '0.35rem 0' }}>
          <TaskPicker value={mergeTaskID} onChange={setMergeTaskID} style={{ flex: 1, minWidth: 0 }} />
          <button
            type="button"
            disabled={busy !== '' || !mergeTaskID}
            onClick={() => void run('merge', async () => {
              const { task } = await mergeWorkInbox(item.id, mergeTaskID)
              if (task) onTaskCreated?.(task)
            })}
            style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }}
          >
            {busy === 'merge' ? <span className="spinner spinner-sm" /> : <Add size={13} />}
            {t('workday.inbox_merge_confirm')}
          </button>
        </div>
      )}
    </div>
  )
}
