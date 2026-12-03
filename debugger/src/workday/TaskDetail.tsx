import { Fragment, useCallback, useEffect, useState } from 'react'
import { Add, ChevronDown, ChevronUp, Close, TrashCan } from '@carbon/icons-react'
import {
  addWorkTaskDependency, addWorkTaskParticipant, deleteWorkTask,
  removeWorkTaskDependency, removeWorkTaskParticipant, updateWorkTask,
  workTask, workTaskEvents,
  type WorkTask, type WorkTaskDependency, type WorkTaskEvent,
  type WorkTaskParticipant, type WorkTaskPatch,
} from '../kernelApi'
import { workspaceApi } from '../workspaceApi'
import { useConfirm } from '../ConfirmDialog'
import { useI18n } from '../i18n'
import { DEADLINE_TYPES, WORK_TASK_PRIORITIES } from '../kernelApi'
import { formatHM, normalizeDeadlineType, normalizePriority } from './helpers'
import { inputStyle, linkStyle, mutedStyle, tinyInputStyle } from './styles'
import { eventActor, taskEventText } from './taskEvents'
import TaskPicker from './TaskPicker'
import TagEditor from './TagEditor'
import Delegate from './Delegate'
import DateInput from './DateInput'
import ParticipantSuggestions from './ParticipantSuggestions'
import SagaField from './SagaField'

// TaskDetail (ТЗ §12.2): the expanded inline card — every attribute editable
// in place (one save), participants & dependencies managed live, context &
// source refs as clickable rows, expectation/delegation facts and the change
// history (newest first, folded by default behind the header toggle — the
// audit trail is not the daily working surface, and its rows are human text
// via taskEvents.ts, never raw kinds or JSON). Tags edit through the
// artifact-style TagEditor (immediate PATCH per change); the Delegate block
// owns both delegation paths (§7.4). No separate edit page exists anywhere
// (§12.3).

const PARTICIPANT_ROLES = ['owner', 'contributor', 'reviewer', 'stakeholder', 'requester']
const DEPENDENCY_KINDS = ['blocks', 'depends_on', 'related', 'duplicate']



export default function TaskDetail({ task, projects, onUpdated, onDeleted, onClose }: {
  task: WorkTask
  projects: { id: string; name: string }[]
  onUpdated: (task: WorkTask) => void
  onDeleted: (id: string) => void
  /** Collapses the card (the list is not a scroll box while a card is open). */
  onClose?: () => void
}) {
  const { t, locale } = useI18n()
  const { confirmDialog, dialog } = useConfirm()

  const [draft, setDraft] = useState(() => ({
    title: task.title,
    description: task.description ?? '',
    deadline: (task.deadline ?? '').slice(0, 10),
    deadline_type: normalizeDeadlineType(task.deadline_type),
    scheduled_start: task.scheduled_start ? task.scheduled_start.slice(0, 16) : '',
    scheduled_end: task.scheduled_end ? task.scheduled_end.slice(0, 16) : '',
    estimated_minutes: task.estimated_minutes ?? 0,
    project_id: task.project_id ?? '',
    saga_id: task.saga_id ?? '',
    owner_id: task.owner_id ?? '',
    expected_result: task.expectation?.expected_result ?? '',
    expected_at: task.expectation?.expected_at ?? '',
    next_event: task.expectation?.next_event ?? '',
    blocker: task.expectation?.blocker ?? '',
  }))
  const [busy, setBusy] = useState(false)
  const [participants, setParticipants] = useState<WorkTaskParticipant[]>([])
  const [dependencies, setDependencies] = useState<WorkTaskDependency[]>([])
  const [events, setEvents] = useState<WorkTaskEvent[]>([])
  const [users, setUsers] = useState<{ id: string; name: string }[]>([])
  const [newUserID, setNewUserID] = useState('')
  const [newRole, setNewRole] = useState('contributor')
  const [depTaskID, setDepTaskID] = useState('')
  const [depKind, setDepKind] = useState('depends_on')
  const [showHistory, setShowHistory] = useState(false)

  const reload = useCallback(() => {
    workTask(task.id)
      .then((page) => {
        setParticipants(page.participants ?? [])
        setDependencies(page.dependencies ?? [])
      })
      .catch(() => {})
    workTaskEvents(task.id)
      .then((page) => {
        setEvents([...(page.events ?? [])].sort((a, b) => (b.created_at ?? '').localeCompare(a.created_at ?? '')))
      })
      .catch(() => {})
  }, [task.id])

  useEffect(() => { reload() }, [reload])

  useEffect(() => {
    let alive = true
    workspaceApi.listUsers()
      .then((page) => { if (alive) setUsers((page.users ?? []).map((u) => ({ id: u.id, name: u.name }))) })
      .catch(() => {})
    return () => { alive = false }
  }, [])

  const save = useCallback(async () => {
    setBusy(true)
    try {
      const expectation = draft.expected_result || draft.expected_at || draft.next_event || draft.blocker
        ? { expected_result: draft.expected_result, expected_at: draft.expected_at, next_event: draft.next_event, blocker: draft.blocker }
        : null
      const patch: WorkTaskPatch = {
        title: draft.title.trim(),
        description: draft.description,
        deadline: draft.deadline ? `${draft.deadline}T18:00:00Z` : null,
        deadline_type: draft.deadline ? draft.deadline_type : 'none',
        // The time block keeps the app's UTC clock contract (the timeline is
        // laid out in UTC, see helpers.timelineSlot).
        scheduled_start: draft.scheduled_start ? new Date(`${draft.scheduled_start}:00Z`).toISOString() : null,
        scheduled_end: draft.scheduled_end ? new Date(`${draft.scheduled_end}:00Z`).toISOString() : null,
        estimated_minutes: draft.estimated_minutes > 0 ? draft.estimated_minutes : null,
        project_id: draft.project_id,
        saga_id: draft.saga_id,
        owner_id: draft.owner_id,
        expectation,
      }
      const { task: next } = await updateWorkTask(task.id, patch)
      onUpdated(next)
    } catch {
      // Draft stays — the user can retry the save.
    } finally {
      setBusy(false)
    }
  }, [draft, task.id, onUpdated])

  const remove = useCallback(async () => {
    const ok = await confirmDialog({ title: t('workday.detail_delete_confirm'), danger: true, confirmLabel: t('action.delete') })
    if (!ok) return
    try {
      await deleteWorkTask(task.id)
      onDeleted(task.id)
    } catch {
      // The row remains; a failed delete is not silent — nothing changed.
    }
  }, [confirmDialog, t, task.id, onDeleted])

  const row = (label: string, control: React.ReactNode) => (
    <>
      <span style={mutedStyle}>{label}</span>
      {control}
    </>
  )
  // One grid row of one or two label/control pairs — «Срок | Оценка»,
  // «Проект | Ответственный» — so the card stays compact instead of a
  // fifty-field form (ТЗ §5.1).
  const pairs = (...cells: Array<[string, React.ReactNode]>) => (
    <div style={{ display: 'grid', gridTemplateColumns: cells.length === 2 ? 'auto minmax(0, 1fr) auto minmax(0, 1fr)' : 'auto minmax(0, 1fr)', gap: '0.35rem 0.6rem', alignItems: 'center' }}>
      {cells.map(([label, control], i) => (
        <Fragment key={i}>
          <span style={{ ...mutedStyle, whiteSpace: 'nowrap' }}>{label}</span>
          {control}
        </Fragment>
      ))}
    </div>
  )

  return (
    <div data-testid="task-detail" style={{ border: '1px solid var(--tm-border)', borderRadius: 6, padding: '0.55rem 0.7rem', margin: '0.35rem 0 0.55rem', background: 'var(--tm-raised)', fontSize: '0.8rem', display: 'flex', flexDirection: 'column', gap: '0.35rem' }}>
      {pairs([t('workday.field_title'), <input value={draft.title} onChange={(e) => setDraft({ ...draft, title: e.target.value })} style={inputStyle} />])}
      {pairs([t('workday.detail_description'), <textarea value={draft.description} onChange={(e) => setDraft({ ...draft, description: e.target.value })} rows={2} style={{ ...inputStyle, width: '100%', boxSizing: 'border-box', resize: 'vertical' }} />])}
      {pairs(
        [t('workday.field_deadline'), (
          <span style={{ display: 'inline-flex', gap: '0.35rem', alignItems: 'center', flexWrap: 'wrap' }}>
            <DateInput value={draft.deadline} onChange={(deadline) => setDraft({ ...draft, deadline })} ariaLabel={t('workday.field_deadline')} testId="detail-deadline" />
            <select value={draft.deadline_type} onChange={(e) => setDraft({ ...draft, deadline_type: e.target.value as typeof draft.deadline_type })} style={tinyInputStyle}>
              {DEADLINE_TYPES.map((d) => <option key={d} value={d}>{t(`workday.deadline_type_${d}`)}</option>)}
            </select>
          </span>
        )],
        [t('workday.detail_estimate'), (
          <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.3rem' }}>
            <input type="number" min={0} step={5} value={draft.estimated_minutes} onChange={(e) => setDraft({ ...draft, estimated_minutes: Number(e.target.value) })} style={{ ...tinyInputStyle, width: '5rem' }} aria-label={t('workday.detail_estimate')} />
            {draft.estimated_minutes > 0 && <span style={mutedStyle}>≈ {formatHM(draft.estimated_minutes)}</span>}
          </span>
        )],
      )}
      {pairs([t('workday.detail_schedule'), (
        <span style={{ display: 'inline-flex', gap: '0.35rem', alignItems: 'center', flexWrap: 'wrap' }}>
          <DateInput withTime value={draft.scheduled_start} onChange={(scheduled_start) => setDraft({ ...draft, scheduled_start })} ariaLabel={t('workday.plan_start')} testId="detail-scheduled-start" />
          <span style={mutedStyle}>–</span>
          <DateInput withTime value={draft.scheduled_end} onChange={(scheduled_end) => setDraft({ ...draft, scheduled_end })} ariaLabel={t('workday.detail_schedule_end')} testId="detail-scheduled-end" />
        </span>
      )])}
      {pairs(
        [t('workday.field_project'), (
          <select value={draft.project_id} onChange={(e) => setDraft({ ...draft, project_id: e.target.value })} style={{ ...tinyInputStyle, width: '100%' }}>
            <option value="">{t('workday.filter_project_all')}</option>
            {projects.map((p) => <option key={p.id} value={p.id}>{p.name}</option>)}
          </select>
        )],
        [t('workday.detail_owner'), users.length > 0 ? (
          <select value={draft.owner_id} onChange={(e) => setDraft({ ...draft, owner_id: e.target.value })} style={{ ...tinyInputStyle, width: '100%' }}>
            {(users.some((u) => u.id === draft.owner_id) ? users : [...users, { id: draft.owner_id, name: task.owner_name || draft.owner_id }]).map((u) => (
              <option key={u.id} value={u.id}>{u.name || u.id}</option>
            ))}
          </select>
        ) : (
          <input value={draft.owner_id} onChange={(e) => setDraft({ ...draft, owner_id: e.target.value })} placeholder={task.owner_name || task.owner_id} style={inputStyle} />
        )],
      )}
      {pairs(
        [t('workday.field_saga'), (
          <SagaField value={draft.saga_id} project={draft.project_id} onChange={(saga_id) => setDraft({ ...draft, saga_id })} style={{ width: '100%' }} testId="detail-saga" />
        )],
        [t('workday.field_tags'), (
          <TagEditor
            id={`tags-${task.id}`}
            value={task.tags ?? []}
            busy={busy}
            placeholder={t('workday.field_tags_ph')}
            onCommit={(tags) => { void updateWorkTask(task.id, { tags }).then(({ task: next }) => onUpdated(next)).catch(() => {}) }}
          />
        )],
      )}

      {/* Expectation (§3.4) — what we wait for and what blocks it; 2×2. */}
      <div style={{ ...mutedStyle, textTransform: 'uppercase', letterSpacing: '0.04em', margin: '0.35rem 0 0' }}>{t('workday.detail_expectation')}</div>
      {pairs(
        [t('workday.expect_result'), <input value={draft.expected_result} onChange={(e) => setDraft({ ...draft, expected_result: e.target.value })} style={inputStyle} />],
        [t('workday.expect_at'), <DateInput withTime value={draft.expected_at.slice(0, 16)} onChange={(expected_at) => setDraft({ ...draft, expected_at: expected_at ? new Date(`${expected_at}:00Z`).toISOString() : '' })} ariaLabel={t('workday.expect_at')} testId="detail-expected-at" />],
      )}
      {pairs(
        [t('workday.expect_next'), <input value={draft.next_event} onChange={(e) => setDraft({ ...draft, next_event: e.target.value })} style={inputStyle} />],
        [t('workday.expect_blocker'), <input value={draft.blocker} onChange={(e) => setDraft({ ...draft, blocker: e.target.value })} style={inputStyle} />],
      )}

      {/* Delegation (§7.4) — «Делегировать» to a human or an agent, state chip,
          run progress; expectation fields live in the Ожидания area above. */}
      <div style={{ marginTop: '0.25rem' }}>
        <Delegate task={task} users={users} onUpdated={onUpdated} />
      </div>

      {/* Participants (§4.3). */}
      <div style={{ ...mutedStyle, textTransform: 'uppercase', letterSpacing: '0.04em', margin: '0.25rem 0 0.15rem' }}>{t('workday.detail_participants')}</div>
      {participants.map((p) => (
        <div key={`${p.user_id}:${p.role}`} style={{ display: 'flex', alignItems: 'center', gap: '0.4rem', padding: '0.12rem 0' }}>
          <span>{p.name || p.user_id}</span>
          <span style={mutedStyle}>{t(`workday.role_${p.role}`)}</span>
          <button
            type="button"
            title={t('action.delete')}
            onClick={() => void removeWorkTaskParticipant(task.id, p.user_id, p.role).then(reload).catch(() => {})}
            style={{ ...linkStyle, color: 'var(--tm-text-3)', display: 'inline-flex' }}
          >
            <Close size={12} />
          </button>
        </div>
      ))}
      <div style={{ display: 'flex', gap: '0.35rem', alignItems: 'center', marginTop: '0.25rem', flexWrap: 'wrap' }}>
        <select value={newUserID} onChange={(e) => setNewUserID(e.target.value)} style={tinyInputStyle}>
          <option value="">{t('workday.detail_user_pick')}</option>
          {users.map((u) => <option key={u.id} value={u.id}>{u.name || u.id}</option>)}
        </select>
        <select value={newRole} onChange={(e) => setNewRole(e.target.value)} style={tinyInputStyle}>
          {PARTICIPANT_ROLES.map((r) => <option key={r} value={r}>{t(`workday.role_${r}`)}</option>)}
        </select>
        <button
          type="button"
          disabled={!newUserID}
          onClick={() => void addWorkTaskParticipant(task.id, { user_id: newUserID, role: newRole }).then(() => { setNewUserID(''); reload() }).catch(() => {})}
          style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }}
        >
          <Add size={13} /> {t('workday.detail_participant_add')}
        </button>
      </div>
      {/* Supervisor participant suggestions (§7.1) with AiBadge provenance. */}
      <div style={{ marginTop: '0.35rem' }}>
        <ParticipantSuggestions taskID={task.id} onAdded={reload} />
      </div>

      {/* Dependencies (§4.4). */}
      <div style={{ ...mutedStyle, textTransform: 'uppercase', letterSpacing: '0.04em', margin: '0.25rem 0 0.15rem' }}>{t('workday.detail_dependencies')}</div>
      {dependencies.map((d) => (
        <div key={`${d.linked_task_id}:${d.kind}`} style={{ display: 'flex', alignItems: 'center', gap: '0.4rem', padding: '0.12rem 0' }}>
          <span>{d.title || d.linked_task_id}</span>
          <span style={mutedStyle}>{t(`workday.dep_${d.kind}`)}</span>
          <button
            type="button"
            title={t('action.delete')}
            onClick={() => void removeWorkTaskDependency(task.id, d.linked_task_id, d.kind).then(reload).catch(() => {})}
            style={{ ...linkStyle, color: 'var(--tm-text-3)', display: 'inline-flex' }}
          >
            <Close size={12} />
          </button>
        </div>
      ))}
      <div style={{ display: 'flex', gap: '0.35rem', alignItems: 'center', marginTop: '0.25rem', flexWrap: 'wrap' }}>
        <TaskPicker value={depTaskID} onChange={setDepTaskID} excludeID={task.id} style={{ ...tinyInputStyle, maxWidth: '12rem' }} />
        <select value={depKind} onChange={(e) => setDepKind(e.target.value)} style={tinyInputStyle}>
          {DEPENDENCY_KINDS.map((k) => <option key={k} value={k}>{t(`workday.dep_${k}`)}</option>)}
        </select>
        <button
          type="button"
          disabled={!depTaskID}
          onClick={() => void addWorkTaskDependency(task.id, { linked_task_id: depTaskID, kind: depKind }).then(() => { setDepTaskID(''); reload() }).catch(() => {})}
          style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }}
        >
          <Add size={13} /> {t('workday.detail_dependency_add')}
        </button>
      </div>

      {/* Context & source references (§4.5) — clickable rows to the origin. */}
      {([['workday.detail_context_refs', task.context_refs], ['workday.detail_source_refs', task.source_refs]] as const).map(([labelKey, refs]) => (
        (refs ?? []).length > 0 && (
          <div key={labelKey} style={{ marginTop: '0.25rem' }}>
            <div style={{ ...mutedStyle, textTransform: 'uppercase', letterSpacing: '0.04em', marginBottom: '0.2rem' }}>{t(labelKey)}</div>
            {(refs ?? []).map((ref, i) => (
              <div key={`${ref.ref}-${i}`} style={{ padding: '0.1rem 0' }}>
                {ref.url ? (
                  <a href={ref.url} target="_blank" rel="noreferrer" style={{ ...linkStyle, fontSize: '0.82rem' }}>
                    {ref.title || ref.ref} <span style={mutedStyle}>{ref.kind}</span>
                  </a>
                ) : (
                  <span style={{ fontSize: '0.82rem', color: 'var(--tm-text)' }}>{ref.title || ref.ref} <span style={mutedStyle}>{ref.kind}</span></span>
                )}
              </div>
            ))}
          </div>
        )
      ))}

      {/* Change history (§11.3) — the audit trail, folded by default behind
          the header toggle; rows are human text (taskEvents.ts), newest first. */}
      <div style={{ display: 'flex', alignItems: 'center', gap: '0.45rem', margin: '0.25rem 0 0.15rem' }}>
        <button
          type="button"
          data-testid="task-history-toggle"
          aria-expanded={showHistory}
          onClick={() => setShowHistory((v) => !v)}
          style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem', color: 'var(--tm-text-2)' }}
        >
          {showHistory ? <ChevronUp size={12} /> : <ChevronDown size={12} />}
          {t('workday.detail_history')}
        </button>
        {events.length > 0 && <span style={mutedStyle}>{events.length}</span>}
      </div>
      {showHistory && (
        events.length === 0
          ? <div style={mutedStyle}>{t('workday.detail_history_empty')}</div>
          : events.map((event) => {
            const text = taskEventText(event, { t, users, locale })
            return (
              <div key={event.id} style={{ display: 'flex', gap: '0.45rem', alignItems: 'baseline', padding: '0.1rem 0', fontSize: '0.76rem' }}>
                <span style={{ color: 'var(--tm-text)', whiteSpace: 'nowrap' }}>{text.label}</span>
                <span style={mutedStyle}>{eventActor(event.actor, { t, users, locale })}</span>
                <span style={{ ...mutedStyle, flexShrink: 0 }}>{new Date(event.created_at).toLocaleString(locale)}</span>
                {text.detail != null && text.detail !== '' && (
                  <span style={{ ...mutedStyle, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }} title={JSON.stringify(event.payload ?? null)}>
                    {text.detail}
                  </span>
                )}
              </div>
            )
          })
      )}

      <div style={{ display: 'flex', gap: '0.6rem', alignItems: 'center', marginTop: '0.65rem' }}>
        <button type="button" disabled={busy || !draft.title.trim()} onClick={() => void save()} style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }}>
          {busy && <span className="spinner spinner-sm" />}
          {t('action.save')}
        </button>
        <button type="button" onClick={() => void remove()} style={{ ...linkStyle, color: 'var(--tm-danger)', display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }}>
          <TrashCan size={13} /> {t('action.delete')}
        </button>
        <span style={{ flex: 1 }} />
        {onClose && (
          <button type="button" onClick={onClose} title={t('workday.task_collapse')} style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem', color: 'var(--tm-text-3)' }}>
            <ChevronUp size={13} /> {t('workday.task_collapse')}
          </button>
        )}
      </div>
      {dialog}
    </div>
  )
}
