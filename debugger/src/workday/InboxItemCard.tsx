import { useCallback, useState } from 'react'
import { Add, Checkmark, Close, Renew, Warning } from '@carbon/icons-react'
import {
  acceptWorkInbox, clarifyWorkInbox, deferWorkInbox, mergeWorkInbox, rejectWorkInbox, retryWorkInbox,
  WORK_TASK_PRIORITIES, type InboxItem, type InboxProposal, type ProposalField, type WorkTask, type WorkTaskPatch,
} from '../kernelApi'
import { useT } from '../i18n'
import { findFieldMeta, formatHM } from './helpers'
import AiBadge from './AiBadge'
import { ClassChip, PriorityChip, StateChip } from './Chips'
import TaskPicker from './TaskPicker'
import { inputStyle, linkStyle, mutedStyle, tinyInputStyle } from './styles'

// One inbox entry (ТЗ §3.3, audit §4 «Inbox»): the original text is always
// visible; the supervisor proposal renders every suggested attribute through
// AiBadge (факт / из контекста / предположение AI — §12.4); actions run
// inline per state (accept w/ overrides, reject, defer, merge, clarify, retry).

interface ProposalRow {
  key: string
  labelKey: string
  value: string
  meta: { source: string; confidence?: string; justification?: string }
  raw?: unknown
}

function proposalRows(proposal: InboxProposal, t: (key: string) => string): ProposalRow[] {
  const task = proposal.task ?? {}
  const rows: ProposalRow[] = []
  const add = (key: string, labelKey: string, value: string, raw?: unknown) => {
    if (value === '' || value == null) return
    const field: ProposalField | undefined = findFieldMeta(proposal, key)
    rows.push({
      key,
      labelKey,
      value,
      raw,
      meta: { source: field?.source ?? 'model', confidence: field?.confidence, justification: field?.justification },
    })
  }
  add('title', 'workday.field_title', task.title ?? '')
  add('description', 'workday.field_description', task.description ?? '')
  add('intent', 'workday.field_intent', task.intent ?? '')
  add('priority', 'workday.field_priority', task.priority ? t(`workday.priority_${task.priority}`) : '', task.priority)
  add('deadline', 'workday.field_deadline', task.deadline ? task.deadline.slice(0, 10) + (task.deadline_type ? ` (${t(`workday.deadline_type_${task.deadline_type}`)})` : '') : '')
  add('estimated_minutes', 'workday.field_estimate', task.estimated_minutes != null ? formatHM(task.estimated_minutes) : '')
  add('tags', 'workday.field_tags', (task.tags ?? []).join(', '))
  add('project_id', 'workday.field_project', task.project_id ?? '')
  add('saga_id', 'workday.field_saga', task.saga_id ?? '')
  add('parent_task_id', 'workday.field_parent', task.parent_task_id ?? '')
  return rows
}

function ProposalCard({ proposal }: { proposal: InboxProposal }) {
  const t = useT()
  const rows = proposalRows(proposal, t)
  const links = proposal.links ?? { project_id: '', project_reason: '', saga_id: '', saga_reason: '', duplicates: [], participants: [] }

  return (
    <div style={{ border: '1px solid var(--tm-border)', borderRadius: 6, padding: '0.45rem 0.6rem', margin: '0.35rem 0', background: 'var(--tm-raised)' }}>
      <div style={{ fontSize: '0.68rem', textTransform: 'uppercase', letterSpacing: '0.04em', color: 'var(--tm-text-3)', marginBottom: '0.3rem' }}>
        {t('workday.proposal_title')}
      </div>
      <div style={{ display: 'grid', gridTemplateColumns: 'auto 1fr', gap: '0.15rem 0.6rem', fontSize: '0.8rem' }}>
        {rows.map((row) => (
          <div key={row.key} style={{ display: 'contents' }}>
            <span style={mutedStyle}>{t(row.labelKey)}</span>
            <span>
              <AiBadge source={row.meta.source} confidence={row.meta.confidence} justification={row.meta.justification}>
                {row.value}
              </AiBadge>
            </span>
          </div>
        ))}
      </div>

      {(links.project_id || links.saga_id || links.duplicates.length > 0 || links.participants.length > 0) && (
        <div style={{ marginTop: '0.45rem', fontSize: '0.8rem' }}>
          <div style={{ fontSize: '0.68rem', textTransform: 'uppercase', letterSpacing: '0.04em', color: 'var(--tm-text-3)', marginBottom: '0.2rem' }}>
            {t('workday.proposal_links')}
          </div>
          {links.project_id && (
            <div style={{ display: 'flex', gap: '0.35rem', alignItems: 'baseline' }}>
              <span style={mutedStyle}>{t('workday.proposal_project')}</span>
              <AiBadge source="model" justification={links.project_reason || undefined}>{links.project_id}</AiBadge>
              {links.project_reason && <span style={mutedStyle}>{links.project_reason}</span>}
            </div>
          )}
          {links.saga_id && (
            <div style={{ display: 'flex', gap: '0.35rem', alignItems: 'baseline' }}>
              <span style={mutedStyle}>{t('workday.proposal_saga')}</span>
              <AiBadge source="model" justification={links.saga_reason || undefined}>{links.saga_id}</AiBadge>
              {links.saga_reason && <span style={mutedStyle}>{links.saga_reason}</span>}
            </div>
          )}
          {links.duplicates.map((dup) => (
            <div key={dup.task_id} style={{ display: 'flex', gap: '0.35rem', alignItems: 'baseline' }}>
              <span style={mutedStyle}>{t('workday.proposal_duplicates')}</span>
              <AiBadge source="model" justification={dup.reason || undefined}>{dup.title || dup.task_id}</AiBadge>
              {dup.reason && <span style={mutedStyle}>{dup.reason}</span>}
            </div>
          ))}
          {links.participants.map((p) => (
            <div key={p.user_id} style={{ display: 'flex', gap: '0.35rem', alignItems: 'baseline' }}>
              <span style={mutedStyle}>{t('workday.proposal_participants')}</span>
              <AiBadge source="model" confidence={p.confidence} justification={p.reason || undefined}>
                {p.name || p.user_id} · {p.role}
              </AiBadge>
              {p.reason && <span style={mutedStyle}>{p.reason}</span>}
            </div>
          ))}
        </div>
      )}

      {(proposal.clarifications ?? []).map((qa, i) => (
        <div key={i} style={{ marginTop: '0.35rem', fontSize: '0.78rem', color: 'var(--tm-text-2)' }}>
          <div><AiBadge source="model">{qa.question}</AiBadge></div>
          <div><AiBadge source="user">{qa.answer}</AiBadge></div>
        </div>
      ))}
    </div>
  )
}

export default function InboxItemCard({ item, highlight, onChanged, onTaskCreated, onOpenTask }: {
  item: InboxItem
  /** Deep-link highlight (notification navigation). */
  highlight?: boolean
  onChanged: () => void
  onTaskCreated?: (task: WorkTask) => void
  onOpenTask?: (taskID: string) => void
}) {
  const t = useT()
  const [busy, setBusy] = useState('')
  const [editing, setEditing] = useState(false)
  const [title, setTitle] = useState(item.proposal?.task?.title ?? '')
  const [priority, setPriority] = useState(item.proposal?.task?.priority ?? 'medium')
  const [deadline, setDeadline] = useState((item.proposal?.task?.deadline ?? '').slice(0, 10))
  const [tags, setTags] = useState((item.proposal?.task?.tags ?? []).join(', '))
  const [project, setProject] = useState(item.proposal?.task?.project_id ?? '')
  const [rejecting, setRejecting] = useState(false)
  const [rejectReason, setRejectReason] = useState('')
  const [merging, setMerging] = useState(false)
  const [mergeTaskID, setMergeTaskID] = useState('')
  const [answer, setAnswer] = useState('')

  const run = useCallback(async (action: string, fn: () => Promise<unknown>) => {
    setBusy(action)
    try {
      await fn()
      onChanged()
    } catch {
      // State chip stays; the row can be retried.
    } finally {
      setBusy('')
    }
  }, [onChanged])

  const accept = useCallback(() => {
    const overrides: WorkTaskPatch = {}
    if (editing) {
      if (title.trim()) overrides.title = title.trim()
      if (priority) overrides.priority = priority as WorkTaskPatch['priority']
      if (deadline) overrides.deadline = `${deadline}T18:00:00Z`
      const tagList = tags.split(',').map((s) => s.trim()).filter(Boolean)
      if (tagList.length > 0) overrides.tags = tagList
      if (project.trim()) overrides.project_id = project.trim()
    }
    void run('accept', async () => {
      const { task } = await acceptWorkInbox(item.id, overrides)
      if (task) onTaskCreated?.(task)
    })
  }, [editing, title, priority, deadline, tags, project, run, item.id, onTaskCreated])

  const proposal = item.proposal
  const state = item.state

  return (
    <div
      data-testid="inbox-item"
      data-inbox-item={item.id}
      style={{ padding: '0.45rem 0', borderBottom: '1px solid var(--tm-border)', outline: highlight ? '2px solid var(--tm-teal, #4fbdba)' : undefined, outlineOffset: 2 }}
    >
      <div style={{ display: 'flex', alignItems: 'flex-start', gap: '0.4rem', fontSize: '0.84rem' }}>
        <span style={{ flex: 1, minWidth: 0 }}>{item.text}</span>
        <ClassChip classification={item.classification} />
        <StateChip state={state} />
        {item.source_title && <span style={{ ...mutedStyle, flexShrink: 0 }}>{item.source_title}</span>}
      </div>

      {/* Передача делегирования (§7.4): who / what / expected result / by when —
          the transfer context of a delegation_offer; accept takes the task over,
          reject sends it back (delegation.status via the backend). */}
      {item.classification === 'delegation_offer' && (
        <div data-testid="delegation-offer" style={{ margin: '0.35rem 0', padding: '0.45rem 0.6rem', border: '1px solid var(--tm-border)', borderRadius: 6, background: 'var(--tm-raised)', fontSize: '0.8rem' }}>
          <div style={{ ...mutedStyle, marginBottom: '0.25rem' }}>{t('workday.inbox_delegation_hint')}</div>
          {proposal?.task?.title && (
            <div style={{ display: 'flex', gap: '0.35rem', alignItems: 'baseline' }}>
              <span style={mutedStyle}>{t('workday.inbox_delegation_what')}</span>
              <AiBadge source="model">{proposal.task.title}</AiBadge>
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
          {item.proposal?.dedupe_task_id && (
            <button
              type="button"
              data-testid="delegation-offer-open"
              onClick={() => onOpenTask?.(item.proposal!.dedupe_task_id!)}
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

      {proposal && state !== 'processing' && state !== 'failed' && <ProposalCard proposal={proposal} />}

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

      {(state === 'proposal_ready' || state === 'needs_clarification') && (
        <div style={{ display: 'flex', alignItems: 'center', gap: '0.55rem', marginTop: '0.35rem', flexWrap: 'wrap' }}>
          {state === 'proposal_ready' && (
            <>
              <button
                type="button"
                disabled={busy !== ''}
                onClick={accept}
                style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }}
              >
                {busy === 'accept' ? <span className="spinner spinner-sm" /> : <Checkmark size={13} />}
                {t('workday.inbox_accept')}
              </button>
              <button type="button" onClick={() => setEditing((prev) => !prev)} style={{ ...linkStyle, color: 'var(--tm-text-2)' }}>
                {editing ? t('workday.inbox_edit_hide') : t('workday.inbox_edit')}
              </button>
            </>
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

      {/* Accept overrides: plain inputs — user-entered values are facts (§12.4). */}
      {editing && state === 'proposal_ready' && (
        <div style={{ display: 'grid', gridTemplateColumns: 'auto 1fr', gap: '0.25rem 0.5rem', alignItems: 'center', margin: '0.35rem 0', fontSize: '0.78rem' }}>
          <span style={mutedStyle}>{t('workday.field_title')}</span>
          <input value={title} onChange={(e) => setTitle(e.target.value)} style={inputStyle} />
          <span style={mutedStyle}>{t('workday.field_priority')}</span>
          <select value={priority} onChange={(e) => setPriority(e.target.value)} style={tinyInputStyle}>
            {WORK_TASK_PRIORITIES.map((p) => <option key={p} value={p}>{t(`workday.priority_${p}`)}</option>)}
          </select>
          <span style={mutedStyle}>{t('workday.field_deadline')}</span>
          <input type="date" value={deadline} onChange={(e) => setDeadline(e.target.value)} style={tinyInputStyle} />
          <span style={mutedStyle}>{t('workday.field_tags')}</span>
          <input value={tags} onChange={(e) => setTags(e.target.value)} placeholder={t('workday.field_tags_ph')} style={inputStyle} />
          <span style={mutedStyle}>{t('workday.field_project')}</span>
          <input value={project} onChange={(e) => setProject(e.target.value)} style={inputStyle} />
        </div>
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
