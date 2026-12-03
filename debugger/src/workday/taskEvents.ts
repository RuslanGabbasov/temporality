import { WORK_TASK_STATUSES, type WorkTaskEvent } from '../kernelApi'

// The task change history (§11.3) as human text: raw kinds (task.participant_added)
// and payloads ({"role":"contributor",...}) never reach the screen. Every kind
// the backend records (workos.go, workos_delegation.go) gets a localized label
// plus a short payload summary; user ids resolve to names via the card's user
// list, unknown kinds degrade to the raw kind + JSON — an audit trail stays an
// audit trail. Pure functions: TaskDetail stays about rendering and API wiring.

export interface TaskEventCtx {
  t: (key: string, vars?: Record<string, string>) => string
  users: Array<{ id: string; name: string }>
  locale: string
}

export interface TaskEventText {
  /** Localized kind label («Участник добавлен»); unknown kinds stay raw. */
  label: string
  /** Short human summary of the payload; absent when there is nothing to show. */
  detail?: string
}

// The §11.3 vocabulary the backend actually records.
const EVENT_KIND_KEYS: Record<string, string> = {
  'task.created': 'workday.ev_task_created',
  'task.updated': 'workday.ev_task_updated',
  'task.status_changed': 'workday.ev_task_status_changed',
  'task.deadline_changed': 'workday.ev_task_deadline_changed',
  'task.assigned': 'workday.ev_task_assigned',
  'task.participant_added': 'workday.ev_task_participant_added',
  'task.delegated': 'workday.ev_task_delegated',
  'task.blocked': 'workday.ev_task_blocked',
  'task.unblocked': 'workday.ev_task_unblocked',
  'task.completed': 'workday.ev_task_completed',
  'task.cancelled': 'workday.ev_task_cancelled',
  'task.review_requested': 'workday.ev_task_review_requested',
  'task.dependency_created': 'workday.ev_task_dependency_created',
  'project.created': 'workday.ev_project_created',
  'project.updated': 'workday.ev_project_updated',
  'agent.result_available': 'workday.ev_agent_result_available',
}

// Generic task.updated / project.updated field names (workTaskDiffEvents,
// delegation accept/reject flows). Unknown fields fall back to the raw name.
const FIELD_KEYS: Record<string, string> = {
  title: 'workday.fld_title',
  description: 'workday.fld_description',
  intent: 'workday.fld_intent',
  priority: 'workday.fld_priority',
  status: 'workday.fld_status',
  deadline_type: 'workday.fld_deadline_type',
  scheduled_start: 'workday.fld_scheduled_start',
  scheduled_end: 'workday.fld_scheduled_end',
  estimated_minutes: 'workday.fld_estimated_minutes',
  actual_minutes: 'workday.fld_actual_minutes',
  project_id: 'workday.fld_project_id',
  saga_id: 'workday.fld_saga_id',
  parent_task_id: 'workday.fld_parent_task_id',
  tags: 'workday.fld_tags',
  context_refs: 'workday.fld_context_refs',
  source_refs: 'workday.fld_source_refs',
  expectation: 'workday.fld_expectation',
  delegation: 'workday.fld_delegation',
}

// Mirrors TaskDetail's editors: only these values get workday.role_* / workday.dep_*.
const PARTICIPANT_ROLES = ['owner', 'contributor', 'reviewer', 'stakeholder', 'requester']
const DEPENDENCY_KINDS = ['blocks', 'depends_on', 'related', 'duplicate']

const UNKNOWN = '—'

/** «system» (the delegation sweep) and user ids become readable names. */
export function eventActor(actor: string, ctx: TaskEventCtx): string {
  if (actor === 'system') return ctx.t('workday.actor_system')
  return userName(actor, ctx) || actor
}

function userName(id: unknown, ctx: TaskEventCtx): string {
  if (typeof id !== 'string' || id === '') return ''
  return ctx.users.find((u) => u.id === id)?.name || ''
}

// The t() fallback renders the whole key for unknown values, so chips are
// gated by the known vocabularies — anything else shows the raw server value.
function statusLabel(status: unknown, ctx: TaskEventCtx): string {
  if (typeof status !== 'string' || status === '') return ''
  return (WORK_TASK_STATUSES as readonly string[]).includes(status) ? ctx.t(`workday.status_${status}`) : status
}

function roleLabel(role: unknown, ctx: TaskEventCtx): string {
  if (typeof role !== 'string' || role === '') return ''
  return PARTICIPANT_ROLES.includes(role) ? ctx.t(`workday.role_${role}`) : role
}

function depLabel(kind: unknown, ctx: TaskEventCtx): string {
  if (typeof kind !== 'string' || kind === '') return ''
  return DEPENDENCY_KINDS.includes(kind) ? ctx.t(`workday.dep_${kind}`) : kind
}

function fieldLabel(field: unknown, ctx: TaskEventCtx): string {
  if (typeof field !== 'string' || field === '') return ''
  return FIELD_KEYS[field] ? ctx.t(FIELD_KEYS[field]) : field
}

function payloadObject(payload: unknown): Record<string, unknown> {
  if (payload != null && typeof payload === 'object' && !Array.isArray(payload)) return payload as Record<string, unknown>
  if (typeof payload === 'string' && payload !== '') {
    try {
      const parsed: unknown = JSON.parse(payload)
      return payloadObject(parsed)
    } catch { return {} }
  }
  return {}
}

/** «05.12» — a short date for deadline transitions; «—» when removed. */
function shortDate(value: unknown, locale: string): string {
  if (typeof value !== 'string' || value === '') return UNKNOWN
  const d = new Date(value)
  if (Number.isNaN(d.getTime())) return value
  return new Intl.DateTimeFormat(locale, { day: '2-digit', month: '2-digit' }).format(d)
}

function transition(from: string, to: string): string | undefined {
  if (from === '' && to === '') return undefined
  return `${from || UNKNOWN} → ${to || UNKNOWN}`
}

function fieldsSummary(payload: Record<string, unknown>, ctx: TaskEventCtx): string {
  const fields = Array.isArray(payload.fields) ? payload.fields : []
  return fields.map((f) => fieldLabel(f, ctx)).filter((f) => f !== '').join(', ')
}

function stringField(payload: Record<string, unknown>, key: string): string {
  const v = payload[key]
  return typeof v === 'string' && v !== '' ? v : ''
}

/** One history row as human text. Known kinds yield a localized label and,
 *  when the payload carries something worth showing, a short summary;
 *  unknown kinds fall back to the raw kind with the JSON as detail. */
export function taskEventText(event: WorkTaskEvent, ctx: TaskEventCtx): TaskEventText {
  const known = EVENT_KIND_KEYS[event.kind]
  const label = known ? ctx.t(known) : event.kind
  const p = payloadObject(event.payload)
  let detail: string | undefined
  switch (event.kind) {
    case 'task.created':
      detail = stringField(p, 'title') || undefined
      break
    case 'task.updated':
    case 'project.updated':
      detail = fieldsSummary(p, ctx) || undefined
      break
    case 'task.status_changed':
      detail = transition(statusLabel(p.from, ctx), statusLabel(p.to, ctx))
      break
    case 'task.deadline_changed':
      detail = `${shortDate(p.from, ctx.locale)} → ${shortDate(p.to, ctx.locale)}`
      break
    case 'task.assigned':
      detail = transition(userName(p.from, ctx), userName(p.to, ctx))
      break
    case 'task.participant_added': {
      const who = userName(p.user_id, ctx) || stringField(p, 'user_id')
      detail = [who, roleLabel(p.role, ctx)].filter((s) => s !== '').join(' — ') || undefined
      break
    }
    case 'task.delegated':
      detail = p.kind === 'agent'
        ? [ctx.t('workday.ev_to_agent'), stringField(p, 'agent_id')].filter((s) => s !== '').join(': ') || undefined
        : [ctx.t('workday.ev_to_human'), userName(p.user_id, ctx) || stringField(p, 'user_id')].filter((s) => s !== '').join(': ') || undefined
      break
    case 'task.blocked':
      detail = stringField(p, 'error') || undefined
      break
    case 'task.unblocked':
      detail = stringField(p, 'unblocked_by')
        ? `${ctx.t('workday.ev_unblocked_by')} ${stringField(p, 'unblocked_by')}`
        : undefined
      break
    case 'task.dependency_created':
      detail = [depLabel(p.kind, ctx), stringField(p, 'linked_task_id')].filter((s) => s !== '').join(' — ') || undefined
      break
    case 'project.created':
      detail = stringField(p, 'name') || undefined
      break
    default:
      if (!known && event.payload != null) detail = JSON.stringify(event.payload)
  }
  return { label, detail }
}
