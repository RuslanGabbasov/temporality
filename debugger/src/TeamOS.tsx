import { useCallback, useEffect, useState, type ReactNode } from 'react'
import {
  Button,
  Checkbox,
  Heading,
  InlineNotification,
  Select,
  SelectItem,
  Tag,
  TextArea,
  TextInput,
} from '@carbon/react'
import { Add, ArrowUp, ArrowDown, Chat, Edit, Locked, Renew, TrashCan, Unlocked } from '@carbon/icons-react'
import PageLoading from './PageLoading'
import AppModal from './Modal'
import { useConfirm } from './ConfirmDialog'
import { ApiError } from './workspaceApi'
import { briefDateTime, fullDateTime } from './timeHint'
import { fmtCost, fmtNum } from './format'
import { useT } from './i18n'
import {
  teamosApi,
  GOAL_STATUSES,
  GOAL_TRANSITIONS,
  STAGE_TRANSITIONS,
  type ActivityItem,
  type ActivityPage,
  type BudgetScopeKind,
  type CostSummary,
  type DiscussionMessage,
  type GoalCriterion,
  type GoalOverview,
  type GoalProgressKind,
  type GoalStatus,
  type StageStatus,
  type TeamBudget,
  type TeamDiscussion,
  type TeamGoal,
  type TeamStage,
  type TeamWorkspace,
  type WorkspaceOverview,
} from './teamosApi'

// Team OS page (docs/team-os.md §4–§14): the web debugger surface over the
// kernel's /v1/desktop Team OS routes. The server owns every computation —
// progress arrives as a percent or absent (rendered «—»), cost as
// complete/note/spend — this page never invents numbers.

type TeamTab = 'overview' | 'goals' | 'stages' | 'discussions' | 'activity' | 'budgets' | 'cost'

const TAG_TABS: TeamTab[] = ['overview', 'goals', 'stages', 'discussions', 'activity', 'budgets', 'cost']

function message(error: unknown): string {
  return error instanceof Error ? error.message : 'Request failed'
}

/** 404 is the server's access mask (§15): the object either does not exist or
 *  belongs to someone else — one honest message instead of guessing. */
function errorText(error: unknown, notFoundLabel: string): string {
  if (error instanceof ApiError && error.status === 404) return notFoundLabel
  return message(error)
}

function progressLabel(progress: number | undefined): string {
  // Progress is server-computed (§5.2/§14.4); absent means «not computable» —
  // rendered as a dash, never guessed from task counts on the client.
  return progress === undefined || progress === null ? '—' : `${Math.round(progress)}%`
}

function goalStatusTag(status: string, t: (k: string) => string) {
  const kind = status === 'active' ? 'blue' : status === 'achieved' ? 'green' : status === 'missed' ? 'red'
    : status === 'draft' ? 'purple' : status === 'paused' ? 'warm-gray' : 'gray'
  return <Tag type={kind} size="sm" title={status}>{t(`teamos.goal_status_${status}`)}</Tag>
}

function stageStatusTag(status: string, t: (k: string) => string) {
  const kind = status === 'active' ? 'blue' : status === 'completed' ? 'green' : status === 'planned' ? 'gray' : 'warm-gray'
  return <Tag type={kind} size="sm" title={status}>{t(`teamos.stage_status_${status}`)}</Tag>
}

/** RFC3339 from a datetime-local input (empty stays empty → field dropped). */
function isoFromLocal(value: string): string | undefined {
  if (!value.trim()) return undefined
  const d = new Date(value)
  return Number.isNaN(d.getTime()) ? undefined : d.toISOString()
}

function localFromIso(value: string | undefined): string {
  if (!value) return ''
  const d = new Date(value)
  if (Number.isNaN(d.getTime())) return ''
  // datetime-local wants YYYY-MM-DDTHH:mm in the local clock.
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`
}

function criterionShareLabel(c: GoalCriterion): string {
  if (c.kind === 'checkbox') return c.done ? '✓' : '○'
  if (c.kind === 'percent') return `${c.current ?? 0}%`
  return `${c.current ?? 0} / ${c.target ?? '—'}`
}

const cardStyle: React.CSSProperties = {
  background: 'var(--tm-surface)',
  border: '1px solid var(--tm-border)',
  borderRadius: '8px',
  padding: '0.8rem 1rem',
}
const mutedStyle: React.CSSProperties = { color: 'var(--tm-text-3)', fontSize: '0.75rem' }

// ── Workspace selection + creation ─────────────────────────────────────────

function WorkspaceCreateModal({ onClose, onCreated }: { onClose: () => void; onCreated: (id: string) => void }) {
  const t = useT()
  const [name, setName] = useState('')
  const [description, setDescription] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const submit = async () => {
    if (!name.trim()) return
    setBusy(true); setError('')
    try {
      const created = await teamosApi.createWorkspace({ name: name.trim(), description: description.trim() || undefined })
      onCreated(created.workspace_id)
      onClose()
    } catch (e) { setError(errorText(e, t('teamos.error_404'))) } finally { setBusy(false) }
  }
  return (
    <AppModal onClose={onClose} panelStyle={{ width: '480px' }}>
      <h2 style={{ margin: '0 0 0.8rem', fontSize: '1rem', fontWeight: 600 }}>{t('teamos.workspace_create')}</h2>
      {error && <InlineNotification kind="error" title={t('common.error')} subtitle={error} lowContrast style={{ marginBottom: '0.7rem' }} />}
      <div style={{ display: 'grid', gap: '0.7rem' }}>
        <TextInput id="teamos-ws-name" labelText={t('teamos.workspace_name')} value={name} onChange={(e) => setName(e.target.value)} />
        <TextArea id="teamos-ws-desc" labelText={t('teamos.workspace_description')} rows={3} value={description} onChange={(e) => setDescription(e.target.value)} />
      </div>
      <div className="form-actions">
        <Button kind="secondary" size="sm" onClick={onClose}>{t('action.cancel')}</Button>
        <Button kind="primary" size="sm" onClick={() => void submit()} disabled={busy || !name.trim()}>{t('action.create')}</Button>
      </div>
    </AppModal>
  )
}

function WorkspaceEditModal({ workspace, onClose, onSaved }: { workspace: TeamWorkspace; onClose: () => void; onSaved: () => void }) {
  const t = useT()
  const [name, setName] = useState(workspace.name)
  const [description, setDescription] = useState(workspace.purpose ?? '')
  const [archived, setArchived] = useState(workspace.status === 'archived')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const submit = async () => {
    setBusy(true); setError('')
    try {
      await teamosApi.updateWorkspace(workspace.id, {
        name: name.trim(),
        description: description.trim(),
        archived,
      })
      onSaved()
      onClose()
    } catch (e) { setError(errorText(e, t('teamos.error_404'))) } finally { setBusy(false) }
  }
  return (
    <AppModal onClose={onClose} panelStyle={{ width: '480px' }}>
      <h2 style={{ margin: '0 0 0.8rem', fontSize: '1rem', fontWeight: 600 }}>{t('teamos.workspace_edit')}</h2>
      {error && <InlineNotification kind="error" title={t('common.error')} subtitle={error} lowContrast style={{ marginBottom: '0.7rem' }} />}
      <div style={{ display: 'grid', gap: '0.7rem' }}>
        <TextInput id="teamos-ws-edit-name" labelText={t('teamos.workspace_name')} value={name} onChange={(e) => setName(e.target.value)} />
        <TextArea id="teamos-ws-edit-desc" labelText={t('teamos.workspace_description')} rows={3} value={description} onChange={(e) => setDescription(e.target.value)} />
        <Checkbox id="teamos-ws-edit-archived" labelText={t('teamos.workspace_archived')} checked={archived} onChange={(_, { checked }) => setArchived(checked)} />
      </div>
      <div className="form-actions">
        <Button kind="secondary" size="sm" onClick={onClose}>{t('action.cancel')}</Button>
        <Button kind="primary" size="sm" onClick={() => void submit()} disabled={busy || !name.trim()}>{t('action.save')}</Button>
      </div>
    </AppModal>
  )
}

// ── Members panel (overview tab) ───────────────────────────────────────────

function MembersPanel({ workspace, onChanged }: { workspace: TeamWorkspace; onChanged: () => void }) {
  const t = useT()
  const { confirmDialog, dialog: confirmNode } = useConfirm()
  const [userId, setUserId] = useState('')
  const [role, setRole] = useState('member')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const members = workspace.members ?? []
  const add = async () => {
    if (!userId.trim()) return
    setBusy(true); setError('')
    try {
      await teamosApi.addMember(workspace.id, { user_id: userId.trim(), role: role || undefined })
      setUserId('')
      onChanged()
    } catch (e) { setError(errorText(e, t('teamos.error_404'))) } finally { setBusy(false) }
  }
  const remove = async (personId: string) => {
    if (!(await confirmDialog({ title: t('teamos.member_remove_confirm'), body: personId, danger: true }))) return
    setError('')
    try {
      await teamosApi.removeMember(workspace.id, personId)
      onChanged()
    } catch (e) { setError(errorText(e, t('teamos.error_404'))) }
  }
  return (
    <div style={cardStyle}>
      <h3 style={{ margin: '0 0 0.5rem', fontSize: '0.9rem' }}>{t('teamos.members')}</h3>
      {error && <InlineNotification kind="error" title={t('common.error')} subtitle={error} lowContrast style={{ marginBottom: '0.5rem' }} />}
      {members.length === 0 && <p style={mutedStyle}>{t('teamos.members_empty')}</p>}
      {members.map((m) => (
        <div key={m.person_id} style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', padding: '0.2rem 0' }}>
          <span style={{ fontSize: '0.8rem' }}>{m.display_name || m.person_id}</span>
          <Tag size="sm" type="cool-gray">{m.role || 'member'}</Tag>
          {m.person_id !== workspace.owner_id && (
            <button className="toolbar-btn" title={t('teamos.member_remove')} onClick={() => void remove(m.person_id)}>
              <TrashCan size={14} />
            </button>
          )}
        </div>
      ))}
      <div style={{ display: 'flex', gap: '0.4rem', marginTop: '0.6rem', alignItems: 'center', flexWrap: 'wrap' }}>
        <TextInput id="teamos-member-id" labelText="" placeholder={t('teamos.member_user_id')} value={userId} onChange={(e) => setUserId(e.target.value)} style={{ maxWidth: '14rem' }} size="sm" />
        <Select id="teamos-member-role" labelText="" value={role} onChange={(e) => setRole(e.target.value)} size="sm" style={{ maxWidth: '9rem' }}>
          <SelectItem value="member" text="member" />
          <SelectItem value="contributor" text="contributor" />
          <SelectItem value="reviewer" text="reviewer" />
          <SelectItem value="stakeholder" text="stakeholder" />
        </Select>
        <Button size="sm" kind="primary" renderIcon={Add} onClick={() => void add()} disabled={busy || !userId.trim()}>{t('teamos.member_add')}</Button>
      </div>
      {confirmNode}
    </div>
  )
}

// ── Overview tab ───────────────────────────────────────────────────────────

function OverviewTab({ workspaceId, reloadKey, onEditWorkspace, onChanged }: {
  workspaceId: string
  reloadKey: number
  onEditWorkspace: (ws: TeamWorkspace) => void
  onChanged: () => void
}) {
  const t = useT()
  const [overview, setOverview] = useState<WorkspaceOverview | null>(null)
  const [discussionsCount, setDiscussionsCount] = useState<number | null>(null)
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  const load = useCallback(async () => {
    setLoading(true); setError('')
    try {
      // Discussions are not part of the projection — the count comes from the
      // listing (read is cheap and scoped to the same workspace).
      const [data, discussions] = await Promise.all([
        teamosApi.workspaceOverview(workspaceId),
        teamosApi.listDiscussions(workspaceId).catch(() => null),
      ])
      setOverview(data)
      setDiscussionsCount(discussions ? (discussions.discussions ?? []).length : null)
    } catch (e) { setError(errorText(e, t('teamos.error_404'))) } finally { setLoading(false) }
  }, [workspaceId, t])
  useEffect(() => { void load() }, [load, reloadKey])

  if (loading && !overview) return <PageLoading />
  if (error && !overview) return <InlineNotification kind="error" title={t('common.error')} subtitle={error} lowContrast />
  if (!overview) return null

  const ws = overview.workspace
  const activeGoals = (overview.goals ?? []).filter((g) => g.status === 'active').length
  const recent = (overview.activity ?? []).slice(0, 10)

  return (
    <div style={{ display: 'grid', gap: '0.8rem' }}>
      {error && <InlineNotification kind="error" title={t('common.error')} subtitle={error} lowContrast onClose={() => setError('')} />}
      {overview.schema && <p style={mutedStyle}>{overview.schema} · {briefDateTime(overview.generated_at)}</p>}
      {overview.partial_errors && overview.partial_errors.length > 0 && (
        <InlineNotification
          kind="warning" lowContrast
          title={t('teamos.partial_errors')}
          subtitle={overview.partial_errors.join(', ')}
        />
      )}

      <div style={cardStyle}>
        <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'flex-start', gap: '0.6rem', flexWrap: 'wrap' }}>
          <div>
            <h2 style={{ margin: 0, fontSize: '1.05rem' }}>{ws.name}</h2>
            {ws.purpose && <p style={{ margin: '0.2rem 0 0', fontSize: '0.82rem', color: 'var(--tm-text-2)' }}>{ws.purpose}</p>}
          </div>
          <Button size="sm" kind="ghost" renderIcon={Edit} onClick={() => onEditWorkspace(ws)}>{t('teamos.workspace_edit')}</Button>
        </div>
        <div style={{ display: 'flex', gap: '1.2rem', marginTop: '0.6rem', flexWrap: 'wrap', fontSize: '0.8rem', color: 'var(--tm-text-2)' }}>
          <span>{t('teamos.workspace_owner')}: <strong>{ws.owner_id || '—'}</strong></span>
          <span>{t('teamos.progress')}: <strong>{progressLabel(ws.progress)}</strong></span>
          <span>{t('teamos.goals')}: <strong>{activeGoals}</strong>/{(overview.goals ?? []).length}</span>
          <span>{t('teamos.stages')}: <strong>{(overview.stages ?? []).length}</strong></span>
          <span>{t('teamos.tasks')}: <strong>{(overview.tasks ?? []).length}</strong></span>
          <span>{t('teamos.discussions')}: <strong>{discussionsCount ?? '—'}</strong></span>
          <span>{t('teamos.decisions_pending')}: <strong>{(overview.pending_decisions ?? []).length}</strong></span>
        </div>
      </div>

      <div style={{ display: 'grid', gap: '0.8rem', gridTemplateColumns: 'repeat(auto-fit, minmax(320px, 1fr))' }}>
        <div style={cardStyle}>
          <h3 style={{ margin: '0 0 0.5rem', fontSize: '0.9rem' }}>{t('teamos.budgets')}</h3>
          {(overview.budgets ?? []).length === 0 && <p style={mutedStyle}>{t('teamos.budgets_empty')}</p>}
          {(overview.budgets ?? []).map((b) => (
            <div key={b.id} style={{ display: 'flex', gap: '0.5rem', alignItems: 'baseline', padding: '0.15rem 0', fontSize: '0.8rem' }}>
              <span>{budgetLimitLabel(b, t)}</span>
              <span style={mutedStyle}>{t(`teamos.budget_period_${b.period_kind}`)} · {b.on_exceed}</span>
            </div>
          ))}
        </div>

        <div style={cardStyle}>
          <h3 style={{ margin: '0 0 0.5rem', fontSize: '0.9rem' }}>{t('teamos.cost')}</h3>
          {overview.cost
            ? <CostSummaryView summary={overview.cost} compact />
            : <p style={mutedStyle}>{t('teamos.cost_unavailable')}</p>}
        </div>
      </div>

      <MembersPanel workspace={ws} onChanged={onChanged} />

      <div style={cardStyle}>
        <h3 style={{ margin: '0 0 0.5rem', fontSize: '0.9rem' }}>{t('teamos.activity_recent')}</h3>
        {recent.length === 0 && <p style={mutedStyle}>{t('teamos.activity_empty')}</p>}
        {recent.map((item) => (
          <div key={item.id} style={{ display: 'flex', gap: '0.5rem', alignItems: 'baseline', padding: '0.15rem 0', fontSize: '0.8rem' }}>
            <span style={mutedStyle}>{briefDateTime(item.occurred_at)}</span>
            <Tag size="sm" type="outline">{item.kind}</Tag>
            <span>{item.summary}</span>
          </div>
        ))}
      </div>
    </div>
  )
}

// ── Goals tab ──────────────────────────────────────────────────────────────

interface GoalFormState {
  title: string
  description: string
  owner_id: string
  priority: string
  dueLocal: string
  progress_kind: string
  progress: string
  criteria: GoalCriterion[]
}

const emptyGoalForm: GoalFormState = {
  title: '', description: '', owner_id: '', priority: '', dueLocal: '',
  progress_kind: 'criteria', progress: '', criteria: [],
}

function goalToForm(goal: TeamGoal): GoalFormState {
  return {
    title: goal.title,
    description: goal.description ?? '',
    owner_id: goal.owner_id ?? '',
    priority: goal.priority ?? '',
    dueLocal: localFromIso(goal.due_at),
    progress_kind: goal.progress_kind || 'criteria',
    progress: goal.progress_kind === 'manual' && goal.progress !== undefined ? String(goal.progress) : '',
    criteria: (goal.criteria ?? []).map((c) => ({ ...c })),
  }
}

function GoalFormModal({ workspaceId, editing, onClose, onSaved }: {
  workspaceId: string
  editing: TeamGoal | null
  onClose: () => void
  onSaved: () => void
}) {
  const t = useT()
  const [form, setForm] = useState<GoalFormState>(() => (editing ? goalToForm(editing) : emptyGoalForm))
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const patch = (p: Partial<GoalFormState>) => setForm((prev) => ({ ...prev, ...p }))
  const patchCriterion = (index: number, p: Partial<GoalCriterion>) => {
    setForm((prev) => ({
      ...prev,
      criteria: prev.criteria.map((c, i) => (i === index ? { ...c, ...p } : c)),
    }))
  }
  const submit = async () => {
    if (!form.title.trim()) return
    setBusy(true); setError('')
    const num = (text: string): number | undefined => {
      const v = Number(text.trim())
      return text.trim() !== '' && Number.isFinite(v) ? v : undefined
    }
    try {
      if (editing) {
        await teamosApi.updateGoal(editing.id, {
          title: form.title.trim(),
          description: form.description.trim(),
          owner_id: form.owner_id.trim() || undefined,
          priority: form.priority || undefined,
          due_at: isoFromLocal(form.dueLocal),
          progress_kind: form.progress_kind,
          progress: form.progress_kind === 'manual' ? num(form.progress) : undefined,
          criteria: form.progress_kind === 'criteria' ? form.criteria : undefined,
        })
      } else {
        await teamosApi.createGoal({
          workspace_id: workspaceId,
          title: form.title.trim(),
          description: form.description.trim() || undefined,
          owner_id: form.owner_id.trim() || undefined,
          priority: form.priority || undefined,
          due_at: isoFromLocal(form.dueLocal),
          progress_kind: form.progress_kind,
          progress: form.progress_kind === 'manual' ? num(form.progress) : undefined,
          criteria: form.progress_kind === 'criteria' ? form.criteria : undefined,
        })
      }
      onSaved()
      onClose()
    } catch (e) {
      // 422 shows the server's validation text verbatim (progress bounds,
      // criterion shapes, unknown owner…).
      setError(errorText(e, t('teamos.error_404')))
    } finally { setBusy(false) }
  }
  return (
    <AppModal onClose={onClose} panelStyle={{ width: '640px', maxHeight: '86vh', overflow: 'auto' }}>
      <h2 style={{ margin: '0 0 0.8rem', fontSize: '1rem', fontWeight: 600 }}>
        {editing ? t('teamos.goal_edit') : t('teamos.goal_create')}
      </h2>
      {error && <InlineNotification kind="error" title={t('common.error')} subtitle={error} lowContrast style={{ marginBottom: '0.7rem' }} />}
      <div style={{ display: 'grid', gap: '0.7rem' }}>
        <TextInput id="teamos-goal-title" labelText={t('teamos.goal_title')} value={form.title} onChange={(e) => patch({ title: e.target.value })} />
        <TextArea id="teamos-goal-desc" labelText={t('teamos.goal_description')} rows={2} value={form.description} onChange={(e) => patch({ description: e.target.value })} />
        <div style={{ display: 'flex', gap: '0.6rem', flexWrap: 'wrap' }}>
          <TextInput id="teamos-goal-owner" labelText={t('teamos.goal_owner')} placeholder="user-id" value={form.owner_id} onChange={(e) => patch({ owner_id: e.target.value })} style={{ width: '14rem' }} />
          <Select id="teamos-goal-priority" labelText={t('teamos.goal_priority')} value={form.priority} onChange={(e) => patch({ priority: e.target.value })} style={{ width: '11rem' }}>
            <SelectItem value="" text={t('teamos.priority_default')} />
            <SelectItem value="low" text="low" />
            <SelectItem value="medium" text="medium" />
            <SelectItem value="high" text="high" />
            <SelectItem value="critical" text="critical" />
          </Select>
          <TextInput id="teamos-goal-due" labelText={t('teamos.goal_due')} type="datetime-local" value={form.dueLocal} onChange={(e) => patch({ dueLocal: e.target.value })} style={{ width: '15rem' }} />
        </div>
        <Select id="teamos-goal-pkind" labelText={t('teamos.goal_progress_kind')} value={form.progress_kind} onChange={(e) => patch({ progress_kind: e.target.value })}>
          <SelectItem value="criteria" text={t('teamos.progress_kind_criteria')} />
          <SelectItem value="tasks" text={t('teamos.progress_kind_tasks')} />
          <SelectItem value="manual" text={t('teamos.progress_kind_manual')} />
        </Select>
        {form.progress_kind === 'manual' && (
          <TextInput id="teamos-goal-progress" labelText={`${t('teamos.goal_progress')} (0–100)`} type="number" min={0} max={100} value={form.progress} onChange={(e) => patch({ progress: e.target.value })} style={{ width: '10rem' }} />
        )}
        {form.progress_kind === 'criteria' && (
          <div>
            <p style={{ margin: '0 0 0.3rem', fontSize: '0.8rem', color: 'var(--tm-text-2)' }}>{t('teamos.goal_criteria')}</p>
            {form.criteria.length === 0 && <p style={mutedStyle}>{t('teamos.criteria_empty')}</p>}
            {form.criteria.map((c, i) => (
              <div key={i} style={{ display: 'flex', gap: '0.4rem', alignItems: 'center', flexWrap: 'wrap', marginBottom: '0.35rem' }}>
                <TextInput id={`teamos-c-title-${i}`} labelText="" placeholder={t('teamos.criterion_title')} value={c.title} onChange={(e) => patchCriterion(i, { title: e.target.value })} style={{ width: '12rem' }} size="sm" />
                <Select id={`teamos-c-kind-${i}`} labelText="" value={c.kind} onChange={(e) => patchCriterion(i, { kind: e.target.value })} size="sm" style={{ width: '8.5rem' }}>
                  <SelectItem value="checkbox" text={t('teamos.criterion_checkbox')} />
                  <SelectItem value="count" text={t('teamos.criterion_count')} />
                  <SelectItem value="percent" text={t('teamos.criterion_percent')} />
                </Select>
                {c.kind === 'checkbox' ? (
                  <Checkbox id={`teamos-c-done-${i}`} labelText={t('teamos.criterion_done')} checked={!!c.done} onChange={(_, { checked }) => patchCriterion(i, { done: checked })} />
                ) : (
                  <>
                    <TextInput id={`teamos-c-current-${i}`} labelText="" placeholder={t('teamos.criterion_current')} type="number" value={c.current ?? ''} onChange={(e) => patchCriterion(i, { current: numOrUndefined(e.target.value) })} style={{ width: '7rem' }} size="sm" />
                    {c.kind === 'count' && (
                      <TextInput id={`teamos-c-target-${i}`} labelText="" placeholder={t('teamos.criterion_target')} type="number" value={c.target ?? ''} onChange={(e) => patchCriterion(i, { target: numOrUndefined(e.target.value) })} style={{ width: '7rem' }} size="sm" />
                    )}
                  </>
                )}
                <TextInput id={`teamos-c-weight-${i}`} labelText="" placeholder={t('teamos.criterion_weight')} type="number" step="0.1" value={c.weight ?? ''} onChange={(e) => patchCriterion(i, { weight: numOrUndefined(e.target.value) })} style={{ width: '6.5rem' }} size="sm" />
                <button className="toolbar-btn" title={t('teamos.criterion_remove')} onClick={() => patch({ criteria: form.criteria.filter((_, j) => j !== i) })}>
                  <TrashCan size={14} />
                </button>
              </div>
            ))}
            <Button size="sm" kind="ghost" renderIcon={Add} onClick={() => patch({ criteria: [...form.criteria, { title: '', kind: 'checkbox' }] })}>
              {t('teamos.criterion_add')}
            </Button>
          </div>
        )}
      </div>
      <div className="form-actions">
        <Button kind="secondary" size="sm" onClick={onClose}>{t('action.cancel')}</Button>
        <Button kind="primary" size="sm" onClick={() => void submit()} disabled={busy || !form.title.trim()}>{t('action.save')}</Button>
      </div>
    </AppModal>
  )
}

function numOrUndefined(text: string): number | undefined {
  const v = Number(text)
  return text.trim() !== '' && Number.isFinite(v) ? v : undefined
}

function budgetLimitLabel(b: TeamBudget, t: (k: string) => string): string {
  const parts: string[] = []
  if (b.limit_usd !== undefined && b.limit_usd !== null) parts.push(fmtCost(b.limit_usd))
  if (b.limit_tokens !== undefined && b.limit_tokens !== null) parts.push(`${fmtNum(b.limit_tokens)} ${t('teamos.tokens')}`)
  return parts.length > 0 ? parts.join(' · ') : '—'
}

function GoalDetailModal({ goalId, onClose }: { goalId: string; onClose: () => void }) {
  const t = useT()
  const [overview, setOverview] = useState<GoalOverview | null>(null)
  const [history, setHistory] = useState<ActivityPage | null>(null)
  const [error, setError] = useState('')
  useEffect(() => {
    let alive = true
    void teamosApi.goalOverview(goalId)
      .then((data) => { if (alive) setOverview(data) })
      .catch((e) => { if (alive) setError(errorText(e, t('teamos.error_404'))) })
    void teamosApi.goalHistory(goalId, { limit: 20 })
      .then((page) => { if (alive) setHistory(page) })
      .catch(() => { /* history degrades to hidden, the overview shows errors */ })
    return () => { alive = false }
  }, [goalId, t])
  const moreHistory = async () => {
    if (!history?.has_more || !history.next_cursor) return
    try {
      const next = await teamosApi.goalHistory(goalId, { cursor: history.next_cursor, limit: 20 })
      setHistory({ items: [...history.items, ...next.items], next_cursor: next.next_cursor, has_more: next.has_more })
    } catch { /* keep the loaded page */ }
  }
  const goal = overview?.goal
  return (
    <AppModal onClose={onClose} panelStyle={{ width: '720px', maxHeight: '88vh', overflow: 'auto' }}>
      <h2 style={{ margin: '0 0 0.6rem', fontSize: '1rem', fontWeight: 600 }}>{goal?.title ?? goalId}</h2>
      {error && <InlineNotification kind="error" title={t('common.error')} subtitle={error} lowContrast style={{ marginBottom: '0.7rem' }} />}
      {!overview && !error && <PageLoading />}
      {overview && goal && (
        <div style={{ display: 'grid', gap: '0.8rem' }}>
          <p style={{ margin: 0, fontSize: '0.8rem', color: 'var(--tm-text-2)' }}>{goal.description || '—'}</p>
          <div style={{ display: 'flex', gap: '0.8rem', flexWrap: 'wrap', alignItems: 'center', fontSize: '0.8rem' }}>
            {goalStatusTag(goal.status, t)}
            <span>{t('teamos.progress')}: <strong>{progressLabel(goal.progress)}</strong></span>
            <span style={mutedStyle}>{t('teamos.goal_progress_kind')}: {t(`teamos.progress_kind_${goal.progress_kind || 'criteria'}`)}</span>
            <span>{t('teamos.goal_owner')}: {goal.owner_id || '—'}</span>
            <span style={mutedStyle}>{briefDateTime(goal.updated_at)}</span>
          </div>
          {(goal.criteria ?? []).length > 0 && (
            <div style={cardStyle}>
              <h3 style={{ margin: '0 0 0.4rem', fontSize: '0.85rem' }}>{t('teamos.goal_criteria')}</h3>
              {(goal.criteria ?? []).map((c, i) => (
                <div key={c.id ?? i} style={{ display: 'flex', gap: '0.5rem', alignItems: 'baseline', fontSize: '0.8rem', padding: '0.12rem 0' }}>
                  <span>{criterionShareLabel(c)}</span>
                  <span>{c.title}</span>
                  {(c.weight ?? 1) !== 1 && <span style={mutedStyle}>×{c.weight}</span>}
                </div>
              ))}
            </div>
          )}
          {overview.cost && <CostSummaryView summary={overview.cost} compact />}
          <div style={{ display: 'flex', gap: '1rem', flexWrap: 'wrap', fontSize: '0.8rem', color: 'var(--tm-text-2)' }}>
            <span>{t('teamos.tasks')}: {(overview.tasks ?? []).length}</span>
            <span>{t('teamos.discussions_open')}: {(overview.open_discussions ?? []).length}</span>
            <span>{t('teamos.decisions_pending')}: {(overview.pending_decisions ?? []).length}</span>
            <span>{t('teamos.artifacts')}: {(overview.artifact_ids ?? []).length}</span>
          </div>
          {history && (
            <div style={cardStyle}>
              <h3 style={{ margin: '0 0 0.4rem', fontSize: '0.85rem' }}>{t('teamos.goal_history')}</h3>
              {history.items.length === 0 && <p style={mutedStyle}>{t('teamos.activity_empty')}</p>}
              {history.items.map((item) => (
                <div key={item.id} style={{ display: 'flex', gap: '0.5rem', alignItems: 'baseline', padding: '0.12rem 0', fontSize: '0.78rem' }}>
                  <span style={mutedStyle}>{briefDateTime(item.occurred_at)}</span>
                  <span>{item.summary}</span>
                </div>
              ))}
              {history.has_more && (
                <Button size="sm" kind="ghost" renderIcon={Renew} onClick={() => void moreHistory()}>{t('teamos.load_more')}</Button>
              )}
            </div>
          )}
        </div>
      )}
    </AppModal>
  )
}

function GoalsTab({ workspaceId, reloadKey }: { workspaceId: string; reloadKey: number }) {
  const t = useT()
  const { confirmDialog, dialog: confirmNode } = useConfirm()
  const [goals, setGoals] = useState<TeamGoal[]>([])
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  const [statusFilter, setStatusFilter] = useState('')
  const [includeArchived, setIncludeArchived] = useState(false)
  const [showForm, setShowForm] = useState(false)
  const [editing, setEditing] = useState<TeamGoal | null>(null)
  const [detailId, setDetailId] = useState<string | null>(null)
  const load = useCallback(async () => {
    setLoading(true); setError('')
    try {
      const data = await teamosApi.listGoals(workspaceId, {
        status: statusFilter || undefined,
        include_archived: includeArchived || undefined,
      })
      setGoals(data.goals ?? [])
    } catch (e) { setError(errorText(e, t('teamos.error_404'))) } finally { setLoading(false) }
  }, [workspaceId, statusFilter, includeArchived, t])
  useEffect(() => { void load() }, [load, reloadKey])

  const setStatus = async (goal: TeamGoal, status: GoalStatus | string) => {
    setError('')
    try {
      const updated = await teamosApi.setGoalStatus(goal.id, status)
      setGoals((prev) => prev.map((g) => (g.id === goal.id ? updated.goal : g)))
    } catch (e) { setError(errorText(e, t('teamos.error_404'))) }
  }
  const archive = async (goal: TeamGoal) => {
    if (!(await confirmDialog({ title: t('teamos.goal_archive_confirm'), body: goal.title, danger: true }))) return
    setError('')
    try {
      await teamosApi.archiveGoal(goal.id)
      await load()
    } catch (e) { setError(errorText(e, t('teamos.error_404'))) }
  }

  return (
    <div style={{ display: 'grid', gap: '0.6rem' }}>
      {error && <InlineNotification kind="error" title={t('common.error')} subtitle={error} lowContrast onClose={() => setError('')} />}
      <div style={{ display: 'flex', gap: '0.6rem', alignItems: 'center', flexWrap: 'wrap' }}>
        <Select id="teamos-goal-filter" labelText="" value={statusFilter} onChange={(e) => setStatusFilter(e.target.value)} size="sm" style={{ width: '12rem' }}>
          <SelectItem value="" text={t('teamos.filter_all')} />
          {GOAL_STATUSES.map((s) => <SelectItem key={s} value={s} text={t(`teamos.goal_status_${s}`)} />)}
        </Select>
        <Checkbox id="teamos-goal-archived" labelText={t('teamos.show_archived')} checked={includeArchived} onChange={(_, { checked }) => setIncludeArchived(checked)} />
        <span style={{ flex: 1 }} />
        <Button size="sm" kind="primary" renderIcon={Add} onClick={() => { setEditing(null); setShowForm(true) }}>{t('teamos.goal_create')}</Button>
      </div>
      {loading && goals.length === 0 && <PageLoading />}
      {goals.length === 0 && !loading && <p style={mutedStyle}>{t('teamos.goals_empty')}</p>}
      {goals.map((goal) => {
        const nexts = GOAL_TRANSITIONS[goal.status as GoalStatus] ?? []
        return (
          <div key={goal.id} style={{ ...cardStyle, display: 'grid', gap: '0.35rem' }}>
            <div style={{ display: 'flex', gap: '0.6rem', alignItems: 'center', flexWrap: 'wrap' }}>
              {goalStatusTag(goal.status, t)}
              <strong style={{ fontSize: '0.88rem' }}>{goal.title}</strong>
              <span>{t('teamos.progress')}: <strong>{progressLabel(goal.progress)}</strong></span>
              {goal.priority && <Tag size="sm" type="cool-gray">{goal.priority}</Tag>}
              {goal.owner_id && <span style={mutedStyle}>{t('teamos.goal_owner')}: {goal.owner_id}</span>}
              {goal.due_at && <span style={mutedStyle} title={fullDateTime(goal.due_at)}>{t('teamos.goal_due')}: {briefDateTime(goal.due_at)}</span>}
              <span style={{ flex: 1 }} />
              <Button size="sm" kind="ghost" onClick={() => setDetailId(goal.id)}>{t('teamos.goal_details')}</Button>
              <button className="toolbar-btn" title={t('teamos.goal_edit')} onClick={() => { setEditing(goal); setShowForm(true) }}><Edit size={14} /></button>
              <button className="toolbar-btn" title={t('teamos.goal_archive')} onClick={() => void archive(goal)}><TrashCan size={14} /></button>
            </div>
            {goal.description && <p style={{ margin: 0, fontSize: '0.78rem', color: 'var(--tm-text-2)' }}>{goal.description}</p>}
            {(goal.criteria ?? []).length > 0 && (
              <div style={{ display: 'flex', gap: '0.6rem', flexWrap: 'wrap', fontSize: '0.75rem', color: 'var(--tm-text-2)' }}>
                {(goal.criteria ?? []).map((c, i) => (
                  <span key={c.id ?? i}>{c.title}: {criterionShareLabel(c)}</span>
                ))}
              </div>
            )}
            {nexts.length > 0 && (
              <div style={{ display: 'flex', gap: '0.35rem', alignItems: 'center', flexWrap: 'wrap' }}>
                <span style={mutedStyle}>{t('teamos.transition')}:</span>
                {nexts.map((s) => (
                  <Button key={s} size="sm" kind="ghost" onClick={() => void setStatus(goal, s)}>{t(`teamos.goal_status_${s}`)}</Button>
                ))}
              </div>
            )}
          </div>
        )
      })}
      {showForm && (
        <GoalFormModal
          workspaceId={workspaceId}
          editing={editing}
          onClose={() => setShowForm(false)}
          onSaved={() => void load()}
        />
      )}
      {detailId && <GoalDetailModal goalId={detailId} onClose={() => setDetailId(null)} />}
      {confirmNode}
    </div>
  )
}

// ── Stages tab ─────────────────────────────────────────────────────────────

function StageFormModal({ workspaceId, goals, onClose, onSaved }: {
  workspaceId: string
  goals: TeamGoal[]
  onClose: () => void
  onSaved: () => void
}) {
  const t = useT()
  const [title, setTitle] = useState('')
  const [description, setDescription] = useState('')
  const [goalId, setGoalId] = useState('')
  const [entry, setEntry] = useState('')
  const [exit, setExit] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const splitList = (text: string) => text.split(',').map((v) => v.trim()).filter(Boolean)
  const submit = async () => {
    if (!title.trim()) return
    setBusy(true); setError('')
    try {
      await teamosApi.createStage(workspaceId, {
        title: title.trim(),
        description: description.trim() || undefined,
        goal_id: goalId || undefined,
        entry_criteria: splitList(entry),
        exit_criteria: splitList(exit),
      })
      onSaved()
      onClose()
    } catch (e) { setError(errorText(e, t('teamos.error_404'))) } finally { setBusy(false) }
  }
  return (
    <AppModal onClose={onClose} panelStyle={{ width: '520px' }}>
      <h2 style={{ margin: '0 0 0.8rem', fontSize: '1rem', fontWeight: 600 }}>{t('teamos.stage_create')}</h2>
      {error && <InlineNotification kind="error" title={t('common.error')} subtitle={error} lowContrast style={{ marginBottom: '0.7rem' }} />}
      <div style={{ display: 'grid', gap: '0.7rem' }}>
        <TextInput id="teamos-stage-title" labelText={t('teamos.stage_title')} value={title} onChange={(e) => setTitle(e.target.value)} />
        <TextArea id="teamos-stage-desc" labelText={t('teamos.stage_description')} rows={2} value={description} onChange={(e) => setDescription(e.target.value)} />
        <Select id="teamos-stage-goal" labelText={t('teamos.stage_goal')} value={goalId} onChange={(e) => setGoalId(e.target.value)}>
          <SelectItem value="" text={t('teamos.stage_goal_none')} />
          {goals.map((g) => <SelectItem key={g.id} value={g.id} text={g.title} />)}
        </Select>
        <TextInput id="teamos-stage-entry" labelText={t('teamos.stage_entry')} placeholder="a, b" value={entry} onChange={(e) => setEntry(e.target.value)} />
        <TextInput id="teamos-stage-exit" labelText={t('teamos.stage_exit')} placeholder="a, b" value={exit} onChange={(e) => setExit(e.target.value)} />
      </div>
      <div className="form-actions">
        <Button kind="secondary" size="sm" onClick={onClose}>{t('action.cancel')}</Button>
        <Button kind="primary" size="sm" onClick={() => void submit()} disabled={busy || !title.trim()}>{t('action.create')}</Button>
      </div>
    </AppModal>
  )
}

function StagesTab({ workspaceId, reloadKey }: { workspaceId: string; reloadKey: number }) {
  const t = useT()
  const { confirmDialog, dialog: confirmNode } = useConfirm()
  const [stages, setStages] = useState<TeamStage[]>([])
  const [goals, setGoals] = useState<TeamGoal[]>([])
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  const [showForm, setShowForm] = useState(false)
  const load = useCallback(async () => {
    setLoading(true); setError('')
    try {
      const [stageData, goalData] = await Promise.all([
        teamosApi.listStages(workspaceId),
        teamosApi.listGoals(workspaceId).catch(() => ({ goals: [] as TeamGoal[] })),
      ])
      setStages(stageData.stages ?? [])
      setGoals(goalData.goals ?? [])
    } catch (e) { setError(errorText(e, t('teamos.error_404'))) } finally { setLoading(false) }
  }, [workspaceId, t])
  useEffect(() => { void load() }, [load, reloadKey])

  const goalTitle = (id: string | undefined) => (id ? goals.find((g) => g.id === id)?.title ?? id : '')

  const transition = async (stage: TeamStage, status: StageStatus | string) => {
    setError('')
    try {
      const updated = await teamosApi.transitionStage(stage.id, status)
      setStages((prev) => prev.map((s) => (s.id === stage.id ? updated.stage : s)))
    } catch (e) { setError(errorText(e, t('teamos.error_404'))) }
  }
  const archive = async (stage: TeamStage) => {
    if (!(await confirmDialog({ title: t('teamos.stage_archive_confirm'), body: stage.title, danger: true }))) return
    setError('')
    try {
      await teamosApi.archiveStage(stage.id)
      await load()
    } catch (e) { setError(errorText(e, t('teamos.error_404'))) }
  }
  // Reorder = send the whole id list in the new order; the server renumbers
  // positions. Swap with the neighbour — one request per click.
  const move = async (index: number, delta: -1 | 1) => {
    const target = index + delta
    if (target < 0 || target >= stages.length) return
    const next = [...stages]
    const moved = next[index]
    next[index] = next[target]
    next[target] = moved
    setError('')
    try {
      const updated = await teamosApi.reorderStages(workspaceId, next.map((s) => s.id))
      setStages(updated.stages ?? next)
    } catch (e) { setError(errorText(e, t('teamos.error_404'))) }
  }

  return (
    <div style={{ display: 'grid', gap: '0.6rem' }}>
      {error && <InlineNotification kind="error" title={t('common.error')} subtitle={error} lowContrast onClose={() => setError('')} />}
      <div style={{ display: 'flex', justifyContent: 'flex-end' }}>
        <Button size="sm" kind="primary" renderIcon={Add} onClick={() => setShowForm(true)}>{t('teamos.stage_create')}</Button>
      </div>
      {loading && stages.length === 0 && <PageLoading />}
      {stages.length === 0 && !loading && <p style={mutedStyle}>{t('teamos.stages_empty')}</p>}
      {stages.map((stage, index) => {
        const nexts = STAGE_TRANSITIONS[stage.status as StageStatus] ?? []
        return (
          <div key={stage.id} style={cardStyle}>
            <div style={{ display: 'flex', gap: '0.6rem', alignItems: 'center', flexWrap: 'wrap' }}>
              <span style={{ ...mutedStyle, minWidth: '2.2rem' }}>#{index + 1}</span>
              {stageStatusTag(stage.status, t)}
              <strong style={{ fontSize: '0.88rem' }}>{stage.title}</strong>
              {stage.goal_id && <span style={mutedStyle}>{t('teamos.stage_goal')}: {goalTitle(stage.goal_id)}</span>}
              <span style={{ flex: 1 }} />
              <button className="toolbar-btn" title={t('teamos.stage_up')} disabled={index === 0} onClick={() => void move(index, -1)}><ArrowUp size={14} /></button>
              <button className="toolbar-btn" title={t('teamos.stage_down')} disabled={index === stages.length - 1} onClick={() => void move(index, 1)}><ArrowDown size={14} /></button>
              <button className="toolbar-btn" title={t('teamos.stage_archive')} onClick={() => void archive(stage)}><TrashCan size={14} /></button>
            </div>
            {stage.description && <p style={{ margin: '0.25rem 0 0', fontSize: '0.78rem', color: 'var(--tm-text-2)' }}>{stage.description}</p>}
            {(stage.entry_criteria.length > 0 || stage.exit_criteria.length > 0) && (
              <div style={{ display: 'flex', gap: '1rem', flexWrap: 'wrap', marginTop: '0.25rem', fontSize: '0.75rem', color: 'var(--tm-text-2)' }}>
                {stage.entry_criteria.length > 0 && <span>{t('teamos.stage_entry')}: {stage.entry_criteria.join(', ')}</span>}
                {stage.exit_criteria.length > 0 && <span>{t('teamos.stage_exit')}: {stage.exit_criteria.join(', ')}</span>}
              </div>
            )}
            {nexts.length > 0 && (
              <div style={{ display: 'flex', gap: '0.35rem', alignItems: 'center', flexWrap: 'wrap', marginTop: '0.35rem' }}>
                <span style={mutedStyle}>{t('teamos.transition')}:</span>
                {nexts.map((s) => (
                  <Button key={s} size="sm" kind="ghost" onClick={() => void transition(stage, s)}>{t(`teamos.stage_status_${s}`)}</Button>
                ))}
              </div>
            )}
          </div>
        )
      })}
      {showForm && <StageFormModal workspaceId={workspaceId} goals={goals} onClose={() => setShowForm(false)} onSaved={() => void load()} />}
      {confirmNode}
    </div>
  )
}

// ── Discussions tab ────────────────────────────────────────────────────────

function DiscussionThreadModal({ discussion, onClose, onChanged }: {
  discussion: TeamDiscussion
  onClose: () => void
  onChanged: (d: TeamDiscussion) => void
}) {
  const t = useT()
  const [messages, setMessages] = useState<DiscussionMessage[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [draft, setDraft] = useState('')
  const [sending, setSending] = useState(false)
  const [renaming, setRenaming] = useState(false)
  const [titleDraft, setTitleDraft] = useState(discussion.title)
  const closed = discussion.state === 'closed'
  const load = useCallback(async () => {
    setLoading(true)
    try {
      const data = await teamosApi.messages(discussion.id)
      setMessages(data.messages ?? [])
    } catch (e) { setError(errorText(e, t('teamos.error_404'))) } finally { setLoading(false) }
  }, [discussion.id, t])
  useEffect(() => { void load() }, [load])

  const send = async () => {
    if (!draft.trim()) return
    setSending(true); setError('')
    try {
      const created = await teamosApi.sendMessage(discussion.id, { body: draft.trim() })
      setMessages((prev) => [...prev, created.message])
      setDraft('')
      // The listing's counter lives on the row — refresh it through the
      // parent so the badge stays honest.
      const fresh = await teamosApi.discussion(discussion.id).catch(() => null)
      if (fresh) onChanged(fresh.discussion)
    } catch (e) {
      // 409: the discussion was closed while typing — the server's text says so.
      setError(errorText(e, t('teamos.error_404')))
    } finally { setSending(false) }
  }
  const setState = async (close: boolean) => {
    setError('')
    try {
      const updated = close
        ? await teamosApi.closeDiscussion(discussion.id)
        : await teamosApi.reopenDiscussion(discussion.id)
      onChanged(updated.discussion)
    } catch (e) { setError(errorText(e, t('teamos.error_404'))) }
  }
  const rename = async () => {
    if (!titleDraft.trim()) return
    setError('')
    try {
      const updated = await teamosApi.renameDiscussion(discussion.id, titleDraft.trim())
      onChanged(updated.discussion)
      setRenaming(false)
    } catch (e) { setError(errorText(e, t('teamos.error_404'))) }
  }

  return (
    <AppModal onClose={onClose} panelStyle={{ width: '640px', maxHeight: '88vh', display: 'flex', flexDirection: 'column' }}>
      <div style={{ display: 'flex', gap: '0.5rem', alignItems: 'center', flexWrap: 'wrap', marginBottom: '0.6rem' }}>
        {closed ? <Locked size={16} /> : <Unlocked size={16} />}
        {renaming ? (
          <>
            <TextInput id="teamos-disc-rename" labelText="" value={titleDraft} onChange={(e) => setTitleDraft(e.target.value)} size="sm" />
            <Button size="sm" kind="primary" onClick={() => void rename()}>{t('action.save')}</Button>
            <Button size="sm" kind="secondary" onClick={() => { setRenaming(false); setTitleDraft(discussion.title) }}>{t('action.cancel')}</Button>
          </>
        ) : (
          <>
            <h2 style={{ margin: 0, fontSize: '1rem', fontWeight: 600 }}>{discussion.title}</h2>
            <button className="toolbar-btn" title={t('teamos.discussion_rename')} onClick={() => setRenaming(true)}><Edit size={14} /></button>
          </>
        )}
        <span style={{ flex: 1 }} />
        <Button size="sm" kind="ghost" renderIcon={closed ? Unlocked : Locked} onClick={() => void setState(!closed)}>
          {closed ? t('teamos.discussion_reopen') : t('teamos.discussion_close')}
        </Button>
      </div>
      {error && <InlineNotification kind="error" title={t('common.error')} subtitle={error} lowContrast style={{ marginBottom: '0.5rem' }} onClose={() => setError('')} />}
      <div style={{ flex: 1, overflowY: 'auto', display: 'grid', gap: '0.5rem', alignContent: 'start', minHeight: '12rem' }}>
        {loading && <PageLoading />}
        {!loading && messages.length === 0 && <p style={mutedStyle}>{t('teamos.messages_empty')}</p>}
        {messages.map((m) => (
          <div key={m.id} style={{ background: 'var(--tm-surface-2)', borderRadius: '8px', padding: '0.45rem 0.65rem' }}>
            <div style={{ display: 'flex', gap: '0.5rem', alignItems: 'baseline', marginBottom: '0.15rem' }}>
              <strong style={{ fontSize: '0.78rem' }}>{m.author_id}</strong>
              <Tag size="sm" type={m.author_kind === 'agent' ? 'purple' : 'cool-gray'}>{m.author_kind}</Tag>
              <span style={mutedStyle}>{briefDateTime(m.created_at)}</span>
            </div>
            <p style={{ margin: 0, fontSize: '0.82rem', whiteSpace: 'pre-wrap' }}>{m.body}</p>
          </div>
        ))}
      </div>
      {closed ? (
        <p style={{ ...mutedStyle, margin: '0.6rem 0 0' }}>{t('teamos.discussion_closed_hint')}</p>
      ) : (
        <div style={{ display: 'flex', gap: '0.5rem', marginTop: '0.7rem', alignItems: 'flex-start' }}>
          <TextArea id="teamos-msg-draft" labelText="" rows={2} value={draft} onChange={(e) => setDraft(e.target.value)} placeholder={t('teamos.message_placeholder')} />
          <Button renderIcon={Chat} onClick={() => void send()} disabled={sending || !draft.trim()}>{t('teamos.message_send')}</Button>
        </div>
      )}
    </AppModal>
  )
}

function DiscussionsTab({ workspaceId, reloadKey }: { workspaceId: string; reloadKey: number }) {
  const t = useT()
  const [discussions, setDiscussions] = useState<TeamDiscussion[]>([])
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  const [showForm, setShowForm] = useState(false)
  const [thread, setThread] = useState<TeamDiscussion | null>(null)
  const load = useCallback(async () => {
    setLoading(true); setError('')
    try {
      const data = await teamosApi.listDiscussions(workspaceId)
      setDiscussions(data.discussions ?? [])
    } catch (e) { setError(errorText(e, t('teamos.error_404'))) } finally { setLoading(false) }
  }, [workspaceId, t])
  useEffect(() => { void load() }, [load, reloadKey])

  return (
    <div style={{ display: 'grid', gap: '0.6rem' }}>
      {error && <InlineNotification kind="error" title={t('common.error')} subtitle={error} lowContrast onClose={() => setError('')} />}
      <div style={{ display: 'flex', justifyContent: 'flex-end' }}>
        <Button size="sm" kind="primary" renderIcon={Add} onClick={() => setShowForm(true)}>{t('teamos.discussion_create')}</Button>
      </div>
      {loading && discussions.length === 0 && <PageLoading />}
      {discussions.length === 0 && !loading && <p style={mutedStyle}>{t('teamos.discussions_empty')}</p>}
      {discussions.map((d) => (
        <div key={d.id} style={{ ...cardStyle, display: 'flex', gap: '0.6rem', alignItems: 'center', flexWrap: 'wrap' }}>
          <Tag type={d.state === 'open' ? 'green' : 'gray'} size="sm">{t(`teamos.discussion_state_${d.state}`)}</Tag>
          <strong style={{ fontSize: '0.88rem' }}>{d.title}</strong>
          <span style={mutedStyle}>{t('teamos.messages')}: {d.message_count ?? 0}</span>
          <span style={mutedStyle}>{d.created_by}</span>
          <span style={mutedStyle}>{briefDateTime(d.updated_at)}</span>
          <span style={{ flex: 1 }} />
          <Button size="sm" kind="ghost" onClick={() => setThread(d)}>{t('teamos.discussion_open')}</Button>
        </div>
      ))}
      {showForm && (
        <DiscussionCreateModal
          workspaceId={workspaceId}
          onClose={() => setShowForm(false)}
          onSaved={() => void load()}
        />
      )}
      {thread && (
        <DiscussionThreadModal
          discussion={thread}
          onClose={() => setThread(null)}
          onChanged={(updated) => {
            setDiscussions((prev) => prev.map((d) => (d.id === updated.id ? updated : d)))
            setThread(updated)
          }}
        />
      )}
    </div>
  )
}

function DiscussionCreateModal({ workspaceId, onClose, onSaved }: {
  workspaceId: string
  onClose: () => void
  onSaved: () => void
}) {
  const t = useT()
  const [title, setTitle] = useState('')
  const [body, setBody] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const submit = async () => {
    if (!title.trim()) return
    setBusy(true); setError('')
    try {
      await teamosApi.createDiscussion({ workspace_id: workspaceId, title: title.trim(), body: body.trim() || undefined })
      onSaved()
      onClose()
    } catch (e) { setError(errorText(e, t('teamos.error_404'))) } finally { setBusy(false) }
  }
  return (
    <AppModal onClose={onClose} panelStyle={{ width: '480px' }}>
      <h2 style={{ margin: '0 0 0.8rem', fontSize: '1rem', fontWeight: 600 }}>{t('teamos.discussion_create')}</h2>
      {error && <InlineNotification kind="error" title={t('common.error')} subtitle={error} lowContrast style={{ marginBottom: '0.7rem' }} />}
      <div style={{ display: 'grid', gap: '0.7rem' }}>
        <TextInput id="teamos-disc-title" labelText={t('teamos.discussion_title')} value={title} onChange={(e) => setTitle(e.target.value)} />
        <TextArea id="teamos-disc-body" labelText={t('teamos.discussion_body')} rows={3} value={body} onChange={(e) => setBody(e.target.value)} />
      </div>
      <div className="form-actions">
        <Button kind="secondary" size="sm" onClick={onClose}>{t('action.cancel')}</Button>
        <Button kind="primary" size="sm" onClick={() => void submit()} disabled={busy || !title.trim()}>{t('action.create')}</Button>
      </div>
    </AppModal>
  )
}

// ── Activity tab ───────────────────────────────────────────────────────────

function ActivityTab({ workspaceId, reloadKey }: { workspaceId: string; reloadKey: number }) {
  const t = useT()
  const [page, setPage] = useState<ActivityPage | null>(null)
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  const [kinds, setKinds] = useState('')
  const [actor, setActor] = useState('')
  const [fromLocal, setFromLocal] = useState('')
  const [toLocal, setToLocal] = useState('')

  const fetchPage = useCallback(async (cursor?: string) => {
    const filters = {
      workspace_id: workspaceId,
      kinds: kinds.trim() || undefined,
      actor: actor.trim() || undefined,
      // from/to travel as RFC3339; a broken local value is simply dropped.
      from: isoFromLocal(fromLocal),
      to: isoFromLocal(toLocal),
      cursor,
      limit: 50,
    }
    return teamosApi.activity(filters)
  }, [workspaceId, kinds, actor, fromLocal, toLocal])

  const load = useCallback(async () => {
    setLoading(true); setError('')
    try {
      setPage(await fetchPage())
    } catch (e) { setError(errorText(e, t('teamos.error_404'))) } finally { setLoading(false) }
  }, [fetchPage, t])
  // A new workspace or edited filters reset the feed; reloadKey refreshes it.
  useEffect(() => { void load() }, [load, reloadKey, workspaceId])

  const more = async () => {
    if (!page?.has_more || !page.next_cursor) return
    setLoading(true); setError('')
    try {
      const next = await fetchPage(page.next_cursor)
      setPage({ items: [...page.items, ...next.items], next_cursor: next.next_cursor, has_more: next.has_more })
    } catch (e) { setError(errorText(e, t('teamos.error_404'))) } finally { setLoading(false) }
  }

  return (
    <div style={{ display: 'grid', gap: '0.6rem' }}>
      {error && <InlineNotification kind="error" title={t('common.error')} subtitle={error} lowContrast onClose={() => setError('')} />}
      <div style={{ display: 'flex', gap: '0.5rem', alignItems: 'center', flexWrap: 'wrap' }}>
        <TextInput id="teamos-act-kinds" labelText={t('teamos.activity_kinds')} placeholder="goal.created, stage.transitioned" value={kinds} onChange={(e) => setKinds(e.target.value)} style={{ width: '18rem' }} size="sm" />
        <TextInput id="teamos-act-actor" labelText={t('teamos.activity_actor')} value={actor} onChange={(e) => setActor(e.target.value)} style={{ width: '10rem' }} size="sm" />
        <TextInput id="teamos-act-from" labelText={t('teamos.activity_from')} type="datetime-local" value={fromLocal} onChange={(e) => setFromLocal(e.target.value)} size="sm" />
        <TextInput id="teamos-act-to" labelText={t('teamos.activity_to')} type="datetime-local" value={toLocal} onChange={(e) => setToLocal(e.target.value)} size="sm" />
        <Button size="sm" kind="ghost" renderIcon={Renew} onClick={() => void load()}>{t('common.refresh')}</Button>
      </div>
      {loading && !page && <PageLoading />}
      {page && page.items.length === 0 && !loading && <p style={mutedStyle}>{t('teamos.activity_empty')}</p>}
      {page && page.items.map((item) => (
        <div key={item.id} style={{ display: 'flex', gap: '0.55rem', alignItems: 'baseline', padding: '0.3rem 0.2rem', borderBottom: '1px solid var(--tm-border)', fontSize: '0.82rem', flexWrap: 'wrap' }}>
          <span style={mutedStyle}>{briefDateTime(item.occurred_at)}</span>
          <Tag size="sm" type="outline">{item.kind}</Tag>
          <span style={{ color: 'var(--tm-text-2)' }}>{item.summary}</span>
          <span style={mutedStyle}>{item.actor}</span>
          <span style={{ flex: 1 }} />
          {item.goal_id && <Tag size="sm" type="cool-gray">{t('teamos.goal_short')}: {item.goal_id}</Tag>}
          {item.task_id && <Tag size="sm" type="cool-gray">{t('teamos.task_short')}: {item.task_id}</Tag>}
        </div>
      ))}
      {page?.has_more && (
        <div>
          <Button size="sm" kind="ghost" renderIcon={Renew} onClick={() => void more()} disabled={loading}>{t('teamos.load_more')}</Button>
        </div>
      )}
    </div>
  )
}

// ── Budgets tab ────────────────────────────────────────────────────────────

function BudgetFormModal({ scopeKind, scopeId, onClose, onSaved }: {
  scopeKind: BudgetScopeKind | string
  scopeId: string
  onClose: () => void
  onSaved: () => void
}) {
  const t = useT()
  const [limitUSD, setLimitUSD] = useState('')
  const [limitTokens, setLimitTokens] = useState('')
  const [periodKind, setPeriodKind] = useState('total')
  const [warnPct, setWarnPct] = useState('80')
  const [onExceed, setOnExceed] = useState('warn')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const usd = numOrUndefined(limitUSD)
  const tokens = numOrUndefined(limitTokens)
  const warn = numOrUndefined(warnPct)
  const submit = async () => {
    setBusy(true); setError('')
    try {
      await teamosApi.createBudget({
        scope_kind: scopeKind,
        scope_id: scopeId,
        limit_usd: usd,
        limit_tokens: tokens !== undefined ? Math.round(tokens) : undefined,
        period_kind: periodKind,
        warn_threshold_pct: warn,
        on_exceed: onExceed as 'warn' | 'pause',
      })
      onSaved()
      onClose()
    } catch (e) {
      // 422 here is the server's limit validation (no limit / negative limit /
      // bad scope) — shown verbatim.
      setError(errorText(e, t('teamos.error_404')))
    } finally { setBusy(false) }
  }
  return (
    <AppModal onClose={onClose} panelStyle={{ width: '500px' }}>
      <h2 style={{ margin: '0 0 0.4rem', fontSize: '1rem', fontWeight: 600 }}>{t('teamos.budget_create')}</h2>
      <p style={mutedStyle}>{t(`teamos.budget_scope_${scopeKind}`)}: {scopeId}</p>
      {error && <InlineNotification kind="error" title={t('common.error')} subtitle={error} lowContrast style={{ margin: '0.5rem 0' }} />}
      <div style={{ display: 'grid', gap: '0.7rem' }}>
        <div style={{ display: 'flex', gap: '0.6rem', flexWrap: 'wrap' }}>
          <TextInput id="teamos-budget-usd" labelText={`${t('teamos.budget_limit_usd')}`} type="number" step="0.01" min={0} placeholder="—" value={limitUSD} onChange={(e) => setLimitUSD(e.target.value)} style={{ width: '11rem' }} />
          <TextInput id="teamos-budget-tokens" labelText={`${t('teamos.budget_limit_tokens')}`} type="number" min={0} placeholder="—" value={limitTokens} onChange={(e) => setLimitTokens(e.target.value)} style={{ width: '13rem' }} />
        </div>
        <div style={{ display: 'flex', gap: '0.6rem', flexWrap: 'wrap' }}>
          <Select id="teamos-budget-period" labelText={t('teamos.budget_period')} value={periodKind} onChange={(e) => setPeriodKind(e.target.value)} style={{ width: '10rem' }}>
            <SelectItem value="total" text={t('teamos.budget_period_total')} />
            <SelectItem value="month" text={t('teamos.budget_period_month')} />
            <SelectItem value="week" text={t('teamos.budget_period_week')} />
          </Select>
          <TextInput id="teamos-budget-warn" labelText={t('teamos.budget_warn_pct')} type="number" min={1} max={100} value={warnPct} onChange={(e) => setWarnPct(e.target.value)} style={{ width: '8rem' }} />
          <Select id="teamos-budget-exceed" labelText={t('teamos.budget_on_exceed')} value={onExceed} onChange={(e) => setOnExceed(e.target.value)} style={{ width: '10rem' }}>
            <SelectItem value="warn" text={t('teamos.budget_exceed_warn')} />
            <SelectItem value="pause" text={t('teamos.budget_exceed_pause')} />
          </Select>
        </div>
        <p style={mutedStyle}>{t('teamos.budget_hint')}</p>
      </div>
      <div className="form-actions">
        <Button kind="secondary" size="sm" onClick={onClose}>{t('action.cancel')}</Button>
        <Button kind="primary" size="sm" onClick={() => void submit()} disabled={busy || (usd === undefined && tokens === undefined)}>{t('action.create')}</Button>
      </div>
    </AppModal>
  )
}

function BudgetsTab({ workspaceId, reloadKey }: { workspaceId: string; reloadKey: number }) {
  const t = useT()
  const { confirmDialog, dialog: confirmNode } = useConfirm()
  const [scopeKind, setScopeKind] = useState<BudgetScopeKind>('workspace')
  const [scopeId, setScopeId] = useState(workspaceId)
  const [budgets, setBudgets] = useState<TeamBudget[]>([])
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  const [showForm, setShowForm] = useState(false)
  const load = useCallback(async () => {
    if (!scopeId.trim()) { setBudgets([]); return }
    setLoading(true); setError('')
    try {
      const data = await teamosApi.listBudgets(scopeKind, scopeId.trim())
      setBudgets(data.budgets ?? [])
    } catch (e) { setError(errorText(e, t('teamos.error_404'))) } finally { setLoading(false) }
  }, [scopeKind, scopeId, t])
  useEffect(() => { void load() }, [load, reloadKey])

  const archive = async (budget: TeamBudget) => {
    if (!(await confirmDialog({ title: t('teamos.budget_archive_confirm'), body: budgetLimitLabel(budget, t), danger: true }))) return
    setError('')
    try {
      await teamosApi.archiveBudget(budget.id)
      await load()
    } catch (e) { setError(errorText(e, t('teamos.error_404'))) }
  }

  return (
    <div style={{ display: 'grid', gap: '0.6rem' }}>
      {error && <InlineNotification kind="error" title={t('common.error')} subtitle={error} lowContrast onClose={() => setError('')} />}
      <div style={{ display: 'flex', gap: '0.5rem', alignItems: 'flex-end', flexWrap: 'wrap' }}>
        <Select id="teamos-budget-scope-kind" labelText={t('teamos.budget_scope')} value={scopeKind} onChange={(e) => setScopeKind(e.target.value as BudgetScopeKind)} size="sm" style={{ width: '11rem' }}>
          <SelectItem value="workspace" text={t('teamos.budget_scope_workspace')} />
          <SelectItem value="goal" text={t('teamos.budget_scope_goal')} />
          <SelectItem value="task" text={t('teamos.budget_scope_task')} />
        </Select>
        <TextInput id="teamos-budget-scope-id" labelText={t('teamos.budget_scope_id')} value={scopeId} onChange={(e) => setScopeId(e.target.value)} style={{ width: '20rem' }} size="sm" />
        <span style={{ flex: 1 }} />
        <Button size="sm" kind="primary" renderIcon={Add} onClick={() => setShowForm(true)} disabled={!scopeId.trim()}>{t('teamos.budget_create')}</Button>
      </div>
      {loading && budgets.length === 0 && <PageLoading />}
      {budgets.length === 0 && !loading && <p style={mutedStyle}>{t('teamos.budgets_empty')}</p>}
      {budgets.map((b) => (
        <div key={b.id} style={{ ...cardStyle, display: 'flex', gap: '0.6rem', alignItems: 'center', flexWrap: 'wrap' }}>
          <strong style={{ fontSize: '0.88rem' }}>{budgetLimitLabel(b, t)}</strong>
          <Tag size="sm" type="cool-gray">{t(`teamos.budget_period_${b.period_kind}`)}</Tag>
          <span style={mutedStyle}>{t('teamos.budget_warn_pct')}: {b.warn_threshold_pct}% · {t(`teamos.budget_exceed_${b.on_exceed}`)}</span>
          <span style={mutedStyle}>{t('teamos.budget_scope')}: {b.scope_kind} {b.scope_id}</span>
          <span style={{ flex: 1 }} />
          <button className="toolbar-btn" title={t('teamos.budget_archive')} onClick={() => void archive(b)}><TrashCan size={14} /></button>
        </div>
      ))}
      {showForm && scopeId.trim() && (
        <BudgetFormModal scopeKind={scopeKind} scopeId={scopeId.trim()} onClose={() => setShowForm(false)} onSaved={() => void load()} />
      )}
      {confirmNode}
    </div>
  )
}

// ── Cost tab ───────────────────────────────────────────────────────────────

function CostSummaryView({ summary, compact }: { summary: CostSummary; compact: boolean }) {
  const t = useT()
  if (!summary.complete) {
    // complete:false = no journal data: show the note, not zeros (§12.4).
    return (
      <div>
        <InlineNotification kind="info" lowContrast title={t('teamos.cost_incomplete')} subtitle={summary.note || t('teamos.cost_incomplete_hint')} />
        {(summary.budgets ?? []).length > 0 && (
          <p style={{ ...mutedStyle, marginTop: '0.3rem' }}>
            {t('teamos.budgets')}: {(summary.budgets ?? []).length}
          </p>
        )}
      </div>
    )
  }
  const s = summary.spend
  const rows: [string, string][] = [
    [t('teamos.cost_total'), fmtCost(s.total_cost_usd)],
    [t('teamos.cost_tokens'), fmtNum(s.total_tokens)],
    [t('teamos.cost_prompt'), fmtNum(s.prompt_tokens)],
    [t('teamos.cost_completion'), fmtNum(s.completion_tokens)],
    [t('teamos.cost_cached'), fmtNum(s.cached_tokens)],
    [t('teamos.cost_runs'), String(s.run_count)],
    [t('teamos.cost_model_calls'), String(s.model_calls)],
    [t('teamos.cost_elapsed'), `${fmtNum(s.elapsed_ms)} ms`],
    [t('teamos.cost_active'), `${fmtNum(s.active_ms)} ms`],
  ]
  const shown = compact ? rows.slice(0, 4) : rows
  return (
    <div style={{ display: 'grid', gap: '0.15rem' }}>
      {summary.source && <p style={mutedStyle}>{t('teamos.cost_source')}: {summary.source}</p>}
      {shown.map(([label, value]) => (
        <div key={label} style={{ display: 'flex', justifyContent: 'space-between', fontSize: '0.8rem', gap: '1rem' }}>
          <span style={{ color: 'var(--tm-text-2)' }}>{label}</span>
          <strong>{value}</strong>
        </div>
      ))}
      {!compact && (summary.budgets ?? []).length > 0 && (
        <div style={{ marginTop: '0.4rem' }}>
          <p style={{ margin: '0 0 0.2rem', fontSize: '0.8rem', color: 'var(--tm-text-2)' }}>{t('teamos.budgets')}:</p>
          {(summary.budgets ?? []).map((b) => (
            <div key={b.id} style={{ fontSize: '0.78rem', color: 'var(--tm-text-2)' }}>
              {budgetLimitLabel(b, t)} · {t(`teamos.budget_period_${b.period_kind}`)} · {t(`teamos.budget_exceed_${b.on_exceed}`)}
            </div>
          ))}
        </div>
      )}
    </div>
  )
}

function CostTab({ workspaceId, goals, reloadKey }: { workspaceId: string; goals: TeamGoal[]; reloadKey: number }) {
  const t = useT()
  const [scope, setScope] = useState<BudgetScopeKind>('workspace')
  const [goalId, setGoalId] = useState('')
  const [taskId, setTaskId] = useState('')
  const [summary, setSummary] = useState<CostSummary | null>(null)
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  const scopeId = scope === 'workspace' ? workspaceId : scope === 'goal' ? goalId : taskId.trim()
  const load = useCallback(async () => {
    if (!scopeId) { setSummary(null); return }
    setLoading(true); setError('')
    try {
      setSummary(await teamosApi.costSummary(scope, scopeId))
    } catch (e) { setError(errorText(e, t('teamos.error_404'))) } finally { setLoading(false) }
  }, [scope, scopeId, t])
  useEffect(() => { void load() }, [load, reloadKey])

  return (
    <div style={{ display: 'grid', gap: '0.6rem' }}>
      {error && <InlineNotification kind="error" title={t('common.error')} subtitle={error} lowContrast onClose={() => setError('')} />}
      <div style={{ display: 'flex', gap: '0.5rem', alignItems: 'center', flexWrap: 'wrap' }}>
        <Select id="teamos-cost-scope" labelText={t('teamos.cost_scope')} value={scope} onChange={(e) => setScope(e.target.value as BudgetScopeKind)} size="sm" style={{ width: '11rem' }}>
          <SelectItem value="workspace" text={t('teamos.budget_scope_workspace')} />
          <SelectItem value="goal" text={t('teamos.budget_scope_goal')} />
          <SelectItem value="task" text={t('teamos.budget_scope_task')} />
        </Select>
        {scope === 'goal' && (
          <Select id="teamos-cost-goal" labelText={t('teamos.goal_short')} value={goalId} onChange={(e) => setGoalId(e.target.value)} size="sm" style={{ width: '16rem' }}>
            <SelectItem value="" text={t('teamos.filter_pick')} />
            {goals.map((g) => <SelectItem key={g.id} value={g.id} text={g.title} />)}
          </Select>
        )}
        {scope === 'task' && (
          <TextInput id="teamos-cost-task" labelText={t('teamos.task_short')} placeholder="task-…" value={taskId} onChange={(e) => setTaskId(e.target.value)} size="sm" style={{ width: '16rem' }} />
        )}
        <Button size="sm" kind="ghost" renderIcon={Renew} onClick={() => void load()} disabled={!scopeId}>{t('common.refresh')}</Button>
      </div>
      {loading && <PageLoading />}
      {!loading && !scopeId && <p style={mutedStyle}>{t('teamos.cost_pick_scope')}</p>}
      {summary && <div style={cardStyle}><CostSummaryView summary={summary} compact={false} /></div>}
    </div>
  )
}

// ── Page ───────────────────────────────────────────────────────────────────

export default function TeamOS() {
  const t = useT()
  const [workspaces, setWorkspaces] = useState<TeamWorkspace[]>([])
  const [workspaceId, setWorkspaceId] = useState('')
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [tab, setTab] = useState<TeamTab>('overview')
  const [reloadKey, setReloadKey] = useState(0)
  const [showCreate, setShowCreate] = useState(false)
  const [editingWorkspace, setEditingWorkspace] = useState<TeamWorkspace | null>(null)
  // The cost tab reads goal titles from the listing; shared so the stages
  // tab's goal select and budgets stay consistent within a render pass.
  const [goals, setGoals] = useState<TeamGoal[]>([])

  const loadWorkspaces = useCallback(async () => {
    setLoading(true); setError('')
    try {
      const data = await teamosApi.listWorkspaces()
      const list = data.workspaces ?? []
      setWorkspaces(list)
      // Keep the current selection when it survives the reload; otherwise
      // land on the first visible workspace.
      setWorkspaceId((current) => (current && list.some((w) => w.id === current) ? current : list[0]?.id ?? ''))
    } catch (e) { setError(errorText(e, t('teamos.error_404'))) } finally { setLoading(false) }
  }, [t])
  useEffect(() => { void loadWorkspaces() }, [loadWorkspaces])

  // Goal titles for the selects of dependent tabs (stages link, cost scope,
  // budget scoping hints). Loads with the workspace; failures leave the
  // selects empty — those tabs degrade, the page still works.
  useEffect(() => {
    if (!workspaceId) { setGoals([]); return }
    let alive = true
    void teamosApi.listGoals(workspaceId)
      .then((data) => { if (alive) setGoals(data.goals ?? []) })
      .catch(() => { if (alive) setGoals([]) })
    return () => { alive = false }
  }, [workspaceId, reloadKey])

  const refresh = () => setReloadKey((k) => k + 1)
  const current = workspaces.find((w) => w.id === workspaceId) ?? null

  const tabLabel = (item: TeamTab): string => {
    const key = `teamos.tab_${item}`
    return t(key)
  }

  return (
    <div data-learn="page.teamos" style={{ padding: '1rem' }}>
      {error && <InlineNotification kind="error" title={t('common.error')} subtitle={error} lowContrast onClose={() => setError('')} />}
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: '0.75rem', flexWrap: 'wrap', marginBottom: '0.75rem' }}>
        <Heading style={{ fontSize: '1.1rem' }}>{t('teamos.title')}</Heading>
        <div style={{ display: 'flex', alignItems: 'center', gap: '0.6rem' }}>
          <Select id="teamos-workspace" labelText="" value={workspaceId} onChange={(e) => setWorkspaceId(e.target.value)} size="sm" style={{ minWidth: '14rem' }} disabled={workspaces.length === 0}>
            {workspaces.length === 0 && <SelectItem value="" text={t('teamos.workspace_none')} />}
            {workspaces.map((w) => <SelectItem key={w.id} value={w.id} text={w.name} />)}
          </Select>
          <Button size="sm" kind="primary" renderIcon={Add} onClick={() => setShowCreate(true)}>{t('teamos.workspace_create')}</Button>
          <button className="toolbar-btn" title={t('common.refresh')} onClick={refresh}>↻</button>
        </div>
      </div>

      {loading && workspaces.length === 0 && <PageLoading />}
      {!loading && workspaces.length === 0 && !error && (
        <InlineNotification kind="info" lowContrast title={t('teamos.workspace_none')} subtitle={t('teamos.workspace_none_hint')} />
      )}

      {current && (
        <>
          <div style={{ display: 'flex', gap: '0.2rem', borderBottom: '1px solid var(--tm-border)', marginBottom: '0.9rem', flexWrap: 'wrap' }}>
            {TAG_TABS.map((item) => (
              <button
                key={item}
                onClick={() => setTab(item)}
                style={{
                  padding: '0.45rem 0.8rem', background: 'none', border: 'none',
                  borderBottom: `2px solid ${tab === item ? 'var(--tm-teal)' : 'transparent'}`,
                  color: tab === item ? 'var(--tm-text)' : 'var(--tm-text-3)', cursor: 'pointer',
                  fontSize: '0.82rem', fontWeight: tab === item ? 600 : 400,
                }}
              >
                {tabLabel(item)}
              </button>
            ))}
          </div>

          {tab === 'overview' && (
            <OverviewTab
              workspaceId={workspaceId}
              reloadKey={reloadKey}
              onEditWorkspace={setEditingWorkspace}
              onChanged={refresh}
            />
          )}
          {tab === 'goals' && <GoalsTab workspaceId={workspaceId} reloadKey={reloadKey} />}
          {tab === 'stages' && <StagesTab workspaceId={workspaceId} reloadKey={reloadKey} />}
          {tab === 'discussions' && <DiscussionsTab workspaceId={workspaceId} reloadKey={reloadKey} />}
          {tab === 'activity' && <ActivityTab workspaceId={workspaceId} reloadKey={reloadKey} />}
          {tab === 'budgets' && <BudgetsTab workspaceId={workspaceId} reloadKey={reloadKey} />}
          {tab === 'cost' && <CostTab workspaceId={workspaceId} goals={goals} reloadKey={reloadKey} />}
        </>
      )}

      {showCreate && (
        <WorkspaceCreateModal
          onClose={() => setShowCreate(false)}
          onCreated={(id) => {
            // Select the fresh workspace after the listing reload picks it up.
            void loadWorkspaces().then(() => setWorkspaceId(id))
          }}
        />
      )}
      {editingWorkspace && (
        <WorkspaceEditModal
          workspace={editingWorkspace}
          onClose={() => setEditingWorkspace(null)}
          onSaved={refresh}
        />
      )}
    </div>
  )
}
