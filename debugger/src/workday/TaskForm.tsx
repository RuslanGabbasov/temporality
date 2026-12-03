import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import {
  Add, Ai, Calendar, ChevronDown, ChevronUp, Close, Folder, Link, Renew, Tag, Time,
  TrashCan, UserMultiple,
} from '@carbon/icons-react'
import {
  addWorkTaskDependency, addWorkTaskParticipant, createWorkTask, deleteWorkTask,
  removeWorkTaskDependency, removeWorkTaskParticipant, updateWorkTask,
  workTask, workTaskEvents, DEADLINE_TYPES, WORK_TASK_PRIORITIES,
  type DeadlineType, type WorkTask, type WorkTaskDependency, type WorkTaskEvent,
  type WorkTaskInput, type WorkTaskParticipant, type WorkTaskPatch, type WorkTaskPriority,
} from '../kernelApi'
import { workspaceApi } from '../workspaceApi'
import { useConfirm } from '../ConfirmDialog'
import { useI18n } from '../i18n'
import { formatHM, normalizeDeadlineType, normalizePriority } from './helpers'
import { inputStyle, linkStyle, mutedStyle, tinyInputStyle } from './styles'
import { eventActor, taskEventText } from './taskEvents'
import DateInput from './DateInput'
import SagaField from './SagaField'
import TagEditor from './TagEditor'
import TaskPicker from './TaskPicker'
import ParticipantSuggestions from './ParticipantSuggestions'
import Delegate from './Delegate'
import { describeDay, type ParsedDraft } from './smartInput'
import { todayKey } from './helpers'

// TaskForm — the task card of creation AND editing, one layout for both
// («не мешанина из контролов»): a hero (title + description), the four field
// tiles (Срок / Оценка / Проект / Теги), the Участники / Связи pair, a single
// «Дополнительно» drawer for everything contextual and the action footer.
// Create mode additionally carries the smart-input provenance card
// («Что мы определили») and the draft badge; edit mode carries the live
// participants/dependencies/history the old inline editor owned.

const PARTICIPANT_ROLES = ['owner', 'contributor', 'reviewer', 'stakeholder', 'requester']
const DEPENDENCY_KINDS = ['blocks', 'depends_on', 'related', 'duplicate']

interface FormDraft {
  title: string
  description: string
  deadline: string
  deadline_type: DeadlineType
  estimated_minutes: number
  project_id: string
  saga_id: string
  owner_id: string
  priority: WorkTaskPriority
  scheduled_start: string
  scheduled_end: string
  expected_result: string
  expected_at: string
  next_event: string
  blocker: string
}

const emptyDraft: FormDraft = {
  title: '', description: '', deadline: '', deadline_type: 'none', estimated_minutes: 0,
  project_id: '', saga_id: '', owner_id: '', priority: 'medium',
  scheduled_start: '', scheduled_end: '',
  expected_result: '', expected_at: '', next_event: '', blocker: '',
}

export interface TaskFormValues extends FormDraft {
  tags: string[]
}

/** The exact save mapping both modes share: the UTC clock contract for the
 *  schedule (the timeline is laid out in UTC — helpers.timelineSlot) and the
 *  18:00Z deadline convention. */
export function taskPatchOf(values: TaskFormValues): WorkTaskPatch {
  const expectation = values.expected_result || values.expected_at || values.next_event || values.blocker
    ? { expected_result: values.expected_result, expected_at: values.expected_at, next_event: values.next_event, blocker: values.blocker }
    : null
  return {
    title: values.title.trim(),
    description: values.description,
    deadline: values.deadline ? `${values.deadline}T18:00:00Z` : null,
    deadline_type: values.deadline ? values.deadline_type : 'none',
    scheduled_start: values.scheduled_start ? new Date(`${values.scheduled_start}:00Z`).toISOString() : null,
    scheduled_end: values.scheduled_end ? new Date(`${values.scheduled_end}:00Z`).toISOString() : null,
    estimated_minutes: values.estimated_minutes > 0 ? values.estimated_minutes : null,
    project_id: values.project_id,
    saga_id: values.saga_id,
    owner_id: values.owner_id,
    priority: values.priority,
    expectation,
    tags: values.tags,
  }
}

export default function TaskForm({
  mode, task, projects, initial, suggestions,
  onCreated, onSaved, onDeleted, onCancel, onClose, onInbox,
}: {
  mode: 'create' | 'edit'
  /** Edit mode: the task being edited (the card owns its live satellites). */
  task?: WorkTask
  projects: { id: string; name: string }[]
  /** Create mode: prefilled values (the QuickAdd smart line hands its parse over). */
  initial?: Partial<TaskFormValues>
  /** Create mode: the smart-input parse behind «Что мы определили». */
  suggestions?: ParsedDraft
  onCreated?: (task: WorkTask) => void
  onSaved?: (task: WorkTask) => void
  onDeleted?: (id: string) => void
  onCancel?: () => void
  onClose?: () => void
  /** Create mode: bare capture — the text goes to the inbox for the supervisor. */
  onInbox?: (title: string) => void
}) {
  const { t, locale } = useI18n()
  const { confirmDialog, dialog } = useConfirm()
  const today = useMemo(() => todayKey(), [])
  const mountedAt = useRef(Date.now())
  const [age, setAge] = useState(0)

  const [draft, setDraft] = useState<FormDraft>(() => ({
    ...emptyDraft,
    ...(task ? {
      title: task.title,
      description: task.description ?? '',
      deadline: (task.deadline ?? '').slice(0, 10),
      deadline_type: normalizeDeadlineType(task.deadline_type),
      estimated_minutes: task.estimated_minutes ?? 0,
      project_id: task.project_id ?? '',
      saga_id: task.saga_id ?? '',
      owner_id: task.owner_id ?? '',
      priority: normalizePriority(task.priority),
      scheduled_start: task.scheduled_start ? task.scheduled_start.slice(0, 16) : '',
      scheduled_end: task.scheduled_end ? task.scheduled_end.slice(0, 16) : '',
      expected_result: task.expectation?.expected_result ?? '',
      expected_at: task.expectation?.expected_at ?? '',
      next_event: task.expectation?.next_event ?? '',
      blocker: task.expectation?.blocker ?? '',
    } : {}),
    ...(initial ?? {}),
  }))
  const [tags, setTags] = useState<string[]>(() => [...(task?.tags ?? []), ...(initial?.tags ?? [])])
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [moreOpen, setMoreOpen] = useState(false)
  const [sugOpen, setSugOpen] = useState(true)
  const [drops, setDrops] = useState<Set<keyof ParsedDraft>>(new Set())
  const values: TaskFormValues = useMemo(() => ({ ...draft, tags }), [draft, tags])

  // Edit satellites: participants, dependencies, history, users.
  const [participants, setParticipants] = useState<WorkTaskParticipant[]>([])
  const [dependencies, setDependencies] = useState<WorkTaskDependency[]>([])
  const [events, setEvents] = useState<WorkTaskEvent[]>([])
  const [users, setUsers] = useState<{ id: string; name: string }[]>([])
  const [newUserID, setNewUserID] = useState('')
  const [newRole, setNewRole] = useState('contributor')
  const [queued, setQueued] = useState<WorkTaskParticipant[]>([])
  const [depTaskID, setDepTaskID] = useState('')
  const [depKind, setDepKind] = useState('depends_on')
  const [showHistory, setShowHistory] = useState(false)

  // The draft badge («Черновик · 1 мин») — create mode only, ticks with the
  // form's age so the card reads as a living draft, not a frozen dialog.
  useEffect(() => {
    if (mode !== 'create') return
    const timer = window.setInterval(() => setAge(Math.max(1, Math.round((Date.now() - mountedAt.current) / 60000))), 30000)
    setAge(1)
    return () => window.clearInterval(timer)
  }, [mode])

  const reload = useCallback(() => {
    if (!task) return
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
  }, [task])

  useEffect(() => { reload() }, [reload])

  useEffect(() => {
    let alive = true
    workspaceApi.listUsers()
      .then((page) => { if (alive) setUsers((page.users ?? []).map((u) => ({ id: u.id, name: u.name }))) })
      .catch(() => {})
    return () => { alive = false }
  }, [])

  const set = <K extends keyof FormDraft>(key: K, value: FormDraft[K]) => setDraft((prev) => ({ ...prev, [key]: value }))

  const submit = useCallback(async () => {
    const title = values.title.trim()
    if (!title || busy) return
    setBusy(true)
    setError('')
    try {
      if (mode === 'create') {
        const { task: created } = await createWorkTask({ ...taskPatchOf(values), title, status: 'ready' })
        // Queued participants ride right after creation — the card collects
        // them, the task id only exists now.
        for (const p of queued) {
          await addWorkTaskParticipant(created.id, { user_id: p.user_id, role: p.role }).catch(() => {})
        }
        onCreated?.(created)
      } else if (task) {
        const { task: next } = await updateWorkTask(task.id, taskPatchOf(values))
        onSaved?.(next)
      }
    } catch (e) {
      // The draft stays on screen — a lost edit is the worst outcome.
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }, [busy, mode, onCreated, onSaved, queued, task, values])

  const remove = useCallback(async () => {
    if (!task) return
    const ok = await confirmDialog({ title: t('workday.detail_delete_confirm'), danger: true, confirmLabel: t('action.delete') })
    if (!ok) return
    try {
      await deleteWorkTask(task.id)
      onDeleted?.(task.id)
    } catch {
      // The row remains; a failed delete is not silent — nothing changed.
    }
  }, [confirmDialog, t, task, onDeleted])

  const dropSuggestion = (key: keyof ParsedDraft) => {
    setDrops((prev) => new Set(prev).add(key))
    // The chip's ✕ says «не используйте эту догадку» — the field value goes
    // with it, otherwise the guess would keep steering the created task.
    if (key === 'project') set('project_id', '')
    if (key === 'deadline') { set('deadline', ''); set('deadline_type', 'none') }
    if (key === 'minutes') set('estimated_minutes', 0)
    if (key === 'tags') setTags([])
    if (key === 'priority') set('priority', 'medium')
  }

  // ── small building blocks of the card ────────────────────────────────────
  const fieldTile = (icon: ReactNode, label: string, control: ReactNode, testId?: string) => (
    <div data-testid={testId} style={{ flex: '1 1 0', minWidth: '9rem', border: '1px solid var(--tm-border)', borderRadius: 10, padding: '0.5rem 0.65rem', display: 'flex', flexDirection: 'column', gap: '0.35rem', background: 'var(--tm-raised)' }}>
      <div style={{ display: 'flex', alignItems: 'center', gap: '0.4rem', color: 'var(--tm-text-3)', fontSize: '0.72rem' }}>
        <span style={{ color: 'var(--tm-teal, #4fbdba)', display: 'inline-flex' }}>{icon}</span>
        {label}
      </div>
      <div style={{ fontSize: '0.84rem', color: 'var(--tm-text)' }}>{control}</div>
    </div>
  )

  const panelCard = (title: string, icon: ReactNode, body: ReactNode, testId?: string) => (
    <div data-testid={testId} style={{ flex: '1 1 0', minWidth: '14rem', border: '1px solid var(--tm-border)', borderRadius: 10, padding: '0.55rem 0.75rem', background: 'var(--tm-raised)', display: 'flex', flexDirection: 'column', gap: '0.4rem' }}>
      <div style={{ display: 'flex', alignItems: 'center', gap: '0.4rem', fontSize: '0.82rem', fontWeight: 600, color: 'var(--tm-text)' }}>
        <span style={{ color: 'var(--tm-teal, #4fbdba)', display: 'inline-flex' }}>{icon}</span>
        {title}
      </div>
      {body}
    </div>
  )

  const estimatePreview = values.estimated_minutes > 0 && (
    <span style={mutedStyle}>≈ {formatHM(values.estimated_minutes)}</span>
  )

  return (
    <div
      data-testid={mode === 'edit' ? 'task-detail' : 'task-form'}
      style={{ border: '1px solid var(--tm-border)', borderRadius: 12, background: 'var(--tm-surface)', display: 'flex', flexDirection: 'column', gap: '0.65rem', padding: '0.85rem 0.95rem', margin: mode === 'edit' ? '0.35rem 0 0.55rem' : undefined, fontSize: '0.82rem' }}
    >
      {/* Header: identity of the card + the draft badge + close. */}
      <div style={{ display: 'flex', alignItems: 'center', gap: '0.55rem' }}>
        <span style={{ color: 'var(--tm-teal, #4fbdba)', display: 'inline-flex' }}><Ai size={17} /></span>
        <span style={{ fontSize: '0.98rem', fontWeight: 650, color: 'var(--tm-text)' }}>
          {mode === 'create' ? t('workday.form_create_title') : t('workday.form_edit_title')}
        </span>
        <span style={{ flex: 1 }} />
        {mode === 'create' && tags.length + (draft.deadline ? 1 : 0) + (values.estimated_minutes ? 1 : 0) + (draft.project_id ? 1 : 0) > 0 && (
          <span data-testid="task-form-draft" style={{ fontSize: '0.72rem', color: 'var(--tm-text-3)', border: '1px solid var(--tm-border)', borderRadius: 999, padding: '0.12rem 0.6rem' }}>
            {t('workday.form_draft_age', { n: String(age) })}
          </span>
        )}
        {(onClose || onCancel) && (
          <button
            type="button"
            data-testid="task-form-close"
            onClick={() => (mode === 'edit' ? onClose?.() : onCancel?.())}
            title={t('action.cancel')}
            style={{ ...linkStyle, color: 'var(--tm-text-3)', display: 'inline-flex', padding: '0.15rem' }}
          >
            <Close size={16} />
          </button>
        )}
      </div>

      {/* Hero: the task itself — big title, quiet description, the ✨ accent. */}
      <div style={{ border: '1px solid var(--tm-border)', borderRadius: 12, background: 'var(--tm-raised)', padding: '0.75rem 0.95rem', display: 'flex', flexDirection: 'column', gap: '0.45rem', position: 'relative' }}>
        <textarea
          data-testid="task-form-title"
          value={draft.title}
          onChange={(e) => set('title', e.target.value)}
          rows={2}
          placeholder={t('workday.form_title_ph')}
          aria-label={t('workday.field_title')}
          style={{ ...inputStyle, border: 'none', background: 'transparent', padding: 0, fontSize: '1.12rem', fontWeight: 650, lineHeight: 1.35, resize: 'vertical', color: 'var(--tm-text)' }}
        />
        <textarea
          data-testid="task-form-description"
          value={draft.description}
          onChange={(e) => set('description', e.target.value)}
          rows={2}
          placeholder={t('workday.form_description_ph')}
          aria-label={t('workday.detail_description')}
          style={{ ...inputStyle, border: 'none', background: 'transparent', padding: 0, fontSize: '0.86rem', color: 'var(--tm-text-2)', resize: 'vertical' }}
        />
        <span title={t('workday.form_ai_hint')} style={{ position: 'absolute', top: '0.65rem', right: '0.65rem', color: 'var(--tm-text-3)', display: 'inline-flex' }}>
          <Ai size={16} />
        </span>
      </div>

      {/* The four field tiles — one row, icon + label + control per tile. */}
      <div data-testid="task-form-fields" style={{ display: 'flex', gap: '0.55rem', flexWrap: 'wrap' }}>
        {fieldTile(
          <Calendar size={14} />, t('workday.field_deadline'),
          <span style={{ display: 'inline-flex', gap: '0.35rem', alignItems: 'center', flexWrap: 'wrap' }}>
            <DateInput value={draft.deadline} onChange={(deadline) => set('deadline', deadline)} ariaLabel={t('workday.field_deadline')} testId="detail-deadline" />
            <select
              value={draft.deadline_type}
              onChange={(e) => set('deadline_type', e.target.value as DeadlineType)}
              style={tinyInputStyle}
              aria-label={t('workday.field_deadline')}
            >
              {DEADLINE_TYPES.map((d) => <option key={d} value={d}>{t(`workday.deadline_type_${d}`)}</option>)}
            </select>
          </span>,
          'form-field-deadline',
        )}
        {fieldTile(
          <Time size={14} />, t('workday.detail_estimate'),
          <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.35rem' }}>
            <input
              type="number" min={0} step={5} value={values.estimated_minutes}
              onChange={(e) => set('estimated_minutes', Number(e.target.value))}
              style={{ ...tinyInputStyle, width: '5.5rem' }} aria-label={t('workday.detail_estimate')}
            />
            {estimatePreview}
          </span>,
          'form-field-estimate',
        )}
        {fieldTile(
          <Folder size={14} />, t('workday.field_project'),
          <select value={draft.project_id} onChange={(e) => set('project_id', e.target.value)} style={{ ...tinyInputStyle, width: '100%' }} aria-label={t('workday.field_project')}>
            <option value="">{t('workday.filter_project_all')}</option>
            {projects.map((p) => <option key={p.id} value={p.id}>{p.name}</option>)}
          </select>,
          'form-field-project',
        )}
        {fieldTile(
          <Tag size={14} />, t('workday.field_tags'),
          <TagEditor
            id={`tags-${mode === 'edit' ? task?.id : 'new'}`}
            value={tags}
            busy={busy}
            placeholder={t('workday.field_tags_ph')}
            onCommit={(next) => setTags(next)}
          />,
          'form-field-tags',
        )}
      </div>

      {/* Участники | Связи — the people and the saga link. */}
      <div data-testid="task-form-relations" style={{ display: 'flex', gap: '0.55rem', flexWrap: 'wrap' }}>
        {panelCard(
          t('workday.detail_participants'), <UserMultiple size={15} />,
          <>
            {(mode === 'edit' ? participants : queued).map((p) => (
              <div key={`${p.user_id}:${p.role}`} style={{ display: 'flex', alignItems: 'center', gap: '0.4rem' }}>
                <span style={{ border: '1px solid var(--tm-border)', borderRadius: 999, padding: '0.12rem 0.55rem', fontSize: '0.78rem' }}>{p.name || p.user_id}</span>
                <button
                  type="button"
                  title={t('action.delete')}
                  onClick={() => {
                    if (mode === 'edit' && task) {
                      void removeWorkTaskParticipant(task.id, p.user_id, p.role).then(reload).catch(() => {})
                    } else {
                      setQueued((prev) => prev.filter((q) => !(q.user_id === p.user_id && q.role === p.role)))
                    }
                  }}
                  style={{ ...linkStyle, color: 'var(--tm-text-3)', display: 'inline-flex', padding: '0.1rem' }}
                >
                  <Close size={12} />
                </button>
                <span style={mutedStyle}>{t(`workday.role_${p.role}`)}</span>
              </div>
            ))}
            <div style={{ display: 'flex', gap: '0.3rem', alignItems: 'center', flexWrap: 'wrap', marginTop: '0.15rem' }}>
              <select value={newUserID} onChange={(e) => setNewUserID(e.target.value)} style={tinyInputStyle}>
                <option value="">{t('workday.detail_user_pick')}</option>
                {users.map((u) => <option key={u.id} value={u.id}>{u.name || u.id}</option>)}
              </select>
              <select value={newRole} onChange={(e) => setNewRole(e.target.value)} style={tinyInputStyle}>
                {PARTICIPANT_ROLES.map((r) => <option key={r} value={r}>{t(`workday.role_${r}`)}</option>)}
              </select>
              <button
                type="button"
                data-testid="form-participant-add"
                disabled={!newUserID}
                onClick={() => {
                  if (mode === 'edit' && task) {
                    void addWorkTaskParticipant(task.id, { user_id: newUserID, role: newRole }).then(() => { setNewUserID(''); reload() }).catch(() => {})
                  } else {
                    const name = users.find((u) => u.id === newUserID)?.name || newUserID
                    setQueued((prev) => [...prev.filter((q) => !(q.user_id === newUserID && q.role === newRole)), { user_id: newUserID, role: newRole, name }])
                    setNewUserID('')
                  }
                }}
                style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }}
              >
                <Add size={13} /> {t('workday.detail_participant_add')}
              </button>
            </div>
            {mode === 'edit' && task && <ParticipantSuggestions taskID={task.id} onAdded={reload} />}
          </>,
          'form-card-participants',
        )}
        {panelCard(
          t('workday.form_relations'), <Link size={15} />,
          <>
            <SagaField value={draft.saga_id} project={draft.project_id} onChange={(saga_id) => set('saga_id', saga_id)} style={{ width: '100%' }} testId="detail-saga" />
            {!draft.project_id && <div style={{ ...mutedStyle, fontSize: '0.72rem' }}>{t('workday.form_relations_hint')}</div>}
          </>,
          'form-card-relations',
        )}
      </div>

      {/* Дополнительно — one drawer for everything contextual. */}
      <div style={{ border: '1px solid var(--tm-border)', borderRadius: 10, background: 'var(--tm-raised)' }}>
        <button
          type="button"
          data-testid="task-form-more"
          aria-expanded={moreOpen}
          onClick={() => setMoreOpen((v) => !v)}
          style={{ ...linkStyle, width: '100%', display: 'flex', alignItems: 'center', gap: '0.55rem', padding: '0.6rem 0.75rem', color: 'var(--tm-text)' }}
        >
          {moreOpen ? <ChevronUp size={14} /> : <ChevronDown size={14} />}
          <span style={{ fontWeight: 600, fontSize: '0.84rem' }}>{t('workday.form_more')}</span>
          <span style={{ ...mutedStyle, fontSize: '0.74rem' }}>{t('workday.form_more_hint')}</span>
        </button>
        {moreOpen && (
          <div data-testid="task-form-more-body" style={{ display: 'flex', flexDirection: 'column', gap: '0.55rem', padding: '0.15rem 0.75rem 0.75rem' }}>
            <div style={{ display: 'flex', gap: '0.55rem', flexWrap: 'wrap' }}>
              <label style={{ display: 'flex', flexDirection: 'column', gap: '0.25rem', fontSize: '0.74rem', color: 'var(--tm-text-3)' }}>
                {t('workday.field_priority')}
                <select value={draft.priority} onChange={(e) => set('priority', e.target.value as WorkTaskPriority)} style={tinyInputStyle}>
                  {WORK_TASK_PRIORITIES.map((p) => <option key={p} value={p}>{t(`workday.priority_${p}`)}</option>)}
                </select>
              </label>
              <label style={{ display: 'flex', flexDirection: 'column', gap: '0.25rem', fontSize: '0.74rem', color: 'var(--tm-text-3)' }}>
                {t('workday.detail_owner')}
                {users.length > 0 ? (
                  <select value={draft.owner_id} onChange={(e) => set('owner_id', e.target.value)} style={tinyInputStyle}>
                    {(users.some((u) => u.id === draft.owner_id) || !draft.owner_id ? users : [...users, { id: draft.owner_id, name: task?.owner_name || draft.owner_id }]).map((u) => (
                      <option key={u.id} value={u.id}>{u.name || u.id}</option>
                    ))}
                  </select>
                ) : (
                  <input value={draft.owner_id} onChange={(e) => set('owner_id', e.target.value)} placeholder={task?.owner_name || task?.owner_id || ''} style={inputStyle} />
                )}
              </label>
              <label style={{ display: 'flex', flexDirection: 'column', gap: '0.25rem', fontSize: '0.74rem', color: 'var(--tm-text-3)' }}>
                {t('workday.detail_schedule')}
                <span style={{ display: 'inline-flex', gap: '0.35rem', alignItems: 'center' }}>
                  <DateInput withTime value={draft.scheduled_start} onChange={(scheduled_start) => set('scheduled_start', scheduled_start)} ariaLabel={t('workday.plan_start')} testId="detail-scheduled-start" />
                  <span style={mutedStyle}>–</span>
                  <DateInput withTime value={draft.scheduled_end} onChange={(scheduled_end) => set('scheduled_end', scheduled_end)} ariaLabel={t('workday.detail_schedule_end')} testId="detail-scheduled-end" />
                </span>
              </label>
            </div>

            {/* Expectation (§3.4) — what we wait for and what blocks it. */}
            <div style={{ display: 'flex', gap: '0.55rem', flexWrap: 'wrap' }}>
              {([
                [t('workday.expect_result'), 'expected_result', null],
                [t('workday.expect_at'), 'expected_at', 'detail-expected-at'],
                [t('workday.expect_next'), 'next_event', null],
                [t('workday.expect_blocker'), 'blocker', null],
              ] as const).map(([label, key, testId]) => (
                <label key={key} style={{ flex: '1 1 12rem', display: 'flex', flexDirection: 'column', gap: '0.25rem', fontSize: '0.74rem', color: 'var(--tm-text-3)' }}>
                  {label}
                  {key === 'expected_at' ? (
                    <DateInput
                      withTime value={draft.expected_at.slice(0, 16)}
                      onChange={(expected_at) => set('expected_at', expected_at ? new Date(`${expected_at}:00Z`).toISOString() : '')}
                      ariaLabel={label} testId={testId ?? 'detail-expected-at'}
                    />
                  ) : (
                    <input value={draft[key]} onChange={(e) => set(key, e.target.value)} style={inputStyle} />
                  )}
                </label>
              ))}
            </div>

            {mode === 'edit' && task && (
              <>
                <div>
                  <div style={{ ...mutedStyle, textTransform: 'uppercase', letterSpacing: '0.04em', marginBottom: '0.25rem' }}>{t('workday.detail_dependencies')}</div>
                  {dependencies.map((d) => (
                    <div key={`${d.linked_task_id}:${d.kind}`} style={{ display: 'flex', alignItems: 'center', gap: '0.4rem', padding: '0.12rem 0' }}>
                      <span>{d.title || d.linked_task_id}</span>
                      <span style={mutedStyle}>{t(`workday.dep_${d.kind}`)}</span>
                      <button
                        type="button"
                        title={t('action.delete')}
                        onClick={() => void removeWorkTaskDependency(task.id, d.linked_task_id, d.kind).then(reload).catch(() => {})}
                        style={{ ...linkStyle, color: 'var(--tm-text-3)', display: 'inline-flex', padding: '0.1rem' }}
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
                </div>

                <div>
                  <Delegate task={task} users={users} onUpdated={(next) => onSaved?.(next)} />
                </div>

                {/* Context & source references (§4.5) — clickable rows to the origin. */}
                {([['workday.detail_context_refs', task.context_refs], ['workday.detail_source_refs', task.source_refs]] as const).map(([labelKey, refs]) => (
                  (refs ?? []).length > 0 && (
                    <div key={labelKey}>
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

                {/* Change history (§11.3) — folded, human text, newest first. */}
                <div>
                  <div style={{ display: 'flex', alignItems: 'center', gap: '0.45rem' }}>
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
                </div>
              </>
            )}
          </div>
        )}
      </div>

      {/* «Что мы определили» — the smart-input provenance (create mode). */}
      {mode === 'create' && suggestions && (() => {
        const shown = {
          project: suggestions.project && !drops.has('project') ? suggestions.project : null,
          deadline: suggestions.deadline && !drops.has('deadline') ? suggestions.deadline : null,
          minutes: suggestions.minutes != null && !drops.has('minutes') ? suggestions.minutes : null,
          tags: suggestions.tags.filter(() => !drops.has('tags')),
          priority: suggestions.priority && !drops.has('priority') ? suggestions.priority : null,
        }
        const total = (shown.project ? 1 : 0) + (shown.deadline ? 1 : 0) + (shown.minutes != null ? 1 : 0) + shown.tags.length + (shown.priority ? 1 : 0)
        if (total === 0) return null
        return (
          <div data-testid="task-form-suggestions" style={{ border: '1px solid var(--tm-border)', borderRadius: 10, background: 'var(--tm-raised)', padding: '0.55rem 0.75rem' }}>
            <div style={{ display: 'flex', alignItems: 'center', gap: '0.45rem' }}>
              <span style={{ color: 'var(--tm-teal, #4fbdba)', display: 'inline-flex' }}><Ai size={15} /></span>
              <span style={{ fontSize: '0.82rem', fontWeight: 600, color: 'var(--tm-text)' }}>{t('workday.form_suggestions')}</span>
              <span style={{ flex: 1 }} />
              <button type="button" aria-expanded={sugOpen} onClick={() => setSugOpen((v) => !v)} style={{ ...linkStyle, color: 'var(--tm-text-3)', display: 'inline-flex', padding: '0.1rem' }}>
                {sugOpen ? <ChevronDown size={14} /> : <ChevronUp size={14} />}
              </button>
            </div>
            {sugOpen && (
              <div style={{ display: 'flex', flexWrap: 'wrap', gap: '0.35rem', marginTop: '0.45rem' }}>
                {shown.project && (
                  <span data-testid="chip-project" style={{ display: 'inline-flex', alignItems: 'center', gap: '0.3rem', border: '1px solid var(--tm-border)', borderRadius: 999, padding: '0.14rem 0.55rem', fontSize: '0.76rem' }}>
                    <Folder size={11} /> {shown.project}
                    <button type="button" onClick={() => dropSuggestion('project')} aria-label={t('action.cancel')} style={{ background: 'none', border: 'none', padding: 0, color: 'var(--tm-text-3)', cursor: 'pointer', lineHeight: 1 }}>✕</button>
                  </span>
                )}
                {shown.deadline && (
                  <span data-testid="chip-deadline" style={{ display: 'inline-flex', alignItems: 'center', gap: '0.3rem', border: '1px solid var(--tm-border)', borderRadius: 999, padding: '0.14rem 0.55rem', fontSize: '0.76rem' }}>
                    <Calendar size={11} /> {describeDay(shown.deadline.slice(0, 10), today, locale)}
                    <button type="button" onClick={() => dropSuggestion('deadline')} aria-label={t('action.cancel')} style={{ background: 'none', border: 'none', padding: 0, color: 'var(--tm-text-3)', cursor: 'pointer', lineHeight: 1 }}>✕</button>
                  </span>
                )}
                {shown.minutes != null && (
                  <span data-testid="chip-minutes" style={{ display: 'inline-flex', alignItems: 'center', gap: '0.3rem', border: '1px solid var(--tm-border)', borderRadius: 999, padding: '0.14rem 0.55rem', fontSize: '0.76rem' }}>
                    <Time size={11} /> {formatHM(shown.minutes)}
                    <button type="button" onClick={() => dropSuggestion('minutes')} aria-label={t('action.cancel')} style={{ background: 'none', border: 'none', padding: 0, color: 'var(--tm-text-3)', cursor: 'pointer', lineHeight: 1 }}>✕</button>
                  </span>
                )}
                {shown.tags.map((tag) => (
                  <span key={tag} data-testid="chip-tag" style={{ display: 'inline-flex', alignItems: 'center', gap: '0.3rem', border: '1px solid var(--tm-border)', borderRadius: 999, padding: '0.14rem 0.55rem', fontSize: '0.76rem' }}>
                    <Tag size={11} /> #{tag}
                    <button type="button" onClick={() => dropSuggestion('tags')} aria-label={t('action.cancel')} style={{ background: 'none', border: 'none', padding: 0, color: 'var(--tm-text-3)', cursor: 'pointer', lineHeight: 1 }}>✕</button>
                  </span>
                ))}
                {shown.priority && (
                  <span data-testid="chip-priority" style={{ display: 'inline-flex', alignItems: 'center', gap: '0.3rem', border: '1px solid var(--tm-border)', borderRadius: 999, padding: '0.14rem 0.55rem', fontSize: '0.76rem' }}>
                    {t(`workday.priority_${shown.priority}`)}
                    <button type="button" onClick={() => dropSuggestion('priority')} aria-label={t('action.cancel')} style={{ background: 'none', border: 'none', padding: 0, color: 'var(--tm-text-3)', cursor: 'pointer', lineHeight: 1 }}>✕</button>
                  </span>
                )}
              </div>
            )}
          </div>
        )
      })()}

      {error && <div style={{ color: 'var(--tm-danger)', fontSize: '0.78rem' }}>{error}</div>}

      {/* Footer: clear / cancel / the primary action. */}
      <div style={{ display: 'flex', alignItems: 'center', gap: '0.6rem' }}>
        {mode === 'create' ? (
          <>
            <button
              type="button"
              data-testid="task-form-clear"
              onClick={() => { setDraft({ ...emptyDraft }); setTags([]); setDrops(new Set()) }}
              style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.3rem', color: 'var(--tm-text-2)' }}
            >
              <Renew size={13} /> {t('workday.form_clear')}
            </button>
            <span style={{ flex: 1 }} />
            {onInbox && draft.title.trim() && (
              <button type="button" data-testid="task-form-inbox" onClick={() => onInbox(draft.title.trim())} style={{ ...linkStyle, color: 'var(--tm-text-3)' }}>
                {t('workday.form_inbox')}
              </button>
            )}
            <button type="button" onClick={() => onCancel?.()} style={{ ...linkStyle, color: 'var(--tm-text-2)' }}>
              {t('action.cancel')}
            </button>
            <button
              type="button"
              data-testid="task-form-submit"
              disabled={busy || !draft.title.trim()}
              onClick={() => void submit()}
              style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.35rem', background: 'linear-gradient(135deg, var(--tm-teal, #4fbdba), #7c6cf0)', color: '#fff', borderRadius: 8, padding: '0.45rem 0.95rem', fontSize: '0.84rem', fontWeight: 600 }}
            >
              {busy ? <span className="spinner spinner-sm" /> : <Ai size={14} />} {t('workday.form_add')}
            </button>
          </>
        ) : (
          <>
            <button type="button" disabled={busy || !draft.title.trim()} onClick={() => void submit()} style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }}>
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
          </>
        )}
      </div>
      {dialog}
    </div>
  )
}
