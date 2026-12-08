import { authHeaders } from './api'
import { reportKernelReachable, reportKernelTransportFailure } from './kernelAvailability'
import { ApiError } from './workspaceApi'

// Team OS web client API (docs/team-os.md §4–§15): the /v1/desktop/* Team OS
// surface of the kernel — workspaces, goals, stages, discussions, activity,
// budgets and cost accounting. Same base as every other kernel route here:
// the /kernel-api proxy (dev vite.config.ts, prod nginx.conf) with the shared
// bearer token from localStorage.

const KERNEL_API = '/kernel-api'

// ── Vocabulary (the state machines live server-side; §5.3/§8.3 answer 422 to
// invalid transitions — these maps only drive the UI affordances) ──────────

export type GoalStatus = 'draft' | 'active' | 'paused' | 'achieved' | 'missed' | 'cancelled'
export type GoalProgressKind = 'criteria' | 'tasks' | 'manual'
export type GoalCriterionKind = 'checkbox' | 'count' | 'percent'
export type StageStatus = 'planned' | 'active' | 'completed' | 'skipped'
export type DiscussionState = 'open' | 'closed'
export type BudgetScopeKind = 'workspace' | 'goal' | 'task'
export type BudgetPeriodKind = 'total' | 'month' | 'week'
export type BudgetOnExceed = 'warn' | 'pause'

export const GOAL_STATUSES: GoalStatus[] = ['draft', 'active', 'paused', 'achieved', 'missed', 'cancelled']

/** Legal goal transitions (§5.3): anything else the server answers 422. */
export const GOAL_TRANSITIONS: Record<GoalStatus, GoalStatus[]> = {
  draft: ['active', 'cancelled'],
  active: ['paused', 'achieved', 'missed', 'cancelled'],
  paused: ['active', 'cancelled'],
  achieved: ['active'],
  missed: ['active'],
  cancelled: ['active'],
}

export const STAGE_STATUSES: StageStatus[] = ['planned', 'active', 'completed', 'skipped']

/** Legal stage transitions (§8.3): anything else the server answers 422. */
export const STAGE_TRANSITIONS: Record<StageStatus, StageStatus[]> = {
  planned: ['active', 'skipped'],
  active: ['completed', 'skipped', 'planned'],
  completed: ['active'],
  skipped: ['active', 'planned'],
}

// ── Entities (the desktop projection shapes of workspace/workos_team.go) ──

export interface GoalCriterion {
  id?: string
  title: string
  kind: GoalCriterionKind | string
  target?: number
  current?: number
  done?: boolean
  weight?: number
}

export interface TeamGoal {
  id: string
  workspace_id: string
  title: string
  description?: string
  status: GoalStatus | string
  due_at?: string
  /** Server-computed percent 0..100; absent = not computable — render «—». */
  progress?: number
  updated_at: string
  owner_id?: string
  priority?: string
  parent_goal_id?: string
  saga_id?: string
  progress_kind?: GoalProgressKind | string
  criteria?: GoalCriterion[]
  created_at?: string
  task_ids?: string[]
}

export interface WorkspaceMember {
  person_id: string
  role: string
  display_name?: string
}

export interface TeamWorkspace {
  id: string
  name: string
  purpose?: string
  expected_outcome?: string
  owner_id?: string
  status?: string
  members?: WorkspaceMember[]
  goal_ids?: string[]
  task_ids?: string[]
  stage_ids?: string[]
  progress?: number
  created_at: string
  updated_at: string
}

export interface TeamStage {
  id: string
  workspace_id: string
  goal_id?: string
  title: string
  description?: string
  position: number
  status: StageStatus | string
  entry_criteria: string[]
  exit_criteria: string[]
  starts_at?: string
  ends_at?: string
  created_by?: string
  archived?: boolean
  created_at: string
  updated_at: string
}

export interface TeamDiscussion {
  id: string
  workspace_id?: string
  goal_id?: string
  task_id?: string
  artifact_id?: string
  title: string
  state: DiscussionState | string
  created_by: string
  message_count?: number
  created_at: string
  updated_at: string
  closed_at?: string
}

export interface DiscussionMessage {
  id: number
  discussion_id: string
  author_id: string
  author_kind: 'human' | 'agent' | string
  body: string
  created_at: string
}

export interface ActivityItem {
  id: number
  kind: string
  actor: string
  actor_kind?: string
  workspace_id?: string
  goal_id?: string
  task_id?: string
  artifact_id?: string
  discussion_id?: string
  run_id?: string
  summary: string
  payload?: unknown
  occurred_at: string
}

/** Page of a feed (§10.4): cursor pages go strictly older. */
export interface ActivityPage {
  items: ActivityItem[]
  next_cursor: string
  has_more: boolean
}

export interface TeamBudget {
  id: string
  scope_kind: BudgetScopeKind | string
  scope_id: string
  limit_usd?: number
  limit_tokens?: number
  period_kind: BudgetPeriodKind | string
  owner_id?: string
  warn_threshold_pct: number
  on_exceed: BudgetOnExceed | string
  created_by?: string
  archived?: boolean
  created_at: string
  updated_at: string
}

/** Aggregated spend as reported by the cost journal (§12.2). */
export interface CostSpend {
  total_cost_usd: number
  total_tokens: number
  prompt_tokens: number
  completion_tokens: number
  cached_tokens: number
  run_count: number
  model_calls: number
  elapsed_ms: number
  active_ms: number
  first_started_at?: string
  last_ended_at?: string
}

/** Cost summary (§12.4): complete:false means no journal data — show note. */
export interface CostSummary {
  scope: string
  scope_id: string
  workspace_id: string
  complete: boolean
  note: string
  source?: string
  spend: CostSpend
  budgets: TeamBudget[]
}

/** Minimal view of the desktopTask projection (overviews embed it). */
export interface OverviewTask {
  id: string
  title: string
  status: string
  priority?: string
  due_at?: string
  project_id?: string
  goal_id?: string
  stage_id?: string
  assignee?: string
  updated_at?: string
}

export interface PendingDecision {
  request: {
    id: string
    requester: string
    reason: string
    workspace_id?: string
    goal_id?: string
    task_id?: string
    created_at: string
    critical?: boolean
  }
  state: string
}

export interface DependencyEdge {
  task_id: string
  linked_task_id: string
  linked_title?: string
  kind: string
  created_at: string
  created_by?: string
}

export interface WorkspaceOverview {
  schema: string
  generated_at: string
  workspace_id: string
  workspace: TeamWorkspace
  goals: TeamGoal[]
  stages: TeamStage[]
  tasks: OverviewTask[]
  activity: ActivityItem[]
  budgets: TeamBudget[]
  pending_decisions?: PendingDecision[]
  cost?: CostSummary
  /** §14.1 fail-soft: parts that failed to load are named here. */
  partial_errors?: string[]
}

export interface GoalOverview {
  schema: string
  generated_at: string
  goal: TeamGoal
  tasks: OverviewTask[]
  artifact_ids: string[]
  open_discussions: TeamDiscussion[]
  pending_decisions?: PendingDecision[]
  activity: ActivityItem[]
  cost?: CostSummary
  partial_errors?: string[]
}

export interface TaskOverview {
  schema: string
  generated_at: string
  task: OverviewTask
  goal?: TeamGoal | null
  stage?: TeamStage | null
  artifact_ids: string[]
  open_discussions: TeamDiscussion[]
  pending_decisions?: PendingDecision[]
  activity: ActivityItem[]
  dependencies?: DependencyEdge[]
  cost?: CostSummary
  partial_errors?: string[]
}

// ── Inputs (optional fields drop out of the JSON; the server validates) ───

export interface WorkspaceCreateInput {
  name: string
  description?: string
  tags?: string[]
}

export interface WorkspacePatch {
  name?: string
  description?: string
  archived?: boolean
}

export interface MemberAddInput {
  user_id: string
  role?: string
}

export interface GoalCreateInput {
  workspace_id: string
  title: string
  description?: string
  owner_id?: string
  priority?: string
  due_at?: string
  parent_goal_id?: string
  progress_kind?: GoalProgressKind | string
  /** Manual progress is a server-validated 0..100 number (§5.2). */
  progress?: number
  criteria?: GoalCriterion[]
}

export interface GoalPatch {
  title?: string
  description?: string
  owner_id?: string
  priority?: string
  due_at?: string
  parent_goal_id?: string
  progress_kind?: GoalProgressKind | string
  progress?: number
  criteria?: GoalCriterion[]
}

export interface StageCreateInput {
  title: string
  description?: string
  goal_id?: string
  position?: number
  entry_criteria?: string[]
  exit_criteria?: string[]
}

export interface StagePatch {
  title?: string
  description?: string
  goal_id?: string
  position?: number
  entry_criteria?: string[]
  exit_criteria?: string[]
}

export interface DiscussionCreateInput {
  workspace_id: string
  title: string
  body?: string
  goal_id?: string
  task_id?: string
  artifact_id?: string
}

export interface MessageSendInput {
  body: string
  author_kind?: 'human' | 'agent'
}

export interface ActivityQuery {
  workspace_id?: string
  goal_id?: string
  task_id?: string
  /** Comma-separated kinds (§10.4 kinds=csv). */
  kinds?: string
  actor?: string
  /** RFC3339 bounds. */
  from?: string
  to?: string
  /** Page strictly older than this cursor id. */
  cursor?: string
  /** Incremental sync: strictly newer than this id (ascending). */
  since?: string
  limit?: number
}

export interface BudgetCreateInput {
  scope_kind: BudgetScopeKind | string
  scope_id: string
  limit_usd?: number
  limit_tokens?: number
  period_kind?: BudgetPeriodKind | string
  warn_threshold_pct?: number
  on_exceed?: BudgetOnExceed | string
}

export interface BudgetPatch {
  limit_usd?: number
  limit_tokens?: number
  period_kind?: BudgetPeriodKind | string
  warn_threshold_pct?: number
  on_exceed?: BudgetOnExceed | string
  archived?: boolean
}

// ── Transport ──────────────────────────────────────────────────────────────

function query(params?: Record<string, string | number | undefined>): string {
  const search = new URLSearchParams()
  Object.entries(params ?? {}).forEach(([key, value]) => {
    if (value !== undefined && value !== '') search.set(key, String(value))
  })
  // NB: no URLSearchParams.size — the HTTP stand keeps working on older
  // engines (cf. apiUrl in api.ts).
  const suffix = search.toString()
  return suffix ? `?${suffix}` : ''
}

async function request<T>(path: string, init?: RequestInit, params?: Record<string, string | number | undefined>): Promise<T> {
  let response: Response
  try {
    response = await fetch(`${KERNEL_API}${path}${query(params)}`, {
      ...init,
      headers: {
        Accept: 'application/json',
        ...(init?.body ? { 'Content-Type': 'application/json' } : {}),
        ...authHeaders(),
      },
    })
  } catch {
    // No HTTP answer at all — the server is unreachable; the calm overlay
    // owns this story (cf. kernelApi.request).
    reportKernelTransportFailure('unreachable')
    throw new Error('server unreachable — no connection')
  }
  if (!response.ok) {
    if (response.status === 502 || response.status === 503 || response.status === 504) {
      reportKernelTransportFailure('gateway')
    }
    const body = await response.json().catch(() => ({}))
    // ApiError keeps body.error as the message — the 422 validation text the
    // forms show verbatim (404 masking is translated at the call site).
    throw new ApiError(response.status, body)
  }
  reportKernelReachable()
  return response.json() as Promise<T>
}

// ── API surface ────────────────────────────────────────────────────────────

export const teamosApi = {
  // Workspaces (§4.3)
  listWorkspaces: () => request<{ workspaces: TeamWorkspace[] }>('/v1/desktop/workspaces'),
  createWorkspace: (input: WorkspaceCreateInput) =>
    request<{ workspace_id: string; name: string }>('/v1/desktop/workspaces', {
      method: 'POST',
      body: JSON.stringify(input),
    }),
  updateWorkspace: (id: string, patch: WorkspacePatch) =>
    request<{ workspace_id: string; archived?: boolean; unchanged?: boolean }>(
      `/v1/desktop/workspaces/${encodeURIComponent(id)}`,
      { method: 'PATCH', body: JSON.stringify(patch) },
    ),
  members: (workspaceId: string) =>
    request<{ members: WorkspaceMember[] }>(`/v1/desktop/workspaces/${encodeURIComponent(workspaceId)}/members`),
  addMember: (workspaceId: string, input: MemberAddInput) =>
    // The POST answers the storage row (user_id/role), the GET the view
    // (person_id) — the UI reads only the shared identifier fields.
    request<{ member: { user_id: string; role?: string; display_name?: string } }>(
      `/v1/desktop/workspaces/${encodeURIComponent(workspaceId)}/members`,
      { method: 'POST', body: JSON.stringify(input) },
    ),
  removeMember: (workspaceId: string, userId: string) =>
    request<{ removed: boolean }>(
      `/v1/desktop/workspaces/${encodeURIComponent(workspaceId)}/members/${encodeURIComponent(userId)}`,
      { method: 'DELETE' },
    ),
  workspaceOverview: (workspaceId: string) =>
    request<WorkspaceOverview>(`/v1/desktop/workspaces/${encodeURIComponent(workspaceId)}/overview`),
  workspaceDependencies: (workspaceId: string) =>
    request<{ edges: DependencyEdge[] }>(`/v1/desktop/workspaces/${encodeURIComponent(workspaceId)}/dependencies`),

  // Stages (§8.3)
  listStages: (workspaceId: string) =>
    request<{ stages: TeamStage[] }>(`/v1/desktop/workspaces/${encodeURIComponent(workspaceId)}/stages`),
  createStage: (workspaceId: string, input: StageCreateInput) =>
    request<{ stage: TeamStage }>(`/v1/desktop/workspaces/${encodeURIComponent(workspaceId)}/stages`, {
      method: 'POST',
      body: JSON.stringify(input),
    }),
  reorderStages: (workspaceId: string, stageIds: string[]) =>
    request<{ stages: TeamStage[] }>(`/v1/desktop/workspaces/${encodeURIComponent(workspaceId)}/stages/reorder`, {
      method: 'POST',
      body: JSON.stringify({ stage_ids: stageIds }),
    }),
  updateStage: (id: string, patch: StagePatch) =>
    request<{ stage: TeamStage }>(`/v1/desktop/stages/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: JSON.stringify(patch),
    }),
  archiveStage: (id: string) =>
    request<{ archived: boolean }>(`/v1/desktop/stages/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  transitionStage: (id: string, status: StageStatus | string) =>
    request<{ stage: TeamStage }>(`/v1/desktop/stages/${encodeURIComponent(id)}/transition`, {
      method: 'POST',
      body: JSON.stringify({ status }),
    }),

  // Goals (§5.3)
  listGoals: (workspaceId: string, opts?: { status?: string; include_archived?: boolean }) =>
    request<{ goals: TeamGoal[] }>('/v1/desktop/goals', undefined, {
      workspace_id: workspaceId,
      status: opts?.status,
      include_archived: opts?.include_archived ? 'true' : undefined,
    }),
  createGoal: (input: GoalCreateInput) =>
    request<{ goal: TeamGoal }>('/v1/desktop/goals', { method: 'POST', body: JSON.stringify(input) }),
  goal: (id: string) => request<{ goal: TeamGoal }>(`/v1/desktop/goals/${encodeURIComponent(id)}`),
  updateGoal: (id: string, patch: GoalPatch) =>
    request<{ goal: TeamGoal }>(`/v1/desktop/goals/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: JSON.stringify(patch),
    }),
  /** DELETE is an archive (§5.3): the goal leaves default listings. */
  archiveGoal: (id: string) =>
    request<{ archived: boolean }>(`/v1/desktop/goals/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  setGoalStatus: (id: string, status: GoalStatus | string) =>
    request<{ goal: TeamGoal }>(`/v1/desktop/goals/${encodeURIComponent(id)}/status`, {
      method: 'POST',
      body: JSON.stringify({ status }),
    }),
  goalHistory: (id: string, opts?: { cursor?: string; limit?: number }) =>
    request<ActivityPage>(`/v1/desktop/goals/${encodeURIComponent(id)}/history`, undefined, {
      cursor: opts?.cursor,
      limit: opts?.limit,
    }),
  goalOverview: (id: string) => request<GoalOverview>(`/v1/desktop/goals/${encodeURIComponent(id)}/overview`),

  // Discussions (§9.3)
  listDiscussions: (workspaceId: string, opts?: { goal_id?: string; task_id?: string; artifact_id?: string; state?: string }) =>
    request<{ discussions: TeamDiscussion[] }>('/v1/desktop/discussions', undefined, {
      workspace_id: workspaceId,
      ...opts,
    }),
  createDiscussion: (input: DiscussionCreateInput) =>
    request<{ discussion: TeamDiscussion }>('/v1/desktop/discussions', {
      method: 'POST',
      body: JSON.stringify(input),
    }),
  discussion: (id: string) => request<{ discussion: TeamDiscussion }>(`/v1/desktop/discussions/${encodeURIComponent(id)}`),
  renameDiscussion: (id: string, title: string) =>
    request<{ discussion: TeamDiscussion }>(`/v1/desktop/discussions/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: JSON.stringify({ title }),
    }),
  messages: (id: string, opts?: { before?: number; limit?: number }) =>
    request<{ messages: DiscussionMessage[] }>(`/v1/desktop/discussions/${encodeURIComponent(id)}/messages`, undefined, {
      before: opts?.before,
      limit: opts?.limit,
    }),
  /** 409 when the discussion is closed — surface, don't retry. */
  sendMessage: (id: string, input: MessageSendInput) =>
    request<{ message: DiscussionMessage }>(`/v1/desktop/discussions/${encodeURIComponent(id)}/messages`, {
      method: 'POST',
      body: JSON.stringify(input),
    }),
  closeDiscussion: (id: string) =>
    request<{ discussion: TeamDiscussion }>(`/v1/desktop/discussions/${encodeURIComponent(id)}/close`, { method: 'POST', body: '{}' }),
  reopenDiscussion: (id: string) =>
    request<{ discussion: TeamDiscussion }>(`/v1/desktop/discussions/${encodeURIComponent(id)}/reopen`, { method: 'POST', body: '{}' }),

  // Activity (§10.4)
  activity: (filters: ActivityQuery) => request<ActivityPage>('/v1/desktop/activity', undefined, { ...filters }),

  // Budgets (§12.3): no limit or a negative one → 422 from the server.
  listBudgets: (scopeKind: BudgetScopeKind | string, scopeId: string) =>
    request<{ budgets: TeamBudget[] }>('/v1/desktop/budgets', undefined, { scope_kind: scopeKind, scope_id: scopeId }),
  createBudget: (input: BudgetCreateInput) =>
    request<{ budget: TeamBudget }>('/v1/desktop/budgets', { method: 'POST', body: JSON.stringify(input) }),
  updateBudget: (id: string, patch: BudgetPatch) =>
    request<{ budget: TeamBudget }>(`/v1/desktop/budgets/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: JSON.stringify(patch),
    }),
  /** DELETE is an archive (§12.3). */
  archiveBudget: (id: string) =>
    request<{ archived: boolean }>(`/v1/desktop/budgets/${encodeURIComponent(id)}`, { method: 'DELETE' }),

  // Cost (§12.4)
  costSummary: (scope: BudgetScopeKind | string, scopeId: string) =>
    request<CostSummary>('/v1/desktop/cost/summary', undefined, { scope, scope_id: scopeId }),

  // Task overview (§14.3)
  taskOverview: (id: string) => request<TaskOverview>(`/v1/desktop/tasks/${encodeURIComponent(id)}/overview`),
}
