import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import {
  Ai, ArrowDownRight, ArrowUpRight, Calendar, Checkmark, ChevronDown, ChevronUp, CircleDash, Close, Copy, Flag, Folder, Link, Pause, Play, Renew, Tag, ThumbsUp, Time,
  TrashCan, UserMultiple, Warning,
} from '@carbon/icons-react'
import {
  addWorkTaskDependency, createWorkTask, deleteWorkTask,
  projectPickerLabel, removeWorkTaskDependency, updateWorkTask, whoami,
  workTask, workTaskEvents, WORK_TASK_PRIORITIES,
  type DeadlineType, type WorkTask, type WorkTaskDependency, type WorkTaskEvent,
  type WorkTaskInput, type WorkTaskParticipant, type WorkTaskPatch, type WorkTaskPriority, type WorkTaskStatus,
} from '../kernelApi'
import { workspaceApi } from '../workspaceApi'
import { useConfirm } from '../ConfirmDialog'
import { useI18n } from '../i18n'
import { formatHM, normalizeDeadlineType, normalizePriority, normalizeStatus, todayKey } from './helpers'
import { wallToISO, zonedWallOf } from './dayTime'
import { browserTimeZone } from './timezones'
import { eventActor, taskEventText } from './taskEvents'
import DateInput from './DateInput'
import EstimateInput from './EstimateInput'
import RangePicker from './RangePicker'
import TaskDescriptionEditor from './TaskDescriptionEditor'
import SagaField from './SagaField'
import TagEditor from './TagEditor'
import TaskPicker from './TaskPicker'
import { useParticipantSuggestions } from './ParticipantSuggestions'
import Delegate, { DelegateDialog, DelegateToggle, useDelegateLaunch } from './Delegate'
import UserSuggestField from './UserSuggestField'
import { describeDay, type ParsedDraft } from './smartInput'
import Popover, { MenuRow } from './Popover'
import { iconButtonStyle, inputStyle, linkStyle, mutedStyle, tinyInputStyle } from './styles'

// TaskForm — the task card of creation AND editing, one layout for both
// («не мешанина из контролов»): a hero (big title + a quiet Notion-like
// markdown description), two field tiles (Срок и приоритет / Теги), the
// Участники (с закреплённым «Ответственным» — owner_id, единственный источник
// правды; роль owner в списке участников дублирует его и больше не
// предлагается) / Контекст (проект + сага) pair, a single «Дополнительно»
// drawer for everything contextual (range-picker schedule, expectation,
// dependency table, history) and the action footer. Create mode additionally
// carries the smart-input provenance card («Что мы определили») and the
// draft badge; edit mode carries the live participants/dependencies the old
// inline editor owned.

const PARTICIPANT_ROLES = ['owner', 'contributor', 'reviewer', 'stakeholder', 'requester']
const DEPENDENCY_KINDS = ['blocks', 'depends_on', 'related', 'duplicate']
// Statuses the «взять в работу» button is offered from (everything open but
// in_progress itself, which gets пауза/блок/завершить instead).
const STARTABLE_STATUSES: readonly string[] = ['inbox', 'proposed', 'ready', 'scheduled', 'waiting', 'blocked']

// The dependency kind shows as an icon at the left edge of every row — the
// arrow direction reads the relation (up = blocks it, down = depends on it).
const DEP_KIND_ICONS: Record<string, ReactNode> = {
  blocks: <ArrowUpRight size={13} />,
  depends_on: <ArrowDownRight size={13} />,
  related: <Link size={13} />,
  duplicate: <Copy size={13} />,
}

/** The kind picker: an icon button opening a short menu; the current kind is
 *  highlighted. Used by every dependency row and by the add-row. */
function DepKindButton({ kind, onPick, testId }: {
  kind: string
  onPick: (kind: string) => void
  testId?: string
}) {
  const { t } = useI18n()
  return (
    <Popover
      testId={testId ? `${testId}-menu` : undefined}
      trigger={(props) => (
        <button
          {...props}
          type="button"
          data-testid={testId}
          title={t(`workday.dep_${kind}`)}
          aria-label={t('workday.form_dep_kind')}
          style={{ ...iconButtonStyle, color: 'var(--tm-teal, #4fbdba)', display: 'inline-flex' }}
        >
          {DEP_KIND_ICONS[kind]}
        </button>
      )}
    >
      {(close) => (
        <>
          {DEPENDENCY_KINDS.map((k) => (
            <MenuRow
              key={k}
              testId={testId ? `${testId}-${k}` : undefined}
              onClick={() => { onPick(k); close() }}
            >
              <span style={{ color: k === kind ? 'var(--tm-teal, #4fbdba)' : 'var(--tm-text-3)', display: 'inline-flex' }}>{DEP_KIND_ICONS[k]}</span>
              <span style={k === kind ? { fontWeight: 600 } : undefined}>{t(`workday.dep_${k}`)}</span>
            </MenuRow>
          ))}
        </>
      )}
    </Popover>
  )
}

/** Deadline strictness — the scale «Желательный → Плановый → Строгий»
 *  (how firm the date is): a suggested date moves freely, a target date lands
 *  in the day plan and the replanner may propose moves, a hard date is never
 *  moved (§4.1). Same pattern as the dependency kind: the icon sits at the
 *  left of the date, the menu explains each level on hover. */
const DEADLINE_KINDS: DeadlineType[] = ['none', 'suggested', 'target', 'hard']
const DEADLINE_KIND_ICONS: Record<string, ReactNode> = {
  none: <CircleDash size={13} />,
  suggested: <ThumbsUp size={13} />,
  target: <Flag size={13} />,
  hard: <Warning size={13} />,
}

function DeadlineKindButton({ kind, onPick, testId }: {
  kind: string
  onPick: (kind: string) => void
  testId?: string
}) {
  const { t } = useI18n()
  return (
    <Popover
      testId={testId ? `${testId}-menu` : undefined}
      trigger={(props) => (
        <button
          {...props}
          type="button"
          data-testid={testId}
          title={t(`workday.deadline_type_${kind}`)}
          aria-label={t('workday.field_deadline_type')}
          style={{ ...iconButtonStyle, color: kind === 'none' ? 'var(--tm-text-4)' : 'var(--tm-teal, #4fbdba)', display: 'inline-flex' }}
        >
          {DEADLINE_KIND_ICONS[kind]}
        </button>
      )}
    >
      {(close) => (
        <>
          {DEADLINE_KINDS.map((k) => (
            <MenuRow
              key={k}
              testId={testId ? `${testId}-${k}` : undefined}
              title={t(`workday.deadline_type_${k}_hint`)}
              onClick={() => { onPick(k); close() }}
            >
              <span style={{ color: k === kind ? 'var(--tm-teal, #4fbdba)' : 'var(--tm-text-3)', display: 'inline-flex' }}>{DEADLINE_KIND_ICONS[k]}</span>
              <span style={k === kind ? { fontWeight: 600 } : undefined}>{t(`workday.deadline_type_${k}`)}</span>
            </MenuRow>
          ))}
        </>
      )}
    </Popover>
  )
}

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
  status: WorkTaskStatus
  scheduled_start: string
  scheduled_end: string
  expected_result: string
  expected_at: string
  next_event: string
  blocker: string
}

const emptyDraft: FormDraft = {
  title: '', description: '', deadline: '', deadline_type: 'none', estimated_minutes: 0,
  project_id: '', saga_id: '', owner_id: '', priority: 'medium', status: 'ready',
  scheduled_start: '', scheduled_end: '',
  expected_result: '', expected_at: '', next_event: '', blocker: '',
}

export interface TaskFormValues extends FormDraft {
  tags: string[]
}

/** The exact save mapping both modes share: the schedule picker values
 *  («YYYY-MM-DDTHH:MM») read as wall time in the display zone `tz` — the
 *  saved instant lands where the user meant it — plus the 18:00Z deadline
 *  convention (a bare date). An empty owner is omitted, not sent: on create
 *  the server then defaults to the caller (an explicit "" is a 422), on edit
 *  it means «keep the current owner». */
export function taskPatchOf(values: TaskFormValues, tz = 'UTC', participants?: { user_id: string; role: string }[]): WorkTaskPatch {
  const expectation = values.expected_result || values.expected_at || values.next_event || values.blocker
    ? { expected_result: values.expected_result, expected_at: values.expected_at, next_event: values.next_event, blocker: values.blocker }
    : null
  return {
    title: values.title.trim(),
    description: values.description,
    deadline: values.deadline ? `${values.deadline}T18:00:00Z` : null,
    deadline_type: values.deadline ? values.deadline_type : 'none',
    scheduled_start: values.scheduled_start ? wallToISO(values.scheduled_start, tz) || null : null,
    scheduled_end: values.scheduled_end ? wallToISO(values.scheduled_end, tz) || null : null,
    estimated_minutes: values.estimated_minutes > 0 ? values.estimated_minutes : null,
    project_id: values.project_id,
    saga_id: values.saga_id,
    ...(values.owner_id ? { owner_id: values.owner_id } : {}),
    priority: values.priority,
    status: values.status,
    expectation,
    tags: values.tags,
    ...(participants ? { participants } : {}),
  }
}

export default function TaskForm({
  mode, task, projects, initial, suggestions, defaultProjectID,
  onCreated, onSaved, onDeleted, onCancel, onClose, onInbox,
}: {
  mode: 'create' | 'edit'
  /** Edit mode: the task being edited (the card owns its live satellites). */
  task?: WorkTask
  projects: { id: string; name: string }[]
  /** Create mode: prefilled values (the QuickAdd smart line hands its parse over). */
  initial?: Partial<TaskFormValues>
  /** The list's project filter — a new task lands in the project the user is
   *  already looking at, and a task without a project inherits it on edit. */
  defaultProjectID?: string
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
  // The display zone: existing instants show their wall clock here, and the
  // schedule the user picks is stored as that wall time's instant.
  const tz = browserTimeZone()
  const today = useMemo(() => todayKey(), [])
  const mountedAt = useRef(Date.now())
  const [age, setAge] = useState(0)

  const [draft, setDraft] = useState<FormDraft>(() => {
    const base: FormDraft = {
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
        status: normalizeStatus(task.status),
        scheduled_start: task.scheduled_start ? zonedWallOf(task.scheduled_start, tz) : '',
        scheduled_end: task.scheduled_end ? zonedWallOf(task.scheduled_end, tz) : '',
        expected_result: task.expectation?.expected_result ?? '',
        expected_at: task.expectation?.expected_at ?? '',
        next_event: task.expectation?.next_event ?? '',
        blocker: task.expectation?.blocker ?? '',
      } : {}),
      ...(initial ?? {}),
    }
    // The context defaults to where the user already is (the list's project
    // filter) — only when the task doesn't carry one of its own.
    if (!base.project_id && defaultProjectID) base.project_id = defaultProjectID
    // A prefilled date (the smart line's parse) starts soft — «Желательный»,
    // not the confusing «без срока» next to a real date.
    if (!task && base.deadline && base.deadline_type === 'none') base.deadline_type = 'suggested'
    return base
  })
  const [tags, setTags] = useState<string[]>(() => [...(task?.tags ?? []), ...(initial?.tags ?? [])])
  const [busy, setBusy] = useState(false)
  // The workflow quick action in flight (its target status) — the clicked
  // button shows the spinner, the others stay disabled.
  const [busyStatus, setBusyStatus] = useState<'' | WorkTaskStatus>('')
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
  const [queued, setQueued] = useState<WorkTaskParticipant[]>([])
  const [depKind, setDepKind] = useState('depends_on')
  const [showHistory, setShowHistory] = useState(false)
  // The delegate dialog is opened from the footer button («Делегировать»
  // left of «Сохранить»). It is mounted OUTSIDE the «Дополнительно» block:
  // that block unmounts when folded, and the button would do nothing.
  const [delegateOpen, setDelegateOpen] = useState(false)
  // The launch state is shared by the facts (inside «Дополнительно») and the
  // dialog (outside it) — one owner, both halves read the same truth.
  const onDelegateUpdated = useCallback((next: WorkTask) => onSaved?.(next), [onSaved])
  const delegateLaunch = useDelegateLaunch(task ?? { id: '' } as WorkTask, onDelegateUpdated)
  // The expectation block stays folded until it holds something — «ожидается,
  // когда, следующее событие, блокирует» reads as noise until it is the
  // user's job to fill it.
  const [expOpen, setExpOpen] = useState(() =>
    !!(task?.expectation?.expected_result || task?.expectation?.expected_at || task?.expectation?.next_event || task?.expectation?.blocker)
  )
  // The description editor is uncontrolled; the counter remounts it when the
  // draft is wiped («Очистить»). Title auto-grows with its content.
  const [descReset, setDescReset] = useState(0)
  const titleRef = useRef<HTMLTextAreaElement>(null)
  useEffect(() => {
    const el = titleRef.current
    if (!el) return
    el.style.height = 'auto'
    el.style.height = `${el.scrollHeight}px`
  }, [draft.title])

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

  // Create mode: the owner defaults to the caller — the server does exactly
  // that when owner_id is omitted, and the select then shows the truth
  // instead of an empty pick.
  useEffect(() => {
    if (mode !== 'create') return
    let alive = true
    whoami()
      .then((me) => {
        if (!alive || !me.user_id) return
        setDraft((prev) => (prev.owner_id ? prev : { ...prev, owner_id: me.user_id as string }))
      })
      .catch(() => {})
    return () => { alive = false }
  }, [mode])

  const set = <K extends keyof FormDraft>(key: K, value: FormDraft[K]) => setDraft((prev) => ({ ...prev, [key]: value }))

  // Workflow quick actions (edit): one PATCH per click, the returned task goes
  // to the parent and the local draft status follows — the footer buttons
  // re-render for the next step of the same lifecycle.
  const setLiveStatus = useCallback(async (status: WorkTaskStatus) => {
    if (!task || busyStatus !== '') return
    setBusyStatus(status)
    setError('')
    try {
      const { task: next } = await updateWorkTask(task.id, { status })
      setDraft((prev) => ({ ...prev, status }))
      if (next && next.id) onSaved?.(next)
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusyStatus('')
    }
  }, [task, busyStatus, onSaved])

  // The lifecycle the footer buttons offer: «взять в работу» from any open
  // status (waiting/blocked say «продолжить»), then пауза/блок/завершить
  // while in progress; on review only «завершить» remains. «Завершить»
  // routes to the reviewer when one participates — otherwise straight to
  // done. Closed tasks (done/cancelled/archived) get no buttons at all.
  const liveStatus = normalizeStatus(draft.status)
  const startable = STARTABLE_STATUSES.includes(liveStatus)
  const hasReviewer = participants.some((p) => p.role === 'reviewer')
  const wfButton = (testId: string, label: string, icon: ReactNode, target: WorkTaskStatus) => (
    <button
      type="button"
      data-testid={testId}
      disabled={busyStatus !== ''}
      onClick={() => void setLiveStatus(target)}
      style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }}
    >
      {busyStatus === target ? <span className="spinner spinner-sm" /> : icon}
      {label}
    </button>
  )

  // «Предложить участников» lives in the Участники header; its result list is
  // rendered in the body — one hook, one shared state (edit mode only: the
  // supervisor needs a saved task to read).
  const participantSuggestions = useParticipantSuggestions({
    taskID: task?.id ?? '',
    onAdded: (row) => {
      const next = { user_id: row.user_id, role: row.role || 'contributor', name: row.name }
      setParticipants((prev) => (prev.some((p) => p.user_id === next.user_id && p.role === next.role) ? prev : [...prev, next]))
    },
    onAssignOwner: (userID) => set('owner_id', userID),
  })

  const submit = useCallback(async () => {
    const title = values.title.trim()
    if (!title || busy) return
    setBusy(true)
    setError('')
    try {
      if (mode === 'create') {
        // Participants ride in the same body as the task — one save, one truth
        // (the chip row is exactly what the user sees).
        const { task: created } = await createWorkTask({ ...taskPatchOf(values, tz, queued.map((p) => ({ user_id: p.user_id, role: p.role }))), title, status: 'ready' })
        onCreated?.(created)
      } else if (task) {
        const { task: next } = await updateWorkTask(task.id, taskPatchOf(values, tz, participants.map((p) => ({ user_id: p.user_id, role: p.role }))))
        onSaved?.(next)
      }
    } catch (e) {
      // The draft stays on screen — a lost edit is the worst outcome.
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }, [busy, mode, onCreated, onSaved, participants, queued, task, tz, values])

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
    // The working folder lives in the description: dropping the chip removes
    // exactly the mention the parse put there, keeping the rest of the text.
    if (key === 'folder') set('description', draft.description.replace(/^@folder:\S*\s*/, '').trim())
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

  const panelCard = (title: string, icon: ReactNode, body: ReactNode, testId?: string, headerExtra?: ReactNode) => (
    <div data-testid={testId} style={{ flex: '1 1 0', minWidth: '14rem', border: '1px solid var(--tm-border)', borderRadius: 10, padding: '0.55rem 0.75rem', background: 'var(--tm-raised)', display: 'flex', flexDirection: 'column', gap: '0.4rem' }}>
      <div style={{ display: 'flex', alignItems: 'center', gap: '0.4rem', fontSize: '0.82rem', fontWeight: 600, color: 'var(--tm-text)' }}>
        <span style={{ color: 'var(--tm-teal, #4fbdba)', display: 'inline-flex' }}>{icon}</span>
        {title}
        {headerExtra && <><span style={{ flex: 1 }} />{headerExtra}</>}
      </div>
      {body}
    </div>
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

      {/* Hero: the task itself — big self-growing title, a quiet Notion-like
          markdown description, the ✨ accent. */}
      <div style={{ border: '1px solid var(--tm-border)', borderRadius: 12, background: 'var(--tm-raised)', padding: '0.75rem 0.95rem', display: 'flex', flexDirection: 'column', gap: '0.45rem', position: 'relative' }}>
        <textarea
          ref={titleRef}
          data-testid="task-form-title"
          value={draft.title}
          onChange={(e) => set('title', e.target.value)}
          rows={1}
          placeholder={t('workday.form_title_ph')}
          aria-label={t('workday.field_title')}
          style={{ ...inputStyle, border: 'none', background: 'transparent', padding: 0, fontSize: '1.12rem', fontWeight: 650, lineHeight: 1.35, resize: 'none', overflow: 'hidden', color: 'var(--tm-text)' }}
        />
        <TaskDescriptionEditor
          key={descReset}
          markdown={draft.description}
          onChange={(description) => set('description', description)}
          testId="task-form-description"
          ariaLabel={t('workday.detail_description')}
        />
        <span title={t('workday.form_ai_hint')} style={{ position: 'absolute', top: '0.65rem', right: '0.65rem', color: 'var(--tm-text-3)', display: 'inline-flex' }}>
          <Ai size={16} />
        </span>
      </div>

      {/* The field tiles — one row: Срок (with the estimate), Теги. */}
      <div data-testid="task-form-fields" style={{ display: 'flex', gap: '0.55rem', flexWrap: 'wrap' }}>
        {fieldTile(
          <Calendar size={14} />, t('workday.field_deadline_priority'),
          <span style={{ display: 'flex', flexDirection: 'column', gap: '0.35rem' }}>
            <span style={{ display: 'inline-flex', gap: '0.35rem', alignItems: 'center', flexWrap: 'wrap' }}>
              <DeadlineKindButton
                kind={draft.deadline_type}
                onPick={(k) => set('deadline_type', k as DeadlineType)}
                testId="detail-deadline-kind"
              />
              <DateInput
                value={draft.deadline}
                onChange={(deadline) => {
                  set('deadline', deadline)
                  // A fresh date starts soft («рекомендован») — strictness is
                  // a deliberate escalation, not an accident of typing.
                  if (deadline && draft.deadline_type === 'none') set('deadline_type', 'suggested')
                  // A date is a plan: a picked-up («отобрана») task becomes
                  // «запланирована» the moment it gets a deadline — and back
                  // to «отобрана» when the date is cleared. Other statuses
                  // (в работе, на проверке, …) tell a story that must not be
                  // rewritten by the date field.
                  if (deadline && draft.status === 'ready') set('status', 'scheduled')
                  if (!deadline && draft.status === 'scheduled') set('status', 'ready')
                }}
                ariaLabel={t('workday.field_deadline')} testId="detail-deadline"
              />
            </span>
            <span style={{ display: 'inline-flex', gap: '0.55rem', alignItems: 'center', flexWrap: 'wrap' }}>
              <span style={{ display: 'inline-flex', gap: '0.35rem', alignItems: 'center' }}>
                <span style={{ ...mutedStyle, fontSize: '0.72rem' }}>{t('workday.field_estimate')}</span>
                <EstimateInput
                  minutes={values.estimated_minutes}
                  onChangeMinutes={(estimated_minutes) => set('estimated_minutes', estimated_minutes)}
                  testId="detail-estimate"
                  ariaLabel={t('workday.detail_estimate')}
                />
              </span>
              <span style={{ display: 'inline-flex', gap: '0.35rem', alignItems: 'center' }}>
                <span style={{ ...mutedStyle, fontSize: '0.72rem' }}>{t('workday.field_priority')}</span>
                <select
                  data-testid="detail-priority"
                  aria-label={t('workday.field_priority')}
                  value={draft.priority}
                  onChange={(e) => set('priority', e.target.value as WorkTaskPriority)}
                  style={tinyInputStyle}
                >
                  {WORK_TASK_PRIORITIES.map((p) => <option key={p} value={p}>{t(`workday.priority_${p}`)}</option>)}
                </select>
              </span>
            </span>
          </span>,
          'form-field-deadline',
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

      {/* Участники | Контекст — the people, and the project + saga the task
          belongs to (the project moved here from the tiles). */}
      <div data-testid="task-form-context" style={{ display: 'flex', gap: '0.55rem', flexWrap: 'wrap' }}>
        {panelCard(
          t('workday.detail_participants'), <UserMultiple size={15} />,
          <>
            {/* Ответственный — the pinned first row: the task's owner_id is the
                single source of truth for responsibility. Participant rows with
                the owner role are the same person recorded twice (the
                participants API never changes the owner field), so they are
                hidden here and the add-row no longer offers the role. */}
            <div data-testid="form-owner-row" style={{ display: 'flex', alignItems: 'center', gap: '0.4rem' }}>
              {users.length > 0 ? (
                <select
                  data-testid="form-owner"
                  aria-label={t('workday.detail_owner')}
                  value={draft.owner_id}
                  onChange={(e) => set('owner_id', e.target.value)}
                  style={tinyInputStyle}
                >
                  {(users.some((u) => u.id === draft.owner_id) || !draft.owner_id ? users : [...users, { id: draft.owner_id, name: task?.owner_name || draft.owner_id }]).map((u) => (
                    <option key={u.id} value={u.id}>{u.name || u.id}</option>
                  ))}
                </select>
              ) : (
                <input
                  data-testid="form-owner"
                  aria-label={t('workday.detail_owner')}
                  value={draft.owner_id}
                  onChange={(e) => set('owner_id', e.target.value)}
                  placeholder={task?.owner_name || task?.owner_id || ''}
                  style={{ ...tinyInputStyle, minWidth: '10rem' }}
                />
              )}
              <span style={mutedStyle}>{t('workday.role_owner')}</span>
            </div>

            {/* Participants as a table: [user] [role ▾] [✕]. Picking a person in
                the last row adds it at once and a fresh empty row with a
                placeholder appears below — there is no separate «Добавить»
                button. Every row is editable in place; «Сохранить» writes the
                whole set. */}
            {(mode === 'edit' ? participants : queued).filter((p) => p.role !== 'owner').map((p) => (
              <div key={`${p.user_id}:${p.role}`} data-testid="form-participant-row" style={{ display: 'flex', alignItems: 'center', gap: '0.4rem' }}>
                <span style={{ flex: 1, minWidth: 0, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }} title={p.user_id}>
                  {p.name || p.user_id}
                </span>
                <select
                  data-testid="form-participant-role"
                  aria-label={t('workday.detail_participant_role')}
                  value={p.role}
                  onChange={(e) => {
                    const role = e.target.value
                    if (mode === 'edit') {
                      setParticipants((prev) => prev.map((q) => (q.user_id === p.user_id && q.role === p.role ? { ...q, role } : q)))
                    } else {
                      setQueued((prev) => prev.map((q) => (q.user_id === p.user_id && q.role === p.role ? { ...q, role } : q)))
                    }
                  }}
                  style={tinyInputStyle}
                >
                  {PARTICIPANT_ROLES.filter((r) => r !== 'owner').map((r) => <option key={r} value={r}>{t(`workday.role_${r}`)}</option>)}
                </select>
                <button
                  type="button"
                  data-testid="form-participant-remove"
                  title={t('action.delete')}
                  aria-label={t('action.delete')}
                  onClick={() => {
                    // Both modes edit the local set; «Сохранить» persists it.
                    if (mode === 'edit') {
                      setParticipants((prev) => prev.filter((q) => !(q.user_id === p.user_id && q.role === p.role)))
                    } else {
                      setQueued((prev) => prev.filter((q) => !(q.user_id === p.user_id && q.role === p.role)))
                    }
                  }}
                  style={{ ...linkStyle, color: 'var(--tm-text-3)', display: 'inline-flex', padding: '0.1rem' }}
                >
                  <Close size={12} />
                </button>
              </div>
            ))}

            {/* The always-present empty row: a placeholder until a person is
                picked, then it becomes a real row and this one reappears. */}
            <div data-testid="form-participant-new-row" style={{ display: 'flex', alignItems: 'center', gap: '0.4rem' }}>
              <UserSuggestField
                users={users}
                value=""
                onChange={(userID) => {
                  const name = users.find((u) => u.id === userID)?.name || userID
                  const next = { user_id: userID, role: 'contributor', name }
                  if (mode === 'edit') {
                    setParticipants((prev) => (prev.some((p) => p.user_id === userID && p.role === next.role) ? prev : [...prev, next]))
                  } else {
                    setQueued((prev) => (prev.some((q) => q.user_id === userID && q.role === next.role) ? prev : [...prev, next]))
                  }
                }}
                testId="form-participant-user"
                excludeIDs={(mode === 'edit' ? participants : queued).map((p) => p.user_id)}
                placeholder={t('workday.detail_user_pick')}
              />
            </div>

            {mode === 'edit' && task && participantSuggestions.list}
          </>,
          'form-card-participants',
          // The trigger sits in the header, on the title line; the result list
          // is rendered in the body above — same hook, one state.
          mode === 'edit' && task ? participantSuggestions.trigger : undefined,
        )}
        {panelCard(
          t('workday.form_context'), <Folder size={15} />,
          <>
            <select
              data-testid="detail-project"
              value={draft.project_id}
              onChange={(e) => set('project_id', e.target.value)}
              style={{ ...tinyInputStyle, width: '100%' }}
              aria-label={t('workday.field_project')}
            >
              <option value="">{t('workday.filter_project_all')}</option>
              {projects.map((p) => <option key={p.id} value={p.id}>{projectPickerLabel(p)}</option>)}
            </select>
            <SagaField value={draft.saga_id} project={draft.project_id} onChange={(saga_id) => set('saga_id', saga_id)} style={{ width: '100%' }} testId="detail-saga" />
            <div style={{ ...mutedStyle, fontSize: '0.72rem' }}>{t('workday.form_context_hint')}</div>
          </>,
          'form-card-context',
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
                {t('workday.detail_schedule')}
                <RangePicker
                  start={draft.scheduled_start}
                  end={draft.scheduled_end}
                  onChange={(scheduled_start, scheduled_end) => { set('scheduled_start', scheduled_start); set('scheduled_end', scheduled_end) }}
                  testId="detail-schedule-range"
                  ariaLabel={t('workday.detail_schedule')}
                />
              </label>
            </div>

            {/* Expectation (§3.4) — folded until it holds something: one quiet
                line when empty, a labelled grid when the user asks for it. */}
            <div>
              <div style={{ display: 'flex', alignItems: 'center', gap: '0.45rem' }}>
                <span style={{ ...mutedStyle, textTransform: 'uppercase', letterSpacing: '0.04em' }}>{t('workday.detail_expectation')}</span>
                <span style={{ ...mutedStyle, fontSize: '0.72rem' }}>{t('workday.form_expect_hint')}</span>
              </div>
              {expOpen ? (
                <div style={{ display: 'flex', flexDirection: 'column', gap: '0.35rem', marginTop: '0.3rem' }}>
                  <div style={{ display: 'grid', gridTemplateColumns: 'repeat(2, minmax(0, 1fr))', gap: '0.55rem' }}>
                    <label style={{ display: 'flex', flexDirection: 'column', gap: '0.2rem', fontSize: '0.74rem', color: 'var(--tm-text-3)' }}>
                      {t('workday.form_expect_result')}
                      <input
                        value={draft.expected_result}
                        onChange={(e) => set('expected_result', e.target.value)}
                        placeholder={t('workday.form_expect_result_ph')}
                        style={inputStyle}
                      />
                    </label>
                    <label style={{ display: 'flex', flexDirection: 'column', gap: '0.2rem', fontSize: '0.74rem', color: 'var(--tm-text-3)' }}>
                      {t('workday.form_expect_signal')}
                      <input
                        value={draft.next_event}
                        onChange={(e) => set('next_event', e.target.value)}
                        placeholder={t('workday.form_expect_signal_ph')}
                        style={inputStyle}
                      />
                    </label>
                    <label style={{ display: 'flex', flexDirection: 'column', gap: '0.2rem', fontSize: '0.74rem', color: 'var(--tm-text-3)' }}>
                      {t('workday.form_expect_when')}
                      <DateInput
                        withTime value={zonedWallOf(draft.expected_at, tz)}
                        onChange={(expected_at) => set('expected_at', expected_at ? wallToISO(expected_at, tz) : '')}
                        ariaLabel={t('workday.form_expect_when')} testId="detail-expected-at"
                      />
                    </label>
                    <label style={{ display: 'flex', flexDirection: 'column', gap: '0.2rem', fontSize: '0.74rem', color: 'var(--tm-text-3)' }}>
                      {t('workday.form_expect_blocker')}
                      <input
                        value={draft.blocker}
                        onChange={(e) => set('blocker', e.target.value)}
                        placeholder={t('workday.form_expect_blocker_ph')}
                        style={inputStyle}
                      />
                    </label>
                  </div>
                  <button
                    type="button"
                    data-testid="expectation-collapse"
                    onClick={() => setExpOpen(false)}
                    style={{ ...linkStyle, color: 'var(--tm-text-3)', alignSelf: 'flex-start' }}
                  >
                    {t('workday.form_expect_collapse')}
                  </button>
                </div>
              ) : (
                <div style={{ display: 'flex', alignItems: 'center', gap: '0.45rem', marginTop: '0.3rem' }}>
                  <span style={mutedStyle}>{t('workday.form_expect_empty')}</span>
                  <button
                    type="button"
                    data-testid="expectation-add"
                    onClick={() => setExpOpen(true)}
                    style={linkStyle}
                  >
                    {t('workday.form_expect_add')}
                  </button>
                </div>
              )}
            </div>

            {mode === 'edit' && task && (
              <>
                <div>
                  <div style={{ ...mutedStyle, textTransform: 'uppercase', letterSpacing: '0.04em', marginBottom: '0.25rem' }}>{t('workday.detail_dependencies')}</div>
                  {/* A borderless table: each row is [kind icon] [title] [✕];
                      filling the add-row is how the next link appears. */}
                  {dependencies.map((d) => (
                    <div key={`${d.linked_task_id}:${d.kind}`} data-testid="dep-row" style={{ display: 'flex', alignItems: 'center', gap: '0.3rem', padding: '0.12rem 0' }}>
                      <DepKindButton
                        kind={d.kind}
                        testId={`dep-kind-${d.linked_task_id}`}
                        onPick={(k) => {
                          if (!task || k === d.kind) return
                          // A kind change is remove + add — the API owns no
                          // patch for the link itself.
                          void (async () => {
                            await removeWorkTaskDependency(task.id, d.linked_task_id, d.kind).catch(() => {})
                            await addWorkTaskDependency(task.id, { linked_task_id: d.linked_task_id, kind: k }).catch(() => {})
                            reload()
                          })()
                        }}
                      />
                      <span style={{ flex: 1, minWidth: 0, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }} title={d.linked_title || d.linked_task_id}>
                        {d.linked_title || d.linked_task_id}
                      </span>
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
                  <div style={{ display: 'flex', alignItems: 'center', gap: '0.3rem', padding: '0.12rem 0', marginTop: '0.1rem' }}>
                    <DepKindButton kind={depKind} testId="dep-kind-new" onPick={setDepKind} />
                    {/* Stays on the placeholder: a pick adds the row and the
                        select is back at «добавить связь…» for the next one. */}
                    <TaskPicker
                      value=""
                      onChange={(id) => {
                        if (!task || !id) return
                        void addWorkTaskDependency(task.id, { linked_task_id: id, kind: depKind }).then(() => { reload() }).catch(() => {})
                      }}
                      excludeID={task.id}
                      placeholder={t('workday.form_dep_add_ph')}
                      style={{ ...tinyInputStyle, flex: 1, minWidth: 0 }}
                    />
                  </div>
                </div>

                <div>
                  <Delegate task={task} launch={delegateLaunch} />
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
          folder: suggestions.folder && !drops.has('folder') ? suggestions.folder : null,
          deadline: suggestions.deadline && !drops.has('deadline') ? suggestions.deadline : null,
          minutes: suggestions.minutes != null && !drops.has('minutes') ? suggestions.minutes : null,
          tags: suggestions.tags.filter(() => !drops.has('tags')),
          priority: suggestions.priority && !drops.has('priority') ? suggestions.priority : null,
        }
        const total = (shown.project ? 1 : 0) + (shown.folder ? 1 : 0) + (shown.deadline ? 1 : 0) + (shown.minutes != null ? 1 : 0) + shown.tags.length + (shown.priority ? 1 : 0)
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
                {shown.folder && (
                  <span data-testid="chip-folder" style={{ display: 'inline-flex', alignItems: 'center', gap: '0.3rem', border: '1px solid var(--tm-border)', borderRadius: 999, padding: '0.14rem 0.55rem', fontSize: '0.76rem' }}>
                    <Folder size={11} /> {t('workday.chip_folder')}: {shown.folder}
                    <button type="button" onClick={() => dropSuggestion('folder')} aria-label={t('action.cancel')} style={{ background: 'none', border: 'none', padding: 0, color: 'var(--tm-text-3)', cursor: 'pointer', lineHeight: 1 }}>✕</button>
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

      {/* The delegation dialog lives here — beside the footer, outside the
          collapsible «Дополнительно» block — so the button opens it even when
          that block is folded. */}
      {mode === 'edit' && task && delegateOpen && (
        <DelegateDialog
          task={task}
          users={users}
          onClose={() => setDelegateOpen(false)}
          onHumanDelegated={(next) => { setDelegateOpen(false); onDelegateUpdated(next) }}
          onAgentDelegated={(result) => {
            // The dialog closes: the action is done — the facts show the
            // launched run (or the «Запустить» retry if the start failed).
            setDelegateOpen(false)
            delegateLaunch.reportLaunch(result)
            // The delegation endpoint does NOT start runs — launch explicitly.
            void delegateLaunch.startRun(result.workspace_task_id, result.agent_id)
          }}
        />
      )}

      {/* Footer: clear / cancel / the primary action. */}
      <div style={{ display: 'flex', alignItems: 'center', gap: '0.6rem' }}>
        {mode === 'create' ? (
          <>
            <button
              type="button"
              data-testid="task-form-clear"
              onClick={() => { setDraft({ ...emptyDraft, project_id: defaultProjectID ?? '' }); setTags([]); setDrops(new Set()); setDescReset((v) => v + 1) }}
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
            <button type="button" onClick={() => void remove()} style={{ ...linkStyle, color: 'var(--tm-danger)', display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }}>
              <TrashCan size={13} /> {t('action.delete')}
            </button>
            <span style={{ flex: 1 }} />
            {(startable || liveStatus === 'in_progress' || liveStatus === 'review') && (
              <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.75rem' }}>
                {startable && wfButton(
                  'task-action-start',
                  liveStatus === 'waiting' || liveStatus === 'blocked' ? t('workday.action_resume') : t('workday.action_start'),
                  <Play size={13} />,
                  'in_progress',
                )}
                {liveStatus === 'in_progress' && <>
                  {wfButton('task-action-pause', t('workday.action_pause'), <Pause size={13} />, 'waiting')}
                  {wfButton('task-action-block', t('workday.action_block'), <Warning size={13} />, 'blocked')}
                  {wfButton('task-action-finish', t('workday.action_finish'), <Checkmark size={13} />, hasReviewer ? 'review' : 'done')}
                </>}
                {liveStatus === 'review' && wfButton('task-action-finish', t('workday.action_finish'), <Checkmark size={13} />, 'done')}
              </span>
            )}
            <DelegateToggle onClick={() => setDelegateOpen(true)} />
            <button type="button" data-testid="task-form-save" disabled={busy || !draft.title.trim()} onClick={() => void submit()} style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }}>
              {busy && <span className="spinner spinner-sm" />}
              {t('action.save')}
            </button>
          </>
        )}
      </div>
      {dialog}
    </div>
  )
}
