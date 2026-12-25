import { useCallback, useEffect, useMemo, useRef, useState, Fragment } from 'react'
import { API_BASE, authHeaders } from './api'
import { observationApi, runEvents, type KnowledgeItem, type ObservationEvent } from './observationApi'
import { workspaceApi, type Agent } from './workspaceApi'
import DelegationTree from './DelegationTree'
import PlanGraph from './PlanGraph'
import RunDisputes from './RunDisputes'
import RunActivity from './RunActivity'
import Markdown from './Markdown'
import AppModal from './Modal'
import { RunReviewDialog } from './RunReviewDialog'
import { useT, useI18n, pluralT } from './i18n'
import { eventSummary, shortTime, explainKernelError, restoreMarkdownLines, unwrapJsonString, formatDuration, approvalHint } from './eventSummary'
import { TimeHint } from './timeHint'
import { humanFactorsOf, type RunHumanFactors } from './humanFactors'
import { useRunTokenMetrics } from './tokenStream'
import { operationKey, turnAlignedWindow } from './traceModel'
import { subscribeRunJournal } from './journalStream'
import {
  clientErrorFromException,
  describeError,
  isStaleRequest,
  parseErrorResponse,
  type ClientErrorModel,
} from '@temporality/ui-core'
import {
  Button,
  TextInput,
  InlineNotification,
  Tag,
  Tile,
  Grid,
  Column,
  Stack,
  Section,
  Heading,
} from '@carbon/react'
import PageLoading from './PageLoading'
import { Time, Play, ChevronDown, ChevronLeft, ChevronRight } from '@carbon/icons-react'
import { runOrigin, type RunOrigin } from './runOrigin'
import { matchesFilter } from './ListFilter'
import {
  runCost, taskCost, runState, type KernelRunState, type RunCost, type TaskCost,
  operations as fetchOperations, reconcile, canReconcile, whoami,
  type UncertainOperation, type ReconcileEffect, type Whoami,
} from './kernelApi'
import TraceLayers from './TraceLayers'
import ConsoleOutput from './ConsoleOutput'
import { ActorSuggestFilter } from './ActorSuggestFilter'
import HumanForm, { type FormSchema } from './HumanForm'
import BrowserHandoffPanel from './BrowserHandoffPanel'
import { runStatusLabel, runningBackgroundOps } from './eventPresentation'
import { parseTraceState, stripTraceParams, traceStateQuery, type TraceUrlState } from './traceFilters'
import { useDebouncedValue } from './useDebouncedValue'
import { useOrgUnits, OrgUnitSelect } from './orgUnits'
import { cacheGet, cacheSet } from './tabCache'
import { SkeletonTiles } from './Skeleton'
import type { ConsoleState } from './consoleStream'

const KERNEL_API = '/kernel-api'
// Same navigation primitive the other pages use: pushState + a synthetic
// popstate — the self-made router repaints the route.
const navigate = (path: string) => { window.history.pushState(null, '', path); window.dispatchEvent(new PopStateEvent('popstate')) }
function message(error: unknown) { return error instanceof Error ? error.message : 'Request failed' }
function json(value: unknown) { return JSON.stringify(value, null, 2) }
function runID(event: ObservationEvent) { return event.context?.run ?? '' }
function pendingApprovals(events: ObservationEvent[]) {
  const ended = new Set(events.filter((event) => ['approval.granted', 'approval.rejected', 'approval.timed_out', 'human.answered', 'human.cancelled', 'human.timed_out', 'human.rejected'].includes(event.type)).map((event) => event.data?.operation_id))
  return events.filter((event) => (event.type === 'approval.requested' || event.type === 'human.requested') && !ended.has(event.data?.operation_id))
}

// Терминальные статусы рана (§4.2, единый словарь с сервером и десктопом):
// карточки ожидания на таком ране неактивны — любой ответ отвечает 409
// (run_finished), поэтому они рендерятся без кнопок.
function runIsTerminal(status: string | undefined | null): boolean {
  return !!status && ['completed', 'succeeded', 'failed', 'cancelled', 'turn_limit', 'time_limit', 'token_limit', 'budget_limit'].includes(status)
}

type RunStatus = 'completed' | 'failed' | 'running' | 'cancelled'

type RunView = 'overview' | 'trace' | 'control' | 'trajectory' | 'budget'
const RUN_VIEWS: RunView[] = ['overview', 'trace', 'control', 'trajectory', 'budget']

/** Trace window (NFR-5): the timeline renders a bounded window of the newest
 *  rows — 50 at first, extended 50 per explicit request — so a 4000-event run
 *  never materializes thousands of DOM nodes; heavy texts (model responses)
 *  render only when a row is expanded. */
export const TRACE_WINDOW = 50
export const TRACE_WINDOW_STEP = 50
// The runs list loads the newest RUNS_LIMIT runs (docs/agents.md §runs-list):
// deeper history belongs to the Timeline, which finds a concrete run and
// links here. Filters work over this loaded window.
export const RUNS_LIMIT = 100

// The virtual state=running query pulls run.started events with no terminal
// twin anywhere in the journal — any age. This window bounds that fetch; an
// installation with more concurrent runs than this loses the oldest ones from
// the list, which is a pathological queue, not a browsing case.
export const RUNNING_WINDOW = 200

// The last rendered list of the scope (tabCache): switching to Chats and back
// remounts this page, and an empty rows array otherwise paints «Запусков пока
// нет» over data the user saw seconds ago while the real fetch runs for
// seconds. Rows are plain journal-derived objects — JSON-safe.
const runsCacheKey = (scope: string | undefined) => `runs.list:${scope ?? 'all'}`

/** Newest `limit` rows of `rows`, newest first (the trace renders in this
 *  order; index 0 stays the live-model row). Exported so the NFR-5 window
 *  bounds are pinned by a unit test instead of by review. */
export function windowedTrace<T>(rows: readonly T[], limit: number): T[] {
  const bounded = Math.max(0, limit)
  return rows.slice(Math.max(0, rows.length - bounded)).reverse()
}

/** Scroll-triggered loader: fires onVisible whenever the sentinel enters the
 *  viewport (page scroll — the trace list itself grows with the page). The
 *  owner extends the render window; the sentinel re-fires only after it
 *  leaves and re-enters, which the growing window naturally provides. */
export function TraceOlderSentinel({ onVisible }: { onVisible: () => void }) {
  const ref = useRef<HTMLDivElement | null>(null)
  useEffect(() => {
    const node = ref.current
    if (!node || typeof IntersectionObserver === 'undefined') return
    const observer = new IntersectionObserver((entries) => {
      for (const entry of entries) {
        if (entry.isIntersecting) {
          onVisible()
          break
        }
      }
    }, { rootMargin: '160px' })
    observer.observe(node)
    return () => observer.disconnect()
  }, [onVisible])
  return <div ref={ref} style={{ height: 1 }} aria-hidden />
}

/** Inline doubt actions for knowledge referenced by a run: challenge keeps the
 *  item visible but flagged (hints carry a caution), invalidation retires it.
 *  Lives next to where the reader noticed the problem — the run itself. The
 *  click is the verdict: the reason field is an optional comment (an empty
 *  one travels as a localized default), so flagging an outdated rule takes
 *  one click, not a form. */
function KnowledgeActions({ knowledgeID, project, actorID, onDone }: { knowledgeID: string; project: string; actorID: string; onDone: () => void }) {
  const t = useT()
  const [open, setOpen] = useState(false)
  const [reason, setReason] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  async function act(kind: 'challenge' | 'invalidate') {
    if (busy) return
    setBusy(true); setError('')
    try {
      const actor = { id: actorID, type: 'human' }
      const comment = reason.trim()
        || (kind === 'challenge'
          ? (t('explorer.default_reason_challenge') ?? 'needs verification')
          : (t('explorer.default_reason_invalidate') ?? 'outdated'))
      const body = { knowledge_id: knowledgeID, project, actor, reason: comment }
      if (kind === 'challenge') await observationApi.challenge(body)
      else await observationApi.invalidate(body)
      setReason(''); setOpen(false); onDone()
    } catch (failure) { setError(message(failure)) }
    finally { setBusy(false) }
  }
  if (!open) {
    return (
      <button onClick={() => setOpen(true)} style={{ background: 'none', border: '1px dashed var(--tm-border)', color: 'var(--tm-text-3)', cursor: 'pointer', fontSize: '0.7rem', padding: '0.1rem 0.45rem', lineHeight: 1.5, borderRadius: '4px', marginTop: '0.3rem' }}>
        ⚑ {t('runs.knowledge_doubt') ?? 'Doubt this knowledge'}
      </button>
    )
  }
  return (
    <div style={{ marginTop: '0.4rem', display: 'flex', gap: '0.5rem', alignItems: 'flex-end', flexWrap: 'wrap' }}>
      <div style={{ minWidth: '220px', flex: 1 }}>
        <TextInput
          id={`doubt-${knowledgeID}`}
          size="sm"
          labelText={t('knowledge.reason') ?? 'Reason'}
          placeholder={t('explorer.lifecycle_reason_optional') ?? 'Comment (optional)'}
          value={reason}
          onChange={(e: React.ChangeEvent<HTMLInputElement>) => setReason(e.target.value)}
        />
      </div>
      <Button size="sm" kind="secondary" disabled={busy} onClick={() => void act('challenge')}>{t('runs.knowledge_challenge') ?? 'Challenge'}</Button>
      <Button size="sm" kind="danger" disabled={busy} onClick={() => void act('invalidate')}>{t('runs.knowledge_invalidate') ?? 'Invalidate'}</Button>
      <Button size="sm" kind="ghost" onClick={() => setOpen(false)}>✕</Button>
      {error && <div style={{ width: '100%', fontSize: '0.75rem', color: '#f7768e' }}>{error}</div>}
    </div>
  )
}

/** Tool metadata for reconcile cards (from the retired Operations page). */
function toolInfo(tool: string, server?: string): { icon: string; label: string; category: string } {
  if (tool.startsWith('mcp__')) {
    const name = tool.replace('mcp__', '')
    return { icon: '🔌', label: name, category: server ? `MCP · ${server}` : 'MCP tool' }
  }
  if (tool === 'run_command') return { icon: '⚡', label: 'Shell command', category: 'Sandbox' }
  if (tool === 'write_file') return { icon: '📝', label: 'Write file', category: 'Sandbox' }
  if (tool === 'read_file') return { icon: '📄', label: 'Read file', category: 'Sandbox' }
  if (tool === 'search') return { icon: '🔍', label: 'Search', category: 'Sandbox' }
  return { icon: '🔧', label: tool, category: 'Tool' }
}

/** Extract turn number from operation_id like ".../turn/05/call_..." */
function turnOf(opId: string): string | null {
  const match = opId.match(/turn\/(\d+)/)
  return match ? match[1] : null
}

/** Tool-specific hint: where to verify whether the effect landed. */
function whereToLook(op: UncertainOperation, t: (key: string) => string): { icon: string; text: string } {
  if (op.tool === 'run_command')
    return { icon: '⚡', text: t('operations.look.sandbox') }
  if (op.tool === 'write_file' || op.tool === 'read_file' || op.tool === 'search')
    return { icon: '📝', text: t('operations.look.files') }
  if (op.tool.startsWith('mcp__'))
    return { icon: '🔌', text: t('operations.look.mcp') }
  return { icon: '🔎', text: t('operations.look.default') }
}

const REASON_KEYS: Record<string, string> = {
  crash_window: 'operations.reason.crash_window',
  stale_in_flight: 'operations.reason.stale_in_flight',
  failed_uncertain: 'operations.reason.failed_uncertain',
}

/** The shared shape of the small inline badges on a row's title line. */
const childBadgeStyle = {
  fontSize: '0.62rem', color: 'var(--tm-text-2)', border: '1px solid var(--tm-border)',
  borderRadius: '3px', padding: '0 0.25rem', verticalAlign: 'middle', whiteSpace: 'nowrap',
  marginLeft: '0.35rem',
}

/** The ⟳ N marker carries the row's «this restarted» signal on its own, so
 *  it reads a size above the × N attempt badge. */
const chainBadgeStyle = {
  ...childBadgeStyle, fontSize: '0.78rem', fontWeight: 600, padding: '0 0.3rem',
}

interface RunRow {
  id: string
  title: string
  role: string
  at: string
  parent: string | null
  depth: number
  status: RunStatus
  sourceId: string
  workflow?: string
  agentId?: string
  /** Rerun attempt number (× N badge): turn-limit continuation `…-r2`,
   * same-task delegation `…/delegate/02`, or run.started restart_attempt. */
  attempt: number
  /** Continuation or delegation — see RunOrigin. */
  origin: RunOrigin
  /** Auto-continuations folded into this row (the ⟳ N marker): a restart is
   *  the same agent resuming the same task, so the list counts them on the
   *  head instead of listing them as sibling runs. */
  continuations: number
  /** A folded attempt: kept in the array with its parent link intact (the
   *  ops/cost subtree walks still need it) but never rendered as a row. */
  folded: boolean
  /** Stand-in row for a delegation parent the journal cannot resolve
   *  (withParentRuns fetched its workspace row, data.phantom): not clickable
   *  — the journal holds no trace behind it — but its status, agent and time
   *  are the parent's own. */
  phantom: boolean
  /** Project attribution of the run (docs/activity-scoping.md §4): global
   *  listings span projects, so every row carries its own project — detail
   *  calls (result, cost, nudge) must use it, not the header filter. */
  project?: string
  /** Who started the run: the event context actor (user id for API/chat
   *  starts, trigger id for automated ones). */
  actor?: string
  /** Owning task id (run.started context): the restart action re-launches
   *  the task — the only durable record of the run's input (the prompt lives
   *  in the task row, the workflow input dies with the execution). Missing
   *  for direct API runs without a task — those cannot be restarted. */
  taskId?: string
}

/** The attempt number of a rerun, for the «× N» badge. Turn-limit
 * continuations run as `…-r2`, same-task delegations as `…/delegate/02`;
 * newer run.started events also carry restart_attempt explicitly. 0 = the
 * first attempt (no badge). Exported for tests. */
export function runAttempt(event: ObservationEvent): number {
  const explicit = event.data?.restart_attempt
  if (typeof explicit === 'number' && explicit > 0) return explicit
  if (typeof explicit === 'string' && Number(explicit) > 0) return Number(explicit)
  const id = runID(event)
  const restart = /-r(\d+)$/.exec(id)
  if (restart) return Number(restart[1])
  const delegate = /\/delegate\/(\d+)$/.exec(id)
  if (delegate) return Number(delegate[1])
  return 0
}

/** Build the run call tree: roots are runs without a known parent, children
 * (delegated runs carry parent_run_id) are nested under their parent. */
export function buildRunRows(started: ObservationEvent[], statuses: Map<string, RunStatus>): RunRow[] {
  const byId = new Map<string, ObservationEvent>()
  for (const event of started) {
    const id = runID(event)
    if (id) byId.set(id, event)
  }
  const childrenOf = new Map<string, ObservationEvent[]>()
  const roots: ObservationEvent[] = []
  for (const event of started) {
    const id = runID(event)
    if (!id) continue
    const parent = event.data?.parent_run_id ? String(event.data.parent_run_id) : ''
    if (parent && parent !== id && byId.has(parent)) {
      const list = childrenOf.get(parent) ?? []
      list.push(event)
      childrenOf.set(parent, list)
    } else {
      roots.push(event)
    }
  }
  const rows: RunRow[] = []
  const walk = (event: ObservationEvent, depth: number) => {
    const id = runID(event)
    const rawTitle = event.data?.title
    rows.push({
      id,
      title: typeof rawTitle === 'string' && rawTitle.trim() ? rawTitle.trim() : '',
      role: String(event.data?.role ?? 'agent'),
      at: event.occurred_at,
      parent: depth === 0 ? null : String(event.data?.parent_run_id ?? ''),
      depth,
      status: statuses.get(id) ?? 'running',
      sourceId: event.source.id,
      workflow: typeof event.data?.workflow === 'string' ? event.data.workflow : undefined,
      agentId: typeof event.data?.agent_id === 'string' && event.data.agent_id ? event.data.agent_id : undefined,
      attempt: runAttempt(event),
      origin: runOrigin(event),
      continuations: 0,
      folded: false,
      phantom: event.data?.phantom === true,
      project: event.context?.project || undefined,
      actor: event.context?.actor?.id || undefined,
      taskId: event.context?.task || undefined,
    })
    for (const child of childrenOf.get(id) ?? []) walk(child, depth + 1)
  }
  // Children read chronologically — the delegation story oldest first — while
  // roots keep the caller's newest-first page order.
  for (const list of childrenOf.values()) {
    list.sort((a, b) => Date.parse(a.occurred_at) - Date.parse(b.occurred_at))
  }
  // Show newest runs first. The caller's page order decides the direction:
  // buildRunRows keeps the incoming order (the list loads desc = newest
  // first) and only folds children under their parents.
  for (const root of roots) walk(root, 0)
  foldContinuations(rows)
  return rows
}

/** Merge the newest-`RUNS_LIMIT` started page with the virtual state=running
 *  page (run.started with no terminal twin anywhere in the journal): runs that
 *  have been running since yesterday are not in the newest-100 window, and
 *  without this merge they fall out of the list entirely. Dedup is by run id
 *  (the newest page wins — both pages carry the same event for a run present
 *  in both); the result is sorted newest-first so buildRunRows keeps that
 *  order for roots. Exported for tests. */
export function mergeRunningStarts(started: ObservationEvent[], running: ObservationEvent[]): ObservationEvent[] {
  const seen = new Set<string>()
  const merged: ObservationEvent[] = []
  for (const event of [...started, ...running]) {
    const key = runID(event) || event.event_id || ''
    if (!key || seen.has(key)) continue
    seen.add(key)
    merged.push(event)
  }
  return merged.sort((a, b) =>
    Date.parse(b.occurred_at) - Date.parse(a.occurred_at)
    || (a.source.id < b.source.id ? -1 : a.source.id > b.source.id ? 1 : 0)
    || (a.event_id < b.event_id ? -1 : a.event_id > b.event_id ? 1 : 0))
}

/** Collapse auto-continuations into their chain head. A restart is the same
 *  agent resuming the same task, not a sibling piece of work: the list shows
 *  ONE row with an ⟳ N marker instead of N rows that read as delegations to
 *  oneself (docs/agent-turn-limit-restarts.md).
 *
 *  Folded rows stay in the array with their parent link untouched — the ops
 *  and cost subtree walks must still reach them — and only the render skips
 *  them. Their non-attempt children are re-parented to the head, so expanding
 *  the head shows the delegations the continuations made. Depth is recomputed
 *  over the surviving tree; folded rows keep theirs (they are never roots,
 *  which is what auto-select keys on). */
function foldContinuations(rows: RunRow[]): void {
  const byId = new Map(rows.map((row) => [row.id, row]))
  // The chain head of an attempt: the nearest ancestor that is not itself a
  // continuation. When no such ancestor is loaded (the head fell out of the
  // window) the segment folds into its topmost loaded attempt; a lone attempt
  // has nowhere to fold and keeps rendering as it did before.
  const targetOf = (row: RunRow): RunRow | null => {
    let current = row
    const seen = new Set<string>([row.id])
    while (current.parent) {
      const parent = byId.get(current.parent)
      if (!parent || seen.has(parent.id)) break
      seen.add(parent.id)
      if (parent.origin !== 'continuation') return parent
      current = parent
    }
    // The head is outside the loaded window: fold the segment into its
    // topmost loaded attempt rather than listing it as sibling rows.
    return current.id === row.id ? null : current
  }
  const targetById = new Map<string, string>()
  for (const row of rows) {
    if (row.origin !== 'continuation') continue
    const target = targetOf(row)
    if (!target) continue
    row.folded = true
    target.continuations += 1
    targetById.set(row.id, target.id)
  }
  for (const row of rows) {
    if (!row.folded) continue
    const headId = targetById.get(row.id)
    if (!headId) continue
    for (const child of rows) {
      if (child.parent === row.id && !child.folded) child.parent = headId
    }
  }
  const surviving = new Map(rows.filter((row) => !row.folded).map((row) => [row.id, row]))
  const depthOf = (row: RunRow): number => {
    let depth = 0
    let current = row
    const seen = new Set<string>([row.id])
    while (current.parent) {
      const parent = surviving.get(current.parent)
      if (!parent || seen.has(parent.id)) break
      seen.add(parent.id)
      current = parent
      depth += 1
    }
    return depth
  }
  for (const row of rows) {
    if (row.folded) continue
    row.depth = depthOf(row)
  }
}

/** The rows an ACTIVE status filter names: an explicit query outranks the
 *  collapse, so they stay listed under any collapsed parent (a dashboard chip
 *  deep-link must land on the clicked subset) — and they are not counted as
 *  hidden, they are right there on the screen. */
function filterPinned(row: RunRow, statusFilter: RunStatus | 'waiting' | '', questionRuns: Set<string>): boolean {
  return statusFilter === 'waiting'
    ? questionRuns.has(row.id) && row.status === 'running'
    : !!statusFilter && row.status === statusFilter
}

/** Running descendants each collapsed row hides, per row id. Collapse is
 *  absolute — no live child leaks out of it — so the count feeds the ● N
 *  marker on the collapsed row and keeps a running delegation tree from
 *  reading as dead. Runs in `exclude` (the selection, filter-pinned rows) are
 *  not counted: they stay visible through any collapse depth. Folded attempts
 *  are skipped — they render under their head's ⟳ marker, never as rows, and
 *  counting them would promise more live children than expanding shows.
 *  Exported for tests. */
export function hiddenLiveRows(rows: RunRow[], expanded: Set<string>, exclude: Iterable<string>): Map<string, number> {
  const excluded = new Set(exclude)
  const rowsById = new Map(rows.map((row) => [row.id, row]))
  const childrenOf = new Map<string, string[]>()
  for (const row of rows) {
    if (!row.parent || row.folded) continue
    const list = childrenOf.get(row.parent) ?? []
    list.push(row.id)
    childrenOf.set(row.parent, list)
  }
  const liveUnder = (id: string): number => {
    let total = 0
    for (const child of childrenOf.get(id) ?? []) {
      if (!excluded.has(child) && rowsById.get(child)?.status === 'running') total += 1
      total += liveUnder(child)
    }
    return total
  }
  const counts = new Map<string, number>()
  for (const row of rows) {
    if (row.folded || expanded.has(row.id)) continue
    const live = liveUnder(row.id)
    if (live) counts.set(row.id, live)
  }
  return counts
}

/** The attempt chain a run belongs to, oldest first: its head plus every
 *  auto-continuation under it. Delegations hanging off an attempt are not
 *  attempts and stay out. Feeds the run card's switcher; exported for tests. */
export function attemptChain(rows: RunRow[], run: string): RunRow[] {
  const byId = new Map(rows.map((row) => [row.id, row]))
  const start = byId.get(run)
  if (!start) return []
  // Only an attempt climbs to its chain head: a delegation is its own run —
  // it may carry continuations of its own, but it never joins its parent's.
  // The climb stops at the first ancestor that is not itself a continuation:
  // going all the way to the root put a delegated run's continuation in its
  // PARENT's chain, where it is not a member — the switcher then could not
  // place the selected run and vanished.
  let top = start
  if (start.origin === 'continuation') {
    const seen = new Set<string>([top.id])
    while (top.origin === 'continuation' && top.parent) {
      const parent = byId.get(top.parent)
      if (!parent || seen.has(parent.id)) break
      seen.add(parent.id)
      top = parent
    }
  }
  const chain: RunRow[] = [top]
  const collect = (parentID: string) => {
    for (const row of rows) {
      if (row.parent !== parentID || row.origin !== 'continuation') continue
      chain.push(row)
      collect(row.id)
    }
  }
  collect(top.id)
  // Attempts are chronological; a stable sort keeps the head first when two
  // shares a timestamp.
  return chain.sort((left, right) => Date.parse(left.at) - Date.parse(right.at))
}

// ── Delegation parents outside the loaded window ──────────────────────────────
// The list loads only the newest RUNS_LIMIT run.started events, so a
// delegation parent older than that window is missing from the page:
// buildRunRows then promotes its children to roots and a run launched by
// delegation reads as an independent one. Those parents are resolved by id —
// an indexed point lookup, one request each, cached per scope — and spliced
// into the page right before their newest child.

/** One parent's own lifecycle: its run.started plus at most one terminal event. */
interface ParentLifecycle { started?: ObservationEvent; status?: RunStatus }
type ParentLifecycleLoader = (run: string, project: string) => Promise<ParentLifecycle>

// v3: the bump retires entries written under earlier shapes of this cache —
// misses keyed by ids the ingest secret scanner once mangled mid-word (fixed
// at the ingest with \b-guards and repaired in place by a boot migration).
const parentCacheKey = (scope: string | undefined) => `runs.parents:v3:${scope ?? 'all'}`

/** Newest-first over the run's lifecycle types: a limit of 4 covers the
 *  started event and the single terminal event a run can have, so one request
 *  answers both the row and its status tag. */
const loadParentLifecycle: ParentLifecycleLoader = async (run, project) => {
  const page = await observationApi.events(project || undefined, undefined, undefined, undefined, {
    run, types: ['run.started', 'run.completed', 'run.failed', 'run.cancelled'], order: 'desc', limit: 4,
  })
  const started = page.events.find((event) => event.type === 'run.started')
  const terminal = page.events.find((event) => event.type === 'run.completed' || event.type === 'run.failed' || event.type === 'run.cancelled')
  let status: RunStatus | undefined
  if (terminal) status = terminal.type === 'run.failed' ? 'failed' : terminal.type === 'run.cancelled' ? 'cancelled' : 'completed'
  return { started, status }
}

/** Parent ids the page points at but does not contain, in page order and
 *  deduplicated. Exported for tests. */
export function missingParents(page: ObservationEvent[]): string[] {
  const loaded = new Set(page.map(runID).filter(Boolean))
  const missing: string[] = []
  const seen = new Set<string>()
  for (const event of page) {
    const parent = event.data?.parent_run_id ? String(event.data.parent_run_id) : ''
    if (!parent || loaded.has(parent) || seen.has(parent)) continue
    seen.add(parent)
    missing.push(parent)
  }
  return missing
}

/** Splice resolved parents into the page immediately before their newest
 *  child. The list is newest-first while the parent is older than the window:
 *  appending it at the bottom would drag a fresh subtree down with it, and
 *  leaving it out tears the tree — splicing keeps the child where the reader
 *  found it and gives the group its header. A parent already in the page, or
 *  one with no child left in it, is skipped rather than duplicated. Exported
 *  for tests. */
export function attachParents(page: ObservationEvent[], parents: ObservationEvent[]): ObservationEvent[] {
  if (parents.length === 0) return page
  const out = [...page]
  const placements: { index: number; event: ObservationEvent }[] = []
  for (const parent of parents) {
    const parentRun = runID(parent)
    if (!parentRun || out.some((event) => runID(event) === parentRun)) continue
    let newest = -1
    for (let index = 0; index < out.length; index++) {
      if (String(out[index].data?.parent_run_id ?? '') === parentRun) { newest = index; break }
    }
    placements.push({ index: newest, event: parent })
  }
  // Descending target: one splice never shifts the slots still to come, and a
  // parent nobody points at (-1) lands at the end instead of mid-list.
  placements.sort((left, right) => right.index - left.index)
  for (const placement of placements) {
    if (placement.index < 0) out.push(placement.event)
    else out.splice(placement.index, 0, placement.event)
  }
  return out
}

/** The workspace row of a parent whose journal is empty: one separate request
 *  about the parent itself — its honest status, agent and start time. 404 (no
 *  row, no events — the run exists nowhere) resolves to an empty lifecycle the
 *  caller caches as an authoritative miss; any other failure throws so nothing
 *  is cached and the next poll retries. The row is never derived from the
 *  children — the family's data stays out of the group row. */
const loadParentRow: ParentLifecycleLoader = async (run) => {
  let row: KernelRunState
  try {
    row = await runState(run)
  } catch (error) {
    if (message(error).startsWith('404')) return {}
    throw error
  }
  const at = row.created_at ?? ''
  return {
    started: {
      schema: 'temporality.event/1',
      event_id: `parent-row/${run}`,
      occurred_at: at,
      received_at: at,
      source: { id: 'workspace-run-row', integration: 'agent-kernel', version: '1' },
      context: { run: row.id || run, project: row.project_id },
      type: 'run.started',
      data: { phantom: true, role: 'agent', agent_id: row.agent_id, task_id: row.task_id },
    },
    status: rowStatusOf(row.status),
  }
}

/** Row status → list status: 'started'/'running'/'' are live; the sweep's
 *  forced-finale statuses (turn_limit & co) delivered an answer — completed,
 *  mirroring the kernel's resolvedTerminalEvent. */
function rowStatusOf(status: string | undefined): RunStatus {
  const value = String(status ?? '')
  if (!value || value === 'started' || value === 'running') return 'running'
  if (value === 'failed' || value === 'cancelled') return value
  return 'completed'
}

/** Resolve the missing parents of a page: fetch only what the cache lacks
 *  (bounded by `cap` per load, so a poll never fans out), keep the started
 *  events (immutable — cached for the scope) and their statuses. A status the
 *  fresh terminal window also carries wins at the call site; the cached one
 *  covers the parents that fell out of it. A parent beyond the window is
 *  fetched by its own id — journal lifecycle first, then its workspace row
 *  when the journal holds nothing. A failed lookup leaves the child a root,
 *  exactly as before — and nothing is fabricated for a run that exists
 *  nowhere: gluing the children under an invented row hides more than it
 *  explains. */
export async function withParentRuns(
  page: ObservationEvent[],
  project: string | undefined,
  load: ParentLifecycleLoader = loadParentLifecycle,
  cap = 24,
  loadRow: ParentLifecycleLoader = loadParentRow,
): Promise<{ events: ObservationEvent[]; statuses: Map<string, RunStatus> }> {
  const missing = missingParents(page)
  const statuses = new Map<string, RunStatus>()
  if (missing.length === 0) return { events: page, statuses }

  const key = parentCacheKey(project)
  const cached = cacheGet<Record<string, ParentLifecycle>>(key) ?? {}
  const resolved: Record<string, ParentLifecycle> = { ...cached }
  let changed = false
  // `in`, not `?.started`: an authoritative miss (the parent's journal is
  // gone or not visible) is cached too, so an unresolvable parent is not
  // re-requested on every 30s poll. A thrown lookup stays uncached — a
  // network blip must retry on the next pass.
  const toFetch = missing.filter((id) => !(id in resolved)).slice(0, cap)
  await Promise.all(toFetch.map(async (id) => {
    try {
      let lifecycle = await load(id, project ?? '')
      if (!lifecycle.started) {
        // The journal holds no events for this id: pull the parent's own row
        // (a separate request, the parent's data — not the children's). An
        // empty row too is the authoritative miss that gets cached.
        lifecycle = await loadRow(id, project ?? '')
      }
      resolved[id] = lifecycle.started ? lifecycle : {}
      changed = true
    } catch { /* transient: retried on the next poll, the row stays a root */ }
  }))
  if (changed) cacheSet(key, resolved)

  const parents: ObservationEvent[] = []
  for (const id of missing) {
    const lifecycle = resolved[id]
    if (!lifecycle?.started) continue
    parents.push(lifecycle.started)
    if (lifecycle.status) statuses.set(id, lifecycle.status)
  }
  return { events: attachParents(page, parents), statuses }
}

export default function AgentRuns({ project }: { project: string }) {
  const t = useT()
  const { locale } = useI18n()
  const scopeKey = project.trim() || undefined
  // Hydrate from the session cache: the previous list paints instantly, the
  // first loadRuns below only updates it. Without a cache this stays empty
  // and the list shows its skeleton until the first fetch lands (see the
  // runsLoaded gate on the empty state).
  const [rows, setRows] = useState<RunRow[]>(() => cacheGet<RunRow[]>(runsCacheKey(scopeKey)) ?? [])
  // Child runs collapse under their parents — delegation trees multiplied into
  // the list. The set holds EXPANDED parents: empty by default, so the list
  // opens with the top-level runs and a delegation tree on demand. Collapse is
  // absolute: the whole subtree hides (only the selected run and the rows an
  // active status filter names stay reachable), and live children surface as
  // a ● N marker on the collapsed row instead of leaking out of the collapse
  // (the old always-visible running child read as a collapse that silently
  // failed).
  const [expandedRuns, setExpandedRuns] = useState<Set<string>>(() => new Set())
  // Whether at least one real fetch of this scope finished: only then does an
  // empty list mean «no runs» — before that it is «not yet», i.e. skeleton.
  const [runsLoaded, setRunsLoaded] = useState(() => (cacheGet<RunRow[]>(runsCacheKey(scopeKey))?.length ?? 0) > 0)
  // Read the run from the URL up front (links from other panels point at
  // /agents?project=…&run=…) — an initializer, not an effect, so the first
  // loadRuns call sees it through its closure and skips auto-select.
  const [selected, setSelected] = useState(() => new URLSearchParams(window.location.search).get('run') ?? '')
  // The runs list container: deep links (?run=...) scroll the list to the
  // linked run and flash it, so a hundred-row list still answers "где твой
  // текущий" at a glance.
  const runsListRef = useRef<HTMLDivElement | null>(null)
  const scrolledForRef = useRef('')
  // Detail tab (docs aside: the run page used to stack answer + approvals +
  // disputes + trees + the whole trace + trajectory + budget in one column
  // that could not be scrolled to the end). URL-initialized so a link can
  // open the trace directly.
  const [view, setView] = useState<RunView>(() => {
    const initial = new URLSearchParams(window.location.search).get('view') as RunView | null
    return initial && RUN_VIEWS.includes(initial) ? initial : 'overview'
  })
  const viewRef = useRef(view)
  useEffect(() => { viewRef.current = view }, [view])
  // The run whose extras (trajectory, budgets) are on screen; loadRun drops
  // them only when this changes (run switch), not on silent refreshes.
  const loadedRunRef = useRef('')
  // loadRuns reads the current selection through a ref so its identity doesn't
  // change (and re-trigger the list effect) every time the user picks a run.
  const selectedRef = useRef(selected)
  useEffect(() => { selectedRef.current = selected }, [selected])
  const [agents, setAgents] = useState<Agent[]>([])
  const [timeline, setTimeline] = useState<ObservationEvent[]>([])
  const [trajectory, setTrajectory] = useState<any>(null)
  const [humanFactors, setHumanFactors] = useState<RunHumanFactors | null>(null)
  const [runCostData, setRunCostData] = useState<RunCost | null>(null)
  // Task budget spans every run of the task (follow-ups + delegation tree).
  const [taskCostData, setTaskCostData] = useState<TaskCost | null>(null)
  const [result, setResult] = useState<Record<string, unknown> | null>(null)
  const [reason, setReason] = useState('Reviewed in Agent Runs UI')
  const [busy, setBusy] = useState(false)
  // Force-stop guard: the first click asks, the second terminates.
  const [confirmStop, setConfirmStop] = useState('')
  const [error, setError] = useState('')
  const [filter, setFilter] = useState('')
  // Filter row (docs/agents.md §runs-list): ONE initiator field — a suggest
  // over directory users AND org units (typing matches both; picking a user
  // pins the exact actor id, picking a unit matches the actor's unit), plus
  // status — all client-side over the loaded newest-100 window.
  const [initiatorPick, setInitiatorPick] = useState<{ kind: 'user' | 'unit'; id: string; name: string } | null>(() => {
    // Deep link (?initiator=<userID>): the Users tab's «all runs» jump lands
    // pre-filtered on that person. Unknown/absent ids degrade to no filter
    // — the same stale-link rule as ?status= below.
    const raw = new URLSearchParams(window.location.search).get('initiator')
    return raw ? { kind: 'user', id: raw, name: raw } : null
  })
  // 'waiting' is a virtual status: a live run paused on a human answer
  // (questionRuns) — not a journal status.
  // Dashboard health chips deep-link into the list (?status=running / waiting
  // / failed, ?ops=1): a click must land on the clicked subset, not the full
  // run list. Unknown values degrade to «no filter» (the stale-link rule).
  const [statusFilter, setStatusFilter] = useState<RunStatus | 'waiting' | ''>(() => {
    const raw = new URLSearchParams(window.location.search).get('status') ?? ''
    return ['completed', 'failed', 'running', 'cancelled', 'waiting'].includes(raw) ? (raw as RunStatus | 'waiting') : ''
  })
  // Age preset: '' (all) | 'today' | '3d' | 'week' — matches the run's own
  // start time (RunRow.at), client-side over the loaded window.
  const [ageFilter, setAgeFilter] = useState<'' | 'today' | '3d' | 'week'>('')
  // Runs with an open human question (human_request entity, §28) — marks the
  // asking run in the list so the inbox is navigable. Older kernels without
  // the endpoint simply show no markers.
  const [questionRuns, setQuestionRuns] = useState<Set<string>>(new Set())
  // Unresolved reconcile operations grouped by run (docs/failure-
  // reconciliation.md). The verdict UI lives next to the trace that produced
  // the uncertainty instead of a standalone page.
  const [opsByRun, setOpsByRun] = useState<Map<string, UncertainOperation[]>>(new Map())
  const [opsOnly, setOpsOnly] = useState(() => new URLSearchParams(window.location.search).get('ops') === '1')
  const [identity, setIdentity] = useState<Whoami | null>(null)
  const [reconcileNote, setReconcileNote] = useState('')
  // Reconcile wall (docs/failure-reconciliation.md): long runs pile up dozens
  // of same-cause operations — groups are collapsed until expanded, and one
  // bulk verdict closes a whole group at once.
  const [expandedGroups, setExpandedGroups] = useState<Set<string>>(new Set())
  const [bulkProgress, setBulkProgress] = useState<{ done: number; total: number } | null>(null)
  // Historical knowledge events (recorded before propositions were embedded in
  // events) carry bare knowledge ids — resolve them against the project list.
  // Full items (not just propositions): the run's knowledge rows also show the
  // current lifecycle state, which changes when the reader doubts one.
  const [knowledgeItems, setKnowledgeItems] = useState<Map<string, KnowledgeItem>>(new Map())
  const [knowledgeRevision, setKnowledgeRevision] = useState(0)
  // The rejected provider call behind a failed run (model.call_failed): the
  // «запрос → ответ» button in the overview opens the same request/response
  // pair the provider test dialog shows — which model, which base URL, which
  // masked credential the call actually used.
  const [callReportOpen, setCallReportOpen] = useState(false)
  // «Изучить и предложить улучшения» (docs/agent-evolution.md §6.3): the
  // supervisor reads this run's trace and reports what to fix — in the
  // agent, in a bound skill, or in the tooling.
  const [improveOpen, setImproveOpen] = useState(false)
  const pending = useMemo(() => pendingApprovals(timeline), [timeline])
  // Ancestors of runs with unresolved ops light up too, so the delegation
  // chain points straight at the failure; subtree counts feed the row tags.
  const opRunIds = useMemo(() => {
    const ids = new Set(opsByRun.keys())
    const direct = new Map<string, number>()
    for (const [id, list] of opsByRun) direct.set(id, list.length)
    const parentOf = new Map<string, string>()
    const childrenOf = new Map<string, string[]>()
    for (const row of rows) {
      if (!row.parent) continue
      parentOf.set(row.id, row.parent)
      const list = childrenOf.get(row.parent) ?? []
      list.push(row.id)
      childrenOf.set(row.parent, list)
    }
    const subtree = (id: string): number => {
      let total = direct.get(id) ?? 0
      for (const child of childrenOf.get(id) ?? []) total += subtree(child)
      return total
    }
    for (const id of [...ids]) {
      let parent = parentOf.get(id)
      while (parent) { ids.add(parent); parent = parentOf.get(parent) }
    }
    const subtreeCount = new Map<string, number>()
    for (const id of ids) subtreeCount.set(id, subtree(id))
    return { ids, subtreeCount }
  }, [opsByRun, rows])
  // Ops anchored to the selected run or any of its delegated children —
  // team-run traces merge child events, so their ops belong here too.
  const selectedOps = useMemo(() => {
    if (!selected) return [] as UncertainOperation[]
    const keys = new Set<string>([selected])
    const childrenOf = new Map<string, string[]>()
    for (const row of rows) {
      if (!row.parent) continue
      const list = childrenOf.get(row.parent) ?? []
      list.push(row.id)
      childrenOf.set(row.parent, list)
    }
    const walk = (id: string) => {
      for (const child of childrenOf.get(id) ?? []) { keys.add(child); walk(child) }
    }
    walk(selected)
    return [...keys].flatMap((key) => opsByRun.get(key) ?? [])
  }, [selected, rows, opsByRun])
  const opById = useMemo(() => {
    const map = new Map<string, UncertainOperation>()
    for (const list of opsByRun.values()) for (const op of list) map.set(op.operation_id, op)
    return map
  }, [opsByRun])
  // Run initiators: rows carry the actor id from the event context; the
  // directory turns it into a name (and carries the org unit for the filter).
  // Failures leave ids — still traceable.
  const [users, setUsers] = useState<Map<string, { name: string; OrgUnitID: string }>>(new Map())
  useEffect(() => {
    workspaceApi.listUsers().then((data) => {
      setUsers(new Map((data.users ?? []).map((u) => [u.id, { name: u.name, OrgUnitID: u.org_unit_id ?? '' }])))
    }).catch(() => { /* ids stay */ })
  }, [])
  const userNameOf = useCallback((id: string | undefined) => (id ? (users.get(id)?.name ?? id) : ''), [users])
  // The deep-linked pick starts with the raw id as its label; the directory
  // upgrades it to the person's name once it lands.
  useEffect(() => {
    setInitiatorPick((pick) => {
      if (!pick || pick.kind !== 'user' || pick.name !== pick.id) return pick
      const name = users.get(pick.id)?.name
      return name ? { ...pick, name } : pick
    })
  }, [users])
  const org = useOrgUnits()

  // Initiator suggest (ActorSuggestFilter's options callback): the ARTIFACTS
  // logic verbatim — the whole directory's people by name/id, then every org
  // unit by name/id. No «actors of the loaded window» narrowing: that
  // cleverness made unit suggestions disappear (a unit whose members hadn't
  // run yet never appeared), and an exact-but-empty filter is honest.
  const initiatorSuggest = useCallback((needle: string) => {
    const needleLower = needle.toLowerCase()
    if (!needleLower) return []
    const out: Array<{ kind: 'user' | 'unit'; id: string; name: string }> = []
    for (const [id, info] of users) {
      const haystack = `${info.name} ${id}`.toLowerCase()
      if (!haystack.includes(needleLower)) continue
      out.push({ kind: 'user', id, name: info.name || id })
      if (out.length >= 5) return out
    }
    for (const unit of org.units ?? []) {
      const haystack = `${unit.name} ${unit.id}`.toLowerCase()
      if (!haystack.includes(needleLower)) continue
      out.push({ kind: 'unit', id: unit.id, name: unit.name || unit.id })
      if (out.length >= 7) break
    }
    return out
  }, [users, org.units])

  // A run row stays visible when it matches the filter or one of its delegated
  // children does, so searching for a child keeps its parent chain.
  const visibleRuns = useMemo(() => {
    const childrenOf = new Map<string, string[]>()
    for (const row of rows) {
      if (!row.parent) continue
      const list = childrenOf.get(row.parent) ?? []
      list.push(row.id)
      childrenOf.set(row.parent, list)
    }
    const selfMatch = new Map<string, boolean>()
    const ageBoundary = ageFilter
      ? new Date(Date.now() - (ageFilter === 'today' ? 0 : ageFilter === '3d' ? 2 : 6) * 86400000)
      : null
    if (ageBoundary) ageBoundary.setHours(0, 0, 0, 0)
    for (const row of rows) {
      // A pinned pick decides the initiator match (exact actor id / org unit);
      // free text now searches titles via `filter` — the initiator dimension
      // is pick-only, like the artifacts author filter.
      const matchesInitiator = !initiatorPick
        || (initiatorPick.kind === 'user' ? row.actor === initiatorPick.id : users.get(row.actor ?? '')?.OrgUnitID === initiatorPick.id)
      const matchesStatus = !statusFilter || (statusFilter === 'waiting'
      				? questionRuns.has(row.id) && row.status === 'running'
      				: row.status === statusFilter)
      const matchesAge = !ageBoundary || !row.at || new Date(row.at) >= ageBoundary
      selfMatch.set(row.id, matchesFilter(filter, row.id, row.title) && matchesInitiator && matchesStatus && matchesAge && (!opsOnly || opRunIds.ids.has(row.id)))
    }
    const subtreeMatch = (id: string): boolean => {
      const match = selfMatch.get(id) ?? false
      if (match) return true
      return (childrenOf.get(id) ?? []).some((child) => subtreeMatch(child))
    }
    const parentOf = new Map<string, string>()
    for (const row of rows) {
      if (row.parent) parentOf.set(row.id, row.parent)
    }
    const collapsedUnder = (row: RunRow): boolean => {
      let parent = parentOf.get(row.id)
      while (parent) {
        if (!expandedRuns.has(parent)) return true
        parent = parentOf.get(parent)
      }
      return false
    }
    return rows.filter((row) => !row.folded && subtreeMatch(row.id)
      // The selected run and the rows an active status filter names stay
      // reachable through any collapse depth. With no filter a collapsed
      // parent hides its whole subtree — live children surface on it as a
      // ● N marker (hiddenLiveRows) instead of leaking out of the collapse.
      && (row.id === selected || filterPinned(row, statusFilter, questionRuns) || !collapsedUnder(row)))
  }, [rows, filter, initiatorPick, statusFilter, ageFilter, questionRuns, opsOnly, opRunIds, userNameOf, users, org.units, expandedRuns, selected])
  // Always-visible running counter: a run started yesterday and still alive
  // sits at the bottom of the merged list where it is easy to miss — the chip
  // is the one-click path to the running-only view.
  const runningCount = useMemo(() => rows.reduce((n, row) => n + (row.status === 'running' ? 1 : 0), 0), [rows])
  const childCount = useMemo(() => {
    const counts = new Map<string, number>()
    for (const row of rows) {
      // Folded attempts are counted by the ⟳ marker on their head, not by the
      // expand control — expanding must reveal real delegations only.
      if (!row.parent || row.folded) continue
      counts.set(row.parent, (counts.get(row.parent) ?? 0) + 1)
    }
    return counts
  }, [rows])
  // Running descendants a collapsed row hides (see hiddenLiveRows). Collapse
  // no longer leaks live children, so the liveness signal moves onto the
  // collapsed row itself: a ● N marker keeps a running delegation tree from
  // reading as dead. The selection and filter-pinned rows are excluded — they
  // are visible, not hidden.
  const hiddenLiveKids = useMemo(() => {
    const exclude = new Set<string>(selected ? [selected] : [])
    for (const row of rows) {
      if (filterPinned(row, statusFilter, questionRuns)) exclude.add(row.id)
    }
    return hiddenLiveRows(rows, expandedRuns, exclude)
  }, [rows, expandedRuns, selected, statusFilter, questionRuns])
  const toggleChildren = (id: string) => {
    setExpandedRuns((prev) => {
      const next = new Set(prev)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }
  // Continuations are folded into one row in the list, so the run card is
  // where a reader steps through the attempts of a chain.
  const attempts = useMemo(() => (selected ? attemptChain(rows, selected) : []), [rows, selected])
  const attemptIndex = attempts.findIndex((row) => row.id === selected)
  const gotoAttempt = (index: number) => {
    const target = attempts[index]
    if (target && target.id !== selected) setSelected(target.id)
  }
  const selectedLive = useMemo(() =>
    timeline.some((event) => event.type === 'run.started' && runID(event) === selected)
      && !timeline.some((event) => (event.type === 'run.completed' || event.type === 'run.failed' || event.type === 'run.cancelled') && runID(event) === selected),
    [timeline, selected])
  // Live model-call progress: the journal only records the call when it
  // completes, so an in-flight "Вызов модели" row would sit silent for minutes.
  // The ephemeral token stream (same SSE the chat preview uses) fills the gap:
  // ~tokens, tok/s and a liveness marker refreshed at 1Hz.
  const [nowTick, setNowTick] = useState(() => Date.now())
  useEffect(() => {
    if (!selectedLive) return
    const timer = window.setInterval(() => setNowTick(Date.now()), 1000)
    return () => window.clearInterval(timer)
  }, [selectedLive])
  const tokenMetrics = useRunTokenMetrics(selected, selectedLive)
  // model.text_delta/model.reasoning carry each turn's response text. They are
  // joined into their model.completed row instead of polluting the trace with
  // duplicate per-turn entries.
  const trace = useMemo(() => {
    const responseByKey = new Map<string, string>()
    const reasoningByKey = new Map<string, string>()
    for (const event of timeline) {
      const turn = event.data?.turn
      const text = event.data?.text
      if (turn === undefined || turn === null || typeof text !== 'string' || !text) continue
      const key = `${runID(event)}:${turn}`
      if (event.type === 'model.text_delta') responseByKey.set(key, text)
      if (event.type === 'model.reasoning') reasoningByKey.set(key, text)
    }
    const visible = timeline.filter((event) => event.type !== 'model.text_delta' && event.type !== 'model.reasoning')
    return { visible, responseByKey, reasoningByKey }
  }, [timeline])

  /** NFR-5: a bounded render window over the trace — the newest TRACE_WINDOW
   *  rows first, extended 50 per explicit request; the DOM never carries the
   *  whole run at once. Reset on every run switch / view open. */
  const [traceLimit, setTraceLimit] = useState(TRACE_WINDOW)
  useEffect(() => { setTraceLimit(TRACE_WINDOW) }, [selected, view])
  // The window snaps back to the nearest turn boundary (a cut mid-turn would
  // strand the turn's tool calls and answers outside their «Ход N» node) and
  // stays CHRONOLOGICAL: foldTraceTree parses the turn spans in order. The
  // newest-first display order is the renderer's concern (newestFirst prop).
  const traceWindow = useMemo(
    () => turnAlignedWindow(trace.visible, traceLimit),
    [trace, traceLimit],
  )
  // Operations whose tool.completed has landed — over the FULL run timeline,
  // not the render window: a completed tool.started row whose completed
  // counterpart fell out of the window would otherwise mount its live console
  // block and 404 against the kernel's swept buffer.
  const completedOps = useMemo(() => {
    const ids = new Set<string>()
    for (const event of timeline) {
      if (event.type === 'tool.completed') ids.add(operationKey(event))
    }
    return ids
  }, [timeline])
  // Running background operations (docs/agent-async-operations.md): pinned
  // panel below the trace header — see runningBackgroundOps in
  // eventPresentation for the membership rules.
  const backgroundOps = useMemo(
    () => runningBackgroundOps(timeline, traceWindow, completedOps, selected),
    [timeline, traceWindow, completedOps, selected],
  )
  const olderAvailable = trace.visible.length > traceWindow.length
  const loadOlder = useCallback(() => {
    setTraceLimit((value) => value + TRACE_WINDOW_STEP)
  }, [])
  // The turn of the in-flight model call — what the ↻ nudge button targets.
  // The call runs from its model.started until model.completed / a failure /
  // the turn closes; the route marker (model.attempt, journaled ~100ms after
  // the start) and its retries land INSIDE that window and must not end it —
  // gating on «newest visible event is model.started» killed the live row
  // milliseconds after every call began once routing markers shipped.
  const liveModelEvent = useMemo(() => {
    if (!selectedLive) return undefined
    let started: ObservationEvent | undefined
    for (const event of trace.visible) {
      if (runID(event) !== selected) continue
      if (event.type === 'model.started') started = event
      else if (event.type === 'model.completed' || event.type === 'model.call_failed' || event.type === 'turn.completed' || event.type === 'run.completed' || event.type === 'run.failed' || event.type === 'run.cancelled') started = undefined
    }
    return started
  }, [selectedLive, trace.visible, selected])
  const liveModelTurn = useMemo(() => {
    if (!liveModelEvent) return undefined
    return Number(liveModelEvent.data?.turn ?? 0) || undefined
  }, [liveModelEvent])

  // The live model-call row for the trace view: this run has a model call in
  // flight right now (liveModelEvent). The parts are assembled here
  // (TraceLayers stays presentation-only): elapsed from the journal clock,
  // then tokens/rate/statuses from the ephemeral token stream.
  const liveModelParts = useMemo(() => {
    if (!selectedLive || !tokenMetrics || !liveModelEvent) return []
    const elapsedMs = Math.max(0, nowTick - Date.parse(liveModelEvent.occurred_at))
    const parts = [formatDuration(elapsedMs, t)]
    if (!tokenMetrics.connected) {
      parts.push(tokenMetrics.reconnects > 0
        ? t('runs.live.sse_reconnecting', { count: String(tokenMetrics.reconnects) })
        : t('runs.live.sse_down'))
      return parts
    }
    if (tokenMetrics.tool) parts.push(`⚙ ${tokenMetrics.tool}`)
    if (tokenMetrics.approxTokens > 0) parts.push(`~${tokenMetrics.approxTokens} tok`)
    if (tokenMetrics.tps > 0) parts.push(`${tokenMetrics.tps} tok/s`)
    const stalled = tokenMetrics.lastChunkAgoMs > 15_000
    if (tokenMetrics.streaming) {
      parts.push(stalled
        ? t('runs.live.stalled', { seconds: String(Math.floor(tokenMetrics.lastChunkAgoMs / 1000)) })
        : t('runs.live.alive'))
    } else if (tokenMetrics.approxTokens === 0) {
      // No chunks yet: either the thinking phase before the first token or a
      // non-streaming transport.
      parts.push(t('runs.live.waiting_first_token'))
    }
    return parts
  }, [selectedLive, tokenMetrics, liveModelEvent, nowTick, t])

  // §8: the trace filter/search state lives in the URL (trace* params) so a
  // link restores the exact filtered view; the existing run/view params stay
  // intact. Keystrokes commit through a ≥300 ms debounce (NFR-9) before they
  // touch the URL or the filtering; the panel itself fetches nothing.
  const [traceState, setTraceState] = useState<TraceUrlState>(() => parseTraceState(new URLSearchParams(window.location.search)))
  const committedTraceState = useDebouncedValue(traceState)
  useEffect(() => {
    const current = new URLSearchParams(window.location.search)
    const qs = traceStateQuery(committedTraceState.filter, committedTraceState.query, committedTraceState.chips)
    if (!qs) {
      const stripped = stripTraceParams(window.location.search)
      if (stripped === current.toString()) return
      window.history.replaceState(null, '', `${window.location.pathname}?${stripped}`)
      return
    }
    for (const key of [...current.keys()]) {
      if (key.startsWith('trace')) current.delete(key)
    }
    for (const [key, value] of new URLSearchParams(qs)) current.set(key, value)
    window.history.replaceState(null, '', `${window.location.pathname}?${current.toString()}`)
  }, [committedTraceState])

  // §8/NFR-9 (T4): console buffers actually loaded by expanded rows, keyed
  // by operation_id — the ONLY source the trace text search reads for
  // command output (the search never fetches; unopened consoles stay out).
  // Cleared on run switch: another run's buffers must not survive it.
  const [consoleStates, setConsoleStates] = useState<ReadonlyMap<string, ConsoleState>>(() => new Map())
  const collectConsoleState = useCallback((state: ConsoleState) => {
    setConsoleStates((prev) => {
      if (prev.get(state.operationId) === state) return prev
      const next = new Map(prev)
      next.set(state.operationId, state)
      return next
    })
  }, [])

  // Fetch unresolved operations and group them by run. The project filter is
  // optional: the global listing spans every project the caller may see
  // (docs/activity-scoping.md §5). Best-effort: older kernels without the
  // endpoint simply show no markers.
  const refreshOps = useCallback(async () => {
    try {
      const page = await fetchOperations(project.trim() || undefined)
      const map = new Map<string, UncertainOperation[]>()
      for (const op of page.operations ?? []) {
        const list = map.get(op.run_id) ?? []
        list.push(op)
        map.set(op.run_id, list)
      }
      setOpsByRun(map)
    } catch { setOpsByRun(new Map()) }
  }, [project])

  // The header filter is a filter, not a mode: empty = every project the
  // caller may see (docs/activity-scoping.md §7). The journal scopes an
  // unfiltered query server-side, so the same code path serves both.
  const scope = project.trim() || undefined
  // Force stop (docs/agent-delegation.md §runs ops): a two-click guard — the
  // first click asks, the second terminates the workflow and journals the
  // terminal event. Terminate lands even when the workflow is stuck failing
  // its determinism check, which a graceful cancel cannot reach.
  const stopRun = async (row: RunRow) => {
    setBusy(true)
    try {
      await workspaceApi.terminateRun(row.id, row.project ?? project ?? '', row.sourceId)
    } catch { /* the silent refresh picks the terminal state up either way */ }
    setConfirmStop('')
    await loadRuns(true, true)
    setBusy(false)
  }
  // Restart a failed run (the orphan-sweep verdict, a provider collapse, …):
  // the run's own workflow input died with the execution, but the owning
  // task survives and startRun rebuilds the input from it — the new attempt
  // even inherits the interrupted journal tail as its prior-tail block. The
  // new run id arrives in the response; selecting it lands the reader in the
  // fresh trace immediately.
  const [restarting, setRestarting] = useState('')
  const restartRun = async (row: RunRow) => {
    if (!row.taskId) return
    setBusy(true); setRestarting(row.id); setError('')
    try {
      const started = await workspaceApi.startRun(row.taskId)
      await loadRuns(true, true)
      const query = new URLSearchParams({ project: row.project ?? '', run: started.run_id })
      navigate(`/agents?${query.toString()}`)
    } catch (failure) {
      setError(message(failure))
      await loadRuns(true, true)
    } finally {
      setRestarting(''); setBusy(false)
    }
  }

  const loadRuns = useCallback(async (autoSelect = false, silent = false) => {
    if (!autoSelect && !silent) setBusy(true)
    if (!silent) setError('')
    try {
      void refreshOps()
      // Fresh-first, bounded (docs/agents.md §runs-list): the list shows the
      // newest RUNS_LIMIT runs — a 5–7s load over thousands of journal events
      // served nobody; deeper digging goes through the Timeline, which finds
      // a concrete run and links here. desc puts the newest runs first.
      const startedPage = await observationApi.events(scope, undefined, undefined, undefined, { type: 'run.started', limit: RUNS_LIMIT, order: 'desc' })
      // Terminal events give every list row its status tag without opening
      // each run. One desc page per type covers the newest slice — matching
      // the bounded list above (the old oldest-first 4-page walk silently
      // kept the OLDEST events once a type outgrew the window).
      const newestTypedEvents = async (type: string): Promise<ObservationEvent[]> => {
        const pageData = await observationApi.events(scope, undefined, undefined, undefined, { type, limit: RUNS_LIMIT * 3, order: 'desc' }).catch(() => ({ events: [] as ObservationEvent[] }))
        return pageData.events ?? []
      }
      // Still-running runs of any age (run.started without a terminal twin —
      // matched server-side over the whole journal): the bounded newest-100
      // window drops a run started yesterday and still executing today, and
      // «их даже оставить негде» was the complaint. Older journals without the
      // state param just answer their newest page — the merge below stays
      // correct either way. Deduped and merged with the fresh window before
      // parent repair so delegation trees span both pages.
      const runningPage = observationApi.events(scope, undefined, undefined, undefined, { type: 'run.started', state: 'running', limit: RUNNING_WINDOW, order: 'desc' }).catch(() => ({ events: [] as ObservationEvent[] }))
      const [completedEvents, failedEvents, cancelledEvents, parents] = await Promise.all([
        newestTypedEvents('run.completed'),
        newestTypedEvents('run.failed'),
        newestTypedEvents('run.cancelled'),
        // Runs in parallel: a torn tree is only repaired when a delegation
        // parent fell out of the window, and the common case is zero requests.
        runningPage.then((pageData) => withParentRuns(mergeRunningStarts(startedPage.events ?? [], pageData.events ?? []), scope)),
      ])
      const statuses = new Map<string, RunStatus>()
      for (const event of failedEvents) statuses.set(runID(event), 'failed')
      for (const event of cancelledEvents) statuses.set(runID(event), 'cancelled')
      for (const event of completedEvents) statuses.set(runID(event), 'completed')
      // Fresh terminal window first: a parent cached as running must not stay
      // «running» after its own completion lands in the newest slice.
      for (const [id, status] of parents.statuses) if (!statuses.has(id)) statuses.set(id, status)
      const allRows = buildRunRows(parents.events, statuses)
      setRows(allRows)
      setRunsLoaded(true)
      cacheSet(runsCacheKey(scope), allRows)
      // Open human questions mark the asking runs (best-effort — the badge
      // in the header falls back to events when the endpoint is missing).
      // ONLY workflow-backed rows qualify: the human_request table also holds
      // channel notices for artifact review rounds (id artifact-review/…,
      // no project, no run) — they live in the artifacts/channels surfaces,
      // and marking them here produced phantom «asks you» badges.
      try {
        const open = await workspaceApi.listHumanRequests({ project: scope, onlyOpen: true, workflowOnly: true })
        setQuestionRuns(new Set((open.requests ?? [])
          .map((request) => request.run_id)
          .filter((id) => id && !id.startsWith('artifact-review/'))))
      } catch { setQuestionRuns(new Set()) }
      const rootRuns = allRows.filter((row) => row.depth === 0)
      // Only auto-select on initial load when nothing is selected
      const currentSelected = selectedRef.current
      if (autoSelect && !currentSelected && rootRuns.length) {
        let found = ''
        for (const row of rootRuns) {
          // The detail endpoint needs the run's own project — in the global
          // listing it is not the header filter.
          const query = new URLSearchParams({ project: row.project ?? '', source_id: row.sourceId })
          let response = await fetch(`${KERNEL_API}/v1/agent/runs/${encodeURIComponent(row.id)}?${query}`, { headers: authHeaders() })
          if (!response.ok && row.workflow === 'LeadCoderReviewerQA') {
            response = await fetch(`${KERNEL_API}/v1/agent/examples/lead-coder-reviewer-qa/runs/${encodeURIComponent(row.id)}?${query}`, { headers: authHeaders() })
          }
          if (response.ok) { found = row.id; break }
        }
        setSelected(found || rootRuns[0]?.id || '')
      }
    } catch (failure) { if (!silent) setError(message(failure)) }
    finally { if (!autoSelect && !silent) setBusy(false) }
  }, [project, refreshOps])

  // Project switch: repaint from that scope's cache at once (the fetch takes
  // seconds) and re-arm the loaded gate — until this scope's first fetch
  // lands, an empty list must show the skeleton, not «no runs». On the first
  // mount this is a no-op re-hydrate of the same rows.
  useEffect(() => {
    const cachedRows = cacheGet<RunRow[]>(runsCacheKey(project.trim() || undefined)) ?? []
    setRows(cachedRows)
    setRunsLoaded(cachedRows.length > 0)
  }, [project])

  const loadRun = useCallback(async (run: string, silent = false) => {
    if (!run) return
    // Extras (trajectory, budgets) belong to a specific run; reset them only
    // when switching runs — the silent poll refreshes the same run and must
    // not flash the tabs' empty placeholders while refetching.
    const runChanged = run !== loadedRunRef.current
    loadedRunRef.current = run
    if (!silent) setBusy(true)
    setError('')
    if (runChanged) {
      setTrajectory(null)
      setRunCostData(null)
      setTaskCostData(null)
    }
    try {
      // Events are fetched by run id alone: the journal scopes the query to
      // the caller's visible projects server-side (docs/activity-scoping.md
      // §5), and the run's own project comes from its root event — the header
      // filter may be the global "All projects". runEvents follows cursors to
      // the run's end: a single page would cut long runs and hide terminal
      // events (answered questions would never clear their cards).
      //
      // The SILENT refresh (10→30s poll) is a light tail pass instead of the
      // full parades: one bounded page of the newest events — no cursor walk
      // to the dawn of the run, no trajectory, no cost endpoints, no
      // per-child fan-out. Those heavy pieces load on the switch (silent
      // false) and on demand from the tabs, not on every poll tick.
      if (silent && timeline.length > 0) {
        // Light tail pass — ONLY when the timeline is already loaded. A page
        // reload (or a fresh dialog) starts with an empty timeline, and
        // merging a tail into nothing would leave the chat forever blank:
        // that case takes the full walk below.
        const tailPage = await observationApi.events(undefined, undefined, undefined, undefined, { run, limit: 200, order: 'desc' }).catch(() => ({ events: [] as ObservationEvent[] }))
        const fresh = [...(tailPage.events ?? [])].reverse()
        if (fresh.length > 0) {
          setTimeline((prev) => {
            // Dedupe by event_id ALONE: SSE-normalized rows stamp the run's
            // root source, but observation events (hint.query/hint.offered)
            // carry the activation source — a source+id key saw them as
            // different events and every hint row arrived twice after a poll.
            const seen = new Set(prev.map((e) => e.event_id))
            const extra = fresh.filter((e) => !seen.has(e.event_id))
            if (extra.length === 0) return prev
            return [...prev, ...extra].sort((left, right) => left.occurred_at.localeCompare(right.occurred_at))
          })
        }
        const failed = fresh.find((e) => e.type === 'run.failed')
        const completed = fresh.find((e) => e.type === 'run.completed')
        if (failed || completed) {
          const answerPath = `/v1/agent/runs/${encodeURIComponent(run)}`
          try {
            const response = await fetch(`${KERNEL_API}${answerPath}`, { headers: authHeaders() })
            if (response.ok) setResult(await response.json() as Record<string, unknown>)
          } catch { /* the next tick retries */ }
        }
        return
      }
      const runEventsAll = await runEvents(run)
      const root = runEventsAll.find((event) => event.type === 'run.started')
      const runProject = root?.context?.project ?? project.trim()
      const teamRun = root?.data?.workflow === 'LeadCoderReviewerQA'
      let allEvents = runEventsAll
      if (teamRun) {
        const childIDs = runEventsAll
          .filter((event) => event.type === 'delegation.started' || event.type === 'plan.task.started')
          .map((event) => String(event.data?.child_run_id ?? ''))
          .filter(Boolean)
        const childEventLists = await Promise.all(childIDs.map((child) => runEvents(child)))
        allEvents = [...runEventsAll, ...childEventLists.flat()].sort((left, right) => left.occurred_at.localeCompare(right.occurred_at))
      }
      setTimeline((prev) => {
        if (!silent) return allEvents
        // The live SSE tail may have appended events the poll snapshot lacks
        // (frames raced the DB snapshot) — merge, never drop. Keys are
        // event_id-only for the same source-mismatch reason as the tail pass.
        const seen = new Set(allEvents.map((e) => e.event_id))
        const extra = prev.filter((e) => !seen.has(e.event_id))
        return [...allEvents, ...extra].sort((left, right) => left.occurred_at.localeCompare(right.occurred_at))
      })
      // Human factors (§7): what this session cost its humans — from the same
      // events the trace already loaded, no second journal scan.
      setHumanFactors(humanFactorsOf(allEvents))
      const resultPath = teamRun ? `/v1/agent/examples/lead-coder-reviewer-qa/runs/${encodeURIComponent(run)}` : `/v1/agent/runs/${encodeURIComponent(run)}`
      const sourceQuery = new URLSearchParams({ project: runProject, source_id: root?.source.id ?? '' })
      let response = await fetch(`${KERNEL_API}${resultPath}?${sourceQuery}`, { headers: authHeaders() })
      if (!response.ok && teamRun) response = await fetch(`${KERNEL_API}/v1/agent/runs/${encodeURIComponent(run)}?${sourceQuery}`, { headers: authHeaders() })
      if (response.ok) {
        setResult(await response.json() as Record<string, unknown>)
      } else if (response.status === 404) {
        setResult({ status: 'workflow_expired', error: 'Workflow no longer available in Temporal (events preserved in journal)' })
      } else {
        const detail = await response.text()
        throw new Error(`${response.status} ${detail}`)
      }
      const query = new URLSearchParams({ project: runProject, run, view: viewRef.current })
      window.history.replaceState(null, '', `/agents?${query}`)
      // Fetch trajectory extraction (deterministic patterns from event stream)
      try {
        const tResp = await fetch(`${KERNEL_API}/v1/workspace/runs/${encodeURIComponent(run)}/trajectory?project=${encodeURIComponent(runProject)}`, { headers: authHeaders() })
        if (tResp.ok) setTrajectory(await tResp.json())
      } catch { /* ignore */ }
      // Token/cost totals for the run (cached prompt tokens billed at half
      // price); stays zero until model prices are configured.
      try {
        setRunCostData(await runCost(runProject, run))
      } catch { /* totals stay hidden */ }
      // Task-wide budget: every run sharing the selected run's task — the
      // conversation follow-ups and the whole delegation tree.
      const taskID = root?.context?.task ?? ''
      if (taskID) {
        try {
          setTaskCostData(await taskCost(runProject, taskID))
        } catch { /* totals stay hidden */ }
      }
    } catch (failure) { setError(message(failure)) }
    finally { if (!silent) setBusy(false) }
  }, [project])

  useEffect(() => { void loadRuns(true) }, [loadRuns])
  // Silent list refresh: keeps status tags and newly started runs (including
  // delegated children) fresh without touching the current selection. A
  // HIDDEN tab pauses the interval entirely — several opened runs pages must
  // not multiply into parallel request piles while nobody watches them; the
  // visibilitychange flip below re-syncs on return.
  const [pageVisible, setPageVisible] = useState(() => !document.hidden)
  useEffect(() => {
    const onVis = () => setPageVisible(!document.hidden)
    document.addEventListener('visibilitychange', onVis)
    return () => document.removeEventListener('visibilitychange', onVis)
  }, [])
  useEffect(() => {
    if (!pageVisible) return
    const timer = window.setInterval(() => { void loadRuns(true, true) }, 30000)
    // Wake-from-sleep (and tab switch back): one immediate refresh re-syncs
    // the list after the hidden gap (and the open run's tail pass follows on
    // its own 30s cadence).
    const onVisible = () => {
      if (document.visibilityState === 'visible') void loadRuns(true, true)
    }
    document.addEventListener('visibilitychange', onVisible)
    return () => {
      window.clearInterval(timer)
      document.removeEventListener('visibilitychange', onVisible)
    }
  }, [loadRuns, pageVisible])
  useEffect(() => { if (selected) void loadRun(selected) }, [selected, loadRun])

  // Deep-link focus (docs: ?run=...): once the rows land, scroll the list to
  // the selected run and flash it. Runs once per selection change — not per
  // poll refresh. When filters hide the run, the container just scrolls to
  // the nearest boundary; the selection itself stays visible in the header
  // and the detail pane.
  useEffect(() => {
    if (!selected || !runsLoaded) return
    if (scrolledForRef.current === selected) return
    scrolledForRef.current = selected
    const container = runsListRef.current
    if (!container) return
    const target = container.querySelector(`[data-run-id="${CSS.escape(selected)}"]`)
    if (target) {
      target.scrollIntoView({ block: 'center', behavior: 'smooth' })
      target.classList.add('run-flash')
      const timer = window.setTimeout(() => target.classList.remove('run-flash'), 2400)
      return () => window.clearTimeout(timer)
    }
    return undefined
  }, [selected, runsLoaded])
  // Tab switches update the URL so a trace/trajectory/budget view is
  // shareable; loadRun preserves the current tab via viewRef.
  useEffect(() => {
    if (!selected) return
    const params = new URLSearchParams(window.location.search)
    if (params.get('view') === view) return
    params.set('view', view)
    window.history.replaceState(null, '', `${window.location.pathname}?${params.toString()}`)
  }, [view, selected])
  useEffect(() => {
    if (!selected || !pageVisible) return
    // Poll only the selected run's events, don't re-fetch the full run list
    // 30s: the light tail pass is cheap, but a 10s cadence on a busy stand
    // still multiplies into a steady hum of journal queries. A HIDDEN tab
    // skips the poll entirely (its next visible tick resyncs) — several
    // opened trace tabs must not multiply into parallel request piles.
    const timer = window.setInterval(() => { void loadRun(selected, true) }, 60000)
    return () => window.clearInterval(timer)
  }, [selected, loadRun, pageVisible])
  // Live journal tail: while the selected run is in flight, events arrive over
  // SSE at the server's ~1.5s cadence instead of the 10s poll above — without
  // it a finishing model call, its tool events and the next turn land in one
  // delayed burst and the run looks frozen while it works. Frames carry only
  // {type, occurred_at, event_id, data}; the shape the rows expect (source,
  // context) is stamped from the run's own root event. The poll stays as the
  // safety net (and covers team-run children the per-run stream skips).
  // Честная индикация потери событий (§4.3 S-04/S-10, §8.1): если
  // восстановление журнального стрима перепрыгнуло часть ленты, трейс
  // говорит об этом явно.
  const [streamGap, setStreamGap] = useState<string | null>(null)
  useEffect(() => {
    if (!selected || !selectedLive || !pageVisible) return
    // The live tail is for eyes on screen: a hidden tab pauses the stream
    // (and its per-frame re-renders of the big trace) and re-subscribes when
    // it becomes visible again — the frames are re-read from the journal by
    // the visibility resync below.
    const controller = new AbortController()
    // §8 search index holds only this run's loaded console buffers.
    setConsoleStates(new Map())
    setStreamGap(null)
    subscribeRunJournal(selected, (frame) => {
      if (frame.event === 'done') return
      let parsed: { type?: string; event_id?: string; occurred_at?: string; data?: Record<string, unknown> }
      try { parsed = JSON.parse(frame.data) } catch { return }
      if (!parsed.type || !parsed.event_id || !parsed.occurred_at) return
      setTimeline((prev) => {
        if (prev.some((existing) => existing.event_id === parsed.event_id)) return prev
        const root = prev.find((e) => e.type === 'run.started')
        const normalized: ObservationEvent = {
          schema: root?.schema ?? 'temporality/observation/event/v1',
          event_id: parsed.event_id!,
          occurred_at: parsed.occurred_at!,
          received_at: parsed.occurred_at!,
          source: root?.source ?? { id: 'temporality-agent-kernel', integration: 'temporality-agent-kernel' },
          context: { ...(root?.context ?? {}), run: selected },
          type: parsed.type!,
          data: parsed.data ?? {},
        }
        return [...prev, normalized].sort((left, right) => left.occurred_at.localeCompare(right.occurred_at))
      })
    }, controller.signal, {
      tail: true,
      onEventsLost: (lost) => setStreamGap(lost.before.occurredAt),
    })
    return () => controller.abort()
  }, [selected, selectedLive, pageVisible])
  // Agents power the delegation tree node names; they rarely change.
  useEffect(() => {
    workspaceApi.listAllAgents().then((page) => setAgents(page.agents)).catch(() => { /* names fall back to ids */ })
  }, [])
  // The selected run's own project: detail endpoints (result, approval,
  // nudge, knowledge doubt actions) need it even when the header filter is the
  // global "All projects". Falls back to the filter for run ids the list
  // hasn't loaded yet. Declared before the effects that depend on it.
  const selectedProject = useMemo(
    () => rows.find((row) => row.id === selected)?.project ?? project.trim(),
    [rows, selected, project],
  )

  // Knowledge propositions resolve historical knowledge.used/hint.* events.
  // Scoped to the selected run's project (not the header filter): the global
  // listing spans projects, and the doubt actions target the run's own store.
  useEffect(() => {
    const projectID = selectedProject.trim()
    if (!projectID) { setKnowledgeItems(new Map()); return }
    observationApi.knowledge(projectID)
      .then((page) => {
        const map = new Map<string, KnowledgeItem>()
        for (const item of page.knowledge ?? []) map.set(item.id, item)
        setKnowledgeItems(map)
      })
      .catch(() => { /* bare ids stay as the fallback */ })
  }, [selectedProject, knowledgeRevision])
  // Verdict buttons need the caller's role. Kernels without /whoami are
  // legacy no-auth deployments — treated as operator (the kernel still
  // enforces the ladder server-side on the reconcile call itself).
  useEffect(() => { void whoami().then(setIdentity).catch(() => setIdentity(null)) }, [])
  const operator = identity === null || canReconcile(identity.role)
  // Terminate and nudge are RoleWriter behind the kernel gate — hide the
  // buttons for a read-mode user the same way (restart keeps showing: the
  // start-run endpoint authorizes per-operation below its flat reader gate).
  const writer = identity === null || ['writer', 'operator', 'admin'].includes(identity.role)
  // Manual knowledge verdicts need an actor id; fall back to a stable label
  // for anonymous/no-auth kernels (the server records it as-is in the event).
  const humanActorID = identity?.subject && identity.subject !== 'anonymous' ? identity.subject : 'human-ui'

  async function submitReconcile(op: UncertainOperation, effect: ReconcileEffect) {
    setBusy(true); setError('')
    try {
      await reconcile({
        project: op.project || project.trim(),
        run_id: op.run_id,
        operation_id: op.operation_id,
        effect,
        note: reconcileNote.trim() || undefined,
        actor_id: identity?.subject && identity.subject !== 'anonymous' ? identity.subject : 'human-ui',
        started_event_id: op.started_event_id,
      })
      setReconcileNote('')
      await Promise.all([refreshOps(), loadRun(selected, true)])
    } catch (failure) { setError(message(failure)) }
    finally { setBusy(false) }
  }

  async function decide(event: ObservationEvent, approved: boolean, response = '', values?: Record<string, unknown>) {
    const operationID = String(event.data?.operation_id ?? '')
    setBusy(true); setError('')
    let failure: ClientErrorModel | null = null
    try {
      const root = timeline.find((item) => item.type === 'run.started' && runID(item) === selected)
      const operation = event.data?.operation as Record<string, unknown> | undefined
      const approvalQuery = new URLSearchParams({ project: selectedProject, source_id: root?.source.id ?? '' })
      const response2 = await fetch(`${KERNEL_API}/v1/agent/runs/${encodeURIComponent(selected)}/approval?${approvalQuery}`, {
        method: 'POST', headers: { 'Content-Type': 'application/json', ...authHeaders() },
        body: JSON.stringify({ operation_id: operationID, arguments_hash: operation?.arguments_hash ?? String(event.data?.arguments_hash ?? ''), approved, actor_id: 'human-ui', reason: reason.trim(), response: response.trim(), values }),
      })
      if (!response2.ok) failure = parseErrorResponse(response2.status, await response2.text())
    } catch (thrown) {
      failure = clientErrorFromException(thrown)
    }
    if (failure) {
      // §5.4 «Сервер как источник истины»: подтверждение не показывается
      // успешным до серверного ответа. Устаревший запрос (H-07/H-09 — уже
      // отвечён/отменён/завершившийся Run; сервер отвечает typed-кодом
      // stale_request либо 409/410 и не применяет решение повторно)
      // объясняется, а состояние ниже перечитывается с сервера.
      setError(isStaleRequest(failure) || failure.status === 409 || failure.status === 410
        ? t('runs.hitl_stale', { detail: describeError(failure, locale) })
        : describeError(failure, locale))
    } else {
      await loadRun(selected, true)
    }
    // The answered question no longer marks the run — refresh the open set
    // и в stale-ветке: запрос мог закрыться на сервере параллельно.
    try {
      const open = await workspaceApi.listHumanRequests({ project: selectedProject || undefined, onlyOpen: true })
      setQuestionRuns(new Set((open.requests ?? []).map((request) => request.run_id)))
    } catch { /* best-effort */ }
    setBusy(false)
  }

  // Nudge is the escape hatch for a stuck provider call: it cancels the
  // in-flight request and retries the turn immediately (kernel.nudge signal).
  // The applied nudge lands in the journal as model.nudged, which is the
  // user-visible confirmation.
  async function nudge(turn: number) {
    setBusy(true); setError('')
    try {
      const root = timeline.find((item) => item.type === 'run.started' && runID(item) === selected)
      const query = new URLSearchParams({ project: selectedProject, source_id: root?.source.id ?? '' })
      const response = await fetch(`${KERNEL_API}/v1/agent/runs/${encodeURIComponent(selected)}/nudge?${query}`, {
        method: 'POST', headers: { 'Content-Type': 'application/json', ...authHeaders() },
        body: JSON.stringify({ turn, actor_id: identity?.subject && identity.subject !== 'anonymous' ? identity.subject : 'human-ui' }),
      })
      if (!response.ok) throw new Error(`${response.status} ${await response.text()}`)
      // Pull the trace right away instead of waiting for the 10s poll: the
      // workflow journals model.nudged within ~1–2s of the signal, and that
      // row is the user-visible confirmation the nudge worked.
      await loadRun(selected, true)
    } catch (failure) { setError(message(failure)) }
    finally { setBusy(false) }
  }

  // Prefer the run result (REST); evicted child runs have none — fall back
  // to the agent.summary event, which survives in the journal. Older summary
  // events are newline-collapsed, so restore the markdown structure.
  const summaryAnswer = (() => {
    const raw = timeline.find((e) => e.type === 'agent.summary')?.data
    const value = (raw as Record<string, unknown> | undefined)?.answer
    return typeof value === 'string' && value.trim() ? restoreMarkdownLines(value) : undefined
  })()
  const answer = ((result?.result as Record<string, unknown> | undefined)?.answer as string | undefined) ?? summaryAnswer
  const stages = (result?.result as Record<string, unknown> | undefined)?.stages
  const rootEvent = timeline.find((event) => event.type === 'run.started')
  const rawTitle = rootEvent?.data?.title
  const runTitle = typeof rawTitle === 'string' && rawTitle.trim() ? rawTitle.trim() : ''
  // Строка исполнителя/останова для Activity UI (§9.2): агент выбранного
  // рана и его строка списка — у карточки есть доступ и к тем, и к другому.
  const selectedRow = rows.find((row) => row.id === selected)
  // Ран уже завершён — плитки ожидания (ask_human, мандат, approval) остаются
  // видны как история, но без кнопок: решать некому, решение ответит 409.
  const pendingRunClosed = runIsTerminal(selectedRow?.status)
  const selectedAgentLabel = (selectedRow?.agentId && agents.find((a) => a.id === selectedRow.agentId)?.name) || selectedRow?.agentId || undefined
  // Team runs surface their rollup in the header (docs/agent-teams.md §9):
  // tokens/cost/rework come from team.completed; a team without it either
  // failed (team.failed names the broken step) or is still running.
  const teamStarted = timeline.find((event) => event.type === 'team.started')
  const teamDone = timeline.find((event) => event.type === 'team.completed')
  const teamFailedEvent = timeline.find((event) => event.type === 'team.failed')
  // Overview empty state: the tab opens by default, and until the run answers
  // (no answer/stages/result yet, no delegations or plan) it would render
  // nothing at all. Instead it onboards: current phase, progress counters and
  // where to watch the run live.
  const ownEvents = useMemo(
    () => timeline.filter((event) => runID(event) === selected),
    [timeline, selected])
  // The supervisor's integrated reconciliation verdict for this run: the
  // settled wall is replaced by ONE card (causes, remedies, what was
  // auto-closed) — the cognitive load the wall created is the supervisor's job
  // now. Re-triage records a new verdict whenever operations appear after an
  // earlier one; the newest verdict carries the current counts.
  const reconcileVerdict = useMemo(() => {
    for (let i = ownEvents.length - 1; i >= 0; i--) {
      const event = ownEvents[i]
      if (event.type === 'supervisor.verdict' && event.data?.kind === 'reconciliation') return event
    }
    return null
  }, [ownEvents])
  // The last rejected provider call of this run (route, masked credential,
  // request/response pair) — the overview's «запрос → ответ» button reads it.
  const callFailedEvent = useMemo(() => {
    for (let i = ownEvents.length - 1; i >= 0; i--) {
      if (ownEvents[i].type === 'model.call_failed') return ownEvents[i]
    }
    return null
  }, [ownEvents])
  // The run-review context (§6.3): the agent behind the run plus the run
  // id + project the supervisor's proposals cite as origin.
  const improveContext = useMemo(() => {
    const started = ownEvents.find((event) => event.type === 'run.started' && runID(event) === selected)
    const agentId = typeof started?.data?.agent_id === 'string' ? started.data.agent_id : ''
    const rowProject = rows.find((row) => row.id === selected)?.project
    return {
      agentId,
      context: { run_id: selected, project: rowProject || project },
    }
  }, [ownEvents, rows, selected, project])
  const overviewEmpty = typeof answer !== 'string' && !Array.isArray(stages) && result?.result === undefined
    && !ownEvents.some((event) => event.type === 'delegation.started' || event.type === 'plan.started' || event.type === 'plan.task.started')
  const overviewRunning = selectedLive || (!result && ownEvents.some((event) => event.type === 'run.started') && !ownEvents.some((event) => event.type === 'run.completed' || event.type === 'run.failed' || event.type === 'run.cancelled'))
  const overviewLast = ownEvents[ownEvents.length - 1]
  const overviewTurns = ownEvents.filter((event) => event.type === 'model.completed').length
  const overviewStartedAt = ownEvents.find((event) => event.type === 'run.started')?.occurred_at
  return (
    <div data-learn="page.runs" style={{ padding: '1rem' }}>
      {error && (
        <InlineNotification kind="error" title={t('action.error') ?? 'Error'} subtitle={error} onClose={() => setError('')} lowContrast style={{ marginBottom: '1rem' }} />
      )}

      <Grid>
        {/* Run list */}
        <Column sm={4} md={3} lg={4} style={{ minWidth: 0 }}>
          <div style={{ position: 'sticky', top: '3rem', maxHeight: 'calc(100vh - 4rem)', overflowY: 'auto' }}>
            <div style={{ padding: '0.5rem 0 0', borderBottom: '1px solid var(--tm-border)', position: 'sticky', top: 0, background: 'var(--tm-bg)', zIndex: 1 }}>
              <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '0.25rem' }}>
                {/* The bare «Запуски» title: the unfiltered list is capped at
                    RUNS_LIMIT, so the count was a meaningless hardcoded "100".
                    A count only informs when a filter narrows the window — then
                    it says how many of the loaded runs match. */}
                <Heading style={{ fontSize: '1rem' }}>
                  {(filter || initiatorPick || statusFilter || ageFilter || opsOnly)
                    ? t('runs.count', { count: String(visibleRuns.length) })
                    : t('runs.title')}
                </Heading>
                <div style={{ display: 'flex', gap: '0.25rem', alignItems: 'center' }}>
                  <button
                    onClick={() => setOpsOnly((value) => !value)}
                    disabled={opRunIds.ids.size === 0 && !opsOnly}
                    title={t('runs.ops_filter')}
                    aria-pressed={opsOnly}
                    style={{ background: opsOnly ? 'rgba(247,118,142,0.15)' : 'none', border: `1px solid ${opsOnly ? '#f7768e' : 'var(--tm-border)'}`, color: opsOnly ? '#f7768e' : 'var(--tm-text-2)', cursor: 'pointer', fontSize: '0.85rem', padding: '0.2rem 0.4rem', lineHeight: 1, borderRadius: '4px' }}
                  >⚠</button>
                  <button onClick={() => { setSelected(''); setTimeline([]); void loadRuns(true) }} disabled={busy} style={{ background: 'none', border: 'none', color: 'var(--tm-text-2)', cursor: 'pointer', fontSize: '1rem', padding: '0.25rem', lineHeight: 1, borderRadius: '4px' }} title="Refresh">↻</button>
                </div>
              </div>
              {/* ONE unified filter field, the artifacts pattern: the query
                  searches titles/ids AND offers the initiators (people, org
                  units) to pin; below it — two combos, statuses and age. The
                  old standalone ListFilter + initiator field were two controls
                  for one job. */}
              <div style={{ position: 'relative' }}>
                <ActorSuggestFilter
                  pick={initiatorPick}
                  onPick={setInitiatorPick}
                  onDraftChange={setFilter}
                  options={(needle) => initiatorSuggest(needle)}
                  placeholder={t('runs.filter_unified') ?? 'Поиск по названию, id или инициатору…'}
                  title={t('runs.filter_unified_hint') ?? 'Текст ищет по названию и id рана; если набранное совпадает с человеком или подразделением — можно закрепить точный фильтр по инициатору'}
                  kindLabels={{ user: t('runs.filter_kind_user') ?? 'сотрудник', unit: t('runs.filter_kind_unit') ?? 'подразделение' }}
                  inputStyle={{ fontSize: '0.8rem', padding: '0.4rem 0.6rem' }}
                />
              </div>
              <div style={{ display: 'flex', gap: '0.35rem', margin: '0.35rem 0 0.1rem', alignItems: 'center', flexWrap: 'nowrap' }}>
                {(runningCount > 0 || statusFilter === 'running') && (
                  <button
                    onClick={() => setStatusFilter(statusFilter === 'running' ? '' : 'running')}
                    title={t('runs.running_chip') ?? 'Выполняются сейчас'}
                    aria-pressed={statusFilter === 'running'}
                    style={{ background: statusFilter === 'running' ? 'rgba(115,201,144,0.15)' : 'none', border: `1px solid ${statusFilter === 'running' ? '#73c98f' : 'var(--tm-border)'}`, color: statusFilter === 'running' ? '#73c98f' : 'var(--tm-text-2)', cursor: 'pointer', fontSize: '0.72rem', padding: '0.3rem 0.45rem', lineHeight: 1, borderRadius: '4px', whiteSpace: 'nowrap', flexShrink: 0 }}
                  >⏳ {runningCount}</button>
                )}
                <select
                  value={statusFilter}
                  onChange={(e) => setStatusFilter(e.target.value as RunStatus | '')}
                  title={t('runs.filter_status') ?? 'Статус'}
                  style={{ background: 'var(--tm-bg)', border: '1px solid var(--tm-border)', borderRadius: '6px', color: 'var(--tm-text)', fontSize: '0.72rem', padding: '0.35rem 0.25rem', outline: 'none', flex: 1, minWidth: 0 }}
                >
                  <option value="">{t('runs.filter_status_all') ?? 'Все статусы'}</option>
                  <option value="running">{t('status.running') ?? 'running'}</option>
                  <option value="waiting">{t('runs.filter_status_waiting') ?? 'ждёт человека'}</option>
                  <option value="completed">{t('status.completed') ?? 'completed'}</option>
                  <option value="failed">{t('status.failed') ?? 'failed'}</option>
                  <option value="cancelled">{t('status.cancelled') ?? 'cancelled'}</option>
                </select>
                <select
                  value={ageFilter}
                  onChange={(e) => setAgeFilter(e.target.value as '' | 'today' | '3d' | 'week')}
                  title={t('runs.filter_age') ?? 'Время запуска'}
                  style={{ background: 'var(--tm-bg)', border: '1px solid var(--tm-border)', borderRadius: '6px', color: 'var(--tm-text)', fontSize: '0.72rem', padding: '0.35rem 0.25rem', outline: 'none', flex: 1, minWidth: 0 }}
                >
                  <option value="">{t('runs.filter_age_all') ?? 'За всё время'}</option>
                  <option value="today">{t('runs.filter_age_today') ?? 'За сегодня'}</option>
                  <option value="3d">{t('runs.filter_age_3d') ?? 'За 3 дня'}</option>
                  <option value="week">{t('runs.filter_age_week') ?? 'За неделю'}</option>
                </select>
                {(filter || initiatorPick || statusFilter || ageFilter) && (
                  <button
                    onClick={() => { setInitiatorPick(null); setStatusFilter(''); setAgeFilter(''); setFilter('') }}
                    title={t('common.clear_filters') ?? 'Сбросить фильтры'}
                    style={{ background: 'none', border: '1px solid var(--tm-border)', borderRadius: '4px', color: 'var(--tm-text-3)', cursor: 'pointer', fontSize: '0.72rem', padding: '0.25rem 0.4rem', lineHeight: 1, flexShrink: 0 }}
                  >✕</button>
                )}
              </div>
            </div>
            <div ref={runsListRef} style={{ display: 'flex', flexDirection: 'column', gap: '0.5rem' }}>
              {/* An empty list only means «no runs» after a real fetch landed
                  (runsLoaded): before that it is the loading skeleton — the
                  old blank-rows render showed «Запусков пока нет» during the
                  multi-second first load and on every remount. */}
              {rows.length === 0 && (runsLoaded ? (
                <Tile style={{ color: 'var(--tm-text-3)', textAlign: 'center' }}>{t('runs.no_runs') ?? 'No runs for this project'}</Tile>
              ) : (
                <SkeletonTiles rows={6} />
              ))}
              {visibleRuns.map((row) => {
                const agentName = row.agentId ? agents.find((a) => a.id === row.agentId)?.name : undefined
                // A phantom parent carries no trace behind it — no selection;
                // its own row (not the children) supplies agent and title, so
                // a real name outranks the «outside the journal» placeholder.
                const label = row.title || agentName || (row.phantom
                  ? (t('runs.phantom_label') ?? 'Родитель вне журнала')
                  : (row.depth > 0 ? `#${row.id.split('/').pop() ?? ''}` : row.id))
                return (
                <Tile
                  key={row.id}
                  data-run-id={row.id}
                  onClick={() => { if (!row.phantom) setSelected(row.id) }}
                  title={row.phantom ? (t('runs.phantom_hint') ?? 'Журнал не содержит событий этого запуска') : undefined}
                  className={`workspace-tile ${selected === row.id ? 'selected' : ''}`}
                  style={{ padding: '0.5rem 0.75rem', cursor: row.phantom ? 'default' : 'pointer', minWidth: 0, overflow: 'hidden', marginLeft: row.depth > 0 ? `${row.depth * 0.75}rem` : undefined }}
                >
                  <div style={{ fontWeight: 500, fontSize: '0.8rem', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                    {(() => {
                      const kids = childCount.get(row.id) ?? 0
                      if (!kids) return null
                      const open = expandedRuns.has(row.id)
                      return (
                        <button
                          type="button"
                          onClick={(e) => { e.stopPropagation(); toggleChildren(row.id) }}
                          title={open ? (t('runs.collapse_children') ?? 'Свернуть дочерние раны') : (t('runs.expand_children', { count: String(kids) }) ?? `Показать дочерние раны (${kids})`)}
                          style={{ background: 'none', border: 0, color: 'var(--tm-text-2)', cursor: 'pointer', fontSize: '0.7rem', padding: '0 0.35rem 0 0', verticalAlign: 'middle', display: 'inline-flex', alignItems: 'center', gap: '0.15rem' }}
                        >{open ? <ChevronDown size={14} /> : <ChevronRight size={14} />}{kids}</button>
                      )
                    })()}
                    {(() => {
                      const live = hiddenLiveKids.get(row.id) ?? 0
                      if (!live || expandedRuns.has(row.id)) return null
                      return (
                        <Tag type="blue" size="sm" title={t('runs.hidden_live', { count: String(live) })} style={{ marginRight: '0.4rem' }}>● {live}</Tag>
                      )
                    })()}
                    {row.depth > 0 && <span style={{ color: 'var(--tm-text-3)', marginRight: '0.25rem' }}>↳</span>}
                    {label}
                    {/* ⟳ N — how many times this chain restarted. Delegations
                     * stay out of it: they are counted by the expand control
                     * below the same way they always were. */}
                    {row.continuations > 0 && (
                      <span title={t('runs.chain_hint')} style={chainBadgeStyle}>⟳ {row.continuations}</span>
                    )}
                    {/* Rerun attempt of the same task (× 2, × 3 …): a restarted or
                     * re-delegated run is indistinguishable by title — the badge
                     * is the only at-a-glance marker of which attempt this is.
                     * Only shows on an attempt the chain could not fold (its head
                     * is outside the loaded window). */}
                    {row.attempt > 1 && (
                      <span
                        title={t('runs.attempt_title') ?? 'Which attempt of the original task this run is'}
                        style={{ ...childBadgeStyle, marginLeft: '0.35rem' }}
                      >× {row.attempt}</span>
                    )}
                  </div>
                  <div style={{ display: 'flex', alignItems: 'center', gap: '0.35rem', fontSize: '0.7rem', color: 'var(--tm-text-3)' }}>
                    <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{(row.agentId && agents.find((a) => a.id === row.agentId)?.name) || row.role || 'agent'} · <TimeHint value={row.at}>{shortTime(row.at)}</TimeHint></span>
                    {/* Project attribution in the global listing
                        (docs/activity-scoping.md §7): shows which project the
                        run worked in without narrowing the list. */}
                    {!project.trim() && row.project && <Tag type="gray" size="sm">{row.project}</Tag>}
                    {row.status === 'completed' && <Tag type="green" size="sm">{t('chat.delegation.completed')}</Tag>}
                    {row.status === 'failed' && <Tag type="red" size="sm">{t('chat.delegation.failed')}</Tag>}
                    {row.status === 'running' && <Tag type="blue" size="sm">{t('chat.delegation.running')}</Tag>}
                    {row.status === 'running' && writer && (
                      confirmStop === row.id ? (
                        <button
                          onClick={(e) => { e.stopPropagation(); void stopRun(row) }}
                          disabled={busy}
                          title={t('runs.stop_confirm') ?? 'Click again to force-stop'}
                          style={{ marginLeft: 'auto', flexShrink: 0, background: 'var(--tm-danger)', border: 'none', color: '#fff', cursor: busy ? 'wait' : 'pointer', fontSize: '0.62rem', padding: '0.05rem 0.3rem', borderRadius: '3px', lineHeight: 1.4 }}
                        >✓?</button>
                      ) : (
                        <button
                          onClick={(e) => { e.stopPropagation(); setConfirmStop(row.id) }}
                          title={`${t('runs.stop') ?? 'Stop'} — ${t('runs.stop_hint') ?? 'Force-stop the workflow; use when a run is stuck'}`}
                          style={{ marginLeft: 'auto', flexShrink: 0, background: 'none', border: '1px solid var(--tm-border)', color: 'var(--tm-text-3)', cursor: 'pointer', fontSize: '0.62rem', padding: '0.05rem 0.3rem', borderRadius: '3px', lineHeight: 1.4 }}
                        >■</button>
                      )
                    )}
                    {/* Restart a failed run of a task: the new attempt rebuilds
                        its input from the surviving task row (the workflow
                        input died with the execution) and inherits the
                        interrupted journal tail as its prior-tail block. A
                        direct API run without a task has nothing to restart
                        from — no button. */}
                    {row.status === 'failed' && row.taskId && (
                      <button
                        onClick={(e) => { e.stopPropagation(); void restartRun(row) }}
                        disabled={busy}
                        title={t('runs.restart_hint') ?? 'Запустить новую попытку этой задачи — продолжит с места остановки'}
                        style={{ marginLeft: 'auto', flexShrink: 0, background: 'none', border: '1px solid var(--tm-border)', color: 'var(--tm-text-2)', cursor: busy ? 'wait' : 'pointer', fontSize: '0.62rem', padding: '0.05rem 0.3rem', borderRadius: '3px', lineHeight: 1.4 }}
                      >{restarting === row.id ? '…' : '↻'}</button>
                    )}
                    {row.status === 'cancelled' && <Tag type="warm-gray" size="sm">{t('status.cancelled')}</Tag>}
                    {/* The ask badge only on a still-running row: a terminal run's
                        open ask row is a ghost the sweep cancels (the old
                        26-asks badge was exactly this graveyard). */}
                    {questionRuns.has(row.id) && row.status === 'running' && <Tag type="warm-gray" size="sm" title={t('runs.asks_human') ?? 'This run is waiting for a human answer'}>❓ {t('runs.asks_human') ?? 'asks you'}</Tag>}
                    {opRunIds.ids.has(row.id) && (
                      <Tag type="red" size="sm" title={t('runs.ops_tag_title')}>⚠ {opRunIds.subtreeCount.get(row.id) ?? 0}</Tag>
                    )}
                  </div>
                  {(row.title || agentName) && (
                    row.depth === 0 && row.actor
                      ? <div title={row.actor} style={{ fontSize: '0.65rem', color: 'var(--tm-muted)', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>👤 {userNameOf(row.actor)}</div>
                      : <div style={{ fontSize: '0.65rem', color: 'var(--tm-muted)', fontFamily: 'monospace', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{row.id}</div>
                  )}
                </Tile>
                )
              })}
            </div>
          </div>
        </Column>

        {/* Run detail — min-width: 0 lets the column shrink below the
         * min-content of long unbreakable strings in trace rows */}
        <Column sm={4} md={5} lg={12} style={{ minWidth: 0 }}>
          <Section level={3}>
            {!selected ? (
              <div style={{ textAlign: 'center', color: 'var(--tm-text-3)', padding: '3rem 1rem' }}>
                <Heading>{t('runs.select') ?? 'Select a run'}</Heading>
                <p style={{ marginTop: '0.5rem' }}>{t('runs.select_hint') ?? 'Click a run on the left to see its trace.'}</p>
              </div>
            ) : (
              <Stack gap={3}>
                <div>
                  <Heading style={{ fontSize: '1.1rem' }}>{runTitle || selected}</Heading>
                  {runTitle && (
                    <div style={{ fontSize: '0.7rem', color: 'var(--tm-muted)', fontFamily: 'monospace', marginTop: '0.25rem', overflowWrap: 'anywhere' }}>{selected}</div>
                  )}
                  {/* Attempt switcher of a continuation chain: the list shows
                      one row per chain, the card steps through its runs. */}
                  {attempts.length > 1 && attemptIndex >= 0 && (
                    <div style={{ display: 'flex', alignItems: 'center', gap: '0.3rem', marginTop: '0.45rem' }}>
                      <button
                        type="button"
                        onClick={() => gotoAttempt(attemptIndex - 1)}
                        disabled={attemptIndex <= 0}
                        aria-label={t('runs.attempt_prev') ?? 'Previous attempt'}
                        style={{ background: 'none', border: '1px solid var(--tm-border)', borderRadius: '4px', color: 'var(--tm-text-2)', cursor: attemptIndex > 0 ? 'pointer' : 'default', opacity: attemptIndex > 0 ? 1 : 0.4, padding: '0.1rem', display: 'inline-flex' }}
                      ><ChevronLeft size={14} /></button>
                      <span title={t('runs.chain_hint')} style={{ fontSize: '0.85rem', color: 'var(--tm-text-2)', fontFamily: 'monospace', fontWeight: 600 }}>⟳ {attemptIndex + 1}/{attempts.length}</span>
                      <button
                        type="button"
                        onClick={() => gotoAttempt(attemptIndex + 1)}
                        disabled={attemptIndex >= attempts.length - 1}
                        aria-label={t('runs.attempt_next') ?? 'Next attempt'}
                        style={{ background: 'none', border: '1px solid var(--tm-border)', borderRadius: '4px', color: 'var(--tm-text-2)', cursor: attemptIndex < attempts.length - 1 ? 'pointer' : 'default', opacity: attemptIndex < attempts.length - 1 ? 1 : 0.4, padding: '0.1rem', display: 'inline-flex' }}
                      ><ChevronRight size={14} /></button>
                    </div>
                  )}
                  {(() => {
                    const root = timeline.find((item) => item.type === 'run.started' && runID(item) === selected)
                    const actor = root?.context?.actor?.id
                    if (!actor) return null
                    return (
                      <div title={actor} style={{ fontSize: '0.75rem', color: 'var(--tm-text-3)', marginTop: '0.3rem' }}>
                        {t('runs.initiator') ?? 'Started by'}: <strong style={{ color: 'var(--tm-text-2)' }}>{userNameOf(actor)}</strong>
                      </div>
                    )
                  })()}
                  {teamStarted && (
                    <div style={{ display: 'flex', gap: '0.4rem', alignItems: 'center', flexWrap: 'wrap', marginTop: '0.4rem' }}>
                      <Tag type="cyan" size="sm">👥 {String(teamStarted.data?.team_name ?? teamStarted.data?.team_id ?? '')}</Tag>
                      {typeof teamStarted.data?.version === 'string' && teamStarted.data.version && <Tag type="gray" size="sm">v{teamStarted.data.version}</Tag>}
                      {teamDone ? (
                        <>
                          <Tag type="green" size="sm">{t('chat.delegation.completed')}</Tag>
                          {typeof teamDone.data?.total_tokens === 'number' && <Tag type="gray" size="sm">{teamDone.data.total_tokens} tok</Tag>}
                          {typeof teamDone.data?.cost_usd === 'number' && <Tag type="gray" size="sm">${teamDone.data.cost_usd.toFixed(4)}</Tag>}
                          {typeof teamDone.data?.rework_rounds === 'number' && teamDone.data.rework_rounds > 0 && (
                            <Tag type="purple" size="sm">{t('runs.event.team_rework_rounds', { count: String(teamDone.data.rework_rounds) })}</Tag>
                          )}
                        </>
                      ) : teamFailedEvent ? (
                        <Tag type="red" size="sm">{t('runs.event.team_failed')}{typeof teamFailedEvent.data?.step === 'string' && teamFailedEvent.data.step ? ` · ${teamFailedEvent.data.step}` : ''}</Tag>
                      ) : (
                        <Tag type="blue" size="sm">{t('chat.delegation.running')}</Tag>
                      )}
                    </div>
                  )}
                </div>

                {/* Detail tabs — trace, trajectory and budget are peer views of
                    the same run; the bar sits right under the title so switching
                    views never depends on content length. Actionable cards
                    (approvals, questions, reconcile) stay visible on every
                    view, directly under the bar. */}
                <div style={{ display: 'flex', gap: 0, borderBottom: '1px solid var(--tm-border)', marginBottom: '0.5rem', flexWrap: 'wrap' }}>
                  {([
                    { key: 'overview' as RunView, label: t('runs.view_overview') ?? 'Overview', badge: selectedOps.length > 0 ? `⚠ ${selectedOps.length}` : '' },
                    { key: 'trace' as RunView, label: t('runs.trace') ?? 'Trace', badge: String(trace.visible.length) },
                    { key: 'control' as RunView, label: t('runs.view_control') ?? 'Control', badge: '' },
                    { key: 'trajectory' as RunView, label: t('runs.trajectory') ?? 'Trajectory', badge: '' },
                    { key: 'budget' as RunView, label: t('runs.task_budget') ?? 'Budget', badge: '' },
                  ]).map((v) => (
                    <button
                      key={v.key}
                      onClick={() => setView(v.key)}
                      style={{
                        padding: '0.5rem 1rem', background: view === v.key ? 'var(--tm-elevated)' : 'transparent',
                        border: 'none', borderBottom: view === v.key ? '2px solid var(--tm-teal)' : '2px solid transparent',
                        color: view === v.key ? 'var(--tm-teal)' : 'var(--tm-text-3)', cursor: 'pointer', fontSize: '0.8rem', fontWeight: 600,
                        display: 'flex', alignItems: 'center', gap: '0.35rem',
                      }}
                    >
                      {v.label}
                      {v.badge && <span style={{ fontSize: '0.7rem', fontWeight: 400 }}>{v.badge}</span>}
                    </button>
                  ))}
                </div>

                {/* Pending approvals and human questions */}
                {pending.length > 0 && error && (
                  <InlineNotification kind="error" title={t('action.error') ?? 'Error'} subtitle={error} onClose={() => setError('')} lowContrast style={{ marginBottom: '0.75rem' }} />
                )}
                {streamGap && (
                  /* S-04/S-10: пропуск событий при восстановлении показан
                     явно — лента может быть неполной, это не молчит. */
                  <InlineNotification
                    kind="warning"
                    title={t('runs.live.gap_title') ?? 'Events skipped'}
                    subtitle={t('runs.live.gap', { at: streamGap })}
                    onClose={() => setStreamGap(null)}
                    lowContrast
                    style={{ marginBottom: '0.75rem' }}
                  />
                )}
                {pending.map((event) => {
                  const details = event.data?.details as Record<string, unknown> | undefined
                  const operation = event.data?.operation as Record<string, unknown> | undefined
                  const operationArgs = operation?.arguments as Record<string, unknown> | undefined
                  const command = operationArgs?.command
                  const risk = event.data?.risk as Record<string, unknown> | undefined
                  const isHuman = event.type === 'human.requested'
                  // Запрос полномочий (execution.mandate.request): решение
                  // approve/reject применяет мандат-эффект на сервере, поэтому
                  // кнопки опций ask_human (они шлют approved=true для любой
                  // опции) сюда не подходят — только да/нет.
                  const isMandate = isHuman && event.data?.kind === 'mandate_request'
                  // Помощь в браузере (§9): человек работает в живой вкладке
                  // агента — вместо свободного ответа панель с пробросом ввода.
                  const isBrowserHelp = isHuman && event.data?.kind === 'browser_help'
                  const browserHelpRun = typeof event.context?.run === 'string' ? event.context.run : ''
                  const options = Array.isArray(event.data?.options) ? (event.data?.options as unknown[]).map((o) => String(o)) : []
                  const schema = (event.data?.schema && typeof event.data.schema === 'object' && !Array.isArray(event.data.schema)) ? event.data.schema as FormSchema : undefined
                  return (
                    <Tile key={event.event_id} style={{ borderLeft: `3px solid ${isHuman ? 'var(--tm-amber)' : '#e6b85c'}` }}>
                      <Heading style={{ fontSize: '0.875rem' }}>{isMandate ? `🔑 ${t('runs.mandate_request') ?? 'Mandate request'}` : isBrowserHelp ? `🌐 ${t('browser.handoff_heading') ?? 'Agent asks for help in the browser'}` : isHuman ? `❓ ${t('runs.human_question') ?? 'Agent asks'}` : `⚠ ${t('runs.approval_required') ?? 'Approval Required'}`}</Heading>
                      {isMandate ? (
                        <>
                          <div className="runs-question-body" style={{ fontSize: '0.9rem', margin: '0.5rem 0' }}>
                            <Markdown content={String(event.data?.question ?? '')} />
                          </div>
                          {Boolean(event.data?.context) && (
                            <div style={{ fontSize: '0.8rem', color: 'var(--tm-text-2)', margin: '0 0 0.5rem' }}>
                              <Markdown content={String(event.data?.context)} />
                            </div>
                          )}
                          {pendingRunClosed ? (
                            <Tag type="warm-gray" size="sm" style={{ marginTop: '0.5rem' }}>{t('runs.question_run_finished') ?? 'Run finished — the question is closed'}</Tag>
                          ) : (
                            <>
                              <div style={{ marginTop: '0.75rem' }}>
                                <TextInput id="mandate-note" labelText={t('runs.decision_note') ?? 'Decision note'} value={reason} onChange={(e: React.ChangeEvent<HTMLInputElement>) => setReason(e.target.value)} />
                              </div>
                              <Stack orientation="horizontal" gap={2} style={{ marginTop: '0.5rem' }}>
                                <Button onClick={() => void decide(event, true)} disabled={busy}>{t('runs.approve') ?? 'Approve'}</Button>
                                <Button kind="secondary" onClick={() => void decide(event, false)} disabled={busy}>{t('runs.reject') ?? 'Reject'}</Button>
                              </Stack>
                            </>
                          )}
                        </>
                      ) : isBrowserHelp ? (
                        <>
                          <div className="runs-question-body" style={{ fontSize: '0.9rem', margin: '0.5rem 0' }}>
                            <Markdown content={String(event.data?.question ?? '')} />
                          </div>
                          {Boolean(event.data?.url) && (
                            <div style={{ fontSize: '0.8rem', color: 'var(--tm-text-2)', margin: '0 0 0.5rem' }}>
                              <Markdown content={String(event.data?.url)} />
                            </div>
                          )}
                          {pendingRunClosed ? (
                            <Tag type="warm-gray" size="sm" style={{ marginTop: '0.5rem' }}>{t('runs.question_run_finished') ?? 'Run finished — the question is closed'}</Tag>
                          ) : (
                            <BrowserHandoffPanel
                              project={project}
                              runId={browserHelpRun}
                              onDone={(note) => { void decide(event, true, note || t('browser.handoff_done_default')) }}
                            />
                          )}
                          {!pendingRunClosed && (
                            <Stack orientation="horizontal" gap={2} style={{ marginTop: '0.5rem' }}>
                              <Button kind="secondary" onClick={() => void decide(event, false)} disabled={busy}>{t('runs.cancel_question') ?? 'Cancel question'}</Button>
                            </Stack>
                          )}
                        </>
                      ) : isHuman ? (
                        <>
                          <div className="runs-question-body" style={{ fontSize: '0.9rem', margin: '0.5rem 0' }}>
                            <Markdown content={String(event.data?.question ?? '')} />
                          </div>
                          {Boolean(event.data?.context) && (
                            <div style={{ fontSize: '0.8rem', color: 'var(--tm-text-2)', margin: '0 0 0.5rem' }}>
                              <Markdown content={String(event.data?.context)} />
                            </div>
                          )}
                          {!pendingRunClosed && options.length > 0 && !schema && (
                            // flex-wrap over the container width; a single option longer
                            // than the row compresses to an ellipsis (full text on hover)
                            // instead of stretching the screen.
                            <div style={{ display: 'flex', flexWrap: 'wrap', gap: '0.4rem', marginTop: '0.5rem', maxWidth: '100%' }}>
                              {options.map((option) => (
                                <Button key={option} size="sm" className="runs-option-btn" style={{ flex: '0 1 auto', minWidth: 0, maxWidth: '100%' }} title={option} onClick={() => void decide(event, true, option)} disabled={busy}>{option}</Button>
                              ))}
                            </div>
                          )}
                          {schema && !pendingRunClosed && (
                            <HumanForm
                              schema={schema}
                              disabled={busy}
                              submitLabel={t('runs.send_answer') ?? 'Send'}
                              onValidSubmit={(values) => { void decide(event, true, '', values) }}
                            />
                          )}
                          {!schema && !pendingRunClosed && (
                            <div style={{ marginTop: '0.75rem' }}>
                              <TextInput id="human-answer" labelText={t('runs.answer_label') ?? 'Your answer'} value={reason} onChange={(e: React.ChangeEvent<HTMLInputElement>) => setReason(e.target.value)} placeholder={t('runs.answer_placeholder') ?? 'Type a free-form answer…'} />
                            </div>
                          )}
                          {pendingRunClosed ? (
                            <Tag type="warm-gray" size="sm" style={{ marginTop: '0.5rem' }}>{t('runs.question_run_finished') ?? 'Run finished — the question is closed'}</Tag>
                          ) : (
                            <Stack orientation="horizontal" gap={2} style={{ marginTop: '0.5rem' }}>
                              {/* The schema form carries its own validated send
                                  button — a second Send here would submit without
                                  the form's values; only the free-form answer
                                  needs the outer one. */}
                              {!schema && <Button onClick={() => void decide(event, true)} disabled={busy}>{t('runs.send_answer') ?? 'Send'}</Button>}
                              <Button kind="secondary" onClick={() => void decide(event, false)} disabled={busy}>{t('runs.cancel_question') ?? 'Cancel question'}</Button>
                            </Stack>
                          )}
                        </>
                      ) : (
                        <>
                          <p style={{ fontSize: '0.875rem', margin: '0.5rem 0' }}>{String(operation?.summary ?? event.data?.reason ?? event.data?.action ?? t('runs.approval_requested') ?? 'Agent requested approval')}</p>
                          {details && (
                            <>
                              <Tag type="warm-gray" size="sm">{String(details.tool)}</Tag>
                              <Tag type="gray" size="sm">{t('runs.risk', { level: String(risk?.level ?? 'unknown') })}</Tag>
                              <pre style={{ background: 'var(--tm-raised)', color: 'var(--tm-text)', padding: '0.5rem', fontSize: '0.75rem', marginTop: '0.5rem', borderRadius: '4px', maxWidth: '100%', overflowX: 'auto' }}>
                                {Array.isArray(command) ? command.join(' ') : json(operation?.arguments ?? details)}
                              </pre>
                            </>
                          )}
                          {pendingRunClosed ? (
                            <Tag type="warm-gray" size="sm" style={{ marginTop: '0.75rem' }}>{t('runs.question_run_finished') ?? 'Run finished — the question is closed'}</Tag>
                          ) : (
                            <>
                              <div style={{ marginTop: '0.75rem' }}>
                                <TextInput id="decision-note" labelText={t('runs.decision_note') ?? 'Decision note'} value={reason} onChange={(e: React.ChangeEvent<HTMLInputElement>) => setReason(e.target.value)} />
                              </div>
                              <Stack orientation="horizontal" gap={2} style={{ marginTop: '0.5rem' }}>
                                <Button onClick={() => void decide(event, true)} disabled={busy}>{t('runs.approve') ?? 'Approve'}</Button>
                                <Button kind="secondary" onClick={() => void decide(event, false)} disabled={busy}>{t('runs.reject') ?? 'Reject'}</Button>
                              </Stack>
                            </>
                          )}
                        </>
                      )}
                    </Tile>
                  )
                })}

                {/* Failure reconciliation — uncertain operations of this run and
                    its delegated children (docs/failure-reconciliation.md). The
                    verdict is recorded next to the trace that produced the
                    uncertainty; unlike approvals it never resumes the run.
                    Long runs pile up dozens of same-cause operations: they are
                    grouped by (reason × tool × agent) with a bulk verdict per
                    group, so one decision closes the wall instead of dozens of
                    separate cards. */}
                {selectedOps.length > 0 && reconcileVerdict && (() => {
                  // The supervisor already reconciled this wall: one integrated
                  // card (causes, remedies, what was auto-closed) instead of the
                  // raw per-op wall. The remaining selectedOps here are ops that
                  // appeared AFTER the verdict — still grouped and bulkable.
                  const needsAttention = reconcileVerdict.data?.needs_attention === true
                  const causes = Array.isArray(reconcileVerdict.data?.causes) ? reconcileVerdict.data.causes as string[] : []
                  const remedies = Array.isArray(reconcileVerdict.data?.remedies) ? reconcileVerdict.data.remedies as string[] : []
                  const fresh = selectedOps.length
                  // This card is the supervisor's ALREADY-APPLIED verdict: the
                  // operations are settled, nothing is waiting on the reader —
                  // informational analysis, so neutral gray, not alarm red.
                  return (
                    <Tile style={{ borderLeft: `3px solid ${needsAttention ? 'var(--tm-border-strong)' : '#9ece6a'}` }}>
                      <Heading style={{ fontSize: '0.875rem', display: 'flex', alignItems: 'center', gap: '0.5rem' }}>
                        🛰 {t('runs.reconcile_supervisor_title')}
                        {needsAttention
                          ? <Tag type="warm-gray" size="sm">{t('runs.reconcile_attention')}</Tag>
                          : <Tag type="green" size="sm">{t('runs.reconcile_no_attention')}</Tag>}
                      </Heading>
                      <p style={{ fontSize: '0.85rem', color: 'var(--tm-text)', margin: '0.5rem 0' }}>{String(reconcileVerdict.data?.summary ?? '')}</p>
                      {causes.length > 0 && (
                        <div style={{ fontSize: '0.8rem', marginBottom: '0.4rem' }}>
                          <strong style={{ color: 'var(--tm-text-2)' }}>{t('runs.reconcile_causes')}:</strong>
                          <ul style={{ margin: '0.25rem 0 0 1rem', padding: 0 }}>
                            {causes.map((cause, i) => <li key={i} style={{ marginBottom: '0.15rem' }}>{cause}</li>)}
                          </ul>
                        </div>
                      )}
                      {remedies.length > 0 && (
                        <div style={{ fontSize: '0.8rem', marginBottom: '0.4rem' }}>
                          <strong style={{ color: 'var(--tm-text-2)' }}>{t('runs.reconcile_remedies')}:</strong>
                          <ul style={{ margin: '0.25rem 0 0 1rem', padding: 0 }}>
                            {remedies.map((remedy, i) => <li key={i} style={{ marginBottom: '0.15rem' }}>{remedy}</li>)}
                          </ul>
                        </div>
                      )}
                      <p style={{ fontSize: '0.75rem', color: 'var(--tm-text-3)', margin: '0.25rem 0 0.5rem' }}>
                        {t('runs.reconcile_closed', { applied: String(reconcileVerdict.data?.applied ?? 0), total: String(reconcileVerdict.data?.operations ?? 0) })}
                      </p>
                      {fresh > 0 && (
                        <p style={{ fontSize: '0.75rem', color: 'var(--tm-text-2)', margin: '0 0 0.5rem' }}>
                          {t('runs.reconcile_fresh', { count: String(fresh) })}
                        </p>
                      )}
                    </Tile>
                  )
                })()}

                {selectedOps.length > 0 && (() => {
                  const signature = (op: UncertainOperation) => `${op.reason}|${op.tool}|${op.agent_id ?? ''}|${op.error_type ?? ''}`
                  const groups = new Map<string, UncertainOperation[]>()
                  for (const op of selectedOps) {
                    const sig = signature(op)
                    const list = groups.get(sig) ?? []
                    list.push(op)
                    groups.set(sig, list)
                  }
                  const opGroups = [...groups.entries()]
                    .map(([sig, ops]) => ({ sig, ops }))
                    .sort((a, b) => b.ops.length - a.ops.length || (a.ops[0].started_at < b.ops[0].started_at ? -1 : 1))
                  const bulkReconcile = async (ops: UncertainOperation[], effect: ReconcileEffect) => {
                    setBusy(true); setError('')
                    setBulkProgress({ done: 0, total: ops.length })
                    let failed = 0
                    try {
                      for (const op of ops) {
                        try {
                          await reconcile({
                            project: op.project || project.trim(),
                            run_id: op.run_id,
                            operation_id: op.operation_id,
                            effect,
                            note: reconcileNote.trim() || t('operations.bulk_note_default'),
                            actor_id: identity?.subject && identity.subject !== 'anonymous' ? identity.subject : 'human-ui',
                            started_event_id: op.started_event_id,
                          })
                        } catch { failed++ }
                        setBulkProgress((p) => (p ? { ...p, done: p.done + 1 } : p))
                      }
                      await Promise.all([refreshOps(), loadRun(selected, true)])
                      if (failed) setError(t('operations.bulk_partial', { failed: String(failed), total: String(ops.length) }))
                    } catch (f) { setError(message(f)) }
                    finally { setBulkProgress(null); setBusy(false) }
                  }
                  return (
                  <Tile style={{ borderLeft: '3px solid #f7768e' }}>
                    <Heading style={{ fontSize: '0.875rem', display: 'flex', alignItems: 'center', gap: '0.5rem' }}>
                      ⚠ {t('runs.reconcile_title')}
                      <Tag type="red" size="sm">{selectedOps.length}</Tag>
                    </Heading>
                    <p style={{ fontSize: '0.8rem', color: 'var(--tm-text-2)', margin: '0.25rem 0 0.75rem' }}>
                      {selectedOps.length > 2 ? t('operations.group_hint') : t('operations.check_external')}
                    </p>
                    <Stack gap={3}>
                      {opGroups.map(({ sig, ops }) => {
                        const first = ops[0]
                        const info = toolInfo(first.tool, first.server)
                        const grouped = ops.length > 1
                        const collapsed = grouped && !expandedGroups.has(sig)
                        const times = ops.map((o) => o.started_at).sort()
                        const bulk = (
                          <div style={{ display: 'flex', gap: '0.4rem', flexWrap: 'wrap', alignItems: 'center' }}>
                            {(['occurred', 'none', 'unknown'] as ReconcileEffect[]).map((effect) => (
                              <Button
                                key={effect}
                                size="sm"
                                kind={effect === 'none' ? 'danger' : effect === 'occurred' ? 'primary' : 'secondary'}
                                disabled={busy || !operator}
                                onClick={() => void bulkReconcile(ops, effect)}
                              >
                                {effect === 'occurred' ? t('operations.happened') : effect === 'none' ? t('operations.did_not_happen') : t('operations.unknown_verdict')}
                              </Button>
                            ))}
                            {bulkProgress && (
                              <span style={{ fontSize: '0.72rem', color: 'var(--tm-text-3)' }}>
                                {t('operations.bulk_progress', { done: String(bulkProgress.done), total: String(bulkProgress.total) })}
                              </span>
                            )}
                          </div>
                        )
                        return (
                          <div key={sig}>
                            {grouped && (
                              <div style={{ padding: '0.6rem 0.75rem', background: 'var(--tm-raised)', borderRadius: '6px', minWidth: 0, marginBottom: collapsed ? 0 : '0.5rem' }}>
                                <div style={{ display: 'flex', alignItems: 'center', gap: '0.4rem', flexWrap: 'wrap', fontSize: '0.85rem' }}>
                                  <span>{info.icon}</span>
                                  <strong>{info.label}</strong>
                                  <Tag type="gray" size="sm">× {ops.length}</Tag>
                                  <Tag type="red" size="sm">{REASON_KEYS[first.reason] ? t(REASON_KEYS[first.reason]) : first.reason}</Tag>
                                  									{first.agent_id && <Tag type="cool-gray" size="sm" title={first.agent_id}>{agents.find((a) => a.id === first.agent_id)?.name ?? first.agent_id}</Tag>}
                                  <span style={{ color: 'var(--tm-text-3)', fontSize: '0.7rem' }}><TimeHint value={times[0]}>{shortTime(times[0])}</TimeHint> — <TimeHint value={times[times.length - 1]}>{shortTime(times[times.length - 1])}</TimeHint></span>
                                  <button
                                    onClick={() => setExpandedGroups((prev) => {
                                      const next = new Set(prev)
                                      if (next.has(sig)) next.delete(sig)
                                      else next.add(sig)
                                      return next
                                    })}
                                    style={{ background: 'none', border: '1px solid var(--tm-border)', borderRadius: '4px', color: 'var(--tm-text-2)', cursor: 'pointer', fontSize: '0.65rem', padding: '0.1rem 0.4rem' }}
                                  >
                                    {collapsed ? t('operations.expand_group', { count: String(ops.length) }) : t('operations.collapse_group')}
                                  </button>
                                </div>
                                <div style={{ marginTop: '0.5rem' }}>{bulk}</div>
                              </div>
                            )}
                            {!collapsed && ops.map((op) => {
                              const info = toolInfo(op.tool, op.server)
                              const turn = turnOf(op.operation_id)
                              const look = whereToLook(op, t)
                              const delegated = op.error_type === 'delegated_run_failed'
                              return (
                          <div key={op.operation_id} style={{ padding: '0.75rem', background: 'var(--tm-raised)', borderRadius: '6px', minWidth: 0, marginTop: grouped ? '0.5rem' : 0 }}>
                            <div style={{ display: 'flex', alignItems: 'center', gap: '0.4rem', flexWrap: 'wrap', fontSize: '0.85rem' }}>
                              <span>{info.icon}</span>
                              <strong style={{ minWidth: 0, overflowWrap: 'anywhere' }}>{info.label}</strong>
                              <Tag type="gray" size="sm">{info.category}</Tag>
                              {turn && <Tag type="cool-gray" size="sm">{t('operations.turn_n', { turn })}</Tag>}
                              <Tag type="red" size="sm">{REASON_KEYS[op.reason] ? t(REASON_KEYS[op.reason]) : op.reason}</Tag>
                              {op.state === 'in_flight' && <Tag type="blue" size="sm">{t('runs.ops_in_flight')}</Tag>}
                              <span style={{ color: 'var(--tm-text-3)', fontSize: '0.7rem', marginLeft: 'auto', flexShrink: 0 }}><TimeHint value={op.started_at}>{shortTime(op.started_at)}</TimeHint></span>
                            </div>
                            <p style={{ fontSize: '0.8rem', color: 'var(--tm-text)', margin: '0.5rem 0' }}>
                              {delegated ? t('operations.delegated_notice', { run: op.child_run_id ?? '' }) : t('operations.agent_notice')}
                            </p>
                            {delegated && (op.child_ops_total ?? 0) > 0 && (
                              <p style={{ fontSize: '0.75rem', color: 'var(--tm-text-3)', margin: '0 0 0.25rem' }}>
                                {t('operations.delegated_stats', { total: String(op.child_ops_total ?? 0), unresolved: String(op.child_ops_unresolved ?? 0) })}
                              </p>
                            )}
                            {op.error_detail && (
                              <pre style={{ background: 'var(--tm-surface)', color: '#f7768e', padding: '0.5rem', fontSize: '0.7rem', marginTop: '0.25rem', borderRadius: '4px', maxWidth: '100%', overflowX: 'auto', whiteSpace: 'pre-wrap', overflowWrap: 'anywhere', margin: '0.25rem 0' }}>{op.error_detail}</pre>
                            )}
                            {op.arguments && (
                              <pre style={{ background: 'var(--tm-surface)', color: 'var(--tm-text)', padding: '0.5rem', fontSize: '0.7rem', borderRadius: '4px', maxWidth: '100%', overflowX: 'auto', whiteSpace: 'pre-wrap', overflowWrap: 'anywhere', margin: '0.25rem 0' }}>{op.arguments}</pre>
                            )}
                            <p style={{ fontSize: '0.75rem', color: 'var(--tm-text-3)', margin: '0.25rem 0 0.5rem' }}>{look.icon} {look.text}</p>
                            <div style={{ fontSize: '0.65rem', color: 'var(--tm-muted)', fontFamily: 'monospace', overflowWrap: 'anywhere', margin: '0 0 0.5rem' }}>{op.operation_id}</div>
                            <div style={{ display: 'flex', gap: '0.5rem', flexWrap: 'wrap', alignItems: 'center' }}>
                              {op.child_run_id && <Button size="sm" kind="tertiary" onClick={() => setSelected(op.child_run_id ?? '')}>{t('operations.open_child_run')}</Button>}
                              {(['occurred', 'none', 'unknown'] as ReconcileEffect[]).map((effect) => (
                                <Button
                                  key={effect}
                                  size="sm"
                                  kind={effect === 'none' ? 'danger' : effect === 'occurred' ? 'primary' : 'secondary'}
                                  disabled={busy || !operator}
                                  onClick={() => void submitReconcile(op, effect)}
                                >
                                  {effect === 'occurred' ? t('operations.happened') : effect === 'none' ? t('operations.did_not_happen') : t('operations.unknown_verdict')}
                                </Button>
                              ))}
                            </div>
                            {!operator && <p style={{ fontSize: '0.75rem', color: 'var(--tm-text-3)', marginTop: '0.5rem', marginBottom: 0 }}>{t('operations.operator_required')}</p>}
                          </div>
                              )
                            })}
                          </div>
                        )
                      })}
                    </Stack>
                    <div style={{ marginTop: '0.75rem' }}>
                      <TextInput id="reconcile-note" labelText={t('operations.what_did_you_find')} value={reconcileNote} onChange={(e: React.ChangeEvent<HTMLInputElement>) => setReconcileNote(e.target.value)} placeholder={t('operations.find_placeholder')} />
                    </div>
                  </Tile>
                  )
                })()}

                {view === 'overview' && (<>
                {/* Empty-state onboarding: the overview tab opens by default,
                    and until the run answers it would be blank. Show the current
                    phase, progress counters and where to watch the run live. */}
                {overviewEmpty && !busy && (
                  <Tile>
                    <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', marginBottom: '0.5rem', flexWrap: 'wrap' }}>
                      <Heading style={{ fontSize: '0.875rem' }}>{overviewRunning ? t('runs.overview.in_progress') : t('runs.overview.no_result_yet')}</Heading>
                      {overviewRunning && <Tag type="blue" size="sm">{t('chat.delegation.running')}</Tag>}
                    </div>
                    {overviewRunning && overviewStartedAt && (
                      <p style={{ fontSize: '0.8rem', color: 'var(--tm-text-2)', margin: '0 0 0.5rem' }}>
                        ⏱ {t('runs.overview.elapsed', { time: formatDuration(Math.max(0, nowTick - Date.parse(overviewStartedAt)), t) })}
                      </p>
                    )}
                    {overviewLast && (() => {
                      const info = eventSummary(overviewLast, t, (id) => knowledgeItems.get(id)?.proposition, locale)
                      const liveModel = overviewRunning && overviewLast.type === 'model.started' && tokenMetrics
                      return (
                        <div style={{ display: 'flex', alignItems: 'center', gap: '0.4rem', flexWrap: 'wrap', padding: '0.5rem 0.75rem', background: 'var(--tm-raised)', borderRadius: '6px', fontSize: '0.8rem', marginBottom: '0.75rem' }}>
                          <span style={{ color: info.color }}>{info.icon}</span>
                          <strong>{info.label}</strong>
                          {info.detail && <span style={{ color: 'var(--tm-text-3)', minWidth: 0, overflowWrap: 'anywhere' }}>{info.detail}</span>}
                          {liveModel && tokenMetrics.tool && <span style={{ color: 'var(--tm-text-3)' }}>⚙ {tokenMetrics.tool}</span>}
                          {liveModel && tokenMetrics.approxTokens > 0 && <span style={{ color: 'var(--tm-text-3)' }}>~{tokenMetrics.approxTokens} tok</span>}
                          {liveModel && tokenMetrics.tps > 0 && <span style={{ color: 'var(--tm-text-3)' }}>{tokenMetrics.tps} tok/s</span>}
                          {liveModel && tokenMetrics.streaming && <Tag type="green" size="sm">{t('runs.live.alive')}</Tag>}
                          <Tag type="gray" size="sm">{pluralT(t, locale, 'runs.events_n', ownEvents.length)}</Tag>
                          {overviewTurns > 0 && <Tag type="gray" size="sm">{pluralT(t, locale, 'runs.turns_n', overviewTurns)}</Tag>}
                        </div>
                      )
                    })()}
                    <p style={{ fontSize: '0.8rem', color: 'var(--tm-text-2)', margin: '0 0 0.75rem' }}>{t('runs.overview.hint')}</p>
                    <div style={{ display: 'flex', gap: '0.5rem', flexWrap: 'wrap' }}>
                      <Button size="sm" kind="secondary" onClick={() => setView('trace')}>{t('runs.overview.open_trace')}</Button>
                      {callFailedEvent && (
                        <Button size="sm" kind="danger" onClick={() => setCallReportOpen(true)}>
                          {t('runs.call_report') ?? 'Запрос → Ответ'}
                        </Button>
                      )}
                      {improveContext.agentId && (
                        <Button size="sm" kind="secondary" onClick={() => setImproveOpen(true)}>
                          {t('runs.review.action') ?? 'Study and suggest improvements'}
                        </Button>
                      )}
                    </div>
                  </Tile>
                )}

                {/* The initiating request: what this run was asked to do — the
                    first thing a reader needs on the overview, before any
                    answer or graph makes sense. For delegated children the
                    parent's plan.task.started/delegation.started prompt is the
                    same text; the run.started copy covers every run kind. */}
                {(() => {
                  const startedEvent = ownEvents.find((event) => event.type === 'run.started' && runID(event) === selected)
                  const request = typeof startedEvent?.data?.request === 'string' ? startedEvent.data.request.trim() : ''
                  if (!request) return null
                  const agent = typeof startedEvent?.data?.agent_id === 'string' ? startedEvent.data.agent_id : ''
                  const turns = Number(startedEvent?.data?.max_turns ?? 0)
                  return (
                    <Tile>
                      <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', marginBottom: '0.5rem', flexWrap: 'wrap' }}>
                        <Heading style={{ fontSize: '0.875rem' }}>🎯 {t('runs.request') ?? 'Request'}</Heading>
                        {agent && <Tag type="gray" size="sm">{agent}</Tag>}
                        {turns > 0 && <Tag type="gray" size="sm">≤ {turns} {t('runs.turns')}</Tag>}
                        {agent && (
                          <Button size="sm" kind="ghost" style={{ marginLeft: 'auto' }} onClick={() => setImproveOpen(true)}>
                            {t('runs.review.action') ?? 'Study and suggest improvements'}
                          </Button>
                        )}
                      </div>
                      {/* Markdown: delegated prompts carry tables and lists
                          (agents delegate to agents) — plain text mangles
                          them. Same scroll cap as before. */}
                      <div style={{ fontSize: '0.85rem', maxHeight: '14rem', overflowY: 'auto', background: 'var(--tm-raised)', borderRadius: '6px', padding: '0.6rem 0.75rem' }}>
                        <Markdown content={request} />
                      </div>
                    </Tile>
                  )
                })()}

                {/* Answer — the overview tab opens with what the run concluded */}
                {typeof answer === 'string' && (
                  <Tile>
                    <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', marginBottom: '0.5rem' }}>
                      <Heading style={{ fontSize: '0.875rem' }}>{t('runs.answer') ?? 'Agent Answer'}</Heading>
                      <Tag type={result?.status === 'completed' ? 'green' : result?.status === 'cancelled' ? 'warm-gray' : 'red'} size="sm">{runStatusLabel(result?.status, locale)}</Tag>
                    </div>
                    <Markdown content={answer} />
                  </Tile>
                )}

                {/* Multi-stage answer */}
                {Array.isArray(stages) && stages.map((stage, index) => {
                  const item = stage as Record<string, unknown>
                  return (
                    <Tile key={`${String(item.run_id ?? item.role ?? index)}`}>
                      <Heading style={{ fontSize: '0.875rem' }}>{String(item.role ?? `Stage ${index + 1}`)}</Heading>
                      <Tag type="gray" size="sm">{String(item.status ?? '')}</Tag>
                      {typeof item.answer === 'string' && <Markdown content={item.answer} />}
                    </Tile>
                  )
                })}

                {/* Raw result if no answer */}
                {result?.result !== undefined && !answer && (
                  <Tile>
                    <Heading style={{ fontSize: '0.875rem' }}>{t('runs.result') ?? 'Run Result'}</Heading>
                    <pre style={{ background: 'var(--tm-raised)', color: 'var(--tm-text)', padding: '0.75rem', fontSize: '0.75rem', overflow: 'auto', borderRadius: '4px', maxHeight: '300px' }}>
                      {json(result.result)}
                    </pre>
                  </Tile>
                )}

                {/* Cross-agent knowledge disputes across the selected run's chain */}
                <RunDisputes project={selectedProject} selected={selected} rows={rows} onOpenRun={setSelected} />

                {/* Delegation call tree — children runs with live status.
                    The wrapper bounds the flex-item width (min-width: 0)
                    so a wide plan DAG scrolls inside its own block instead of
                    stretching the whole overview layout. */}
                <div className="run-overview-graphs">
                  <DelegationTree project={selectedProject} runId={selected} agents={agents} live={selectedLive} onOpenRun={setSelected} />

                  {/* Plan DAG view — task graph of plan calls with live statuses */}
                  <PlanGraph project={selectedProject} runId={selected} agents={agents} live={selectedLive} onOpenRun={setSelected} />
                </div>
                </>)}

                {/* Execution Control (web-desktop-parity-v2 §2.2, §7):
                    наблюдение и управление исполнением вынесены из Overview —
                    активность/здоровье/фокус/граф/рекомендации живут здесь,
                    история событий остаётся в Trace (лента скрыта). */}
                {view === 'control' && (
                <RunActivity
                  project={selectedProject}
                  runId={selected}
                  live={selectedLive}
                  title={runTitle || selected}
                  executor={selectedAgentLabel}
                  duration={overviewStartedAt ? formatDuration(Math.max(0, nowTick - Date.parse(overviewStartedAt)), t) : undefined}
                  onOpenFull={() => setView('trace')}
                  onManage={() => {
                    // «Перейти к управлению run» (§18.5): строка списка несёт
                    // управляющие кнопки (остановка/перезапуск) с проверкой прав.
                    const container = runsListRef.current
                    const target = container?.querySelector(`[data-run-id="${CSS.escape(selected)}"]`)
                    if (target) {
                      target.scrollIntoView({ block: 'center', behavior: 'smooth' })
                      target.classList.add('run-flash')
                      window.setTimeout(() => target.classList.remove('run-flash'), 2400)
                    }
                  }}
                  onStop={writer && selectedRow && selectedRow.status === 'running' ? () => void stopRun(selectedRow) : undefined}
                  // История событий остаётся в Trace (§2.2): режим «Управление»
                  // не дублирует ленту истории.
                  hideFeed
                />
                )}

                {view === 'trace' && (
                <Tile>
                  <Heading style={{ fontSize: '0.875rem', marginBottom: '0.5rem' }}>{t('runs.trace') ?? 'Trace'} ({t('runs.events_count', { count: String(trace.visible.length) })})</Heading>
                  {/* T2: the three-layer trace (v2-consolidated.md §4–§5) —
                      the §5-folded timeline, inline details and the collapsed
                      raw envelope replace the old «Детализация» row body
                      (DoD-1/2/3/9). NFR-5: the bounded window feeds the
                      renderer; heavy texts (model responses) render only for
                      expanded rows. */}
                  {/* Detached commands whose tool.started row fell out of the
                      bounded window: their live console streams here for as
                      long as the operation runs (docs/agent-async-operations.md). */}
                  {backgroundOps.length > 0 && (
                    <div style={{ marginBottom: '0.6rem', border: '1px dashed var(--tm-border)', borderRadius: '6px', padding: '0.5rem', minWidth: 0 }}>
                      <div style={{ fontSize: '0.75rem', color: 'var(--tm-text-2)', marginBottom: '0.35rem' }}>
                        ⚙ {t('runs.background_ops', { count: String(backgroundOps.length) })}
                      </div>
                      {backgroundOps.map((op) => (
                        <div key={op.operationId} style={{ marginBottom: '0.4rem', minWidth: 0 }}>
                          <div title={op.operationId} style={{ fontSize: '0.7rem', color: 'var(--tm-text-3)', overflowWrap: 'anywhere', marginBottom: '0.15rem' }}>
                            {op.command || op.operationId}
                          </div>
                          <ConsoleOutput operationId={op.operationId} project={selectedProject} runId={selected} live={selectedLive} />
                        </div>
                      ))}
                    </div>
                  )}
                  <TraceLayers
                    events={traceWindow}
                    locale={locale}
                    t={t}
                    project={selectedProject}
                    responsesByTurn={trace.responseByKey}
                    reasoningsByTurn={trace.reasoningByKey}
                    knowledgeDoubtOf={(event) => (operator && typeof event.data?.knowledge_id === 'string' && event.data.knowledge_id
                      ? <KnowledgeActions knowledgeID={String(event.data.knowledge_id)} project={selectedProject} actorID={humanActorID} onDone={() => setKnowledgeRevision((r) => r + 1)} />
                      : undefined)}
                    live={selectedLive}
                    emptyHint={trace.visible.length === 0 ? (t('runs.layers.timeline.empty')) : undefined}
                    filterState={committedTraceState}
                    onFilterState={setTraceState}
                    consoleStates={consoleStates}
                    onConsoleState={collectConsoleState}
                    liveModelParts={liveModelParts}
                    liveModelTurn={liveModelTurn}
                    pendingTool={liveModelParts.length > 0 && tokenMetrics?.tool ? { tool: tokenMetrics.tool, argsTail: tokenMetrics.argsTail } : undefined}
                    completedOps={completedOps}
                    newestFirst
                    onNudgeTurn={writer ? (turn) => void nudge(turn) : undefined}
                  />
                  {olderAvailable && view === 'trace' && (
                    /* key = window size: after each extension the sentinel
                       remounts and a fresh IntersectionObserver re-reports a
                       still-visible intersection. Without it a sentinel that
                       never leaves the viewport (collapsed turn nodes keep
                       the page short) fires exactly once and older events
                       stop loading. */
                    <TraceOlderSentinel key={traceWindow.length} onVisible={loadOlder} />
                  )}
                </Tile>
                )}

                {view === 'trajectory' && (!(trajectory || runCostData) ? (
                  <Tile style={{ textAlign: 'center', color: 'var(--tm-text-3)', padding: '2rem' }}>
                    <p>{t('runs.no_trajectory') ?? 'Trajectory extraction is not available for this run.'}</p>
                  </Tile>
                ) : (
                  <Tile>
                    <Heading style={{ fontSize: '0.875rem', marginBottom: '0.75rem' }}>{t('runs.trajectory') ?? 'Trajectory'}</Heading>
                    {/* Summary */}
                    <div style={{ display: 'flex', gap: '1rem', flexWrap: 'wrap', marginBottom: '0.75rem', fontSize: '0.8rem' }}>
                      {trajectory && (<>
                      <span><strong>{trajectory.summary?.total_turns ?? 0}</strong> {t('runs.turns') ?? 'turns'}</span>
                      <span><strong>{trajectory.summary?.total_tools ?? 0}</strong> {t('runs.tool_calls') ?? 'tool calls'}</span>
                      <span><strong>{trajectory.summary?.total_tokens ?? 0}</strong> {t('runs.tokens') ?? 'tokens'}</span>
                      <span><strong>{trajectory.summary?.knowledge_formed ?? 0}</strong> {t('runs.learned') ?? 'learned'}</span>
                      <span><strong>{trajectory.summary?.knowledge_recalled ?? 0}</strong> {t('runs.recalled') ?? 'recalled'}</span>
                      {trajectory.summary?.failed_tools > 0 && <span style={{ color: '#f7768e' }}><strong>{trajectory.summary.failed_tools}</strong> {t('runs.failed') ?? 'failed'}</span>}
                      </>)}
                      {runCostData && runCostData.total_cost_usd > 0 && (
                        <span><strong>${runCostData.total_cost_usd.toFixed(4)}</strong> {t('runs.cost') ?? 'cost'}</span>
                      )}
                      {runCostData && (runCostData.total_cached_tokens ?? 0) > 0 && (
                        <span>↻ <strong>{(runCostData.total_cached_tokens ?? 0).toLocaleString()}</strong> {t('runs.cached') ?? 'cached'}</span>
                      )}
                      {humanFactors && humanFactors.hwtSeconds > 0 && (
                        <span title={t('runs.hwt_hint') ?? 'Wall-clock time the run spent waiting for a human (HWT)'}>⏳ <strong>{formatDuration(humanFactors.hwtSeconds * 1000, t)}</strong> {t('runs.hwt') ?? 'human wait'}</span>
                      )}
                      {humanFactors && humanFactors.habSeconds > 0 && (
                        <span title={t('runs.hab_hint') ?? 'Estimated human attention: decisions, answers and reading (HAB, estimate)'}>👁 <strong>{formatDuration(humanFactors.habSeconds * 1000, t)}</strong> {t('runs.hab') ?? 'human attention'}</span>
                      )}
                      {humanFactors && humanFactors.approvalDecisions + humanFactors.askHumanAnswered > 0 && (
                        <span>✋ <strong>{humanFactors.approvalDecisions + humanFactors.askHumanAnswered}</strong> {t('runs.decisions') ?? 'human decisions'}</span>
                      )}
                    </div>
                    {trajectory && (<>
                    {trajectory.summary?.tools_used?.length > 0 && (
                      <div style={{ display: 'flex', gap: '0.25rem', flexWrap: 'wrap', marginBottom: '0.75rem' }}>
                        {trajectory.summary.tools_used.map((t: string) => <Tag key={t} type="blue" size="sm">{t}</Tag>)}
                      </div>
                    )}
                    {/* Turns */}
                    {trajectory.turns?.length > 0 && (
                      <div style={{ marginBottom: '0.75rem' }}>
                        <h5 style={{ fontSize: '0.75rem', fontWeight: 600, color: 'var(--tm-text-3)', textTransform: 'uppercase', letterSpacing: '0.05em', marginBottom: '0.5rem' }}>{t('runs.turns_heading') ?? 'Turns'}</h5>
                        {trajectory.turns.map((turn: any) => (
                          <div key={turn.number} style={{ padding: '0.4rem 0.5rem', borderLeft: '3px solid #bb9af7', marginBottom: '0.25rem', background: 'var(--tm-surface)', borderRadius: '0 4px 4px 0', fontSize: '0.8rem' }}>
                            <strong>Turn {turn.number}</strong>
                            {turn.tokens > 0 && <span style={{ color: 'var(--tm-text-3)', marginLeft: '0.5rem' }}>{turn.tokens} tok</span>}
                            {turn.latency_ms > 0 && <span style={{ color: 'var(--tm-text-3)', marginLeft: '0.5rem' }}>{(turn.latency_ms / 1000).toFixed(1)}s</span>}
                            {turn.tools?.length > 0 && (
                              <div style={{ marginTop: '0.25rem', display: 'flex', gap: '0.25rem', flexWrap: 'wrap' }}>
                                {turn.tools.map((tool: any, ti: number) => (
                                  <Tag key={ti} type={tool.success ? 'green' : 'red'} size="sm">{tool.tool}{tool.exit_code !== undefined && tool.exit_code !== 0 ? ` (${tool.exit_code})` : ''}</Tag>
                                ))}
                              </div>
                            )}
                          </div>
                        ))}
                      </div>
                    )}
                    {/* Patterns */}
                    {trajectory.patterns?.length > 0 && (
                      <div style={{ marginBottom: '0.75rem' }}>
                        <h5 style={{ fontSize: '0.75rem', fontWeight: 600, color: 'var(--tm-text-3)', textTransform: 'uppercase', letterSpacing: '0.05em', marginBottom: '0.5rem' }}>{t('runs.patterns_heading') ?? 'Repeating patterns'}</h5>
                        {trajectory.patterns.map((p: any, i: number) => (
                          <div key={i} style={{ fontSize: '0.8rem', marginBottom: '0.25rem', color: 'var(--tm-text)' }}>
                            <Tag type="cyan" size="sm">×{p.count}</Tag>
                            <code style={{ marginLeft: '0.5rem', color: '#9e8cff', overflowWrap: 'anywhere' }}>{p.signature}</code>
                            <span style={{ color: 'var(--tm-text-3)', marginLeft: '0.5rem' }}>turns {p.turns.join(', ')}</span>
                          </div>
                        ))}
                      </div>
                    )}
                    {/* Knowledge events — doubt/invalidate in place: the
                        reader looking at a wrong proposition is the right
                        moment to record the verdict */}
                    {trajectory.knowledge?.length > 0 && (
                      <div>
                        <h5 style={{ fontSize: '0.75rem', fontWeight: 600, color: 'var(--tm-text-3)', textTransform: 'uppercase', letterSpacing: '0.05em', marginBottom: '0.5rem' }}>{t('runs.knowledge_heading') ?? 'Knowledge'}</h5>
                        {trajectory.knowledge.map((k: any, i: number) => {
                          const live = knowledgeItems.get(String(k.knowledge_id ?? ''))
                          return (
                            <div key={i} style={{ fontSize: '0.8rem', marginBottom: '0.25rem' }}>
                              <Tag type={k.kind === 'proposed' ? 'blue' : k.kind === 'recalled' ? 'purple' : 'red'} size="sm">{k.kind}</Tag>
                              {live && live.state !== 'proposed' && live.state !== 'confirmed' && (
                                <Tag type={live.state === 'invalidated' || live.state === 'superseded' || live.state === 'corrected' ? 'red' : 'warm-gray'} size="sm">{live.state}</Tag>
                              )}
                              <span style={{ marginLeft: '0.5rem' }}>{k.proposition || k.knowledge_id}</span>
                              {operator && k.knowledge_id && (
                                <KnowledgeActions
                                  knowledgeID={String(k.knowledge_id)}
                                  project={selectedProject}
                                  actorID={humanActorID}
                                  onDone={() => setKnowledgeRevision((r) => r + 1)}
                                />
                              )}
                              {k.knowledge_id && (
                                <a
                                  href={`/knowledge?project=${encodeURIComponent(selectedProject)}&dossier=${encodeURIComponent(String(k.knowledge_id))}`}
                                  onClick={(e) => { e.preventDefault(); window.history.pushState(null, '', `/knowledge?project=${encodeURIComponent(selectedProject)}&dossier=${encodeURIComponent(String(k.knowledge_id))}`); window.dispatchEvent(new PopStateEvent('popstate')) }}
                                  title={t('runs.knowledge_dossier') ?? 'Open the knowledge dossier'}
                                  style={{ fontSize: '0.72rem', color: 'var(--tm-teal)', marginLeft: '0.4rem' }}
                                >{t('runs.knowledge_dossier') ?? 'dossier'} →</a>
                              )}
                            </div>
                          )
                        })}
                      </div>
                    )}
                    </>)}
                  </Tile>
                ))}

                {view === 'budget' && (!(taskCostData && taskCostData.run_count > 0) ? (
                  <Tile style={{ textAlign: 'center', color: 'var(--tm-text-3)', padding: '2rem' }}>
                    <p>{t('runs.no_budget') ?? 'No task budget data for this run yet.'}</p>
                  </Tile>
                ) : (() => {
                  const running = taskCostData.runs.filter((r) => r.status === 'running').length
                  const anyCost = taskCostData.agents.some((a) => a.cost_usd > 0)
                  const agentLabel = (id: string) => {
                    const name = id !== '-' ? agents.find((a) => a.id === id)?.name : undefined
                    return name || (id === '-' ? (t('runs.task_unknown_agent') ?? 'unknown agent') : id)
                  }
                  return (
                  <Tile>
                    <Heading style={{ fontSize: '0.875rem', marginBottom: '0.75rem', display: 'flex', alignItems: 'center', gap: '0.5rem' }}>
                      {t('runs.task_budget') ?? 'Task budget'}
                      {running > 0 && <Tag type="cool-gray" size="sm">{pluralT(t, locale, 'runs.task_running_n', running)}</Tag>}
                    </Heading>
                    <div style={{ display: 'flex', gap: '1rem', flexWrap: 'wrap', marginBottom: '0.75rem', fontSize: '0.8rem' }}
                      title={taskCostData.first_started_at ? `${taskCostData.first_started_at} → ${taskCostData.last_ended_at ?? '…'}` : undefined}>
                      <span><strong>{taskCostData.run_count}</strong> {pluralT(t, locale, 'runs.task_runs_n', taskCostData.run_count)}</span>
                      <span><strong>{taskCostData.agents.length}</strong> {pluralT(t, locale, 'runs.task_agents_n', taskCostData.agents.length)}</span>
                      <span>⏱ <strong>{formatDuration(taskCostData.elapsed_ms, t)}</strong> {t('runs.task_elapsed') ?? 'elapsed'}</span>
                      <span>⚒ <strong>{formatDuration(taskCostData.active_ms, t)}</strong> {t('runs.task_active') ?? 'active'}</span>
                      <span><strong>{taskCostData.total_tokens.toLocaleString()}</strong> {t('runs.tokens') ?? 'tokens'}</span>
                      {(taskCostData.total_cached_tokens ?? 0) > 0 && (
                        <span>↻ <strong>{(taskCostData.total_cached_tokens ?? 0).toLocaleString()}</strong> {t('runs.cached') ?? 'cached'}</span>
                      )}
                      {taskCostData.total_cost_usd > 0 && (
                        <span><strong>${taskCostData.total_cost_usd.toFixed(4)}</strong> {t('runs.cost') ?? 'cost'}</span>
                      )}
                      {taskCostData.approvals && taskCostData.approvals.requested > 0 && (
                        <span title={approvalHint(t, taskCostData.approvals)} style={{ cursor: 'help' }}>
                          👤 <strong>{taskCostData.approvals.granted + taskCostData.approvals.rejected}/{taskCostData.approvals.requested}</strong> {t('runs.approvals_col') ?? 'approvals'} · {formatDuration(taskCostData.approvals.wait_ms, t)}
                        </span>
                      )}
                      {taskCostData.human && taskCostData.human.hab_seconds > 0 && (
                        <span title={t('runs.human_hint') ?? undefined} style={{ cursor: 'help' }}>
                          🧠 <strong>{formatDuration(taskCostData.human.hab_seconds * 1000, t)}</strong> {t('runs.hab') ?? 'attention'} · {formatDuration(taskCostData.human.hwt_seconds * 1000, t)} {t('runs.hwt') ?? 'wait'}
                        </span>
                      )}
                    </div>
                    {taskCostData.agents.length > 0 && (
                      <div>
                        <h5 style={{ fontSize: '0.75rem', fontWeight: 600, color: 'var(--tm-text-3)', textTransform: 'uppercase', letterSpacing: '0.05em', marginBottom: '0.5rem' }}>{t('runs.task_by_agent') ?? 'By agent'}</h5>
                        <div style={{ display: 'grid', gridTemplateColumns: `minmax(8rem, 1.5fr) repeat(${anyCost ? 4 : 3}, minmax(4rem, 1fr))`, gap: '0.25rem 0.75rem', fontSize: '0.8rem', alignItems: 'baseline' }}>
                          <span style={{ color: 'var(--tm-text-3)' }}>{t('runs.task_col_agent') ?? 'Agent'}</span>
                          <span style={{ color: 'var(--tm-text-3)' }}>{t('runs.task_col_runs') ?? 'Runs'}</span>
                          <span style={{ color: 'var(--tm-text-3)' }}>{t('runs.task_active') ?? 'Active'}</span>
                          <span style={{ color: 'var(--tm-text-3)' }}>{t('runs.tokens') ?? 'Tokens'}</span>
                          {anyCost && <span style={{ color: 'var(--tm-text-3)' }}>{t('runs.cost') ?? 'Cost'}</span>}
                          {taskCostData.agents.map((a) => (
                            <Fragment key={a.agent_id}>
                              <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }} title={a.agent_id}>{agentLabel(a.agent_id)}</span>
                              <span>{a.runs}</span>
                              <span>{formatDuration(a.active_ms, t)}</span>
                              <span>{a.total_tokens.toLocaleString()}{(a.cached_tokens ?? 0) > 0 ? <span style={{ color: 'var(--tm-text-3)' }}> ↻{((a.cached_tokens ?? 0) / a.total_tokens * 100).toFixed(0)}%</span> : null}</span>
                              {anyCost && <span>{a.cost_usd > 0 ? `$${a.cost_usd.toFixed(4)}` : '—'}</span>}
                            </Fragment>
                          ))}
                        </div>
                      </div>
                    )}
                  </Tile>
                  )
                })())}
              </Stack>
            )}
          </Section>
        </Column>
      </Grid>

      {callReportOpen && callFailedEvent && (
        <AppModal onClose={() => setCallReportOpen(false)} panelStyle={{ width: '640px' }}>
          <CallReportView event={callFailedEvent} t={t} />
        </AppModal>
      )}

      {/* «Изучить и предложить улучшения» (docs/agent-evolution.md §6.3): the
          supervisor reads this run's trace; the dialog reports per lever. */}
      {improveOpen && improveContext.agentId && (
        <RunReviewDialog
          agentId={improveContext.agentId}
          runId={improveContext.context.run_id}
          project={improveContext.context.project}
          onClose={() => setImproveOpen(false)}
        />
      )}

      {busy && <PageLoading />}
    </div>
  )
}

/** The rejected provider call behind a failed run, in the same request →
 *  response shape the provider test dialog shows: which model, which base
 *  URL, which masked credential the call actually carried — the quickest way
 *  to see «ран ушёл в env-fallback с кривым токеном» vs «правильный
 *  провайдер отклонил ключ». Data comes from the run's model.call_failed
 *  journal event; no extra request is made. */
export function CallReportView({ event, t }: { event: ObservationEvent; t: (key: string, vars?: Record<string, string>) => string }) {
  const data = (event.data ?? {}) as Record<string, unknown>
  const report = (data.request ?? {}) as Record<string, unknown>
  const routing = (data.routing ?? null) as Record<string, unknown> | null
  const requestHeaders = (report.request_headers ?? {}) as Record<string, string>
  const responseHeaders = (report.response_headers ?? {}) as Record<string, string>
  const route = String(data.route ?? '')
  const model = String(data.model ?? '')
  const requestText = [
    `${String(report.method ?? 'POST')} ${String(report.url ?? '')}`,
    ...Object.entries(requestHeaders).map(([k, v]) => (v ? `${k}: ${v}` : '')),
    '',
    String(report.request_body ?? ''),
  ].join('\n')
  const responseText = [
    `HTTP ${String(report.status ?? data.status ?? '?')}`,
    ...Object.entries(responseHeaders).map(([k, v]) => (v ? `${k}: ${v}` : '')),
    '',
    String(report.response_body ?? ''),
  ].join('\n')
  // A routing failure (pinned provider unknown/disabled/model mismatch) never
  // made the HTTP call: no request/response pair exists. The ERROR and the
  // routing map ARE the diagnosis then — render them, hide the empty pair.
  const hasPair = Boolean(report.request_body || report.response_body || report.url)
  const pre = { background: 'var(--tm-raised)', borderRadius: '6px', padding: '0.6rem 0.75rem', fontSize: '0.75rem', overflowX: 'auto', whiteSpace: 'pre-wrap', wordBreak: 'break-word', margin: '0.25rem 0 0.75rem' } as const
  // The routing map: which providers were visible, which one served, where
  // its credential was supposed to come from. The provider row the call
  // actually took is highlighted; key sources name env vars / secrets.
  const providers = (Array.isArray(routing?.providers) ? routing!.providers : []) as Array<Record<string, unknown>>
  const routedProvider = (routing?.routed_provider ?? null) as Record<string, unknown> | null
  return (
    <>
      <h3 style={{ margin: '0 0 0.25rem', fontSize: '1rem' }}>{t('runs.call_report_title') ?? 'Отклонённый вызов провайдера'}</h3>
      <div style={{ display: 'flex', gap: '0.35rem', flexWrap: 'wrap', margin: '0.25rem 0 0.75rem' }}>
        {route && <Tag type={route.startsWith('env') ? 'red' : 'blue'} size="sm">{t('runs.call_report_route') ?? 'Маршрут'}: {route}</Tag>}
        {model && <Tag type="gray" size="sm">{t('runs.model', { name: model })}</Tag>}
      </div>
      {data.error ? (
        <div style={{ border: '1px solid var(--tm-danger)', borderRadius: '6px', padding: '0.5rem 0.7rem', margin: '0.25rem 0 0.75rem', fontSize: '0.78rem', color: 'var(--tm-danger)', overflowWrap: 'anywhere' }}>
          {String(data.error)}
        </div>
      ) : null}
      {providers.length > 0 && (
        <>
          <h5 style={{ fontSize: '0.75rem', textTransform: 'uppercase', letterSpacing: '0.05em', color: 'var(--tm-text-3)', margin: '0.5rem 0 0.15rem' }}>{t('runs.call_report_routing') ?? 'Маршрутизация и провайдеры'}</h5>
          {routedProvider && (
            <p style={{ fontSize: '0.78rem', color: 'var(--tm-text-2)', margin: '0.15rem 0 0.4rem' }}>
              {t('runs.call_report_routed_summary', {
                provider: String(routedProvider.name || routedProvider.id || '—'),
                base: String(routedProvider.base_url ?? '—'),
                key: String(routedProvider.key_source ?? '—'),
              }) ?? `Вызов ушёл к «${String(routedProvider.name || routedProvider.id)}» (${String(routedProvider.base_url ?? '')}), ключ: ${String(routedProvider.key_source ?? '')}`}
            </p>
          )}
          <div style={{ border: '1px solid var(--tm-border)', borderRadius: '6px', overflow: 'hidden', marginBottom: '0.6rem', fontSize: '0.74rem' }}>
            <div style={{ display: 'grid', gridTemplateColumns: '1.4fr 0.7fr 1.6fr 1.4fr', gap: '0.4rem', padding: '0.3rem 0.5rem', background: 'var(--tm-raised)', color: 'var(--tm-text-3)' }}>
              <span>{t('providers.col_provider') ?? 'Provider'}</span>
              <span>{t('providers.col_enabled') ?? 'Enabled'}</span>
              <span>{t('providers.col_base_url') ?? 'Base URL'}</span>
              <span>{t('providers.col_models') ?? 'Models'}</span>
            </div>
            {providers.map((p, i) => {
              const isRouted = String(p.id ?? '') === String(routedProvider?.id ?? '')
              const models = Array.isArray(p.models) ? (p.models as string[]).join(', ') : ''
              return (
                <div key={String(p.id ?? i)} style={{ display: 'grid', gridTemplateColumns: '1.4fr 0.7fr 1.6fr 1.4fr', gap: '0.4rem', padding: '0.3rem 0.5rem', borderTop: '1px solid var(--tm-border)', background: isRouted ? 'var(--tm-elevated)' : 'transparent', alignItems: 'baseline' }}>
                  <span style={{ fontWeight: isRouted ? 600 : 400, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }} title={String(p.id ?? '')}>
                    {isRouted && '➜ '}{String(p.name || p.id || '—')}
                    {String(p.key_source ?? '').startsWith('none') && <Tag type="warm-gray" size="sm" style={{ marginLeft: '0.3rem' }} title={String(p.key_source)}>{t('providers.keyless') ?? 'без ключа'}</Tag>}
                  </span>
                  <span style={{ color: p.enabled ? 'var(--tm-text-2)' : 'var(--tm-danger)' }}>{p.enabled ? '✓' : '✗'}</span>
                  <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }} title={String(p.base_url ?? '')}>{String(p.base_url ?? '—')}</span>
                  <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', color: p.serves_model ? 'var(--tm-teal)' : 'var(--tm-text-3)' }} title={models}>
                    {p.serves_model ? '◉ ' : ''}{models || '—'}
                  </span>
                </div>
              )
            })}
          </div>
          <p style={{ fontSize: '0.72rem', color: 'var(--tm-text-3)', margin: '0 0 0.6rem' }}>
            {t('runs.call_report_routing_hint') ?? '◉ — провайдер, декларирующий модель вызова. «без ключа» = api_key_ref пуст: уйдёт пустой Bearer. Ключ из env-переменной берётся из окружения контейнера kernel.'}
          </p>
        </>
      )}
      {hasPair && (
        <>
          <h5 style={{ fontSize: '0.75rem', textTransform: 'uppercase', letterSpacing: '0.05em', color: 'var(--tm-text-3)', margin: '0.25rem 0' }}>{t('providers.test_request') ?? 'Request'}</h5>
          <pre style={pre}>{requestText}</pre>
          <h5 style={{ fontSize: '0.75rem', textTransform: 'uppercase', letterSpacing: '0.05em', color: 'var(--tm-text-3)', margin: '0.25rem 0' }}>{t('providers.test_response') ?? 'Response'}</h5>
          <pre style={pre}>{responseText}</pre>
        </>
      )}
    </>
  )
}
