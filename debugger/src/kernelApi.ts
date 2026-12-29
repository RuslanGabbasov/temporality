import { authHeaders } from './api'
import { reportKernelReachable, reportKernelTransportFailure } from './kernelAvailability'
import type { Agent, AgentDefinition, AgentProposal, AgentVersion } from './workspaceApi'

export const KERNEL_API = '/kernel-api'

export interface UncertainOperation {
  project: string
  run_id: string
  operation_id: string
  tool: string
  server?: string
  arguments_hash?: string
  started_at: string
  started_event_id: string
  source_id: string
  state: string
  reason: string
  // Investigation context: what was called, with which arguments, by which
  // agent, and why the effect is unresolved. Lets the operator answer without
  // opening the run trace (docs/failure-reconciliation.md).
  arguments?: string
  error_detail?: string
  agent_id?: string
  parent_run_id?: string
  title?: string
  // Delegation context (docs/failure-reconciliation.md): set when the failed
  // tool is a delegate call, so the UI can point at the child trajectory.
  error_type?: string
  child_run_id?: string
  child_ops_total?: number
  child_ops_unresolved?: number
}

export interface Whoami {
  subject: string
  role: string
  projects: string[]
  auth_enabled: boolean
  user_id?: string // workspace_user id when the token belongs to a DB user
  org_unit_id?: string // caller's primary unit (docs/org-structure.md §11)
  // Gate for the operational dashboard (health/users/usage tabs): admins,
  // org-role holders and unit heads. Everyone else lands on «Мой день».
  full_dashboard?: boolean
}

export interface LoginResponse {
  token: string
  user_id: string
  subject: string
}

export type ReconcileEffect = 'none' | 'occurred' | 'unknown'

export interface ReconcileRequest {
  project: string
  run_id: string
  operation_id: string
  effect: ReconcileEffect
  note?: string
  actor_id: string
  started_event_id?: string
}

export interface ReconcileReceipt {
  event_id: string
  operation_id: string
  effect: string
  recorded: boolean
}

const EFFECTS: ReconcileEffect[] = ['none', 'occurred', 'unknown']

export function isReconcileEffect(value: string): value is ReconcileEffect {
  return EFFECTS.includes(value as ReconcileEffect)
}

// Roles that may record reconciliation verdicts (the kernel enforces the
// same ladder server-side; this drives the UI affordances).
export function canReconcile(role: string): boolean {
  return role === 'operator' || role === 'admin'
}

const REASON_TEXT: Record<string, string> = {
  crash_window: 'workflow ended before the terminal event landed — the effect may or may not have executed',
  stale_in_flight: 'no terminal event while the workflow still runs — the activity appears stuck',
  failed_uncertain: 'the tool failed at the execution boundary — the effect may have landed downstream',
  liveness_error: 'workflow state could not be checked — the effect question stays open until reconciled',
}

export function reasonText(reason: string): string {
  return REASON_TEXT[reason] ?? reason
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  let response: Response
  try {
    response = await fetch(`${KERNEL_API}${path}`, {
      ...init,
      headers: { ...(init?.body ? { 'Content-Type': 'application/json' } : {}), ...authHeaders() },
    })
  } catch {
    // Network refusal — no HTTP answer at all: the server is unreachable
    // (down network/VPN), which is a different story from a kernel restart.
    // The calm overlay owns this, the raw TypeError helps nobody.
    reportKernelTransportFailure('unreachable')
    throw new Error('server unreachable — no connection')
  }
  if (!response.ok) {
    if (response.status === 502 || response.status === 503 || response.status === 504) {
      reportKernelTransportFailure('gateway')
    }
    throw new Error(`${response.status} ${await response.text()}`)
  }
  reportKernelReachable()
  return response.json() as Promise<T>
}

// The project filter is optional (docs/activity-scoping.md §5): an empty
// value asks for the global listing, which the server constrains to the
// caller's visible projects.
export function operations(project?: string): Promise<{ operations: UncertainOperation[]; count: number }> {
  const suffix = project && project.trim() ? `?project=${encodeURIComponent(project.trim())}` : ''
  return request(`/v1/agent/operations${suffix}`)
}

export function whoami(): Promise<Whoami> {
  return request('/v1/agent/whoami')
}

// ---- Personal daily brief («Мой день») + GTD todos (docs: kernel routes
// /v1/dashboard/…) ----

export type TodoGroup = 'inbox' | 'next' | 'waiting' | 'someday' | 'done'

export const TODO_GROUPS: TodoGroup[] = ['inbox', 'next', 'waiting', 'someday', 'done']

// Unknown groups degrade to the inbox — same vocabulary fold the kernel does.
export function normalizeTodoGroup(value: string | undefined): TodoGroup {
  const g = (value ?? '').trim().toLowerCase() as TodoGroup
  return TODO_GROUPS.includes(g) ? g : 'inbox'
}

export interface UserBriefRun {
  run_id: string
  task_id?: string
  title?: string
  project?: string
  agent?: string
  status: string
  at: string
  error?: string
}

export interface UserBriefApproval {
  artifact_id: string
  artifact_title: string
  review_id: string
  mode?: string
  requested_at?: string
  origin_user?: string
}

export interface UserBriefLearning {
  active: boolean
  done: number
  total: number
  next_id?: string
  next_state?: string
}

export interface UserBriefMetrics {
  month: string
  runs: number
  failed_runs: number
  tokens: number
  cost_usd: number
  model_calls: number
}

// The GTD slice of the brief: undone todos due today / overdue (old stored
// payloads may omit it).
export interface UserBriefTodosFocus {
  today: number
  overdue: number
}

export interface UserBrief {
  day: string
  generated_at: string
  source: 'model' | 'fallback'
  summary: string[]
  running: UserBriefRun[]
  recent: UserBriefRun[]
  failed: UserBriefRun[]
  approvals: UserBriefApproval[]
  learning: UserBriefLearning
  todos_focus?: UserBriefTodosFocus
  metrics: UserBriefMetrics
}

export interface UserTodo {
  id: string
  user_id: string
  group: TodoGroup
  text: string
  note?: string
  /** Due date YYYY-MM-DD (UTC midnight from the kernel's DATE column). */
  due?: string
  /** Where a checkbox-completed todo returns when unchecked. */
  return_group?: TodoGroup
  sort: number
  created_at: string
  updated_at: string
}

export function dashboardBrief(refresh?: boolean): Promise<{ brief: UserBrief; cached: boolean }> {
  const suffix = refresh ? '?refresh=1' : ''
  return request(`/v1/dashboard/brief${suffix}`)
}

export function dashboardTodos(): Promise<{ todos: UserTodo[] }> {
  return request('/v1/dashboard/todos')
}

export function createDashboardTodo(input: { group: TodoGroup; text: string; note?: string; due?: string }): Promise<{ todo: UserTodo }> {
  return request('/v1/dashboard/todos', { method: 'POST', body: JSON.stringify(input) })
}

export function updateDashboardTodo(id: string, patch: { group?: TodoGroup; text?: string; note?: string; due?: string; sort?: number }): Promise<{ todo: UserTodo }> {
  return request(`/v1/dashboard/todos/${encodeURIComponent(id)}`, { method: 'PATCH', body: JSON.stringify(patch) })
}

export function deleteDashboardTodo(id: string): Promise<{ ok: boolean }> {
  return request(`/v1/dashboard/todos/${encodeURIComponent(id)}`, { method: 'DELETE' })
}

// ---- Personal Work OS: work tasks, projects, inbox proposals, «Мой день»
// (docs/personal-work-os-audit.md §4 — the frozen REST contract). All routes
// are self-scoped to the requesting user behind the /kernel-api proxy.

export type WorkTaskStatus =
  | 'inbox' | 'proposed' | 'ready' | 'scheduled' | 'in_progress'
  | 'waiting' | 'blocked' | 'review' | 'done' | 'cancelled' | 'archived'

export const WORK_TASK_STATUSES: WorkTaskStatus[] = [
  'inbox', 'proposed', 'ready', 'scheduled', 'in_progress',
  'waiting', 'blocked', 'review', 'done', 'cancelled', 'archived',
]

export type WorkTaskPriority = 'critical' | 'high' | 'medium' | 'low'

export const WORK_TASK_PRIORITIES: WorkTaskPriority[] = ['critical', 'high', 'medium', 'low']

export type DeadlineType = 'hard' | 'target' | 'suggested' | 'none'

export const DEADLINE_TYPES: DeadlineType[] = ['hard', 'target', 'suggested', 'none']

export type InboxClassification =
  | 'task' | 'commitment' | 'idea' | 'info' | 'reminder'
  | 'request' | 'delegation_offer' | 'decision' | 'agent_result'

export type InboxItemState =
  | 'processing' | 'proposal_ready' | 'needs_clarification'
  | 'failed' | 'applied' | 'rejected' | 'deferred'

/** {kind, ref, title, url} — context_refs rows; source_refs carry no url. */
export interface WorkTaskRef {
  kind: string
  ref: string
  title?: string
  url?: string
}

export interface WorkTaskExpectation {
  expected_result?: string
  expected_at?: string
  next_event?: string
  blocker?: string
}

export interface WorkTaskDelegation {
  kind: 'agent' | 'human'
  agent_id?: string
  run_id?: string
  workspace_task_id?: string
  requested_at?: string
  expected_result?: string
  /** Human target identity (not spelled out in the contract — optional). */
  user_id?: string
  name?: string
  /** Human-delegation lifecycle (§7.4): pending → accepted | rejected. */
  status?: 'pending' | 'accepted' | 'rejected' | string
  /** Agent-delegation mode (§7.4 delegate-agent). */
  mode?: string
}

export interface WorkTask {
  id: string
  title: string
  description: string
  intent: string
  status: WorkTaskStatus
  priority: WorkTaskPriority
  owner_id: string
  owner_name?: string
  created_by: string
  deadline: string | null
  deadline_type: DeadlineType
  scheduled_start: string | null
  scheduled_end: string | null
  estimated_minutes: number | null
  actual_minutes: number | null
  project_id: string
  saga_id: string
  parent_task_id: string
  tags: string[]
  context_refs: WorkTaskRef[]
  source_refs: WorkTaskRef[]
  expectation: WorkTaskExpectation | null
  delegation: WorkTaskDelegation | null
  sort: number
  created_at: string
  updated_at: string
  completed_at: string | null
}

/** Writable task fields — the POST body subset (title required) and the
 *  PATCH body (any subset). */
export interface WorkTaskInput {
  title: string
  description?: string
  intent?: string
  status?: WorkTaskStatus
  priority?: WorkTaskPriority
  owner_id?: string
  deadline?: string | null
  deadline_type?: DeadlineType
  scheduled_start?: string | null
  scheduled_end?: string | null
  estimated_minutes?: number | null
  actual_minutes?: number | null
  project_id?: string
  saga_id?: string
  parent_task_id?: string
  tags?: string[]
  context_refs?: WorkTaskRef[]
  source_refs?: WorkTaskRef[]
  expectation?: WorkTaskExpectation | null
  delegation?: WorkTaskDelegation | null
  /** The FULL participant set the save carries (create and edit alike): the
   *  chip row is what the user sees, so it is what gets stored. Omit it and
   *  the rows stay untouched; an empty array clears them. */
  participants?: { user_id: string; role: string }[]
  sort?: number
}

export type WorkTaskPatch = Partial<Omit<WorkTaskInput, 'title'>> & { title?: string }

export interface WorkTaskParticipant {
  task_id?: string
  user_id: string
  name?: string
  role: string
  created_at?: string
  created_by?: string
}

export interface WorkTaskDependency {
  task_id?: string
  linked_task_id: string
  /** The linked task's title, resolved by the store's JOIN. */
  linked_title?: string
  kind: string
  created_at?: string
  created_by?: string
}

export interface WorkTaskEvent {
  id: string
  kind: string
  actor: string
  payload?: unknown
  created_at: string
}

export interface WorkProject {
  id: string
  name: string
  description: string
  owner_id: string
  owner_name?: string
  status: string
  tags: string[]
  context_refs: WorkTaskRef[]
  related_projects: string[]
  archived: boolean
  /** Always 'workspace' for rows created through the work OS
   * (docs/entity-model.md §2). */
  kind?: string
  created_at: string
  updated_at: string
}

// Inbox proposals: every suggested attribute carries provenance in
// proposal.fields[] («факт» / «из контекста» / «предположение AI» — §12.4).
export type InboxProposalSource = 'user' | 'context' | 'model'
export type ProposalConfidence = 'high' | 'medium' | 'low'

export interface ProposalField {
  field: string
  value: string
  source: InboxProposalSource | string
  confidence: ProposalConfidence | string
  justification: string
  needs_confirmation: boolean
}

export interface ProposalDuplicate {
  task_id: string
  title: string
  reason: string
}

export interface ProposalParticipant {
  user_id: string
  name: string
  role: string
  reason: string
  confidence: ProposalConfidence | string
}

export interface ProposalLinks {
  project_id: string
  project_reason: string
  saga_id: string
  saga_reason: string
  duplicates: ProposalDuplicate[]
  participants: ProposalParticipant[]
}

export interface ProposalTask {
  title?: string
  description?: string
  intent?: string
  priority?: string
  deadline?: string
  deadline_type?: string
  estimated_minutes?: number
  tags?: string[]
  project_id?: string
  saga_id?: string
  parent_task_id?: string
}

export interface InboxProposal {
  task: ProposalTask
  fields: ProposalField[]
  links: ProposalLinks
  question: string
  clarifications: { question: string; answer: string }[]
  /** Existing task the proposal recommends deduplicating into on accept. */
  dedupe_task_id?: string
}

export interface InboxItem {
  id: string
  user_id: string
  text: string
  classification: string
  state: InboxItemState
  source_kind: string
  source_ref: string
  source_title: string
  group_key: string
  proposal: InboxProposal | null
  applied_task_id: string
  error: string
  created_at: string
  updated_at: string
  decided_at: string | null
}

// «Мой день» (workday) aggregates.
export interface WorkdayFocusItem {
  task_id: string
  title: string
  reason: string
  status: string
  priority: string
  deadline: string | null
  estimated_minutes: number | null
}

export type WorkBlockKind = 'task' | 'meeting' | 'focus' | 'buffer' | string

export interface WorkdayBlock {
  task_id: string
  title: string
  start: string
  end: string
  kind: WorkBlockKind
  /** work_task_block id (§7.2); absent for the synthetic block rendered for a
   *  task whose scheduled_* mirror is set without persisted blocks. */
  id?: string
  note?: string
  created_by?: string
  created_at?: string
}

export interface WorkdayFree {
  start: string
  end: string
}

/** A cached calendar occurrence inside the workday window (§8.4 `calendar`):
 *  busy events also surface as read-only meeting blocks, `busy: false` is
 *  drawn as free time, `all_day` as a banner above the timeline. */
export interface WorkdayCalendarEvent {
  id: string
  calendar_id: string
  title: string
  start: string
  end: string
  all_day: boolean
  busy: boolean
  location?: string
}

export interface WorkdayLoad {
  capacity_minutes: number
  scheduled_minutes: number
  estimated_minutes: number
  committed_minutes: number
  overloaded: boolean
  /** Actual logged time (§7.3 load.actual_minutes); optional so day views
   *  from before the field landed keep rendering. */
  actual_minutes?: number | null
  /** Minutes in busy meetings (§8.4); optional so day views from before the
   *  calendar integration landed keep rendering. */
  meeting_minutes?: number | null
}

/** A day-view conflict (§7.3): overlap of blocks, a deadline squeeze, a
 *  capacity overload or a task block over a busy meeting slot (§8.4 kind
 *  "meeting") — with the affected task ids for linking. */
export interface WorkConflict {
  kind: 'overlap' | 'deadline' | 'capacity' | 'meeting' | string
  message: string
  task_ids: string[]
}

/** The span=day / span=week day row — the day object without focus (§7.3). */
export interface WorkdayDayView {
  date: string
  today: WorkTask[]
  unscheduled: WorkTask[]
  overdue: WorkTask[]
  expectations: WorkTask[]
  blocks: WorkdayBlock[]
  free: WorkdayFree[]
  load: WorkdayLoad
  conflicts?: WorkConflict[]
  /** Calendar events of the day window (§8.4): busy ones are mirrored as
   *  read-only `kind: "meeting"` blocks with «cal-…» ids. */
  calendar?: WorkdayCalendarEvent[]
}

export interface Workday extends WorkdayDayView {
  focus: WorkdayFocusItem[]
}

/** GET /v1/dashboard/workday?span=week — {date, span, days: [dayView × 7 (пн–вс)]}. */
export interface WorkdayWeek {
  date: string
  span: 'week'
  days: WorkdayDayView[]
}

export interface ReplanProposal {
  id: string
  task_id: string
  title: string
  action: 'move' | 'schedule' | 'defer' | string
  to_date: string
  to_start: string
  to_end: string
  reason: string
}

// ---- Этапы 3–4 contract additions (audit §7) ----

/** work_task_block (§7.2) — the source of truth for the timeline; the task's
 *  scheduled_start/scheduled_end mirror the FIRST block. */
export interface WorkTaskBlock {
  id: string
  task_id: string
  start: string
  end: string
  kind: WorkBlockKind
  note?: string
  created_by?: string
  created_at?: string
}

export interface WorkTaskBlockInput {
  start: string
  end: string
  kind?: string
  note?: string
}

/** Tag catalog row (§7.1): GET /v1/dashboard/tasks/tags, top-200 by frequency. */
export interface WorkTag {
  tag: string
  count: number
}

/** Review digest row (§7.3 done/remaining/to_move/new_commitments). The
 *  contract does not spell the row shape out; task_id + title are the stable
 *  minimum and the rest degrades gracefully. */
export interface ReviewRow {
  task_id: string
  title: string
  status?: string
  priority?: string
  deadline?: string | null
  reason?: string
}

export interface ReviewNeedsConfirmation {
  kind: 'inbox' | 'review' | string
  id: string
  title: string
  text: string
}

export interface ReviewChange {
  kind: string
  count: number
}

/** GET /v1/dashboard/workday/review?date= (§7.3) — deterministic digest +
 *  optional model narrative in summary. */
export interface ReviewDigest {
  date: string
  done: ReviewRow[]
  remaining: ReviewRow[]
  to_move: ReviewRow[]
  new_commitments: ReviewRow[]
  needs_confirmation: ReviewNeedsConfirmation[]
  changed: ReviewChange[]
  summary: string[]
}

export type WorkNotificationKind =
  | 'delegation_offer' | 'delegation_result' | 'review_ready'
  | 'unblocked' | 'overdue' | 'proposal' | string

/** Derived notification feed row (§7.5) — 7 days, no read-state server-side. */
export interface WorkNotification {
  id: string
  kind: WorkNotificationKind
  title: string
  text: string
  task_id?: string
  item_id?: string
  created_at: string
}

export interface DelegateHumanInput {
  user_id: string
  expected_result?: string
  expected_at?: string
  note?: string
}

export type DelegateAgentMode = 'execute' | 'research' | 'decide' | 'part' | 'review'

export const DELEGATE_AGENT_MODES: DelegateAgentMode[] = ['execute', 'research', 'decide', 'part', 'review']

export interface DelegateAgentInput {
  agent_id: string
  project_id?: string
  mode: DelegateAgentMode | string
  prompt?: string
  expected_result?: string
}

/** delegate-agent response (§7.4) — the run is started separately via the
 *  existing workspaceApi.startRun(workspace_task_id, {agent_id}). */
export interface DelegateAgentResult {
  delegation: WorkTaskDelegation
  workspace_task_id: string
  project_id: string
  agent_id: string
}

// ---- Work tasks ----

export interface WorkTaskQuery {
  /** CSV of statuses. */
  status?: string
  project?: string
  saga?: string
  /** CSV of tags — AND semantics (§7.1): every listed tag must be present. */
  tag?: string
  q?: string
  due?: 'overdue' | 'today' | 'week' | 'none' | 'any'
  scope?: 'mine' | 'all'
  /** One participant's tasks, owner included (§7.6). */
  participant?: string
  sort?: 'deadline' | 'priority' | 'updated' | 'created'
  limit?: number
  offset?: number
}

export function workTasks(query?: WorkTaskQuery): Promise<{ tasks: WorkTask[]; total: number }> {
  const params = new URLSearchParams()
  if (query) {
    for (const [key, value] of Object.entries(query)) {
      if (value !== undefined && value !== '') params.set(key, String(value))
    }
  }
  const suffix = params.size > 0 ? `?${params.toString()}` : ''
  return request(`/v1/dashboard/tasks${suffix}`)
}

export function createWorkTask(input: WorkTaskInput): Promise<{ task: WorkTask }> {
  return request('/v1/dashboard/tasks', { method: 'POST', body: JSON.stringify(input) })
}

export function workTask(id: string): Promise<{ task: WorkTask; participants: WorkTaskParticipant[]; dependencies: WorkTaskDependency[] }> {
  return request(`/v1/dashboard/tasks/${encodeURIComponent(id)}`)
}

export function updateWorkTask(id: string, patch: WorkTaskPatch): Promise<{ task: WorkTask }> {
  return request(`/v1/dashboard/tasks/${encodeURIComponent(id)}`, { method: 'PATCH', body: JSON.stringify(patch) })
}

export function deleteWorkTask(id: string): Promise<{ deleted: boolean }> {
  return request(`/v1/dashboard/tasks/${encodeURIComponent(id)}`, { method: 'DELETE' })
}

export function workTaskEvents(id: string): Promise<{ events: WorkTaskEvent[] }> {
  return request(`/v1/dashboard/tasks/${encodeURIComponent(id)}/events`)
}

export function workTaskParticipants(id: string): Promise<{ participants: WorkTaskParticipant[] }> {
  return request(`/v1/dashboard/tasks/${encodeURIComponent(id)}/participants`)
}

export function addWorkTaskParticipant(id: string, input: { user_id: string; role: string }): Promise<{ participant: WorkTaskParticipant }> {
  return request(`/v1/dashboard/tasks/${encodeURIComponent(id)}/participants`, { method: 'POST', body: JSON.stringify(input) })
}

export function removeWorkTaskParticipant(id: string, userID: string, role?: string): Promise<{ deleted: boolean }> {
  const suffix = role ? `?role=${encodeURIComponent(role)}` : ''
  return request(`/v1/dashboard/tasks/${encodeURIComponent(id)}/participants/${encodeURIComponent(userID)}${suffix}`, { method: 'DELETE' })
}

export function workTaskDependencies(id: string): Promise<{ dependencies: WorkTaskDependency[] }> {
  return request(`/v1/dashboard/tasks/${encodeURIComponent(id)}/dependencies`)
}

export function addWorkTaskDependency(id: string, input: { linked_task_id: string; kind: string }): Promise<{ dependency: WorkTaskDependency }> {
  return request(`/v1/dashboard/tasks/${encodeURIComponent(id)}/dependencies`, { method: 'POST', body: JSON.stringify(input) })
}

export function removeWorkTaskDependency(id: string, linkedTaskID: string, kind?: string): Promise<{ deleted: boolean }> {
  const suffix = kind ? `?kind=${encodeURIComponent(kind)}` : ''
  return request(`/v1/dashboard/tasks/${encodeURIComponent(id)}/dependencies/${encodeURIComponent(linkedTaskID)}${suffix}`, { method: 'DELETE' })
}

// ---- Work projects ----

export function workProjects(): Promise<{ projects: WorkProject[] }> {
  return request('/v1/dashboard/projects')
}

/** Label for project pickers: Team OS workspaces ride the same list as
 * classic projects (docs/entity-model.md §2) — mark them so a same-named
 * workspace never reads as a duplicate project (the «two Omni» incident). */
export function projectPickerLabel(p: { name: string; kind?: string }): string {
  return p.kind === 'workspace' ? `${p.name} · workspace` : p.name
}

/** P1 name-check (docs/entity-model.md §9): resolve a name against both kinds
 * before creating a project or workspace that would collide. */
export function checkProjectName(name: string): Promise<{ name: string; conflict: null | { id: string; kind: string; name: string } }> {
  return request(`/v1/workspace/projects/name-check?name=${encodeURIComponent(name)}`)
}

export function createWorkProject(input: { name: string; description?: string; owner_id?: string; tags?: string[] }): Promise<{ project: WorkProject; warnings?: string[] }> {
  return request('/v1/dashboard/projects', { method: 'POST', body: JSON.stringify(input) })
}

export function updateWorkProject(id: string, patch: Partial<Pick<WorkProject, 'name' | 'description' | 'owner_id' | 'status' | 'tags' | 'context_refs' | 'related_projects'>>): Promise<{ project: WorkProject }> {
  return request(`/v1/dashboard/projects/${encodeURIComponent(id)}`, { method: 'PATCH', body: JSON.stringify(patch) })
}

// ---- Inbox (async supervisor proposals) ----

export function workInbox(state?: string, group?: string): Promise<{ items: InboxItem[] }> {
  const params = new URLSearchParams()
  if (state) params.set('state', state)
  if (group) params.set('group', group)
  const suffix = params.size > 0 ? `?${params.toString()}` : ''
  return request(`/v1/dashboard/inbox${suffix}`)
}

export function createWorkInbox(input: { text: string; source_kind?: string; source_ref?: string; source_title?: string; group_key?: string }): Promise<{ item: InboxItem }> {
  return request('/v1/dashboard/inbox', { method: 'POST', body: JSON.stringify(input) })
}

/** A participant the user confirmed on accept (redesign §4.4): the chip
 *  row sends back the proposed names the user kept; `role` overrides the
 *  proposed one. The body only gates what the proposal offers. */
export interface AcceptParticipant {
  user_id: string
  role?: string
}

export function acceptWorkInbox(id: string, task?: WorkTaskPatch, participants?: AcceptParticipant[]): Promise<{ item: InboxItem; task: WorkTask }> {
  return request(`/v1/dashboard/inbox/${encodeURIComponent(id)}/accept`, {
    method: 'POST',
    body: JSON.stringify({ task: task ?? {}, ...(participants && participants.length > 0 ? { participants } : {}) }),
  })
}

export function rejectWorkInbox(id: string, reason?: string): Promise<{ item: InboxItem }> {
  return request(`/v1/dashboard/inbox/${encodeURIComponent(id)}/reject`, { method: 'POST', body: JSON.stringify({ reason: reason ?? '' }) })
}

export function deferWorkInbox(id: string, until?: string): Promise<{ item: InboxItem }> {
  return request(`/v1/dashboard/inbox/${encodeURIComponent(id)}/defer`, { method: 'POST', body: JSON.stringify({ until: until ?? '' }) })
}

export function mergeWorkInbox(id: string, taskID: string): Promise<{ item: InboxItem; task: WorkTask }> {
  return request(`/v1/dashboard/inbox/${encodeURIComponent(id)}/merge`, { method: 'POST', body: JSON.stringify({ task_id: taskID }) })
}

export function clarifyWorkInbox(id: string, answer: string): Promise<{ item: InboxItem }> {
  return request(`/v1/dashboard/inbox/${encodeURIComponent(id)}/clarify`, { method: 'POST', body: JSON.stringify({ answer }) })
}

/** Re-run the async parse of a failed item. NOTE: the frozen contract lists no
 *  retry endpoint (only accept/reject/defer/merge/clarify) — the «Повторить»
 *  affordance of §12 needs one, so this posts to the conventional
 *  /inbox/{id}/retry; swap it if the kernel folds retry into clarify. */
export function retryWorkInbox(id: string): Promise<{ item: InboxItem }> {
  return request(`/v1/dashboard/inbox/${encodeURIComponent(id)}/retry`, { method: 'POST' })
}

// ---- «Мой день» (focus / plan / load / expectations) ----

// `tz` — the display IANA zone of «Мой день»: the backend scopes the day
// (bounds, the 09:00–18:00 window, day membership) to it; empty means UTC.
export function workday(date?: string, span?: 'day', tz?: string): Promise<Workday>
export function workday(date: string | undefined, span: 'week', tz?: string): Promise<WorkdayWeek>
export function workday(date?: string, span: 'day' | 'week' = 'day', tz?: string): Promise<Workday | WorkdayWeek> {
  const params = new URLSearchParams()
  if (date) params.set('date', date)
  if (span !== 'day') params.set('span', span)
  if (tz) params.set('tz', tz)
  const suffix = params.size > 0 ? `?${params.toString()}` : ''
  return request(`/v1/dashboard/workday${suffix}`)
}

/** Ежедневный обзор (§7.3): deterministic digest + optional model narrative. */
export function workdayReview(date: string, tz?: string): Promise<ReviewDigest> {
  const suffix = tz ? `&tz=${encodeURIComponent(tz)}` : ''
  return request(`/v1/dashboard/workday/review?date=${encodeURIComponent(date)}${suffix}`)
}

export function workdayReplan(date: string, tz?: string): Promise<{ proposals: ReplanProposal[] }> {
  return request('/v1/dashboard/workday/replan', { method: 'POST', body: JSON.stringify({ date, tz }) })
}

export function workdayReplanApply(proposals: ReplanProposal[]): Promise<{ updated: WorkTask[] }> {
  return request('/v1/dashboard/workday/replan/apply', { method: 'POST', body: JSON.stringify({ proposals }) })
}

// ---- Tags catalog (§7.1) — merged with workspaceApi.artifactTags() in the UI ----

export function workTaskTags(): Promise<{ tags: WorkTag[] }> {
  return request('/v1/dashboard/tasks/tags')
}

// ---- Time blocks (§7.2) — work_task_block CRUD ----

export function workTaskBlocks(taskID: string): Promise<{ blocks: WorkTaskBlock[] }> {
  return request(`/v1/dashboard/tasks/${encodeURIComponent(taskID)}/blocks`)
}

export function createWorkTaskBlock(taskID: string, input: WorkTaskBlockInput): Promise<{ block: WorkTaskBlock }> {
  return request(`/v1/dashboard/tasks/${encodeURIComponent(taskID)}/blocks`, { method: 'POST', body: JSON.stringify(input) })
}

export function updateWorkTaskBlock(blockID: string, patch: Partial<WorkTaskBlockInput>): Promise<{ block: WorkTaskBlock }> {
  return request(`/v1/dashboard/blocks/${encodeURIComponent(blockID)}`, { method: 'PATCH', body: JSON.stringify(patch) })
}

export function deleteWorkTaskBlock(blockID: string): Promise<{ deleted: boolean }> {
  return request(`/v1/dashboard/blocks/${encodeURIComponent(blockID)}`, { method: 'DELETE' })
}

// ---- Delegation (§7.4) ----

/** Передача человеку: the recipient gets a delegation_offer inbox item, the
 *  task goes waiting with the expectation filled. */
export function delegateHuman(taskID: string, input: DelegateHumanInput): Promise<{ item: InboxItem; task: WorkTask }> {
  return request(`/v1/dashboard/tasks/${encodeURIComponent(taskID)}/delegate-human`, { method: 'POST', body: JSON.stringify(input) })
}

/** Делегирование агенту: creates the workspace_task execution shell only —
 *  the run is started via the existing workspaceApi.startRun call. */
export function delegateAgent(taskID: string, input: DelegateAgentInput): Promise<DelegateAgentResult> {
  return request(`/v1/dashboard/tasks/${encodeURIComponent(taskID)}/delegate-agent`, { method: 'POST', body: JSON.stringify(input) })
}

/** Supervisor participant suggestions; applied via addWorkTaskParticipant. */
export function suggestParticipants(taskID: string): Promise<{ proposal: { participants: ProposalParticipant[] } }> {
  return request(`/v1/dashboard/tasks/${encodeURIComponent(taskID)}/suggest-participants`, { method: 'POST' })
}

// ---- Notifications (§7.5) — derived feed for the last 7 days ----

export function workNotifications(): Promise<{ notifications: WorkNotification[] }> {
  return request('/v1/dashboard/notifications')
}

// ---- Calendar connections (§8.3) — workspace_calendar CRUD + test + sync ----

export type CalendarProvider = 'caldav' | 'ews' | 'ics'
export type CalendarAuthKind = 'basic' | 'ntlm' | 'oauth2'

/** A calendar connection (§8.3 GET /v1/dashboard/calendars row). Credentials
 *  are write-only — the server never serializes them back; `has_password`
 *  reports the stored secret's presence instead. */
export interface WorkspaceCalendar {
  id: string
  name: string
  provider: CalendarProvider | string
  url: string
  username?: string
  auth_kind: CalendarAuthKind | string
  oauth_tenant?: string
  oauth_client_id?: string
  timezone: string
  enabled: boolean
  sync_interval_minutes: number
  last_sync_at?: string | null
  last_sync_error?: string | null
  has_password: boolean
}

/** POST /v1/dashboard/calendars body (also the optional {id}/test body); the
 *  PATCH variant is partial. `password` is write-only (§8.3): omitted =
 *  unchanged, "" = clear, non-empty = replace. */
export interface WorkspaceCalendarInput {
  name: string
  provider: CalendarProvider | string
  url: string
  username?: string
  password?: string
  auth_kind?: CalendarAuthKind | string
  oauth_tenant?: string
  oauth_client_id?: string
  timezone?: string
  enabled?: boolean
  sync_interval_minutes?: number
}

/** POST /v1/dashboard/calendars/{id}/test — connection check over a small
 *  window without saving. */
export interface CalendarTestResult {
  ok: boolean
  message: string
  sample: number
}

export function workCalendars(): Promise<{ calendars: WorkspaceCalendar[] }> {
  return request('/v1/dashboard/calendars')
}

export function createWorkCalendar(input: WorkspaceCalendarInput): Promise<{ calendar: WorkspaceCalendar }> {
  return request('/v1/dashboard/calendars', { method: 'POST', body: JSON.stringify(input) })
}

/** PATCH is partial; the password follows the write-only rule (omitted =
 *  unchanged, "" = clear, non-empty = replace). */
export function updateWorkCalendar(id: string, patch: Partial<WorkspaceCalendarInput>): Promise<{ calendar: WorkspaceCalendar }> {
  return request(`/v1/dashboard/calendars/${encodeURIComponent(id)}`, { method: 'PATCH', body: JSON.stringify(patch) })
}

export function deleteWorkCalendar(id: string): Promise<{ deleted: boolean }> {
  return request(`/v1/dashboard/calendars/${encodeURIComponent(id)}`, { method: 'DELETE' })
}

/** The `{id}` sentinel for a pre-save «Проверить подключение»: the frozen
 *  contract has no id-less test route and its "optional body = same fields as
 *  POST" clause makes the body the source of truth, so an unsaved connection
 *  is tested under this id with the full draft as the body. */
export const CALENDAR_PRE_SAVE_ID = 'new'

/** POST /v1/dashboard/calendars/{id}/test — with a body it checks the supplied
 *  fields without saving (pre-save testing), without one the stored config. */
export function testWorkCalendar(id: string, input?: Partial<WorkspaceCalendarInput>): Promise<CalendarTestResult> {
  return request(`/v1/dashboard/calendars/${encodeURIComponent(id)}/test`, {
    method: 'POST',
    ...(input ? { body: JSON.stringify(input) } : {}),
  })
}

/** POST /v1/dashboard/calendars/{id}/sync — «Синхронизировать сейчас» (§8.3):
 *  returns the refreshed row (last_sync_at / last_sync_error). */
export function syncWorkCalendar(id: string): Promise<{ calendar: WorkspaceCalendar }> {
  return request(`/v1/dashboard/calendars/${encodeURIComponent(id)}/sync`, { method: 'POST' })
}

// Federation login surface (docs/auth-federation.md §8-§9): which buttons the
// login screen may offer. Fetched without credentials — before any exist.
export interface AuthMethods {
  sso: { enabled: boolean; display_name: string }
  local: boolean
}

export function authMethods(): Promise<AuthMethods> {
  return request('/v1/auth/methods')
}

// Best-effort server-side session drop (204, no body): a stale cookie is
// cleared either way, so failures are irrelevant for the client flow.
export function authLogout(): Promise<void> {
  return fetch(`${KERNEL_API}/v1/auth/logout`, { method: 'POST' }).then(() => undefined)
}

// A signed-in user changes their own local password. The server re-checks
// the current one when the account has a password (an SSO account without
// one sets its first), enforces the same 8-character bar the admin path
// uses, and keeps the bearer token alive — the session survives the change.
export function changePassword(currentPassword: string, newPassword: string): Promise<{ ok: boolean }> {
  return request('/v1/auth/password', {
    method: 'POST',
    body: JSON.stringify({ current_password: currentPassword, new_password: newPassword }),
  })
}

// First-run bootstrap status (docs/ROADMAP.md — onboarding): tells the wizard
// which pieces (admin user, provider, sandbox image) are still missing.
// INTAKE_PROJECT_ID mirrors the kernel-side system project (cmd/agent-kernel
// intake.go): it exists on every install, so UI "is this a fresh install"
// checks must ignore it.
export const INTAKE_PROJECT_ID = 'intake'

export interface SetupStatus {
  needs_setup: boolean
  auth_enabled: boolean
  master_key_configured: boolean
  model_configured: boolean
  sandbox: {
    configured: boolean
    image: string
    available: boolean
    /** KERNEL_SANDBOX_IMAGE pinned by the operator's env: the build step
     *  refuses to override it, so the wizard offers skip instead. */
    pinned_by_env?: boolean
  }
}

export function setupStatus(): Promise<SetupStatus> {
  return request('/v1/setup/status')
}

/** Live progress of the running (or last) sandbox build: phases pull →
 *  build → export, the dockerfile step counter and the build log tail. */
export interface SandboxBuildStatus {
  running?: boolean
  done?: boolean
  failed?: boolean
  error?: string
  image?: string
  phase?: 'pull' | 'build' | 'export' | string
  step?: number
  total?: number
  last_line?: string
  elapsed_ms?: number
  started_at?: string
}

export function buildSandbox(): Promise<{ started: boolean }> {
  return request('/v1/setup/sandbox/build', { method: 'POST' })
}

export function buildSandboxStatus(): Promise<SandboxBuildStatus> {
  return request('/v1/setup/sandbox/build/status')
}

/** Manual embeddings retry (docs/onboarding-readiness): the readiness banner's
 *  «Retry load» button. Skips the automatic backoff wait — safe to press when
 *  the model is already ready or loading (202 with the current status). */
export function retryEmbeddings(): Promise<{ started: boolean; status: { model: string; ready: boolean; error?: string } }> {
  return request('/v1/setup/embeddings/retry', { method: 'POST' })
}

// Password login: exchanges name-or-email + password for the user's bearer
// token, which then lives in localStorage exactly like a pasted token.
export function login(login: string, password: string): Promise<LoginResponse> {
  return request('/v1/auth/login', { method: 'POST', body: JSON.stringify({ login, password }) })
}

export function reconcile(body: ReconcileRequest): Promise<ReconcileReceipt> {
  return request('/v1/agent/operations/reconcile', { method: 'POST', body: JSON.stringify(body) })
}

// Run cost is aggregated by the kernel from model.completed events
// (docs: cost accounting); cached prompt tokens are billed at half price.
export interface RunCost {
  run_id: string
  project: string
  total_cost_usd: number
  total_prompt_tokens: number
  total_cached_tokens?: number
  total_completion_tokens: number
  call_count: number
}

export function runCost(project: string, runID: string): Promise<RunCost> {
  return request(`/v1/agent/cost/run?project=${encodeURIComponent(project)}&run=${encodeURIComponent(runID)}`)
}

/** GET /v1/workspace/runs/{runID}: the run's own row merged with its live
 *  workflow state (kernel resolveRunState). The runs list uses it as the
 *  fallback source for a delegation parent whose journal events are all gone
 *  — the row carries the honest status, agent and start time of the PARENT,
 *  so the group row is the parent's own data, never derived from children.
 *  404 (no row at all) surfaces through the thrown «404 …» error message. */
export interface KernelRunState {
  id: string
  run_id?: string
  task_id?: string
  project_id?: string
  agent_id?: string
  agent_version?: number
  status?: string
  model?: string
  turns?: number
  created_at?: string
  updated_at?: string
}

export function runState(runID: string): Promise<KernelRunState> {
  return request(`/v1/workspace/runs/${encodeURIComponent(runID)}`)
}

// Task budget spans every run of the task — conversation follow-ups and the
// full delegation tree — with summed time/tokens/cost (docs: long tasks that
// cross runs and agents must total their spend at the end).
export interface TaskRunBreakdown {
  run_id: string
  parent_run_id?: string
  agent_id?: string
  status: string
  started_at: string
  ended_at?: string
  duration_ms: number
  model_calls: number
  prompt_tokens: number
  cached_tokens?: number
  completion_tokens: number
  total_tokens: number
  cost_usd: number
}

export interface TaskAgentRollup {
  agent_id: string
  runs: number
  model_calls: number
  active_ms: number
  prompt_tokens: number
  cached_tokens?: number
  completion_tokens: number
  total_tokens: number
  cost_usd: number
}

export interface TaskCost {
  project: string
  task_id: string
  run_count: number
  model_calls: number
  first_started_at?: string
  last_ended_at?: string
  elapsed_ms: number
  active_ms: number
  total_prompt_tokens: number
  total_cached_tokens?: number
  total_completion_tokens: number
  total_tokens: number
  total_cost_usd: number
  approvals: ApprovalStats
  human?: HumanStats
  runs: TaskRunBreakdown[]
  agents: TaskAgentRollup[]
}

export function taskCost(project: string, taskID: string): Promise<TaskCost> {
  return request(`/v1/agent/cost/task?project=${encodeURIComponent(project)}&task=${encodeURIComponent(taskID)}`)
}

/** Effort profile per agent definition version: tokens and turns averaged
 * over the version's completed runs (docs/agent-quality-loop.md, effort
 * signal) — «стало ли дороже» рядом с pass-rate регрессией. */
export interface VersionEffort {
  agent_version: number
  runs: number
  total_tokens: number
  avg_tokens: number
  avg_turns: number
  total_cost_usd?: number
}

export function versionEffort(project: string): Promise<{ versions: VersionEffort[]; count: number }> {
  return request(`/v1/agent/cost/versions?project=${encodeURIComponent(project)}`)
}

// Human-approval budget of a scope: decisions asked of people, how they
// resolved and how long the work waited on them.
export interface ApprovalStats {
  requested: number
  granted: number
  rejected: number
  timed_out: number
  auto_granted?: number
  pending?: number
  wait_ms: number
  max_wait_ms?: number
}

// Persistent human-factor rollup of a scope (docs/supervisor-model.md §5):
// HAB — estimated attention (decisions, answers, reading conclusions);
// HWT — wall-clock wait on humans; flow efficiency — the attention share.
export interface HumanStats {
  decisions: number
  answers: number
  hab_seconds: number
  hwt_seconds: number
  flow_efficiency: number
}

// One explicitly registered saga (docs/sagas.md): a long-running effort
// uniting one or more tasks — each with its runs, agents and delegation
// stages — with summed time/tokens/cost.
export interface SagaRollup {
  saga_id: string
  title?: string
  goal?: string
  merged_into?: string
  task_ids: string[]
  root_run_id?: string
  registered_by_run?: string
  registered_at?: string
  run_count: number
  running: number
  model_calls: number
  agent_count: number
  first_started_at?: string
  last_ended_at?: string
  elapsed_ms: number
  active_ms: number
  total_prompt_tokens: number
  total_cached_tokens?: number
  total_completion_tokens: number
  total_tokens: number
  total_cost_usd: number
  approvals: ApprovalStats
  human?: HumanStats
}

// One task inside a project: totals across every run it spans (follow-ups +
// delegation tree) and the saga it is bound to, if any.
export interface TaskRollup {
  task_id: string
  saga_id?: string
  title?: string
  root_run_id?: string
  run_count: number
  running: number
  model_calls: number
  agent_count: number
  first_started_at?: string
  last_ended_at?: string
  elapsed_ms: number
  active_ms: number
  total_prompt_tokens: number
  total_cached_tokens?: number
  total_completion_tokens: number
  total_tokens: number
  total_cost_usd: number
  approvals: ApprovalStats
  human?: HumanStats
}

// Project rollup: totals across every task plus a row per saga and per task
// (unbound tasks carry no saga_id).
export interface ProjectBudget {
  project: string
  saga_count: number
  task_count: number
  run_count: number
  model_calls: number
  first_started_at?: string
  last_ended_at?: string
  elapsed_ms: number
  active_ms: number
  total_prompt_tokens: number
  total_cached_tokens?: number
  total_completion_tokens: number
  total_tokens: number
  total_cost_usd: number
  approvals: ApprovalStats
  human?: HumanStats
  sagas: SagaRollup[]
  tasks: TaskRollup[]
}

export function projectBudget(project: string, opts?: { refresh?: '1' }): Promise<ProjectBudget> {
  return request(`/v1/agent/cost/project-budget?project=${encodeURIComponent(project)}${opts?.refresh ? '&refresh=1' : ''}`)
}

// ── Manual saga management (docs/sagas.md §8) ──────────────────────────────────

/** One live saga as the task editor's suggester sees it (GET /v1/workspace/sagas). */
export interface WorkSaga {
  saga_id: string
  title: string
  goal?: string
}

/** Live sagas of a project (reader access) — the same fold the agent's
 *  saga_list tool renders. Feeds the saga suggester in the task editor. */
export function listSagas(project: string): Promise<{ sagas: WorkSaga[]; project: string }> {
  return request(`/v1/workspace/sagas?project=${encodeURIComponent(project)}`)
}
// Event-sourced on the server: these calls only emit journal events, the
// projection (rename/merge/detach replay) happens on read.

export function sagaCreate(project: string, body: { title: string; goal?: string; task_id?: string }): Promise<{ saga_id: string; status: string }> {
  return request(`/v1/workspace/sagas?project=${encodeURIComponent(project)}`, { method: 'POST', body: JSON.stringify(body) })
}

export function sagaRename(project: string, sagaID: string, body: { title?: string; goal?: string }): Promise<{ status: string }> {
  return request(`/v1/workspace/sagas/${encodeURIComponent(sagaID)}/rename?project=${encodeURIComponent(project)}`, { method: 'POST', body: JSON.stringify(body) })
}

export function sagaMerge(project: string, targetSagaID: string, sourceSagaIDs: string[]): Promise<{ status: string }> {
  return request(`/v1/workspace/sagas/${encodeURIComponent(targetSagaID)}/merge?project=${encodeURIComponent(project)}`, { method: 'POST', body: JSON.stringify({ source_saga_ids: sourceSagaIDs }) })
}

export function sagaDelete(project: string, sagaID: string): Promise<{ status: string }> {
  return request(`/v1/workspace/sagas/${encodeURIComponent(sagaID)}/delete?project=${encodeURIComponent(project)}`, { method: 'POST', body: JSON.stringify({}) })
}

export function taskSagaBind(project: string, taskID: string, sagaID: string): Promise<{ status: string }> {
  return request(`/v1/workspace/tasks/${encodeURIComponent(taskID)}/saga?project=${encodeURIComponent(project)}`, { method: 'POST', body: JSON.stringify({ saga_id: sagaID }) })
}

export interface SagaCuratePlan {
  assignments: Array<{ task_id: string; saga_id: string }>
  new_sagas: Array<{ title: string; goal?: string; task_ids: string[] }>
  merges: Array<{ into: string; sources: string[] }>
  notes?: string
}

export interface SagaCurateReport {
  applied: boolean
  assignments: number
  new_sagas: string[]
  merges: number
}

/** The supervisor judge walks the recent tasks and re-points them at the
 *  right sagas. Dry-run by default: apply=true emits the re-binding. */
export function sagasCurate(project: string, opts: { days?: number; apply?: boolean }): Promise<{ plan: SagaCuratePlan; report: SagaCurateReport; note?: string }> {
  return request(`/v1/workspace/projects/${encodeURIComponent(project)}/sagas/curate`, { method: 'POST', body: JSON.stringify({ days: opts.days ?? 14, apply: !!opts.apply }) })
}

// ── System dashboard (docs/system-dashboard.md §3.2–§3.3) ─────────────────────

export interface OverviewProjectRow {
  project: string
  org_units?: string[]
  runs_started: number
  runs_running: number
  runs_failed: number
  model_calls: number
  total_tokens: number
  total_cost_usd: number
  pending_approvals: number
  last_activity_at?: string
}

export interface ProjectsOverview {
  window: string
  generated_at: string
  projects: OverviewProjectRow[]
}

export function projectsOverview(window?: string): Promise<ProjectsOverview> {
  const suffix = window && window.trim() ? `?window=${encodeURIComponent(window.trim())}` : ''
  return request(`/v1/agent/cost/projects-overview${suffix}`)
}

// ── Storage inventory & host health (docs/sandbox-storage.md §5) ──────────

export interface StorageTopPath {
  path: string
  bytes: number
}

/** One run's disposable scratch tree (`<sandbox-root>/scratch/<project>/<run>/`),
 *  listed by bytes desc. */
export interface StorageScratchRun {
  run: string
  bytes: number
  files: number
  mod_at?: string
}

export interface StorageProjectRow {
  project: string
  workspace_bytes: number
  workspace_files: number
  cache_bytes: number
  scratch_bytes: number
  scratch_files: number
  scratch_runs: StorageScratchRun[]
  /** Per-area honesty flags. A zero byte count is ambiguous on its own — it can
   *  mean «empty», «the walk ran out of budget» or «the directory could not be
   *  read» — and the page used to render all three as «пусто». Older kernels
   *  omit these fields; the page then falls back to the snapshot-level
   *  `truncated` flag to decide whether a zero can be trusted. */
  workspace_truncated?: boolean
  cache_truncated?: boolean
  scratch_truncated?: boolean
  scratch_unreadable?: boolean
  quota_bytes: number
  quota_used: number
  top_paths: StorageTopPath[]
  last_activity_at?: string
}

export interface StorageSnapshot {
  generated_at: string
  root: string
  disk: { total_bytes: number; free_bytes: number }
  truncated: boolean
  projects: StorageProjectRow[]
}

export function storageOverview(): Promise<StorageSnapshot> {
  return request('/v1/workspace/storage')
}

// File-level browser over one project's persistent areas (workspace/cache).
export interface StorageFileEntry {
  name: string
  path: string
  dir: boolean
  bytes: number
  mod_at?: string
  entries?: number
}

export interface StorageFileEntry {
  name: string
  path: string
  dir: boolean
  bytes: number
  mod_at?: string
  entries?: number
}

// NOTE the /file suffix — without it the request lands on the tree endpoint
// and a JSON document gets rendered instead of the file content.
function storageFileQuery(project: string, area: string, path: string): string {
  return `/v1/workspace/storage/projects/${encodeURIComponent(project)}/file` +
    `?area=${encodeURIComponent(area)}&path=${encodeURIComponent(path)}`
}

export function storageListDir(project: string, area: 'workspace' | 'cache', path: string): Promise<{ entries: StorageFileEntry[] }> {
  return request(`/v1/workspace/storage/projects/${encodeURIComponent(project)}/dir?area=${encodeURIComponent(area)}&path=${encodeURIComponent(path)}`)
}

/** Raw file content for inline preview (text) and object URLs (images). */
export async function storageFileContent(project: string, area: 'workspace' | 'cache', path: string): Promise<Response> {
  const response = await fetch(`${KERNEL_API}${storageFileQuery(project, area, path)}`, { headers: authHeaders() })
  if (!response.ok) throw new Error(`HTTP ${response.status}`)
  return response
}

/** Direct content URL is not usable for <img>/<a> with header auth — callers
 *  fetch via storageFileContent and object URLs; download goes through
 *  storageDownloadFile so auth headers ride along. */
export function storageFileURL(project: string, area: 'workspace' | 'cache', path: string, download = false): string {
  return `${KERNEL_API}${storageFileQuery(project, area, path)}${download ? '&download=1' : ''}`
}

/** Download via fetch so auth headers ride along, then hand the blob to the
 *  browser's save dialog. */
export async function storageDownloadFile(project: string, area: 'workspace' | 'cache', path: string): Promise<void> {
  const response = await storageFileContent(project, area, path)
  const blob = await response.blob()
  const url = URL.createObjectURL(blob)
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = path.split('/').pop() || 'file'
  anchor.click()
  URL.revokeObjectURL(url)
}

export function storageDeleteFile(project: string, area: 'workspace' | 'cache', path: string): Promise<{ deleted: string }> {
  return request(storageFileQuery(project, area, path), { method: 'DELETE' })
}

/** A persisted original of one vision block produced by a run's tools — the
 *  `images` array on tool.completed events. The agent may have received only
 *  a text inspection (describe-only mode); this is the original the human
 *  trace renders. Name is run-relative metadata, never a path. */
export interface TraceImageRef {
  name: string
  mime_type?: string
  width?: number
  height?: number
  bytes?: number
}

/** Fetch one persisted trace image (header auth → object URL, same pattern as
 *  storageFileContent: a bare URL cannot carry the bearer token). */
export async function runTraceImage(project: string, runID: string, name: string): Promise<Response> {
  const response = await fetch(
    `${KERNEL_API}/v1/agent/runs/${encodeURIComponent(runID)}/trace-images/${encodeURIComponent(name)}?project=${encodeURIComponent(project)}`,
    { headers: authHeaders() },
  )
  if (!response.ok) throw new Error(`HTTP ${response.status}`)
  return response
}

// ── Browser handoff (docs/interactive-HITL.md §9): the human's window into
// the agent's tab while a browser_help question is open ─────────────────────

/** One live snapshot of the run's browser tab: where the page is and its
 *  current pixels (data URL — the panel polls this ~1s while open). */
export interface BrowserLiveSnapshot {
  project: string
  run_id: string
  url: string
  title: string
  /** CSS viewport size — displayed clicks are scaled by it onto page coords. */
  css_width: number
  css_height: number
  image: string
}

export function browserLiveView(project: string, runID: string): Promise<BrowserLiveSnapshot> {
  return request(`/v1/agent/runs/${encodeURIComponent(runID)}/browser/live?project=${encodeURIComponent(project)}`)
}

/** One human input event forwarded into the agent's tab over CDP. Typed
 *  text may be a password — it goes straight into the page and is never
 *  journaled or echoed anywhere. fill_field/click_element address the nth
 *  visible form control of the page (the fields mode — works even when the
 *  page renders unstyled). */
export interface BrowserLiveInput {
  type: 'click' | 'text' | 'key' | 'scroll' | 'fill_field' | 'click_element'
  x?: number
  y?: number
  text?: string
  key?: string
  delta_y?: number
  index?: number
}

export function browserLiveInput(project: string, runID: string, input: BrowserLiveInput): Promise<{ ok: boolean }> {
  return request(`/v1/agent/runs/${encodeURIComponent(runID)}/browser/input?project=${encodeURIComponent(project)}`, {
    method: 'POST',
    body: JSON.stringify(input),
  })
}

/** One visible form control of the agent's tab (fields mode): a field to
 *  fill or a button to press, addressed by its index in the listing. */
export interface BrowserFormField {
  index: number
  kind: 'input' | 'textarea' | 'select' | 'button'
  input_type?: string
  name?: string
  label?: string
  placeholder?: string
  value?: string
}

export interface BrowserFormListing {
  project: string
  run_id: string
  url: string
  title: string
  fields: BrowserFormField[]
  buttons: BrowserFormField[]
}

/** Enumerate the tab's visible form controls — the escape hatch for pages
 *  that render unstyled: fill fields and press buttons from a labeled list. */
export function browserLiveFields(project: string, runID: string): Promise<BrowserFormListing> {
  return request(`/v1/agent/runs/${encodeURIComponent(runID)}/browser/fields?project=${encodeURIComponent(project)}`)
}

export async function storageUploadFile(project: string, area: 'workspace' | 'cache', path: string, data: Blob | ArrayBuffer, overwrite = false): Promise<{ path: string }> {
  const response = await fetch(`${KERNEL_API}/v1/workspace/storage/projects/${encodeURIComponent(project)}/files?area=${encodeURIComponent(area)}&path=${encodeURIComponent(path)}${overwrite ? '&overwrite=1' : ''}`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/octet-stream', ...authHeaders() },
    body: data,
  })
  if (!response.ok) throw new Error(`HTTP ${response.status}: ${await response.text().catch(() => response.statusText)}`)
  return response.json()
}

/** Download one folder (or a whole area with an empty path) as a .tar.gz —
 *  the same fetch→blob→anchor flow as storageDownloadFile, streamed by the
 *  kernel so multi-GB trees never materialize on the kernel host. */
export async function storageDownloadArchive(project: string, area: 'workspace' | 'cache', path: string): Promise<void> {
  const query = `/v1/workspace/storage/projects/${encodeURIComponent(project)}/files/archive?area=${encodeURIComponent(area)}&path=${encodeURIComponent(path)}`
  const response = await fetch(`${KERNEL_API}${query}`, { headers: authHeaders() })
  if (!response.ok) throw new Error(`HTTP ${response.status}: ${await response.text().catch(() => response.statusText)}`)
  const blob = await response.blob()
  const url = URL.createObjectURL(blob)
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = `${path ? path.split('/').pop() : `${project}-${area}`}.tar.gz`
  anchor.click()
  URL.revokeObjectURL(url)
}

/** Upload a .tar.gz (or plain .tar) and have the kernel extract it into ?path=.
 *  Existing files are overwritten — archive semantics. */
export async function storageUploadArchive(project: string, area: 'workspace' | 'cache', path: string, data: Blob): Promise<{ path: string; files: number; dirs: number; skipped: number; bytes: number }> {
  const response = await fetch(`${KERNEL_API}/v1/workspace/storage/projects/${encodeURIComponent(project)}/files/archive?area=${encodeURIComponent(area)}&path=${encodeURIComponent(path)}`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/gzip', ...authHeaders() },
    body: data,
  })
  if (!response.ok) throw new Error(`HTTP ${response.status}: ${await response.text().catch(() => response.statusText)}`)
  return response.json()
}

// ── Storage search / sweep / policies / project tree (stage 1–3) ──────────

/** One flat-search hit; `path` is relative to the area root. */
export interface StorageSearchHit {
  path: string
  area: 'workspace' | 'cache'
  bytes: number
  mod_at: string
  dir: boolean
}

export interface StorageSearchResponse {
  results: StorageSearchHit[]
  truncated: boolean
  elapsed_ms: number
}

/** Case-insensitive substring search (≥2 chars) over names and paths. */
export function storageSearch(project: string, query: string, opts?: { area?: 'workspace' | 'cache'; sort?: 'recent' | 'size' | 'name'; limit?: number }): Promise<StorageSearchResponse> {
  const params = new URLSearchParams({ q: query })
  if (opts?.area) params.set('area', opts.area)
  if (opts?.sort) params.set('sort', opts.sort)
  if (opts?.limit) params.set('limit', String(opts.limit))
  return request(`/v1/workspace/storage/projects/${encodeURIComponent(project)}/search?${params.toString()}`)
}

/** One recorded mutation of a file (file.changed journal event). */
export interface StorageFileChange {
  occurred_at: string
  run: string
  op: 'write' | 'edit' | 'upload' | 'delete' | string
  bytes: number
  operation?: string
}

/** Change history of one path, newest first — attribution (§7.2). */
export function storageFileHistory(project: string, area: string, path: string, limit = 20): Promise<{ changes: StorageFileChange[] }> {
  const params = new URLSearchParams({ area, path, limit: String(limit) })
  return request(`/v1/workspace/storage/projects/${encodeURIComponent(project)}/file/history?${params.toString()}`)
}

/** One path a run touched, aggregated. */
export interface StorageRunFile {
  path: string
  area: string
  changes: number
  last_op: string
  last_at: string
}

/** Every file one run touched (file.changed), newest touch first. */
export function storageRunFiles(project: string, run: string, limit = 100): Promise<{ files: StorageRunFile[] }> {
  const params = new URLSearchParams({ run, limit: String(limit) })
  return request(`/v1/workspace/storage/projects/${encodeURIComponent(project)}/file/run-files?${params.toString()}`)
}

/**
 * Child directory sizes for one level — the async companion of the listing:
 * the tree paints from the cheap dir response and fills sizes in afterwards.
 */
export function storageDirSizes(project: string, area: string, path: string): Promise<{ sizes: Array<{ path: string; bytes: number }> }> {
  const params = new URLSearchParams({ area, path })
  return request(`/v1/workspace/storage/projects/${encodeURIComponent(project)}/dir-sizes?${params.toString()}`)
}

export interface StorageSweepBody {
  dry_run: boolean
  /** cache and workspace are the browsable areas; run scratch, regenerable
   *  build output and stale agent worktrees are sweep-only targets. */
  areas: ('cache' | 'workspace' | 'scratch' | 'artifacts' | 'worktrees')[]
  older_than_hours?: number
  paths?: string[]
}

export interface StorageSweepResult {
  removed: number
  freed_bytes: number
  plan?: { path: string; bytes: number }[]
  dry_run: boolean
  /** true = удаление продолжается в фоне; removed/freed_bytes — итоги плана,
   *  фактические итоги придут событием storage.swept. */
  async?: boolean
  /** План неполный: обход дерева упёрся в бюджет — запустите очистку ещё раз. */
  truncated?: boolean
}

/** Dry-run first, then the real sweep; operator rights are enforced
 *  server-side — permission errors come back as plain HTTP errors here. */
export function storageSweep(project: string, body: StorageSweepBody): Promise<StorageSweepResult> {
  return request(`/v1/workspace/storage/projects/${encodeURIComponent(project)}/sweep`, { method: 'POST', body: JSON.stringify(body) })
}

export interface StoragePolicies {
  enabled: boolean
  cache_ttl_hours: number
  workspace_stale_hours: number
  scratch_ttl_hours: number
  /** Retention of regenerable build output inside the workspace (node_modules,
   *  bin, obj, …) — aged by the artifact directory's own newest mtime, not by
   *  the working tree around it. 0 (the default) disables it. Optional on
   *  older kernels. */
  workspace_artifact_ttl_hours?: number
  /** Retention of stale agent-created git worktrees inside the workspace
   *  (`.git`-file checkouts; clones with a `.git` directory are never
   *  touched). 0 = выкл, the default. Optional on older kernels. */
  workspace_worktree_ttl_hours?: number
  /** Retention of FINISHED temporality-sandbox-* containers (writable layers
   *  live outside the sandbox root). 0 = выкл, the default. Optional on
   *  older kernels. */
  docker_container_ttl_hours?: number
  /** `docker builder prune --keep-duration`. 0 = выкл, the default. Optional
   *  on older kernels. */
  docker_build_cache_hours?: number
  quota_bytes: number
}

export function storageGetPolicies(): Promise<StoragePolicies> {
  return request('/v1/workspace/storage/policies')
}

export function storagePutPolicies(body: StoragePolicies): Promise<StoragePolicies> {
  return request('/v1/workspace/storage/policies', { method: 'PUT', body: JSON.stringify(body) })
}

/** Node of the project drill-down tree (kernel `storage.TreeNode`): sizes,
 *  file counts, mtimes and children preloaded up to the requested depth. */
export interface StorageTreeNode {
  name: string
  path: string
  bytes: number
  files: number
  mod_at?: string
  children?: StorageTreeNode[]
}

export interface StorageProjectDetails {
  project: string
  root: string
  depth: number
  truncated: boolean
  workspace: StorageTreeNode | null
  cache: StorageTreeNode | null
  top_files: StorageTopPath[]
}

/** `GET /v1/workspace/storage/projects/{id}?depth=N` — the whole tree with
 *  sizes/mtimes plus the largest files (used by the overview panel). */
export function storageProjectDetails(project: string, depth = 4): Promise<StorageProjectDetails> {
  return request(`/v1/workspace/storage/projects/${encodeURIComponent(project)}?depth=${depth}`)
}

export interface SandboxContainerInfo {
  name: string
  image: string
  labels?: Record<string, string>
  cpu_percent: number
  mem_used_bytes: number
  mem_limit_bytes: number
  mem_percent: number
  net_in_bytes: number
  net_out_bytes: number
}

export interface SystemHealth {
  disk: { path: string; total_bytes: number; free_bytes: number }[]
  cpu: { load1: number; load5: number; cores: number }
  memory: { total_bytes: number; available_bytes: number }
  docker: { images_bytes: number; containers_running: number; available: boolean }
  sandboxes?: SandboxContainerInfo[]
  // Memory breakdown over ALL running containers (top consumers first):
  // answers «куда ушла память» when the host line dwarfs the sandbox list.
  containers?: { name: string; image?: string; used_mb: number; limit_mb?: number; percent?: number }[]
}

export function systemHealth(): Promise<SystemHealth> {
  return request('/v1/system/health')
}

// ── Docker store (docs/sandbox-storage.md §3.5) ───────────────────────────

/** One `docker system df` line: Images, Containers, Local Volumes, Build
 *  Cache — sizes plus how much of each is reclaimable. */
export interface DockerStoreRow {
  type: string
  count: number
  size_bytes: number
  reclaimable_bytes: number
}

/** One Temporality sandbox container in any state, with its writable layer
 *  (the bytes `docker rm` frees) and exit time when known. */
export interface DockerSandboxContainerInfo {
  name: string
  image: string
  state: 'running' | 'exited' | 'created' | 'paused' | 'dead' | string
  status: string
  created_at?: string
  finished_at?: string
  size_rw_bytes: number
}

export interface DockerStoreInfo {
  available: boolean
  error?: string
  rows?: DockerStoreRow[]
  containers?: DockerSandboxContainerInfo[]
  generated_at: string
}

/** Store accounting: what docker holds outside the sandbox root, and the
 *  sandbox containers whose writable layers live there. */
export function dockerStore(): Promise<DockerStoreInfo> {
  return request('/v1/system/docker')
}

export interface DockerPruneBody {
  dry_run: boolean
  /** Finished temporality-sandbox-* containers past the TTL. */
  containers: boolean
  /** `docker builder prune --keep-duration`. */
  build_cache: boolean
  /** Absent = use the retention policy value. Explicit 0 is rejected. */
  container_ttl_hours?: number
  build_cache_ttl_hours?: number
}

export interface DockerPruneResult {
  removed: number
  freed_bytes: number
  plan?: { kind: 'container' | 'build_cache' | string; name: string; bytes: number }[]
  dry_run: boolean
  /** true = удаление продолжается в фоне; итоги придут событием docker.pruned. */
  async?: boolean
}

/** Dry-run first, then the real prune; operator rights enforced server-side.
 *  The build cache row of a dry-run plan is an estimate (docker system df's
 *  reclaimable) — the real prune reports actuals in the journal. */
export function dockerPrune(body: DockerPruneBody): Promise<DockerPruneResult> {
  return request('/v1/system/docker/prune', { method: 'POST', body: JSON.stringify(body) })
}

// Tool readiness (docs/onboarding-readiness): every background feature that
// silently degrades when a piece of configuration is missing — which tools
// stop working, and what to toggle. The dashboard renders this as a checklist.
export interface ReadinessCheck {
  key: string
  configured: boolean
  used_by?: string[]
  fix?: string
  detail?: string
  /** Machine-readable repair hint (docs/onboarding-readiness): what the UI
   *  can DO about this check instead of only printing the fix text. Absent
   *  on older kernels — the banner then renders the fix text alone. */
  action?: ReadinessAction
}

export type ReadinessAction =
  | { type: 'build_sandbox' }
  | { type: 'retry_embeddings' }
  | { type: 'navigate'; path: string }
  | { type: 'recheck' }

export function readiness(): Promise<{ checks: ReadinessCheck[] }> {
  return request('/v1/setup/readiness')
}

// ── Agent evolution v2 (docs/agent-evolution.md §4–§5) ────────────────────
//
// Versions, proposals, the observation window, per-version metrics and the
// control check-cases. Gate-free by contract (§1): apply always lands and
// degradation is answered by a one-click rollback — never silently.

/** Proposal origin (§2.2): agent_propose, the "suggest an improvement"
 * button (user) or the supervisor. */
export type ProposalSource = 'agent' | 'user' | 'supervisor' | string

/** Where a proposal was born (§2.2): the run that surfaced the problem. */
export interface ProposalContext {
  run_id?: string
  project?: string
}

/** A proposal as served by the v2 API (§4): the old anatomy plus source,
 * behavioral change_summary, origin context and the version it landed in. */
export interface EvolutionProposal extends AgentProposal {
  source: ProposalSource
  change_summary: string
  context?: ProposalContext | null
  applied_version?: number
}

/** Version row as served by the v2 API (§4): snapshot metadata plus how the
 * version came to be and its observation verdict. */
export interface EvolutionVersion extends AgentVersion {
  kind: 'edit' | 'proposal' | 'rollback' | string
  baseline_version?: number
  rollback_of?: number
  change_summary?: string
  verdict?: string | null
}

/** One structural difference between two definition snapshots (§4 diff):
 * purpose, constraints, completion items and capability names. */
export interface DefinitionChange {
  field: string
  kind: 'added' | 'removed' | 'changed' | string
  value: string
  from?: string
  redacted?: boolean
}

/** Structural + compiled-prompt diff of two versions (§4). A proposal diff
 * is the same shape plus the behavioral change_summary. Prompt lines are
 * prefixed "- " / "+ " (changed lines only). */
export interface VersionDiff {
  from: number
  to: number
  definition_changes: DefinitionChange[]
  prompt_diff: string[]
  redacted?: boolean
  change_summary?: string
}

/** Draft returned by proposals/from-text (§4): a pending source=user
 * proposal; the definition is the full target definition. */
export interface ProposalDraft {
  proposal_id: number
  change_summary: string
  definition: AgentDefinition
}

/** Apply always succeeds (§1): the answer is just the new version (§4). */
export interface ApplyProposalReceipt {
  version: number
}

/** Observation window config (§2.3): the window closes when both the day
 * count and the run minimum are reached. */
export interface ObservationSettings {
  days: number
  min_runs: number
}

/** Observation window state (§5 «observation»): verdict is null/empty while
 * the window is still open. */
export interface ObservationState {
  state: 'observing' | 'closed' | string
  verdict: 'improved' | 'stable' | 'degraded' | 'insufficient' | '' | null
  days: number
  min_runs: number
  started_at?: string
  elapsed_days: number
  runs: number
}

/** Aggregated metrics of one comparison arm (§5 «current» / «baseline»). */
export interface WindowSummary {
  runs: number
  succeeded: number
  failed: number
  cancelled: number
  turn_limited: number
  verdicts: { accepted: number; corrected: number; rejected: number }
  interventions: number
  reworks: number
  tokens_avg: number
  cost_usd_avg: number
  wall_ms_avg: number
  uncertain_ops_avg: number
  incidents: number
}

/** One row of the «сейчас / база / Δ» table (§5 «delta»). `signal` is the
 * §5 "signal"/"noise" marker; the rollup may also send a plain bool —
 * isSignalMark() in agentEvolution.ts folds both. */
export interface MetricDelta {
  metric: string
  current: number
  baseline: number
  delta: number
  signal: 'signal' | 'noise' | boolean
}

/** Daily rollup row (§5 «daily»). */
export interface MetricsDay {
  day: string
  runs: number
  succeeded?: number
  [key: string]: unknown
}

/** GET versions/{v}/metrics payload (§5). */
export interface VersionMetrics {
  observation: ObservationState
  current: WindowSummary
  baseline: WindowSummary | null
  delta: MetricDelta[]
  daily: MetricsDay[]
}

/** Control check-case (§2.4): a task input plus answer pattern checks. */
export interface CheckCase {
  id: number
  agent_id: string
  input: string
  must_contain: string[]
  must_not_contain: string[]
  from_run_id?: string
  created_by?: string
  created_at?: string
}

/** Synchronous smoke run of the control cases (§4): an informational signal,
 * never a condition of applying. */
export interface CheckRunResult {
  passed: number
  failed: number
  results: { input: string; pass: boolean; detail?: string }[]
}

const agentPath = (agentID: string) => `/v1/workspace/agents/${encodeURIComponent(agentID)}`

// Versions (§4)
export function listEvolutionVersions(agentID: string): Promise<{ versions: EvolutionVersion[] }> {
  return request(`${agentPath(agentID)}/versions`)
}

export function evolutionVersionDiff(agentID: string, from: number, to: number): Promise<VersionDiff> {
  return request(`${agentPath(agentID)}/versions/diff?from=${from}&to=${to}`)
}

/** Rollback creates a NEW version with the old content (§1): history is
 * append-only and the rollback itself is revertible. */
export function rollbackEvolutionVersion(agentID: string, version: number): Promise<Agent> {
  return request(`${agentPath(agentID)}/versions/${version}/rollback`, { method: 'POST' })
}

// Proposals (§2.2)
export function listEvolutionProposals(agentID: string): Promise<{ proposals: EvolutionProposal[] }> {
  return request(`${agentPath(agentID)}/proposals`)
}

export function createEvolutionProposal(agentID: string, data: {
  problem: string
  change: string
  effect?: string
  description?: string
  definition?: { constraints?: string[]; completion?: string[] }
  evidence?: string[]
  source?: ProposalSource
  context?: ProposalContext
}): Promise<EvolutionProposal> {
  return request(`${agentPath(agentID)}/proposals`, { method: 'POST', body: JSON.stringify(data) })
}

/** Free-text problem → LLM draft proposal (§4): lands as pending source=user.
 * May take a while — the caller shows a generating state. */
export function proposalFromText(agentID: string, data: { problem: string; context?: ProposalContext }): Promise<ProposalDraft> {
  return request(`${agentPath(agentID)}/proposals/from-text`, { method: 'POST', body: JSON.stringify(data) })
}

/** One concrete problem the supervisor saw in a run's trace, with the
 * hypothesis about why the agent did it and where in the trace to look. */
export interface RunReviewFinding {
  title: string
  what: string
  where: string
  likely_cause: string
  severity: 'high' | 'medium' | 'low' | string
  fix: string
  evidence?: string[]
}

/** Proposed definition change for the agent (same contract as agent_propose:
 * constraints and completion as full replacement lists; empty = no change). */
export interface RunReviewAgentChange {
  problem: string
  change: string
  effect: string
  change_summary: string
  constraints: string[]
  completion: string[]
}

/** Proposed new SKILL.md body for a skill the run's agent was bound to. */
export interface RunReviewSkillChange {
  skill_id: string
  observed_problem: string
  proposed_change: string
  expected_effect: string
  markdown: string
}

/** The supervisor's review of one run (docs/agent-evolution.md §6.3,
 * «Изучить и предложить улучшения»): what to fix in the agent, in a bound
 * skill, and what no definition can fix. Report only — saving goes through
 * the regular proposal / skill-version endpoints. */
export interface RunReview {
  run_id: string
  agent_id: string
  outcome: string
  summary: string
  agent: RunReviewAgentChange
  skills: RunReviewSkillChange[]
  findings: RunReviewFinding[]
}

/** Supervisor reads the run's trace and reports improvements. `focus` is the
 * optional human note the judge prioritises. Slow (one long model call). */
export function reviewRun(agentID: string, data: { run_id: string; focus?: string }): Promise<RunReview> {
  return request(`${agentPath(agentID)}/proposals/from-run`, { method: 'POST', body: JSON.stringify(data) })
}

export function evolutionProposalDiff(agentID: string, proposalID: number): Promise<VersionDiff> {
  return request(`${agentPath(agentID)}/proposals/${proposalID}/diff`)
}

/** Gate-free apply (§1): always succeeds, no body, answer is {version}. */
export function applyEvolutionProposal(agentID: string, proposalID: number): Promise<ApplyProposalReceipt> {
  return request(`${agentPath(agentID)}/proposals/${proposalID}/apply`, { method: 'POST' })
}

export function rejectEvolutionProposal(agentID: string, proposalID: number): Promise<EvolutionProposal> {
  return request(`${agentPath(agentID)}/proposals/${proposalID}/reject`, { method: 'POST' })
}

// Observation window (§2.3)
export function getObservationSettings(agentID: string): Promise<ObservationSettings> {
  return request(`${agentPath(agentID)}/observation`)
}

export function setObservationSettings(agentID: string, settings: ObservationSettings): Promise<ObservationSettings> {
  return request(`${agentPath(agentID)}/observation`, { method: 'PUT', body: JSON.stringify(settings) })
}

// Version metrics (§5): observation state + current/baseline windows +
// signal-folded deltas over `days` of real work.
export function evolutionVersionMetrics(agentID: string, version: number, days?: number): Promise<VersionMetrics> {
  const suffix = days && days > 0 ? `?days=${days}` : ''
  return request(`${agentPath(agentID)}/versions/${version}/metrics${suffix}`)
}

// Control check-cases (§2.4)
export async function listAgentCheckCases(agentID: string): Promise<{ cases: CheckCase[] }> {
  // The contract fixes the list, not its envelope: accept both the
  // {cases:[…]} convention and a bare array.
  const page = await request<{ cases?: CheckCase[] } | CheckCase[]>(`${agentPath(agentID)}/check-cases`)
  return { cases: Array.isArray(page) ? page : page.cases ?? [] }
}

export function addAgentCheckCase(agentID: string, data: {
  input: string
  must_contain: string[]
  must_not_contain: string[]
  from_run_id?: string
}): Promise<CheckCase> {
  return request(`${agentPath(agentID)}/check-cases`, { method: 'POST', body: JSON.stringify(data) })
}

export function deleteAgentCheckCase(agentID: string, caseID: number): Promise<{ deleted?: boolean }> {
  return request(`${agentPath(agentID)}/check-cases/${caseID}`, { method: 'DELETE' })
}

/** Synchronous smoke run (§4): against a stored version or a pending
 * proposal's draft definition — informational, never a condition of apply. */
export function runAgentCheckCases(agentID: string, target: number | { proposal: number }): Promise<CheckRunResult> {
  const query = typeof target === 'number' ? `version=${target}` : `proposal=${target.proposal}`
  return request(`${agentPath(agentID)}/check-cases/run?${query}`)
}

// Presentation Engine interaction (docs/presentation-engine.md §11): submit
// one declared action of a presentation (button click / form values). The
// handler routes it into the HITL machinery; a 409 means the ask was already
// answered (stale button), 403/422 mean the action is not declared or the
// payload is invalid.
export async function interactWithPresentation(presentationID: string, body: {
  component_id: string
  action_type?: string
  target?: string
  payload?: Record<string, unknown>
}): Promise<{ accepted: boolean; target: string }> {
  const response = await fetch(`${KERNEL_API}/v1/workspace/presentations/${encodeURIComponent(presentationID)}/interact`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', ...authHeaders() },
    body: JSON.stringify(body),
  })
  if (response.status === 409) throw new Error('already answered')
  if (!response.ok) throw new Error(`${response.status} ${await response.text()}`)
  return response.json() as Promise<{ accepted: boolean; target: string }>
}
