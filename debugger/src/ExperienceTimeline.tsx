import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { CenterToFit, ChevronDown } from '@carbon/icons-react'
import { API_BASE } from './api'
import { pluralT, useI18n, useT } from './i18n'
import { observationApi, type ObservationEvent } from './observationApi'
import { runStatusLabel } from './eventPresentation'
import { stateLabel } from './explorer/shared'
import { aliveRowAt, buildRunChains, detectMisleads, foldExperience, forensicOf, LIFECYCLE_KINDS, shortKnowledge, stateBucket, windowAround, type ForensicRecord, type KnowledgeLineage, type KnowledgeRow, type LifecycleKind, type MemoryBucket, type MisleadSignal, type RunChain, type RunInfo } from './experience'
import { useOrgUnits } from './orgUnits'
import { orgApi, type OrgDelivery } from './orgApi'
import { workspaceApi, type User } from './workspaceApi'
import { projectBudget, type ProjectBudget } from './kernelApi'
import { queryMatchesText } from './knowledgeQuery'

const GUTTER = 210
const AXIS_HEIGHT = 34
const RUN_LANE = 24
const GROUP_HEADER = 34
const SCOPE_HEADER = 34
const ROW_LANE = 22
const AGGREGATE_LANE = 26
const POPULATION_LANE = 64
// Semantic zoom: zoomed out beyond this share of the full span, and only once
// the corpus is big enough to need it, multi-row lanes collapse into summary
// bands (manual click always overrides; `fit` returns to the automatic mode).
const AGGREGATE_RATIO = 0.45
const AUTO_AGGREGATE_ROWS = 12
// Episode zoom: when the visible span is below this share of the full span,
// individual tool-call episodes become visible within each knowledge row.
const EPISODE_RATIO = 0.15
// Run grouping: with few chains the collapsed-by-default groups would only
// add a pointless click, so small corpora auto-expand.
const AUTO_EXPAND_CHAINS = 12

const MEMORY_BUCKETS: MemoryBucket[] = ['active', 'stale', 'invalidated', 'archived']

type RecencyFilter = 'all' | 'last-run' | '24h' | '7d' | '30d'
type TerminalFilter = 'all' | 'alive' | 'dead'
/** The lazy-load window has no user-facing date filter: loading always starts
 *  at «now» and walks into the past, so the range chips went away. This is
 *  just how deep the initial auto-load goes before it pauses for the pan.
 *  The user asked for the last 3 working days as the standing window. */
const INITIAL_DEPTH_MS = 3 * 86400e3
/** The timeline's own event vocabulary: everything foldExperience renders
 *  (run lifecycle, approvals with commands, hint/knowledge points). Loading
 *  without it lets a supervision-verdict burst fill the newest-first page
 *  with events the timeline cannot draw — the lane area went blank. */
const TIMELINE_TYPES = [
  'run.started', 'run.completed', 'run.failed', 'run.cancelled',
  'tool.started', 'model.started',
  'approval.requested', 'approval.granted', 'approval.rejected', 'approval.auto_granted', 'approval.timed_out',
  'hint.offered',
  'knowledge.proposed', 'knowledge.confirmed', 'knowledge.challenged', 'knowledge.disproved',
  'knowledge.corrected', 'knowledge.invalidated', 'knowledge.superseded', 'knowledge.used',
]
/** Enough structure: a page burst without a single run/row means keep paging.
 *  Cap guards against paging a project that genuinely has no timeline events. */
const MIN_RUNS_FOR_PAUSE = 1
const MAX_INITIAL_PAGES = 24
/** Primary run-section grouping dimension. */
type GroupBy = 'unit' | 'orguser' | 'agent' | 'day' | 'theme' | 'none'
const GROUP_BY_OPTIONS: { value: GroupBy; label: string }[] = [
  { value: 'unit', label: 'timeline.group.unit' },
  { value: 'orguser', label: 'timeline.group.orguser' },
  { value: 'agent', label: 'timeline.group.agent' },
  { value: 'theme', label: 'timeline.group.theme' },
  { value: 'day', label: 'timeline.group.day' },
  { value: 'none', label: 'timeline.group.none' },
]

/** One collapsed run group: everything a team lead needs before drilling into
 * individual chains — volume, failures, knowledge touched, disagreements. */
interface RunGroup {
  id: string
  label: string
  order: string
  chains: RunChain[]
  runs: RunInfo[]
  failed: number
  knowledgeEvents: number
  firstAt: string
  lastAt: string
  misleads: MisleadSignal[]
}
const RECENCY_OPTIONS: { value: RecencyFilter; label: string }[] = [
  { value: 'all', label: 'timeline.recency.all' },
  { value: 'last-run', label: 'timeline.recency.last_run' },
  { value: '24h', label: 'timeline.recency.24h' },
  { value: '7d', label: 'timeline.recency.7d' },
  { value: '30d', label: 'timeline.recency.30d' },
]

const LIFECYCLE_COLORS: Record<LifecycleKind, string> = {
  appeared: '#7aa2f7',
  recalled: '#9d7cd8',
  injected: '#bb9af7',
  reused: '#9ece6a',
  validated: '#73daca',
  contradicted: '#f7768e',
  weakened: '#e0af68',
  archived: '#565f89',
}

const STATE_COLORS: Record<string, string> = {
  proposed: '#7aa2f7',
  confirmed: '#73daca',
  challenged: '#f7768e',
  corrected: '#e0af68',
  superseded: '#565f89',
  invalidated: '#565f89',
}

const ROLE_COLORS = ['#73daca', '#7aa2f7', '#e0af68', '#f7768e', '#bb9af7', '#9ece6a', '#ff9e64', '#4fd6be']

interface Lens {
  trajectory: boolean
  experience: boolean
  lifecycle: boolean
  conflicts: boolean
  activation: boolean
}

const DEFAULT_LENS: Lens = { trajectory: true, experience: true, lifecycle: true, conflicts: false, activation: false }

// §12 memory-lens presets: quick ways to see only the activation chains or
// only the conflicts, on top of the same folded event space.
const ACTIVATION_KINDS: LifecycleKind[] = ['recalled', 'injected', 'reused']
const CONFLICT_KINDS: LifecycleKind[] = ['contradicted', 'weakened', 'archived']

type MemoryLensPreset = { label: string; bucket: 'all' | MemoryBucket; terminal: TerminalFilter; recency: RecencyFilter; activated: boolean; xscope: boolean; strength: number }
const MEMORY_LENS_PRESETS: MemoryLensPreset[] = [
  { label: 'timeline.all', bucket: 'all', terminal: 'all', recency: 'all', activated: false, xscope: false, strength: 0 },
  { label: 'timeline.active_only', bucket: 'active', terminal: 'alive', recency: 'all', activated: false, xscope: false, strength: 0 },
  { label: 'timeline.activated', bucket: 'all', terminal: 'all', recency: 'all', activated: true, xscope: false, strength: 0 },
  { label: 'timeline.cross_scope', bucket: 'all', terminal: 'all', recency: 'all', activated: false, xscope: true, strength: 0 },
  { label: 'timeline.strong_recent', bucket: 'active', terminal: 'alive', recency: '7d', activated: false, xscope: false, strength: 0.5 },
  { label: 'timeline.dead', bucket: 'all', terminal: 'dead', recency: 'all', activated: false, xscope: false, strength: 0 },
]

// View presets merge the three independent lens/kinds/memory states into
// one-click starting points; any manual tweak moves the toolbar to `custom`.
const VIEW_PRESETS = {
  all: { lens: DEFAULT_LENS, kinds: LIFECYCLE_KINDS, memory: MEMORY_LENS_PRESETS[0] },
  active: { lens: DEFAULT_LENS, kinds: LIFECYCLE_KINDS, memory: MEMORY_LENS_PRESETS[1] },
  activation: { lens: { trajectory: true, experience: true, lifecycle: true, conflicts: false, activation: true }, kinds: ACTIVATION_KINDS, memory: MEMORY_LENS_PRESETS[0] },
  conflicts: { lens: { trajectory: false, experience: true, lifecycle: true, conflicts: true, activation: false }, kinds: CONFLICT_KINDS, memory: MEMORY_LENS_PRESETS[0] },
} as const
type PresetName = keyof typeof VIEW_PRESETS

function message(error: unknown) { return error instanceof Error ? error.message : 'Request failed' }
function shortRun(id: string) {
  // ids look like `forge-20260925-13` (optionally `/role/agent`): the project
  // prefix and the date are constant within a corpus, so `forge 13` scans
  // better than the date tail.
  const parts = id.split('/')
  const root = parts[0].replace(/^([a-z][a-z0-9]*)-\d{8}-/i, '$1 ')
  return parts.length > 1 ? `${root}/${parts[parts.length - 1]}` : root
}
/** Cap a lane label so it never overflows the gutter over the ↗ button:
 *  SVG text neither wraps nor clips, and a long run title used to push the
 *  trace-jump button out of reach. The full title stays in the lane's
 *  <title> tooltip. Newlines collapse — task-derived titles carry them. */
export function capTail(text: string, max = 24): string {
  const flat = text.replace(/\s+/g, ' ').trim()
  return flat.length > max ? flat.slice(0, max - 1) + '…' : flat
}
function clock(iso: string) {
  const date = new Date(iso)
  return Number.isNaN(date.getTime()) ? '' : date.toTimeString().slice(0, 8)
}
/** Picker-friendly stamp: time only for today, `Mon DD HH:MM` for older runs. */
function when(iso: string) {
  const date = new Date(iso)
  if (Number.isNaN(date.getTime())) return ''
  if (date.toDateString() === new Date().toDateString()) return date.toTimeString().slice(0, 8)
  return `${date.toLocaleDateString('en', { month: 'short', day: 'numeric' })} ${date.toTimeString().slice(0, 5)}`
}

/** Format tick label adaptively based on visible time span and the axis step
 *  (stepMonths > 0 = calendar-month grid: month names, past ~10 months with
 *  the year, years only when a step spans 12+ months). */
export function formatTick(ms: number, span: number, stepMonths = 0): string {
  const d = new Date(ms)
  if (Number.isNaN(d.getTime())) return ''
  if (stepMonths >= 12) return String(d.getFullYear())
  if (stepMonths > 0) {
    const month = d.toLocaleDateString('en', { month: 'short' })
    // Eleven months can repeat a month name (Sep → Aug of the next year),
    // so the year joins the label once the window stretches that far.
    return span > 320 * 86400e3 ? `${month} '${String(d.getFullYear()).slice(2)}` : month
  }
  if (span <= 3 * 3600e3) return d.toTimeString().slice(0, 8)           // HH:MM:SS
  if (span <= 86400e3) return d.toTimeString().slice(0, 5)               // HH:MM
  const day = d.toLocaleDateString('en', { month: 'short', day: 'numeric' })
  const hm = d.toTimeString().slice(0, 5)
  if (span <= 7 * 86400e3) return `${day} ${hm}`                          // Mon DD HH:MM
  return day                                                                 // Mon DD
}
function ms(iso: string) { return new Date(iso).getTime() }

/** Gutter label budget is ~180px of .66rem mono ≈ 30 chars: propositions,
 * not opaque ids, are what the reader scans lanes by. */
function claimLabel(proposition: string): string {
  const flat = proposition.replace(/\s+/g, ' ').trim()
  return flat.length > 30 ? `${flat.slice(0, 29)}…` : flat
}


function roleColor(role: string | undefined, index: number) {
  if (!role) return '#565f89'
  const palette: Record<string, string> = { lead: '#7aa2f7', coder: '#73daca', reviewer: '#e0af68', qa: '#bb9af7' }
  return palette[role] ?? ROLE_COLORS[index % ROLE_COLORS.length]
}

/** Tooltip for a cross-agent disagreement: who proposed, who disputed, what
 * and why — the "where agents misled each other" story in one line. */
function misleadTitle(signal: MisleadSignal, t: (key: string, vars?: Record<string, string>) => string) {
  const head = t('timeline.mislead', { proposed: signal.proposedBy ?? '?', challenged: signal.challengedBy ?? '?' })
  const kind = t(`timeline.kind.${signal.kind}`) || signal.kind
  const why = signal.reason ? `\n${signal.reason}` : ''
  return `${head}\n${kind} · ${clock(signal.at)}\n«${claimLabel(signal.proposition)}»${why}`
}

/** Adaptive tick step so labels never collide. Day-level steps hold to a
 *  ~3-month window, weeks carry it to ~8; beyond that months have no fixed
 *  length, so 0 means «switch to the calendar-month grid» (axisTicks). */
function tickStep(span: number, width: number): number {
  const steps = [10e3, 30e3, 60e3, 120e3, 300e3, 600e3, 900e3, 1800e3, 3600e3, 3 * 3600e3, 6 * 3600e3, 12 * 3600e3, 86400e3, 2 * 86400e3, 3 * 86400e3, 7 * 86400e3, 14 * 86400e3]
  for (const step of steps) if ((step / span) * width >= 90) return step
  return 0
}

/** Axis ticks for the visible window. Sub-month steps are epoch-aligned
 *  multiples — weeks align to Mondays (the epoch was a Thursday, so the −3d
 *  shift lands the grid on week starts). At month granularity the grid
 *  becomes real calendar months (1/2/3/6/12… anchored to the 1st, local
 *  time), because a fixed «30d» step drifts against the wall calendar. */
export function axisTicks(t0: number, t1: number, width: number): { ticks: number[]; stepMonths: number } {
  const step = tickStep(t1 - t0, width)
  if (step > 0) {
    const weekShift = step >= 7 * 86400e3 ? 3 * 86400e3 : 0
    const ticks: number[] = []
    for (let t = Math.ceil((t0 + weekShift) / step) * step - weekShift; t <= t1; t += step) ticks.push(t)
    return { ticks, stepMonths: 0 }
  }
  const span = Math.max(1, t1 - t0)
  const maxTicks = Math.max(1, Math.floor(width / 90))
  const raw = span / (30.44 * 86400e3 * maxTicks)
  const stepMonths = [1, 2, 3, 6, 12, 24, 60, 120, 240].find((c) => c >= raw) ?? 480
  const anchor = new Date(t0)
  const monthIndex = anchor.getFullYear() * 12 + anchor.getMonth()
  const aligned = monthIndex - (monthIndex % stepMonths)
  const ticks: number[] = []
  for (let m = aligned; ; m += stepMonths) {
    const t = new Date(Math.floor(m / 12), ((m % 12) + 12) % 12, 1).getTime()
    if (t > t1) break
    if (t >= t0) ticks.push(t)
  }
  return { ticks, stepMonths }
}

export default function ExperienceTimeline({ project }: { project: string }) {
  const { t, locale } = useI18n()
  const org = useOrgUnits()
  const params = new URLSearchParams(window.location.search)
  const [events, setEvents] = useState<ObservationEvent[]>([])
  const [loading, setLoading] = useState(false)
  const [progress, setProgress] = useState<{ count: number; more: boolean } | null>(null)
  const [error, setError] = useState('')
  const [users, setUsers] = useState<User[]>([])
  // Names beat ids everywhere a human reads the page: details panes resolve
  // actor ids through the directory, the raw id stays the fallback.
  const userNameOf = useCallback((id: string | undefined) => (id ? (users.find((u) => u.id === id)?.name ?? id) : ''), [users])
  const [groupBy, setGroupBy] = useState<GroupBy>(() => { const v = params.get('group'); return (['unit','orguser','agent','day','theme','none'] as const).includes(v as GroupBy) ? v as GroupBy : 'unit' })
  const parseLens = (s: string | null): Lens => { if (!s) return DEFAULT_LENS; try { return { ...DEFAULT_LENS, ...JSON.parse(s) } } catch { return DEFAULT_LENS } }
  const [lens, setLens] = useState<Lens>(() => parseLens(params.get('lens')))
  const parseKinds = (s: string | null): Set<LifecycleKind> => { if (!s) return new Set(LIFECYCLE_KINDS); const arr = s.split(',').filter((k): k is LifecycleKind => LIFECYCLE_KINDS.includes(k as LifecycleKind)); return arr.length ? new Set(arr) : new Set(LIFECYCLE_KINDS) }
  const [kinds, setKinds] = useState<Set<LifecycleKind>>(() => parseKinds(params.get('kinds')))
  const [roleFilter, setRoleFilter] = useState(params.get('role') ?? 'all')
  const [scopeFilter, setScopeFilter] = useState(params.get('scope') ?? 'all')
  // Saga scoping: 'all' | saga id | 'none' (runs outside every saga).
  const [sagaFilter, setSagaFilter] = useState(params.get('saga') ?? 'all')
  const [bucketFilter, setBucketFilter] = useState<'all' | MemoryBucket>(() => { const v = params.get('bucket'); return (['active','stale','invalidated','archived'] as const).includes(v as MemoryBucket) ? v as MemoryBucket : 'all' })
  const [strengthMin, setStrengthMin] = useState(() => { const v = parseFloat(params.get('str') ?? ''); return Number.isFinite(v) && v >= 0 && v <= 1 ? v : 0 })
  const [recencyFilter, setRecencyFilter] = useState<RecencyFilter>(() => { const v = params.get('recency'); return (['all','last-run','24h','7d','30d'] as const).includes(v as RecencyFilter) ? v as RecencyFilter : 'all' })
  const [hasActivations, setHasActivations] = useState(params.get('activated') === '1')
  const [crossScopeOnly, setCrossScopeOnly] = useState(params.get('xscope') === '1')
  const [terminalFilter, setTerminalFilter] = useState<TerminalFilter>(() => { const v = params.get('life'); return (['all','alive','dead'] as const).includes(v as TerminalFilter) ? v as TerminalFilter : 'all' })
  const [hiddenRoots, setHiddenRoots] = useState<Set<string>>(() => { const v = params.get('hidden'); return v ? new Set(v.split(',')) : new Set() })
  // Lane aggregation state: id → aggregated?. Auto execution observations are
  // noise lanes (one per command); their merged lane starts aggregated.
  const [laneOverrides, setLaneOverrides] = useState<Record<string, boolean>>({ execution: true })
  // Run section collapse state, same override pattern as knowledge lanes:
  // groups default collapsed (the point of grouping at team scale), but a
  // small corpus auto-expands so single-user projects stay readable.
  const [groupOverrides, setGroupOverrides] = useState<Record<string, boolean>>({})
  const [chainOverrides, setChainOverrides] = useState<Record<string, boolean>>({})
  const [query, setQuery] = useState(params.get('q') ?? '')
  // The detail panel is selection-driven: it exists only while a knowledge
  // row is selected (opened by clicking a row, closed by its × button).
  const [selected, setSelected] = useState(params.get('selected') ?? '')
  const [runsOpen, setRunsOpen] = useState(false)
  const [runsQuery, setRunsQuery] = useState('')
  const [runsFailedOnly, setRunsFailedOnly] = useState(false)
  const [tuneOpen, setTuneOpen] = useState(false)
  const [focus, setFocus] = useState<{ at: string; eventId: string; label: string } | null>(null)
  const parseWindow = (s: string | null): { t0: number; t1: number } | null => { if (!s) return null; const [a, b] = s.split(',').map(Number); return a && b ? { t0: a, t1: b } : null }
  const [window_, setWindow] = useState<{ t0: number; t1: number } | null>(() => parseWindow(params.get('w')))
  const [width, setWidth] = useState(1100)

  const shellRef = useRef<HTMLDivElement>(null)
  const canvasRef = useRef<HTMLElement>(null)
  const svgRef = useRef<SVGSVGElement>(null)
  const dragRef = useRef<{ x: number; t0: number; t1: number } | null>(null)

  // Progressive load: pages walk newest-first from «now» using the timeline's
  // type vocabulary; every page paints as it lands. The initial burst stops at
  // the standing depth (3 days) once real structure (a run or a knowledge
  // row) is on the canvas; panning into the older, not-yet-loaded time pulls
  // the next page — the lazy-loading design has no date-filter UI.
  const eventsRef = useRef<ObservationEvent[]>([])
  const cursorRef = useRef<string | null>(null)
  const loadingMoreRef = useRef(false)
  const exhaustedRef = useRef(false)
  const windowRef = useRef<{ t0: number; t1: number } | null>(null)
  const sagaTasksRef = useRef<string[]>([])
  const [loadedCount, setLoadedCount] = useState(0)
  const [loadedRuns, setLoadedRuns] = useState(0)

  // Saga scoping data (docs/sagas.md): the project budget rollup carries the
  // sagas with their task_ids and the per-task saga_id — the task_ids feed the
  // journal's «tasks» filter so a saga-scoped timeline loads only that saga's
  // events, not the whole project window. Best-effort: a failed rollup just
  // leaves the filter on «all» (the client-side re-filter still narrows).
  const [budget, setBudget] = useState<ProjectBudget | null>(null)
  useEffect(() => {
    if (!project.trim()) return
    let cancelled = false
    void projectBudget(project.trim()).then((data) => { if (!cancelled) setBudget(data) }).catch(() => { if (!cancelled) setBudget(null) })
    return () => { cancelled = true }
  }, [project])
  /** Task ids of the selected saga — the server-side journal scope. Empty for
   *  «all»/«none»: neither narrows the fetch («none» has no positive task
   *  list; it re-filters the full window client-side). */
  const sagaTasks = useMemo(() => (sagaFilter !== 'all' && sagaFilter !== 'none' ? budget?.sagas?.find((saga) => saga.saga_id === sagaFilter)?.task_ids ?? [] : []), [sagaFilter, budget])
  const sagaScoped = sagaFilter !== 'all' && sagaFilter !== 'none' && sagaTasks.length > 0
  // Latest-ref pattern: fetchPage/load keep stable identities, so the chosen
  // scope rides a ref — pan backfills and the reload button pick up a saga
  // selected after the initial walk started.
  sagaTasksRef.current = sagaTasks

  const foldHasStructure = (events: ObservationEvent[]) => {
    const folded = foldExperience(events)
    return folded.runs.length >= MIN_RUNS_FOR_PAUSE || folded.rows.length >= MIN_RUNS_FOR_PAUSE
  }

  /** One page of the walk. Returns whether more pages may follow. */
  const fetchPage = async (projectID: string): Promise<boolean> => {
    if (!cursorRef.current) return false
    const cursor = cursorRef.current
    // tasks: the saga's bound task ids — the journal returns only that saga's
    // events (delegation children inherit the task), an order of magnitude
    // less traffic on a saga-scoped view. An older journal ignores the
    // unknown param and ships the whole window; the client-side saga filter
    // keeps the view correct either way.
    const page = await observationApi.events(projectID.trim(), cursor, undefined, undefined, { limit: 500, order: 'desc', types: TIMELINE_TYPES, tasks: sagaTasksRef.current.length ? sagaTasksRef.current : undefined })
    if (cursorRef.current !== cursor) return false // a reset happened meanwhile
    eventsRef.current = [...eventsRef.current, ...page.events]
    cursorRef.current = page.next_cursor ?? null
    exhaustedRef.current = !page.next_cursor
    setEvents([...eventsRef.current])
    setLoadedCount(eventsRef.current.length)
    setLoadedRuns(foldExperience(eventsRef.current).runs.length)
    return !exhaustedRef.current
  }

  const load = useCallback(async (projectID: string) => {
    if (!projectID.trim()) return
    setLoading(true); setError(''); setEvents([]); setWindow(null); setSelected('')
    eventsRef.current = []
    cursorRef.current = null
    exhaustedRef.current = false
    setLoadedCount(0)
    setLoadedRuns(0)
    try {
      // First page paints immediately; further pages extend into the past in
      // the background until the standing window has enough structure.
      const first = await observationApi.events(projectID.trim(), undefined, undefined, undefined, { limit: 500, order: 'desc', types: TIMELINE_TYPES })
      eventsRef.current = first.events
      cursorRef.current = first.next_cursor ?? null
      exhaustedRef.current = !first.next_cursor
      setEvents(first.events)
      setLoadedCount(first.events.length)
      setLoadedRuns(foldExperience(first.events).runs.length)
      const oldestLoaded = () => eventsRef.current.length ? ms(eventsRef.current[eventsRef.current.length - 1].occurred_at) : Number.POSITIVE_INFINITY
      const depthReached = () => oldestLoaded() <= Date.now() - INITIAL_DEPTH_MS
      const structured = () => foldHasStructure(eventsRef.current)
      let pages = 1
      while (!exhaustedRef.current && cursorRef.current && pages < MAX_INITIAL_PAGES && !(depthReached() && structured())) {
        pages += 1
        await fetchPage(projectID.trim())
      }
      const query = new URLSearchParams({ project: projectID.trim() })
      window.history.replaceState(null, '', `/experience?${query}`)
    } catch (failure) { setError(message(failure)) }
    finally { setLoading(false) }
  }, [])

  /** Backfills pages of history while the viewport reaches past the oldest
   *  loaded moment. Bounded per call so a deep pan loads in visible steps. */
  const refillOlder = useCallback(async (projectID: string) => {
    if (loadingMoreRef.current || exhaustedRef.current || !cursorRef.current) return
    loadingMoreRef.current = true
    setProgress({ count: eventsRef.current.length, more: true })
    try {
      for (let page = 0; page < 6; page += 1) {
        const oldest = eventsRef.current.length ? ms(eventsRef.current[eventsRef.current.length - 1].occurred_at) : Number.POSITIVE_INFINITY
        const viewportNeedsMore = (windowRef.current?.t0 ?? Number.NEGATIVE_INFINITY) < oldest
        if (!viewportNeedsMore) break
        if (!(await fetchPage(projectID.trim()))) break
      }
    } catch { /* the next pan retries */ } finally { loadingMoreRef.current = false; setProgress(null) }
  }, [])

  // When the viewport stretches past the oldest loaded moment, pull the next
  // page of history in (progressive backfill on pan/zoom into the past).
  useEffect(() => {
    windowRef.current = window_
    if (!window_ || !project.trim() || exhaustedRef.current) return
    const oldest = eventsRef.current.length ? eventsRef.current[eventsRef.current.length - 1].occurred_at : ''
    if (!oldest) return
    if (window_.t0 < ms(oldest)) void refillOlder(project.trim())
  }, [window_, project, refillOlder])

  useEffect(() => { void load(project) }, [project, load, sagaFilter, sagaScoped])
  // Org-unit grouping maps run actors to their unit via the user directory.
  useEffect(() => { void workspaceApi.listUsers().then((data) => setUsers(data.users ?? [])).catch(() => setUsers([])) }, [])

  // Awareness deliveries (docs/temporality-organizational-operations-spec.md
  // §7-8): what the supervisor routed to which run — the overlay draws dots
  // on the target runs' lanes and a vertical link per spread. Best-effort:
  // an older kernel without the org API simply renders no overlay.
  const [deliveries, setDeliveries] = useState<OrgDelivery[]>([])
  useEffect(() => {
    if (!project.trim()) return
    let cancelled = false
    void orgApi.awarenessFlow({ limit: 1000 })
      .then((page) => { if (!cancelled) setDeliveries((page.flow ?? []).map((entry) => entry.delivery)) })
      .catch(() => { if (!cancelled) setDeliveries([]) })
    return () => { cancelled = true }
  }, [project])

  // Sync investigation state to URL for shareable links.
  useEffect(() => {
    const urlParams = new URLSearchParams()
    urlParams.set('project', project)
    const lensObj: Record<string, boolean> = {}
    for (const [k, v] of Object.entries(lens)) { if (v !== DEFAULT_LENS[k as keyof Lens]) lensObj[k] = v }
    if (Object.keys(lensObj).length) urlParams.set('lens', JSON.stringify(lensObj))
    const kindArr = [...kinds]
    if (kindArr.length !== LIFECYCLE_KINDS.length || !LIFECYCLE_KINDS.every((k) => kinds.has(k))) urlParams.set('kinds', kindArr.join(','))
    if (roleFilter !== 'all') urlParams.set('role', roleFilter)
    if (scopeFilter !== 'all') urlParams.set('scope', scopeFilter)
    if (sagaFilter !== 'all') urlParams.set('saga', sagaFilter)
    if (bucketFilter !== 'all') urlParams.set('bucket', bucketFilter)
    if (strengthMin > 0) urlParams.set('str', strengthMin.toFixed(2))
    if (recencyFilter !== 'all') urlParams.set('recency', recencyFilter)
    if (hasActivations) urlParams.set('activated', '1')
    if (crossScopeOnly) urlParams.set('xscope', '1')
    if (terminalFilter !== 'all') urlParams.set('life', terminalFilter)
    if (hiddenRoots.size) urlParams.set('hidden', [...hiddenRoots].join(','))
    if (query) urlParams.set('q', query)
    if (selected) urlParams.set('selected', selected)
    if (window_) urlParams.set('w', `${window_.t0},${window_.t1}`)
    if (groupBy !== 'unit') urlParams.set('group', groupBy)
    window.history.replaceState(null, '', `/experience?${urlParams.toString()}`)
  }, [project, lens, kinds, roleFilter, scopeFilter, sagaFilter, bucketFilter, strengthMin, recencyFilter, hasActivations, crossScopeOnly, terminalFilter, hiddenRoots, query, selected, window_, groupBy])

  const model = useMemo(() => (events.length ? foldExperience(events) : null), [events])

  // Saga filter plumbing (docs/sagas.md): the server-side scope is the saga's
  // task_ids via the journal «tasks» filter (see fetchPage); this block is
  // the client-side mirror — task → saga from the budget rollup, run → task
  // from the journal context (the first event that names a task wins). A
  // saga binds TASKS, so its runs are the ones whose events carry one of the
  // saga's tasks; child runs inherit through the root id prefix. It keeps
  // the view correct when the journal is old (ignores «tasks») and powers
  // the «без саги» mode, which has no positive task list at all.
  const taskSaga = useMemo(() => {
    const map = new Map<string, string>()
    if (budget) for (const task of budget.tasks ?? []) if (task.saga_id) map.set(task.task_id, task.saga_id)
    return map
  }, [budget])
  const sagaOptions = useMemo(() =>
    (budget?.sagas ?? []).filter((saga) => !saga.merged_into).map((saga) => ({ id: saga.saga_id, title: saga.title || saga.saga_id })),
  [budget])
  const runTask = useMemo(() => {
    const map = new Map<string, string>()
    for (const event of events) {
      const run = event.context?.run
      const task = event.context?.task
      if (run && task && !map.has(run)) map.set(run, task)
    }
    return map
  }, [events])
  /** Root run ids inside the selected saga (for «none» — outside every
   *  saga). null = no saga scoping. */
  const sagaRoots = useMemo(() => {
    if (sagaFilter === 'all') return null
    const allowed = new Set<string>()
    for (const [run, task] of runTask) {
      const saga = taskSaga.get(task)
      if (sagaFilter === 'none' ? !saga : saga === sagaFilter) allowed.add(run.split('/')[0])
    }
    return allowed
  }, [sagaFilter, runTask, taskSaga])

  // Canvas width, not shell width: the svg must fit the column it renders in
  // (and re-measure when the detail panel is hidden).
  useEffect(() => {
    const element = canvasRef.current
    if (!element) return
    const fitHeight = () => {
      // The section gets exactly what the window has below its top edge:
      // window height minus the real chrome stacked above (app header,
      // controls, meta, toolbar — measured, never guessed).
      const top = element.getBoundingClientRect().top
      element.style.height = `${Math.max(360, window.innerHeight - Math.max(0, top))}px`
    }
    const observer = new ResizeObserver((entries) => {
      setWidth(Math.max(640, entries[0].contentRect.width))
      fitHeight()
    })
    observer.observe(element)
    window.addEventListener('resize', fitHeight)
    fitHeight()
    return () => { observer.disconnect(); window.removeEventListener('resize', fitHeight) }
  }, [model])

  const view = useMemo(() => {
    if (!model) return null
    const from = ms(model.bounds.from)
    const to = ms(model.bounds.to)
    const pad = Math.max(1, (to - from) * 0.03)
    const full = { t0: from - pad, t1: to + pad }
    const active = window_ ?? full
    const roots = model.runs.filter((run) => !run.parentRun)
    const roleRuns = model.runs.filter((run) => run.role)
    const roles = [...new Set(roleRuns.map((run) => run.role))].sort()
    const scopes = model.scopes.map((scope) => scope.id).sort()
    const needle = query.trim().toLowerCase()
    const lastRunId = model.runs.length ? model.runs[model.runs.length - 1].id : ''
    const now = Date.now()
    const recencyCutoff = recencyFilter === 'all' ? 0 : recencyFilter === 'last-run' ? (model.runs.length ? ms(model.runs[model.runs.length - 1].startedAt) : 0) : recencyFilter === '24h' ? now - 86400e3 : recencyFilter === '7d' ? now - 7 * 86400e3 : now - 30 * 86400e3
    // Runs must EARN their lane: only runs with at least one knowledge
    // activity point inside the active window stay visible — otherwise the
    // timeline fills with long empty stripes of runs that did nothing here.
    const runsWithWindowActivity = new Set<string>()
    for (const row of model.rows) {
      for (const point of row.points) {
        const at = ms(point.at)
        if (at >= active.t0 && at <= active.t1 && point.run) runsWithWindowActivity.add(point.run)
      }
    }
    const visibleRun = (run: RunInfo) => !hiddenRoots.has(run.parentRun ?? '') && !hiddenRoots.has(run.id.split('/')[0]) && (sagaRoots === null || sagaRoots.has(run.id.split('/')[0]) || sagaRoots.has(run.parentRun ?? '')) && (roleFilter === 'all' || run.role === roleFilter || !run.role) && (recencyFilter === 'all' || ms(run.startedAt) >= recencyCutoff) && runsWithWindowActivity.has(run.id)
    const visibleRuns = model.runs.filter(visibleRun)
    const visibleRunIds = new Set(visibleRuns.map((r) => r.id))
    const visibleRow = (row: KnowledgeRow) =>
      (bucketFilter === 'all' || stateBucket(row.state) === bucketFilter) &&
      (scopeFilter === 'all' || row.scopes.primary === scopeFilter) &&
      (roleFilter === 'all' || row.roles.includes(roleFilter)) &&
      (!needle || queryMatchesText(needle, row.proposition) || row.knowledgeId.toLowerCase().includes(needle)) &&
      row.points.some((point) => kinds.has(point.kind)) &&
      row.runs.some((run) => !hiddenRoots.has(run.split('/')[0])) &&
      (sagaRoots === null || row.runs.some((run) => sagaRoots.has(run.split('/')[0]))) &&
      row.strength >= strengthMin &&
      (recencyFilter === 'all' || ms(row.lastAt) >= recencyCutoff) &&
      (!hasActivations || row.points.some((pt) => ['recalled', 'injected', 'reused'].includes(pt.kind))) &&
      (!crossScopeOnly || row.scopes.secondary.length > 0) &&
      (terminalFilter === 'all' || (terminalFilter === 'alive' ? !row.terminal : !!row.terminal)) &&
      // Viewport discipline: a zoomed timeline must not drag in the whole
      // corpus — a row earns its lane only when something actually happened
      // to it inside the visible window. At full zoom this is a no-op.
      row.points.some((point) => { const at = ms(point.at); return at >= active.t0 && at <= active.t1 })
    const visibleRows = model.rows.filter(visibleRow)
    const visibleRowIds = new Set(visibleRows.map((row) => row.knowledgeId))
    // Claim lanes render as before; every execution lane merges into one
    // collapsed-by-default lane so per-command auto rows stop flooding lanes.
    const claimLanes = model.scopes
      .filter((scope) => scope.kind !== 'execution')
      .map((scope) => ({ scope, rows: scope.rows.filter((row) => visibleRowIds.has(row.knowledgeId)) }))
      .filter((entry) => entry.rows.length > 0)
    const executionRows = model.scopes.filter((scope) => scope.kind === 'execution').flatMap((scope) => scope.rows.filter((row) => visibleRowIds.has(row.knowledgeId)))
    const executionLane = executionRows.length ? [{
      scope: {
        id: 'execution', title: 'execution observations', kind: 'execution' as const, rows: executionRows,
        runs: [...new Set(executionRows.flatMap((row) => row.runs))], roles: [...new Set(executionRows.flatMap((row) => row.roles))],
        firstAt: executionRows.reduce((min, row) => row.firstAt < min ? row.firstAt : min, executionRows[0].firstAt),
        lastAt: executionRows.reduce((max, row) => row.lastAt > max ? row.lastAt : max, executionRows[0].lastAt),
      },
      rows: executionRows,
    }] : []
    const visibleScopes = [...claimLanes, ...executionLane]
    // Semantic zoom: at wide spans and scale, multi-row lanes collapse into
    // one summary band each; explicit clicks override, `fit` resets.
    const autoAggregate = (active.t1 - active.t0) / Math.max(1, full.t1 - full.t0) > AGGREGATE_RATIO && visibleRows.length > AUTO_AGGREGATE_ROWS
    const aggregatedIds = new Set<string>()
    for (const { scope, rows } of visibleScopes) {
      if (rows.length < 2 && scope.id !== 'execution') continue
      const override = laneOverrides[scope.id]
      const aggregated = override !== undefined ? override : (scope.id === 'execution' ? true : autoAggregate)
      if (aggregated) aggregatedIds.add(scope.id)
    }
    const conflictsPresent = model.lineage.length > 0 || model.rows.some((row) => row.points.some((point) => point.kind === 'contradicted' || point.kind === 'weakened' || point.kind === 'archived'))
    const showEpisodes = (active.t1 - active.t0) / Math.max(1, full.t1 - full.t0) < EPISODE_RATIO
    // ── Run section layout: groups → chains → run lanes ─────────────────────
    // At team scale a flat run list is unreadable, so runs collapse three
    // levels deep: org group (or agent/day) → delegation chain → single run.
    const { chains, rootOf } = buildRunChains(visibleRuns)
    // Run → dominant theme (for group-by-theme): the topic most of the run's
    // knowledge activity belongs to, from the same taxonomy as the map.
    const runTheme = (() => {
      const counts = new Map<string, Map<string, number>>()
      for (const row of model.rows) {
        for (const topic of row.topics ?? []) {
          const key = topic.trim().toLowerCase()
          if (!key) continue
          for (const point of row.points) {
            if (!point.run) continue
            const perRun = counts.get(point.run) ?? new Map<string, number>()
            perRun.set(key, (perRun.get(key) ?? 0) + 1)
            counts.set(point.run, perRun)
          }
        }
      }
      const top = new Map<string, string>()
      for (const [run, topics] of counts) {
        let best = '', bestCount = 0
        for (const [topic, count] of topics) {
          if (count > bestCount) { bestCount = count; best = topic }
        }
        if (best) top.set(run, best)
      }
      return top
    })()
    const userById = new Map(users.map((u) => [u.id, u]))
    const userName = (id: string | undefined) => (id ? (userById.get(id)?.name ?? id) : '')
    const unitName = new Map(org.units.map((u) => [u.id, u.name]))
    const groupOf = (root: RunInfo): { key: string; label: string; order: string } => {
      if (groupBy === 'none') return { key: 'all', label: t('timeline.group.all_runs'), order: '0' }
      if (groupBy === 'day') { const day = root.startedAt.slice(0, 10); return { key: day, label: day, order: day } }
      if (groupBy === 'agent') { const agent = root.agentId || root.role || '—'; return { key: agent, label: agent, order: agent } }
      if (groupBy === 'theme') {
        // The run's dominant theme: the topic most of its knowledge activity
        // belongs to (unknown → «без темы»). Тема — та же таксономия, что
        // красит карту и treemap.
        const topic = runTheme.get(root.id) || runTheme.get(`${root.id}/%`)
        if (topic) return { key: `theme:${topic}`, label: topic, order: topic }
        return { key: 'theme:none', label: t('timeline.group.unassigned'), order: 'zzz-theme' }
      }
      const actor = root.actor
      const user = actor ? userById.get(actor) : undefined
      if (user?.org_unit_id) { const name = unitName.get(user.org_unit_id) ?? user.org_unit_id; return { key: user.org_unit_id, label: name, order: name } }
      if (user) return { key: `actor:${actor}`, label: user.name, order: user.name }
      if (actor && !user) return { key: `actor:${actor}`, label: actor, order: `zz-${actor}` }
      return { key: 'unassigned', label: t('timeline.group.unassigned'), order: 'zzz-unassigned' }
    }
    // Org unit → user: the composite groups read as a two-level collapse —
    // the unit's people and their runs, one header per person.
    const groupOfOrgUser = (root: RunInfo): { key: string; label: string; order: string } => {
      const actor = root.actor
      const user = actor ? userById.get(actor) : undefined
      const unitLabel = user?.org_unit_id ? (unitName.get(user.org_unit_id) ?? user.org_unit_id) : t('timeline.group.unassigned')
      const userLabel = user?.name ?? (actor || t('timeline.group.unassigned'))
      const key = `${user?.org_unit_id ?? 'no-unit'}\u0000${user?.id ?? actor ?? 'no-actor'}`
      return { key: `orguser:${key}`, label: `${unitLabel} · ${userLabel}`, order: `${unitLabel}\u0000${userLabel}` }
    }
    const groupOfFor = (root: RunInfo) => (groupBy === 'orguser' ? groupOfOrgUser(root) : groupOf(root))
    const groupsMap = new Map<string, RunGroup>()
    for (const chain of chains) {
      const g = groupOfFor(chain.root)
      let group = groupsMap.get(g.key)
      if (!group) { group = { id: g.key, label: g.label, order: g.order, chains: [], runs: [], failed: 0, knowledgeEvents: 0, firstAt: chain.root.startedAt, lastAt: chain.lastAt, misleads: [] }; groupsMap.set(g.key, group) }
      group.chains.push(chain)
      group.runs.push(...chain.runs)
      if (chain.failed) group.failed += 1
      for (const run of chain.runs) group.knowledgeEvents += run.knowledgeEvents
      if (chain.root.startedAt < group.firstAt) group.firstAt = chain.root.startedAt
      if (chain.lastAt > group.lastAt) group.lastAt = chain.lastAt
    }
    const groups = [...groupsMap.values()].sort((a, b) => a.order < b.order ? -1 : a.order > b.order ? 1 : 0)
    // Cross-agent disagreements land on the run where the contradiction was
    // discovered, so each signal is attributable to a chain and a group.
    const misleads = detectMisleads(visibleRows)
    const runIdsByGroup = new Map(groups.map((group) => [group.id, new Set(group.runs.map((run) => run.id))]))
    for (const group of groups) group.misleads = []
    const misleadsByRun = new Map<string, MisleadSignal[]>()
    for (const signal of misleads) {
      if (!signal.run) continue
      const list = misleadsByRun.get(signal.run) ?? []
      list.push(signal)
      misleadsByRun.set(signal.run, list)
      for (const group of groups) {
        if (runIdsByGroup.get(group.id)?.has(signal.run)) group.misleads.push(signal)
      }
    }
    const autoExpand = chains.length <= AUTO_EXPAND_CHAINS
    const groupExpanded: Record<string, boolean> = {}
    const chainExpanded: Record<string, boolean> = {}
    const groupHeaderY = new Map<string, number>()
    const groupBandY = new Map<string, number>()
    const chainLaneY = new Map<string, number>()
    const runLaneY = new Map<string, number>()
    let y = AXIS_HEIGHT
    for (const group of groups) {
      const expanded = groupOverrides[group.id] ?? autoExpand
      groupExpanded[group.id] = expanded
      groupHeaderY.set(group.id, y + GROUP_HEADER / 2)
      y += GROUP_HEADER
      if (!expanded) {
        const bandCenter = y + AGGREGATE_LANE / 2
        groupBandY.set(group.id, bandCenter)
        y += AGGREGATE_LANE
        for (const run of group.runs) runLaneY.set(run.id, bandCenter)
        continue
      }
      for (const chain of group.chains) {
        const chainOpen = chainOverrides[chain.root.id] ?? autoExpand
        chainExpanded[chain.root.id] = chainOpen
        if (!chainOpen) {
          const laneCenter = y + RUN_LANE / 2
          chainLaneY.set(chain.root.id, laneCenter)
          y += RUN_LANE
          for (const run of chain.runs) runLaneY.set(run.id, laneCenter)
          continue
        }
        for (const run of chain.runs) { runLaneY.set(run.id, y + RUN_LANE / 2); y += RUN_LANE }
      }
      y += 4
    }
    const rowY = new Map<string, number>()
    const scopeHeaderY = new Map<string, number>()
    const bandY = new Map<string, number>()
    const populationY = y + 10
    if (lens.experience) {
      y = populationY + POPULATION_LANE
      for (const { scope, rows } of visibleScopes) {
        scopeHeaderY.set(scope.id, y + SCOPE_HEADER / 2)
        y += SCOPE_HEADER
        if (aggregatedIds.has(scope.id)) { bandY.set(scope.id, y + AGGREGATE_LANE / 2); y += AGGREGATE_LANE; continue }
        for (const row of rows) { rowY.set(row.knowledgeId, y + ROW_LANE / 2); y += ROW_LANE }
        y += 4
      }
    }
    const visibleLinks = model.links.filter((link) => {
      const offeredRun = link.offeredRun?.split('/')[0] ?? ''
      const usedRun = link.usedRun?.split('/')[0] ?? ''
      if (hiddenRoots.has(offeredRun) || hiddenRoots.has(usedRun)) return false
      if (recencyFilter !== 'all') {
        const offeredVisible = link.offeredRun ? visibleRunIds.has(link.offeredRun) : false
        const usedVisible = link.usedRun ? visibleRunIds.has(link.usedRun) : false
        if (!offeredVisible && !usedVisible) return false
      }
      return visibleRowIds.has(link.knowledgeId)
    })
    return { full, active, roots, roles, scopes, visibleRuns, visibleRows, visibleRowIds, visibleRunIds, visibleLinks, visibleScopes, aggregatedIds, conflictsPresent, showEpisodes, runLaneY, rowY, scopeHeaderY, bandY, populationY, groups, groupExpanded, groupHeaderY, groupBandY, chainLaneY, chainExpanded, rootOf, autoExpand, misleadsByRun, height: y + 8 }
  }, [model, window_, hiddenRoots, sagaRoots, roleFilter, scopeFilter, bucketFilter, strengthMin, recencyFilter, hasActivations, crossScopeOnly, terminalFilter, kinds, lens.experience, laneOverrides, query, groupBy, users, org.units, groupOverrides, chainOverrides, t])

  const activity = useMemo(() => {
    const map = new Map<string, { tools: number[]; models: number[] }>()
    for (const event of events) {
      const run = event.context?.run
      if (!run) continue
      if (event.type !== 'tool.started' && event.type !== 'model.started') continue
      const entry = map.get(run) ?? { tools: [], models: [] }
      const at = ms(event.occurred_at)
      if (event.type === 'tool.started') entry.tools.push(at)
      else entry.models.push(at)
      map.set(run, entry)
    }
    return map
  }, [events])

  // Native wheel listener: React attaches wheel as passive, so zoom needs preventDefault.
  useEffect(() => {
    const element = svgRef.current
    if (!element || !view) return
    const onWheel = (wheel: WheelEvent) => {
      // The left label column is a panel, not timeline canvas: wheel there must
      // keep native page scrolling instead of zooming.
      const rect = element.getBoundingClientRect()
      if (wheel.clientX - rect.left < GUTTER) return

      // Detect pinch-to-zoom: ctrl+wheel (desktop trackpad) or very large deltaY
      // with no deltaX (touchscreen pinch).
      const isPinch = wheel.ctrlKey || (Math.abs(wheel.deltaY) > 30 && wheel.deltaX === 0 && !Number.isInteger(wheel.deltaY))

      // Horizontal pan: only horizontal movement, not a pinch
      if (!isPinch && Math.abs(wheel.deltaX) > Math.abs(wheel.deltaY) && Math.abs(wheel.deltaX) > 2) {
        wheel.preventDefault()
        setWindow((current) => {
          const state = current ?? view.full
          const msPerPx = (state.t1 - state.t0) / Math.max(1, rect.width - GUTTER)
          const bounded = Math.min(view.full.t1 - state.t1, Math.max(view.full.t0 - state.t0, wheel.deltaX * msPerPx))
          return { t0: state.t0 + bounded, t1: state.t1 + bounded }
        })
        return
      }

      // Vertical scroll (not pinch, not horizontal): let the page scroll
      if (!isPinch && Math.abs(wheel.deltaY) > Math.abs(wheel.deltaX)) {
        return // don't preventDefault — let the page scroll normally
      }

      // Pinch zoom
      if (!isPinch) return
      wheel.preventDefault()
      const x = wheel.clientX - rect.left - GUTTER
      setWindow((current) => {
        const state = current ?? view.full
        const span = state.t1 - state.t0
        const ratio = Math.min(1, Math.max(0, x / Math.max(1, rect.width - GUTTER)))
        const pivot = state.t0 + span * ratio
        // Smooth exponential scale for pinch
        const factor = Math.min(2, Math.max(0.5, Math.exp(wheel.deltaY * 0.005)))
        let next0 = pivot - (pivot - state.t0) * factor
        let next1 = pivot + (state.t1 - pivot) * factor
        if (next1 - next0 < 5000) return state
        const min = view.full.t0, max = view.full.t1
        if (next0 < min) { next1 += min - next0; next0 = min }
        if (next1 > max) { next0 -= next1 - max; next1 = max }
        return { t0: next0, t1: next1 }
      })
    }
    element.addEventListener('wheel', onWheel, { passive: false })
    return () => element.removeEventListener('wheel', onWheel)
  }, [view])

  if (!model || !view) {
    return <div className="observability-shell" data-learn="page.experience" ref={shellRef}>
      <Header project={project} load={load} loading={loading} />
      {error && <div className="obs-error" role="alert">{error}<small>Проверьте, что журнал доступен на {API_BASE}.</small></div>}
      {loading && <div className="status" role="status"><span className="spinner" /> {t('timeline.loading')} {progress ? `${pluralT(t, locale, 'timeline.loaded_events_n', progress.count)}${progress.more ? '…' : ''}` : ''}</div>}
      {!loading && !error && <div className="obs-controls">
        <p className="obs-empty">{project
          ? (t('timeline.empty_project') ?? 'No events for this project yet.')
          : (t('timeline.empty_no_project') ?? 'Enter a project ID and open the timeline.')}</p>
      </div>}
    </div>
  }

  const track = Math.max(200, width - GUTTER)
  const x = (at: string | number) => {
    const value = typeof at === 'number' ? at : ms(at)
    const span = view.active.t1 - view.active.t0
    return GUTTER + ((value - view.active.t0) / span) * track
  }
  const selectedRow = model.rows.find((row) => row.knowledgeId === selected)
  const rowOf = new Map(model.rows.map((row) => [row.knowledgeId, row]))

  const toggleKind = (kind: LifecycleKind) => setKinds((current) => {
    const next = new Set(current)
    if (next.has(kind)) next.delete(kind)
    else next.add(kind)
    return next.size ? next : new Set(LIFECYCLE_KINDS)
  })
  const toggleRoot = (root: string) => setHiddenRoots((current) => {
    const next = new Set(current)
    if (next.has(root)) next.delete(root)
    else next.add(root)
    return next
  })
  const focusOn = (at: string, eventId: string, label: string) => {
    setFocus({ at, eventId, label })
    setWindow(windowAround(at, model.bounds))
  }
  const resetMemoryLens = () => {
    setBucketFilter('all'); setTerminalFilter('all'); setRecencyFilter('all')
    setHasActivations(false); setCrossScopeOnly(false); setStrengthMin(0)
  }
  const applyViewPreset = (name: PresetName) => {
    const preset = VIEW_PRESETS[name]
    setLens({ ...preset.lens })
    setKinds(new Set(preset.kinds))
    setBucketFilter(preset.memory.bucket)
    setTerminalFilter(preset.memory.terminal)
    setRecencyFilter(preset.memory.recency)
    setHasActivations(preset.memory.activated)
    setCrossScopeOnly(preset.memory.xscope)
    setStrengthMin(preset.memory.strength)
  }
  const activePreset: PresetName | 'custom' = (Object.keys(VIEW_PRESETS) as PresetName[]).find((name) => {
    const preset = VIEW_PRESETS[name]
    return (Object.keys(DEFAULT_LENS) as (keyof Lens)[]).every((key) => lens[key] === preset.lens[key]) &&
      kinds.size === preset.kinds.length && [...kinds].every((kind) => preset.kinds.includes(kind)) &&
      preset.memory.bucket === bucketFilter && preset.memory.terminal === terminalFilter && preset.memory.recency === recencyFilter &&
      preset.memory.activated === hasActivations && preset.memory.xscope === crossScopeOnly && preset.memory.strength === strengthMin
  }) ?? 'custom'
  // Tune-button badge: how many fine-grained filters currently constrain the view.
  const fineCount = [roleFilter !== 'all', scopeFilter !== 'all', bucketFilter !== 'all', terminalFilter !== 'all', recencyFilter !== 'all', strengthMin > 0, hasActivations, crossScopeOnly].filter(Boolean).length

  const { ticks, stepMonths } = axisTicks(view.active.t0, view.active.t1, track)

  // Run-picker list: search + failed-only narrow the roots; «all/none» act on
  // this visible subset so filtering stays meaningful with hundreds of runs.
  const runsNeedle = runsQuery.trim().toLowerCase()
  const pickerRoots = view.roots.filter((root) => {
    if (runsFailedOnly && root.status !== 'failed') return false
    if (!runsNeedle) return true
    const title = model.runs.find((run) => run.id === root.id)?.title
    return (title ?? root.id).toLowerCase().includes(runsNeedle) || root.id.toLowerCase().includes(runsNeedle)
  })

  return <div className="observability-shell" data-learn="page.experience" ref={shellRef}>
    <Header project={project} load={load} loading={loading} />
    {error && <div className="obs-error" role="alert">{error}</div>}
    <div className="experience-meta">
      <span>{view.groups.length} {t('timeline.groups_abbr')} · {view.groups.reduce((sum, group) => sum + group.chains.length, 0)} {t('timeline.team_runs')} · {view.visibleRows.length}{view.visibleRows.length < model.rows.length ? `/${model.rows.length}` : ''} {t('timeline.experiences')} · {model.scopes.length} {t('timeline.scopes')} · {model.totals.events} {t('timeline.events')}</span>
      <span className="experience-note">
        {t('timeline.active')} {model.rows.filter((row) => stateBucket(row.state) === 'active').length} · {t('timeline.stale')} {model.rows.filter((row) => stateBucket(row.state) === 'stale').length} · {t('timeline.invalidated')} {model.rows.filter((row) => stateBucket(row.state) === 'invalidated').length} · {t('timeline.archived')} {model.rows.filter((row) => stateBucket(row.state) === 'archived').length} · {t('timeline.activations')} {view.visibleLinks.length}
      </span>
      {loading || progress ? (
        <span className="experience-note" role="status">
          <span className="spinner" /> {pluralT(t, locale, 'timeline.loaded_events_n', loadedCount)} · {pluralT(t, locale, 'timeline.loaded_runs_n', loadedRuns)}{exhaustedRef.current ? '' : ` · ${t('timeline.loading_more')}`}
        </span>
      ) : null}
      {lens.conflicts && !view.conflictsPresent && <span className="experience-note">{t('timeline.no_conflicts')}</span>}
    </div>
    <div className="experience-toolbar">
      {(Object.keys(VIEW_PRESETS) as PresetName[]).map((name) => (
        <button key={name} className={`preset-chip ${activePreset === name ? 'on' : ''}`} onClick={() => applyViewPreset(name)}>{t(`timeline.preset.${name}`)}</button>
      ))}
      <span className="lens-sep" />
      <input className="toolbar-search" type="search" value={query} onChange={(change) => setQuery(change.target.value)} placeholder={t('timeline.claim_text_id')} title={t('timeline.filter_experiences')} />
      <label className="toolbar-select">{t('timeline.group.label')}
        <select value={groupBy} onChange={(change) => { setGroupBy(change.target.value as GroupBy); setGroupOverrides({}); setChainOverrides({}) }} title={t('timeline.group.title')}>
          {GROUP_BY_OPTIONS.map((opt) => <option key={opt.value} value={opt.value}>{t(opt.label)}</option>)}
        </select>
      </label>
      <label className="toolbar-select">{t('timeline.filter.saga')}
        <select value={sagaFilter} onChange={(change) => setSagaFilter(change.target.value)} title={t('timeline.filter.saga_hint')}>
          <option value="all">{t('timeline.saga.all')}</option>
          {sagaOptions.map((saga) => <option key={saga.id} value={saga.id}>{capTail(saga.title, 42)}</option>)}
          {sagaFilter !== 'all' && sagaFilter !== 'none' && !sagaOptions.some((saga) => saga.id === sagaFilter) && <option value={sagaFilter}>{capTail(sagaFilter, 42)}</option>}
          <option value="none">{t('timeline.saga.none')}</option>
        </select>
      </label>
      <div className="toolbar-right">
        <div className="run-picker">
          {runsOpen && <div className="run-picker-backdrop" onClick={() => setRunsOpen(false)} />}
          <button className={`run-picker-toggle ${hiddenRoots.size ? 'filtered' : ''}`} onClick={() => setRunsOpen((open) => !open)}>
            {t('timeline.runs_abbr')} {view.roots.filter((root) => !hiddenRoots.has(root.id)).length}/{view.roots.length}
            <ChevronDown size={12} className="chevron-flip" data-open={runsOpen ? 'true' : 'false'} style={{ color: 'currentColor', flexShrink: 0 }} />
          </button>
          {runsOpen && <div className="run-picker-panel">
            <div className="run-picker-filter">
              <input type="search" value={runsQuery} onChange={(change) => setRunsQuery(change.target.value)} placeholder={t('timeline.runs_filter')} />
              <button className={`run-picker-chip ${runsFailedOnly ? 'on' : ''}`} onClick={() => setRunsFailedOnly((only) => !only)}>{t('timeline.runs_failed_only')}</button>
            </div>
            <div className="run-picker-actions">
              <button onClick={() => setHiddenRoots((current) => { const next = new Set(current); pickerRoots.forEach((root) => next.delete(root.id)); return next })}>{t('timeline.runs_all')}</button>
              <button onClick={() => setHiddenRoots((current) => { const next = new Set(current); pickerRoots.forEach((root) => next.add(root.id)); return next })}>{t('timeline.runs_none')}</button>
            </div>
            <ul>
              {pickerRoots.map((root) => {
                const title = model.runs.find((run) => run.id === root.id)?.title
                return (
                  <li key={root.id}>
                    <label>
                      <input type="checkbox" checked={!hiddenRoots.has(root.id)} onChange={() => toggleRoot(root.id)} />
                      <span>{title ?? shortRun(root.id)}</span>
                      <small className={root.status === 'failed' ? 'failed' : ''}>{when(root.startedAt)}{root.status ? ` · ${runStatusLabel(root.status, locale)}` : ''}</small>
                    </label>
                  </li>
                )
              })}
              {pickerRoots.length === 0 && <li className="run-picker-empty">{t('timeline.runs_not_found')}</li>}
            </ul>
          </div>}
        </div>
        <div className="tune-picker">
          {tuneOpen && <div className="run-picker-backdrop" onClick={() => setTuneOpen(false)} />}
          <button className={`tune-toggle ${tuneOpen ? 'open' : ''} ${fineCount ? 'filtered' : ''}`} onClick={() => setTuneOpen((open) => !open)}>
            {t('timeline.tune')}
            {fineCount > 0 && <span className="tune-badge">{fineCount}</span>}
            <ChevronDown size={12} className="chevron-flip" data-open={tuneOpen ? 'true' : 'false'} style={{ color: 'currentColor', flexShrink: 0 }} />
          </button>
          {tuneOpen && <div className="tune-panel">
            <section>
              <h5>{t('timeline.tune.layers')}</h5>
              <div className="tune-row">
                {(Object.keys(DEFAULT_LENS) as (keyof Lens)[]).map((key) => (
                  <label key={key} className={`lens-toggle ${lens[key] ? 'on' : ''}`}>
                    <input type="checkbox" checked={lens[key]} onChange={(change) => setLens((current) => ({ ...current, [key]: change.target.checked }))} />
                    {t(`timeline.${key}`)}
                  </label>
                ))}
              </div>
            </section>
            <section>
              <h5>{t('timeline.tune.kinds')}</h5>
              <div className="tune-row">
                {LIFECYCLE_KINDS.map((kind) => (
                  <button key={kind} className={`kind-chip ${kinds.has(kind) ? 'on' : ''}`} style={{ ['--chip' as string]: LIFECYCLE_COLORS[kind] }} onClick={() => toggleKind(kind)}>{t(`timeline.kind.${kind}`)}</button>
                ))}
              </div>
            </section>
            <section>
              <h5>{t('timeline.tune.memory')}</h5>
              <div className="tune-row">
                {MEMORY_LENS_PRESETS.map((preset) => (
                  <button key={preset.label} className="preset-chip" onClick={() => { setBucketFilter(preset.bucket); setTerminalFilter(preset.terminal); setRecencyFilter(preset.recency); setHasActivations(preset.activated); setCrossScopeOnly(preset.xscope); setStrengthMin(preset.strength) }}>{t(preset.label)}</button>
                ))}
                {(bucketFilter !== 'all' || terminalFilter !== 'all' || recencyFilter !== 'all' || hasActivations || crossScopeOnly || strengthMin > 0) && (
                  <button className="preset-chip tune-reset" onClick={resetMemoryLens}>{t('timeline.reset')}</button>
                )}
              </div>
              <div className="tune-grid">
                <label>{t('timeline.filter.memory')}
                  <select value={bucketFilter} onChange={(change) => setBucketFilter(change.target.value as 'all' | MemoryBucket)}>
                    <option value="all">{t('timeline.terminal.all')}</option>
                    {MEMORY_BUCKETS.map((bucket) => <option key={bucket} value={bucket}>{bucket}</option>)}
                  </select>
                </label>
                <label>{t('timeline.filter.terminal')}
                  <select value={terminalFilter} onChange={(change) => setTerminalFilter(change.target.value as TerminalFilter)}>
                    {([['all','timeline.terminal.all'],['alive','timeline.terminal.alive'],['dead','timeline.terminal.dead']] as const).map(([v, l]) => <option key={v} value={v}>{t(l)}</option>)}
                  </select>
                </label>
                <label>{t('timeline.filter.recency')}
                  <select value={recencyFilter} onChange={(change) => setRecencyFilter(change.target.value as RecencyFilter)}>
                    {RECENCY_OPTIONS.map((opt) => <option key={opt.value} value={opt.value}>{t(opt.label)}</option>)}
                  </select>
                </label>
                <label>{t('timeline.filter.strength')} ≥ {strengthMin.toFixed(2)}
                  <input type="range" min={0} max={1} step={0.05} value={strengthMin} onChange={(change) => setStrengthMin(parseFloat(change.target.value))} />
                </label>
                <label className={`lens-toggle ${hasActivations ? 'on' : ''}`}>
                  <input type="checkbox" checked={hasActivations} onChange={(change) => setHasActivations(change.target.checked)} />
                  {t('timeline.filter.activated')}
                </label>
                <label className={`lens-toggle ${crossScopeOnly ? 'on' : ''}`}>
                  <input type="checkbox" checked={crossScopeOnly} onChange={(change) => setCrossScopeOnly(change.target.checked)} />
                  {t('timeline.filter.cross_scope')}
                </label>
              </div>
            </section>
            <section>
              <h5>{t('timeline.tune.dimensions')}</h5>
              <div className="tune-grid">
                <label>{t('timeline.filter.role')}
                  <select value={roleFilter} onChange={(change) => setRoleFilter(change.target.value)}>
                    <option value="all">{t('timeline.terminal.all')}</option>
                    {view.roles.map((role) => <option key={role} value={role}>{role}</option>)}
                  </select>
                </label>
                <label>{t('timeline.filter.scope')}
                  <select value={scopeFilter} onChange={(change) => setScopeFilter(change.target.value)}>
                    <option value="all">{t('timeline.terminal.all')}</option>
                    {view.scopes.map((scope) => <option key={scope} value={scope}>{scope}</option>)}
                  </select>
                </label>
              </div>
            </section>
          </div>}
        </div>
      </div>
    </div>
    <main className={`experience-grid ${selected ? '' : 'no-details'}`}>
      <section className="obs-panel experience-canvas" ref={canvasRef}>
        <button className="timeline-fit-float" title={t('timeline.fit_hint')} aria-label={t('timeline.fit')} onClick={() => { setWindow(null); setFocus(null); setLaneOverrides({ execution: true }) }}><CenterToFit size={16} /></button>
        {/* Constant time-axis strip: it sits OUTSIDE the lane scroller, so
            the moment in time is always readable — the lanes scroll under it. */}
        <div className="experience-axis-strip" aria-hidden="true">
          <svg width={width} height={22}>
            {ticks.map((tick) => (
              <g key={tick}>
                <text x={x(tick)} y={14} textAnchor="middle" className="tick-label">{formatTick(tick, view.active.t1 - view.active.t0, stepMonths)}</text>
                <line x1={x(tick)} x2={x(tick)} y1={19} y2={22} stroke="#1c2530" strokeWidth={1} />
              </g>
            ))}
          </svg>
        </div>
        <div className="experience-canvas-scroll">
        <svg ref={svgRef} width={width} height={view.height} className="experience-svg"
          onPointerDown={(down) => {
            if (down.button !== 0) return
            const svg = svgRef.current!
            const rect = svg.getBoundingClientRect()
            const drag = { x: down.clientX - rect.left, t0: view.active.t0, t1: view.active.t1 }
            dragRef.current = drag
            // Pan via window listeners instead of setPointerCapture: capture
            // retargets pointerup to the <svg> and the browser then synthesizes
            // the click on the svg, swallowing row selection.
            const onMove = (move: PointerEvent) => {
              const bounds = svg.getBoundingClientRect()
              const span = drag.t1 - drag.t0
              const dt = ((move.clientX - bounds.left - drag.x) / track) * span
              setWindow({ t0: drag.t0 - dt, t1: drag.t1 - dt })
            }
            const onUp = () => {
              dragRef.current = null
              window.removeEventListener('pointermove', onMove)
              window.removeEventListener('pointerup', onUp)
            }
            window.addEventListener('pointermove', onMove)
            window.addEventListener('pointerup', onUp)
          }}
        >
          <g>
            {ticks.map((tick) => <line key={tick} x1={x(tick)} x2={x(tick)} y1={0} y2={view.height} stroke="#1c2530" strokeWidth={1} />)}
          </g>
          {/* Activation links target run lanes: keep the lanes rendered
             (labels + bars) whenever the arrows need somewhere to land.
             Runs render three levels deep: group → delegation chain → run. */}
          {(lens.trajectory || lens.activation) && view.groups.map((group) => {
            const headerY = view.groupHeaderY.get(group.id)!
            const expanded = view.groupExpanded[group.id]
            const toggleGroup = () => setGroupOverrides((current) => ({ ...current, [group.id]: !expanded }))
            const bandCenter = view.groupBandY.get(group.id)
            return <g key={group.id} className={`run-group ${expanded ? 'expanded' : ''}`}>
              <g onClick={toggleGroup} style={{ cursor: 'pointer' }}>
                <title>{expanded ? t('timeline.collapse') : t('timeline.expand')}</title>
                {/* Invisible hit rect makes the whole header row clickable — the old
                    bare text glyph was too small to aim at. */}
                <rect x={2} y={headerY - 14} width={280} height={18} fill="transparent" />
                {expanded
                  ? <path d={`M10 ${headerY - 8} l4 4 l4 -4`} fill="none" stroke={group.failed ? '#f7768e' : 'var(--tm-text-3)'} strokeWidth={1.5} strokeLinecap="round" strokeLinejoin="round" />
                  : <path d={`M12 ${headerY - 10} l4 4 l-4 4`} fill="none" stroke={group.failed ? '#f7768e' : 'var(--tm-text-3)'} strokeWidth={1.5} strokeLinecap="round" strokeLinejoin="round" />}
                <text x={24} y={headerY - 2} className="lane-label scope-label" style={{ fill: group.failed ? '#f7768e' : undefined }}>{group.label.toUpperCase()}</text>
              </g>
              <text x={24} y={headerY + 10} className="lane-sublabel">
                {group.chains.length} {t('timeline.chains_abbr')} · {group.runs.length} {t('timeline.runs_abbr')}
                {group.failed > 0 && <tspan fill="#f7768e"> · {group.failed} {t('timeline.failed_abbr')}</tspan>}
                {group.knowledgeEvents > 0 && ` · ${group.knowledgeEvents} ${t('timeline.knowledge_abbr')}`}
                {group.misleads.length > 0 && <tspan fill="#ff9e64"> · {group.misleads.length} {t('timeline.misleads_abbr')}</tspan>}
              </text>
              <line x1={GUTTER - 6} x2={width} y1={headerY + GROUP_HEADER / 2 - 2} y2={headerY + GROUP_HEADER / 2 - 2} stroke="#1c2530" strokeWidth={1} />
              {!expanded && bandCenter !== undefined && (() => {
                const bx0 = Math.max(GUTTER, x(group.firstAt))
                const bx1 = Math.min(GUTTER + track, x(group.lastAt))
                const expand = () => setGroupOverrides((current) => ({ ...current, [group.id]: true }))
                const ticks: number[] = []
                for (const run of group.runs) { const acts = activity.get(run.id); if (acts) ticks.push(...acts.tools) }
                return <g className="group-band" onClick={expand} style={{ cursor: 'pointer' }}>
                  <rect x={0} y={bandCenter - AGGREGATE_LANE / 2} width={width} height={AGGREGATE_LANE} fill="transparent" onClick={expand} />
                  <rect x={bx0} y={bandCenter - 4} width={Math.max(3, bx1 - bx0)} height={8} rx={4} fill={group.failed ? '#f7768e' : '#7aa2f7'} opacity={0.16}>
                    <title>{`${group.label}: ${group.chains.length} ${t('timeline.chains_abbr')} · ${group.runs.length} ${t('timeline.runs_abbr')} · ${clock(group.firstAt)} → ${clock(group.lastAt)}`}</title>
                  </rect>
                  {ticks.map((at, index) => { const px = x(at); return px >= GUTTER && px <= GUTTER + track ? <line key={index} x1={px} x2={px} y1={bandCenter - 6} y2={bandCenter + 6} stroke={group.failed ? '#f7768e' : '#7aa2f7'} strokeWidth={1} opacity={0.35} /> : null })}
                  {group.misleads.map((signal) => { const px = x(signal.at); if (px < GUTTER || px > GUTTER + track) return null; return <text key={`ms-${signal.knowledgeId}-${signal.at}`} x={px} y={bandCenter + 4} textAnchor="middle" fontSize={11} fill="#ff9e64" onClick={(click) => { click.stopPropagation(); setSelected(signal.knowledgeId) }} style={{ cursor: 'pointer' }}>
                    <title>{misleadTitle(signal, t)}</title>⚠</text> })}
                </g>
              })()}
              {expanded && group.chains.map((chain, index) => {
                const chainOpen = view.chainExpanded[chain.root.id]
                if (!chainOpen) {
                  const yLane = view.chainLaneY.get(chain.root.id)!
                  const x0 = x(chain.root.startedAt)
                  const x1 = x(chain.endedAt ?? chain.root.startedAt)
                  const expandChain = () => setChainOverrides((current) => ({ ...current, [chain.root.id]: true }))
                  const openInRuns = (click: React.MouseEvent) => { click.stopPropagation(); window.location.assign(`/agents?project=${encodeURIComponent(project)}&run=${encodeURIComponent(chain.root.id)}`) }
                  const roles = [...new Set(chain.runs.map((run) => run.role).filter(Boolean))] as string[]
                  const chainMisleads = chain.runs.flatMap((run) => view.misleadsByRun.get(run.id) ?? [])
                  					const ticks: number[] = []
                  					const dots: number[] = []
                  					for (const run of chain.runs) { const acts = activity.get(run.id); if (acts) { ticks.push(...acts.tools); dots.push(...acts.models) } }
                  					// The title is capped so the label stays inside the gutter and the
                  					// ↗ jump button keeps its place; the suffixes (+N runs, failed ✕)
                  					// are outside the cap — they survive any title length.
                  					const suffix = `${chain.runs.length > 1 ? ` +${chain.runs.length - 1}` : ''}${chain.failed ? ' ✕' : ''}`
                  					const chainLabel = capTail(chain.root.title ?? shortRun(chain.root.id), 24 - suffix.length) + suffix
                  					return <g key={chain.root.id} className={`chain-lane ${selected === chain.root.id ? 'selected' : ''}`} onClick={expandChain} style={{ cursor: 'pointer' }}>
                  						<title>{`${chain.root.title ?? chain.root.id}\n${roles.join(' → ')} · ${chain.runs.length} ${t('timeline.runs_abbr')}${chain.failed ? ` · ${t('timeline.chain_failed')}` : ''}${chainMisleads.length ? ` · ${chainMisleads.length} ${t('timeline.misleads_abbr')}` : ''}\n${clock(chain.root.startedAt)} → ${clock(chain.endedAt ?? chain.root.startedAt)}`}</title>
                  						<text x={20} y={yLane + 3} className="lane-label run-label">{chainLabel}</text>
                    <text x={GUTTER - 8} y={yLane + 3} textAnchor="end" className="lane-sublabel" onClick={openInRuns} style={{ cursor: 'pointer' }}>
                      <title>{t('timeline.open_in_runs')}</title>↗
                    </text>
                    <rect x={GUTTER} y={yLane - RUN_LANE / 2 + 3} width={track} height={RUN_LANE - 6} fill="var(--tm-ink)" rx={3} />
                    <rect x={Math.max(GUTTER, x0)} width={Math.max(2, Math.min(x1, GUTTER + track) - Math.max(GUTTER, x0))} y={yLane - RUN_LANE / 2 + 3} height={RUN_LANE - 6} fill={roleColor(chain.root.role, index)} opacity={0.28} rx={3} />
                    {ticks.map((at, ti) => { const px = x(at); return px >= GUTTER && px <= GUTTER + track ? <line key={`t${ti}`} x1={px} x2={px} y1={yLane - 6} y2={yLane + 6} stroke={roleColor(chain.root.role, index)} strokeWidth={1} opacity={0.55} /> : null })}
                    {dots.map((at, mi) => { const px = x(at); return px >= GUTTER && px <= GUTTER + track ? <circle key={`m${mi}`} cx={px} cy={yLane} r={1.8} fill="#e8e8e8" opacity={0.7} /> : null })}
                    {chainMisleads.map((signal) => { const px = x(signal.at); if (px < GUTTER || px > GUTTER + track) return null; return <text key={`ms-${signal.knowledgeId}-${signal.at}`} x={px} y={yLane - RUN_LANE / 2 + 1} textAnchor="middle" fontSize={10} fill="#ff9e64" onClick={(click) => { click.stopPropagation(); setSelected(signal.knowledgeId) }} style={{ cursor: 'pointer' }}>
                      <title>{misleadTitle(signal, t)}</title>⚠</text> })}
                  </g>
                }
                return <g key={chain.root.id} className="chain-expanded">
                  {chain.runs.map((run, runIndex) => {
                    const yLane = view.runLaneY.get(run.id)!
                    const x0 = x(run.startedAt)
                    const x1 = x(run.endedAt ?? run.startedAt)
                    const acts = activity.get(run.id)
                    const chainRoot = view.rootOf.get(run.id) ?? run.id
                    const runMisleads = view.misleadsByRun.get(run.id) ?? []
                    return <g key={run.id} className={`run-lane ${selected === run.id ? 'selected' : ''}`}>
                      <text x={20} y={yLane + 3} className="lane-label run-label">{run.parentRun ? '↳ ' : ''}{shortRun(run.id)}{run.status ? ` · ${runStatusLabel(run.status, locale)}` : ''}</text>
                      <text x={runIndex === 0 ? GUTTER - 18 : GUTTER - 8} y={yLane + 3} textAnchor="end" className="lane-sublabel" onClick={(click) => { click.stopPropagation(); window.location.assign(`/agents?project=${encodeURIComponent(project)}&run=${encodeURIComponent(run.id)}`) }} style={{ cursor: 'pointer' }}>
                        <title>{t('timeline.open_in_runs')}</title>↗
                      </text>
                      <rect x={GUTTER} y={yLane - RUN_LANE / 2 + 3} width={track} height={RUN_LANE - 6} fill="var(--tm-ink)" rx={3} />
                      <rect x={Math.max(GUTTER, x0)} width={Math.max(2, Math.min(x1, GUTTER + track) - Math.max(GUTTER, x0))} y={yLane - RUN_LANE / 2 + 3} height={RUN_LANE - 6} fill={roleColor(run.role, runIndex)} opacity={0.28} rx={3} />
                      {acts?.tools.map((at, ti) => { const px = x(at); return px >= GUTTER && px <= GUTTER + track ? <line key={`t${ti}`} x1={px} x2={px} y1={yLane - 6} y2={yLane + 6} stroke={roleColor(run.role, runIndex)} strokeWidth={1} opacity={0.55} /> : null })}
                      {acts?.models.map((at, mi) => { const px = x(at); return px >= GUTTER && px <= GUTTER + track ? <circle key={`m${mi}`} cx={px} cy={yLane} r={1.8} fill="#e8e8e8" opacity={0.7} /> : null })}
                      {runMisleads.map((signal) => { const px = x(signal.at); if (px < GUTTER || px > GUTTER + track) return null; return <text key={`ms-${signal.knowledgeId}-${signal.at}`} x={px} y={yLane - RUN_LANE / 2 + 1} textAnchor="middle" fontSize={10} fill="#ff9e64" onClick={(click) => { click.stopPropagation(); setSelected(signal.knowledgeId) }} style={{ cursor: 'pointer' }}>
                        <title>{misleadTitle(signal, t)}</title>⚠</text> })}
                      {runIndex === 0 && (
                        <g onClick={() => setChainOverrides((current) => ({ ...current, [chainRoot]: false }))} style={{ cursor: 'pointer' }}>
                          <title>{t('timeline.collapse')}</title>
                          <circle cx={GUTTER - 12} cy={yLane} r={9} fill="transparent" />
                          <path d={`M${GUTTER - 16} ${yLane - 2} l4 4 l4 -4`} fill="none" stroke="var(--tm-text-3)" strokeWidth={1.5} strokeLinecap="round" strokeLinejoin="round" />
                        </g>
                      )}
                    </g>
                  })}
                </g>
              })}
            </g>
          })}
          {/* Awareness overlay (docs/temporality-organizational-operations-
              spec.md §12 on the timeline): the supervisor's knowledge spreads
              read as short vertical links from source to target lanes. Each
              target run wears a dot at its delivery moment — FILL = decision
              (saturated dark tones, white glyph legible in both themes),
              RING = status (green consumed/acted, red failed, gray
              dismissed/expired, no ring = delivered/queued). */}
          {deliveries.length > 0 && (() => {
            const laneYOf = (runID: string): number | undefined =>
              view.runLaneY.get(runID) ?? view.chainLaneY.get(view.rootOf.get(runID) ?? runID)
            const DECISION_GLYPH: Record<string, string> = {
              notify: '✉', recommend_lookup: '↗', urgent_steer: '⚡', update_awareness: '↻', ignore: '·',
            }
            // Dark, saturated decision colors: a white glyph needs a dark
            // background to survive both themes — a white glyph on the old
            // bright teal/blue fills was unreadable at dot size.
            const DECISION_COLOR: Record<string, string> = {
              notify: '#3b5bdb', recommend_lookup: '#7048b6', urgent_steer: '#d9480f', update_awareness: '#b08d2e', ignore: '#495a6b',
            }
            // Status rides the ring: green = consumed/acted/follow-up/details
            // delivered, red = failed, dim gray = dismissed/expired. No ring —
            // in flight (delivered/queued/selected).
            const STATUS_RING: Record<string, { stroke: string; dash?: string }> = {
              consumed: { stroke: '#2f9e8f' },
              acted_upon: { stroke: '#2f9e8f' },
              follow_up_requested: { stroke: '#2f9e8f', dash: '2 1.4' },
              details_delivered: { stroke: '#2f9e8f', dash: '2 1.4' },
              failed: { stroke: '#c92a52' },
              dismissed: { stroke: '#5c6f82', dash: '2 1.4' },
              expired: { stroke: '#5c6f82', dash: '2 1.4' },
            }
            const dots: React.ReactNode[] = []
            // spread groups: one source event fanned out to many runs reads as
            // one vertical link.
            const spreads = new Map<string, { at: number; ys: number[]; count: number }>()
            for (const delivery of deliveries) {
              const when = delivery.delivered_at ?? delivery.queued_at ?? delivery.created_at
              if (!when) continue
              const at = ms(when)
              const px = x(at)
              if (px < GUTTER || px > GUTTER + track) continue
              const status = delivery.status
              const yLane = laneYOf(delivery.target_run_id)
              if (yLane !== undefined) {
                const fill = DECISION_COLOR[delivery.decision] ?? '#3b5bdb'
                const glyph = DECISION_GLYPH[delivery.decision] ?? '✉'
                const ring = STATUS_RING[status]
                const dim = status === 'dismissed' || status === 'expired'
                const title = [
                  `${glyph} ${delivery.decision} · ${status}`,
                  delivery.source_run_id ? `from: ${delivery.source_run_id}` : '',
                  delivery.reason ? delivery.reason : '',
                  clock(when),
                ].filter(Boolean).join('\n')
                dots.push(
                  <g key={delivery.id} className="awareness-dot" onClick={(click) => { click.stopPropagation(); window.location.assign(`/org/flow?target_run=${encodeURIComponent(delivery.target_run_id)}`) }} style={{ cursor: 'pointer' }}>
                    <title>{title}</title>
                    <circle cx={px} cy={yLane} r={7} fill="transparent" />
                    <circle cx={px} cy={yLane} r={5.5} fill={fill} stroke={ring?.stroke ?? 'transparent'} strokeWidth={ring ? 1.6 : 0} strokeDasharray={ring?.dash} opacity={dim ? 0.55 : 1} />
                    <text x={px} y={yLane + 2.8} textAnchor="middle" fontSize={8} fontWeight={700} fill="#ffffff" pointerEvents="none">{glyph}</text>
                  </g>,
                )
              }
              // The spread link: same source event, delivered to ≥ 2 lanes.
              if (delivery.source_event_id && yLane !== undefined && !(status === 'expired' || status === 'failed')) {
                const spread = spreads.get(delivery.source_event_id) ?? { at: px, ys: [], count: 0 }
                spread.ys.push(yLane)
                spread.count += 1
                spreads.set(delivery.source_event_id, spread)
              }
            }
            const links: React.ReactNode[] = []
            for (const [sourceEventID, spread] of spreads) {
              const uniq = [...new Set(spread.ys)]
              if (uniq.length < 2) continue
              const top = Math.min(...uniq) - 8
              const bottom = Math.max(...uniq) + 8
              links.push(
                <g key={sourceEventID} className="awareness-spread">
                  <line x1={spread.at} x2={spread.at} y1={top} y2={bottom} stroke="#73daca" strokeWidth={1.2} opacity={0.4} strokeDasharray="2 3" />
                  <path d={`M${spread.at} ${top - 4} l4 5 l-4 5 l-4 -5 z`} fill="#73daca" opacity={0.55} />
                  <title>{pluralT(t, locale, 'timeline.awareness_spread', spread.count)}</title>
                </g>,
              )
            }
            if (!dots.length && !links.length) return null
            return <g className="awareness-overlay">{links}{dots}</g>
          })()}
          {lens.experience && (() => {
            // Normalize bar heights against the lane cap: small batches keep
            // the 5px-per-unit look, large ones scale so the tallest bar
            // (the visible maximum) fills the lane instead of flying past
            // the rows above it.
            const points = view.roots
              .filter((run) => !hiddenRoots.has(run.id))
              .map((run) => ({ id: run.id, px: x(run.startedAt), alive: aliveRowAt(model.rows, run.startedAt) }))
              .filter((point) => point.px >= GUTTER && point.px <= GUTTER + track && point.alive > 0)
            const base = view.populationY + POPULATION_LANE - 8
            const maxAlive = points.reduce((max, point) => Math.max(max, point.alive), 0)
            const unit = maxAlive > 0 ? Math.min(5, (base - view.populationY - 10) / maxAlive) : 5
            return <g className="population-lane">
              <text x={8} y={view.populationY + 12} className="lane-label population-label">{t('timeline.memory_population')}</text>
              <text x={8} y={view.populationY + 24} className="lane-sublabel">{t('timeline.alive_at_run_start')}</text>
              {points.map((point) => {
                const barHeight = Math.max(2, point.alive * unit)
                return <g key={point.id}>
                  <rect x={point.px - 4} y={base - barHeight} width={8} height={barHeight} fill="#4fd6be" opacity={0.65} rx={1.5}>
                    <title>{`${shortRun(point.id)} · ${point.alive} ${t('timeline.tooltip_alive_at_start')}`}</title>
                  </rect>
                  <text x={point.px} y={base - barHeight - 3} textAnchor="middle" className="population-count">{point.alive}</text>
                </g>
              })}
            </g>
          })()}
          {lens.experience && view.visibleScopes.map(({ scope, rows }) => {
            const headerY = view.scopeHeaderY.get(scope.id)!
            const aggregated = view.aggregatedIds.has(scope.id)
            const toggleLane = () => setLaneOverrides((current) => ({ ...current, [scope.id]: !aggregated }))
            const activations = view.visibleLinks.filter((link) => scope.rows.some((row) => row.knowledgeId === link.knowledgeId)).length
            const retired = scope.rows.filter((row) => row.terminal).length
            const alive = rows.length - retired
            return <g key={scope.id} className="scope-section">
              <g onClick={toggleLane} style={{ cursor: 'pointer' }}>
                <title>{aggregated ? t('timeline.expand') : t('timeline.collapse')}</title>
                <rect x={2} y={headerY - 14} width={280} height={18} fill="transparent" />
                {aggregated
                  ? <path d={`M12 ${headerY - 10} l4 4 l-4 4`} fill="none" stroke="var(--tm-text-3)" strokeWidth={1.5} strokeLinecap="round" strokeLinejoin="round" />
                  : <path d={`M10 ${headerY - 8} l4 4 l4 -4`} fill="none" stroke="var(--tm-text-3)" strokeWidth={1.5} strokeLinecap="round" strokeLinejoin="round" />}
                <text x={24} y={headerY - 2} className="lane-label scope-label">{scope.title.toUpperCase()}</text>
              </g>
              <text x={24} y={headerY + 10} className="lane-sublabel">{rows.length} {t('timeline.exp_abbr')} · {scope.runs.length} {t('timeline.runs_abbr')} · {activations} {t('timeline.act_abbr')}{retired ? ` · ${retired} ${t('timeline.retired')}` : ''}</text>
              <line x1={GUTTER - 6} x2={width} y1={headerY + SCOPE_HEADER / 2 - 2} y2={headerY + SCOPE_HEADER / 2 - 2} stroke="#1c2530" strokeWidth={1} />
              {aggregated ? (() => {
                const bandCenter = view.bandY.get(scope.id)!
                const bx0 = Math.max(GUTTER, x(scope.firstAt))
                const bx1 = Math.min(GUTTER + track, x(scope.lastAt))
                const expand = () => setLaneOverrides((current) => ({ ...current, [scope.id]: false }))
                return <g className="scope-band" onClick={expand} style={{ cursor: 'pointer' }}>
                  <rect x={0} y={bandCenter - AGGREGATE_LANE / 2} width={width} height={AGGREGATE_LANE} fill="transparent" onClick={expand} />
                  <rect x={bx0} y={bandCenter - 4} width={Math.max(3, bx1 - bx0)} height={8} rx={4} fill="#7aa2f7" opacity={0.16}>
                    <title>{`${scope.title}: ${rows.length} ${t('timeline.experiences')} · ${alive} ${t('timeline.alive')} · ${retired} ${t('timeline.retired')} · ${clock(scope.firstAt)} → ${clock(scope.lastAt)}`}</title>
                  </rect>
                  {rows.map((row) => {
                    const px = x(row.firstAt)
                    if (px < GUTTER || px > GUTTER + track) return null
                    return <line key={`born-${row.knowledgeId}`} x1={px} x2={px} y1={bandCenter - 9} y2={bandCenter - 4} stroke={STATE_COLORS[row.state] ?? '#7aa2f7'} strokeWidth={1.8} >
                      <title>{`${row.knowledgeId} ${t('timeline.appeared')} · ${clock(row.firstAt)}`}</title>
                    </line>
                  })}
                  {rows.map((row) => row.terminal && (() => {
                    const px = x(row.terminal.at)
                    if (px < GUTTER || px > GUTTER + track) return null
                    return <g key={`died-${row.knowledgeId}`} stroke={row.state === 'invalidated' ? '#f7768e' : '#565f89'} strokeWidth={1.4}>
                      <line x1={px - 3} y1={bandCenter + 4} x2={px + 3} y2={bandCenter + 9} />
                      <line x1={px - 3} y1={bandCenter + 9} x2={px + 3} y2={bandCenter + 4} />
                      <title>{`${row.knowledgeId} ${t('timeline.kind.' + row.terminal.kind) || row.terminal.kind} · ${clock(row.terminal.at)}`}</title>
                    </g>
                  })())}
                  <text x={Math.min(bx1 + 8, width - 78)} y={bandCenter + 3} className="lane-sublabel">{rows.length} {t('timeline.exp_abbr')} · {alive} {t('timeline.alive')}</text>
                </g>
              })() : rows.map((row) => {
                const yLane = view.rowY.get(row.knowledgeId)!
                const x0 = x(row.firstAt)
                const x1 = x(row.terminal?.at ?? row.lastAt)
                const stateColor = STATE_COLORS[row.state] ?? '#7aa2f7'
                const points = lens.lifecycle ? row.points.filter((point) => kinds.has(point.kind)) : []
                return <g key={row.knowledgeId} className={`row-lane ${selected === row.knowledgeId ? 'selected' : ''}`} onClick={() => setSelected(row.knowledgeId)}>
                  <rect x={0} y={yLane - ROW_LANE / 2} width={width} height={ROW_LANE} fill="transparent" />
                  <circle cx={12} cy={yLane} r={3.4} fill={stateColor}>
                    <title>{`${stateLabel(row.state, t)}${row.scopes.secondary.length ? ` · +${row.scopes.secondary.join(', ')}` : ''}`}</title>
                  </circle>
                  <text x={20} y={yLane + 3} className="row-label"><title>{`${row.knowledgeId} · ${stateLabel(row.state, t)}`}</title>{claimLabel(row.proposition)}</text>
                  <rect x={Math.max(GUTTER, x0)} width={Math.max(3, Math.min(x1, GUTTER + track) - Math.max(GUTTER, x0))} y={yLane - 2} height={4} rx={2} fill={stateColor} opacity={0.25 + row.strength * 0.55}>
                    <title>{`${row.knowledgeId} · ${t('timeline.state.' + row.state) || row.state} · ${t('timeline.strength_abbr')} ${row.strength.toFixed(2)} (${t('timeline.derived')})${row.terminal ? ` · ${t('timeline.died')} ${row.terminal.at}` : ` · ${t('timeline.alive')}`}`}</title>
                  </rect>
                  {points.map((point) => {
                    const px = x(point.at)
                    if (px < GUTTER || px > GUTTER + track) return null
                    const hollow = point.kind === 'contradicted' || point.kind === 'weakened'
                    const isFocus = focus?.eventId === point.eventId
                    return <g key={point.eventId}>
                      {isFocus && <circle cx={px} cy={yLane} r={8} className="point-focus-ring" />}
                      <circle cx={px} cy={yLane} r={point.kind === 'appeared' ? 4.5 : 3.4} fill={hollow ? 'var(--tm-ink)' : LIFECYCLE_COLORS[point.kind]} fillOpacity={point.kind === 'appeared' ? 0.25 : 0.95} stroke={LIFECYCLE_COLORS[point.kind]} strokeWidth={isFocus ? 2.4 : 1.4}>
                        <title>{`${t('timeline.kind.' + point.kind) || point.kind} · ${point.at} · ${point.run ?? ''}${point.role ? ` (${point.role})` : ''}${point.rule ? ` · ${point.rule}` : ''}`}</title>
                      </circle>
                    </g>
                  })}
                  {/* Episode bars: visible when zoomed in past EPISODE_RATIO */}
                  {view.showEpisodes && row.episodes.map((ep, ei) => {
                    const px = x(ep.at)
                    if (px < GUTTER || px > GUTTER + track) return null
                    const epColor = ep.kind === 'artifact' ? '#9ece6a' : ep.kind === 'validation' ? '#73daca' : ep.kind === 'invalidation' ? '#f7768e' : '#7e8a9c'
                    return <g key={`ep-${ei}`}>
                      <rect x={px - 1.5} y={yLane - ROW_LANE / 2 + 2} width={3} height={ROW_LANE - 4} rx={1} fill={epColor} opacity={0.6}>
                        <title>{`${ep.kind === 'artifact' ? (t('timeline.episode_artifact') ?? 'artifact') : ep.kind === 'validation' ? (t('timeline.episode_validation') ?? 'validation') : ep.kind === 'invalidation' ? (t('timeline.episode_invalidation') ?? 'invalidation') : ep.kind} · ${ep.at} · ${ep.run}${ep.role ? ` (${ep.role})` : ''}`}</title>
                      </rect>
                    </g>
                  })}
                  {row.terminal && (() => {
                    const px = x(row.terminal.at)
                    if (px < GUTTER - 4 || px > GUTTER + track + 4) return null
                    const dead = row.state === 'invalidated'
                    const stroke = dead ? '#f7768e' : '#565f89'
                    return <g className="death-marker" stroke={stroke} strokeWidth={1.6}>
                      <line x1={px - 3.5} y1={yLane - 3.5} x2={px + 3.5} y2={yLane + 3.5} />
                      <line x1={px - 3.5} y1={yLane + 3.5} x2={px + 3.5} y2={yLane - 3.5} />
                      <title>{`${t('timeline.kind.' + row.terminal.kind) || row.terminal.kind} · ${row.terminal.at}`}</title>
                    </g>
                  })()}
                </g>
              })}
            </g>
          })}
          {lens.conflicts && model.lineage.map((edge) => {
            const y1 = view.rowY.get(edge.fromId)
            const y2 = view.rowY.get(edge.toId)
            if (y1 === undefined || y2 === undefined) return null
            const fromRow = rowOf.get(edge.fromId)
            const toRow = rowOf.get(edge.toId)
            const fromAt = fromRow?.terminal?.at ?? fromRow?.points[fromRow.points.length - 1]?.at
            const toAt = toRow?.points.find((point) => point.kind === 'appeared')?.at ?? toRow?.firstAt
            if (!fromAt || !toAt) return null
            const x1 = x(fromAt)
            const x2 = x(toAt)
            if (Math.max(x1, x2) < GUTTER || Math.min(x1, x2) > GUTTER + track) return null
            const bend = Math.max(20, Math.abs(x2 - x1) * 0.35)
            return <g key={`${edge.eventId}-${edge.fromId}`} className="lineage-link">
              <path d={`M ${x1} ${y1} C ${x1 + bend} ${y1}, ${x2 - bend} ${y2}, ${x2} ${y2}`} fill="none" stroke="#ff9e64" strokeWidth={1.2} opacity={0.8} markerEnd="url(#lineage-arrow)" />
              <title>{`${edge.fromId} → ${edge.toId} · ${edge.inferred ? t('timeline.inferred') : t('timeline.explicit')}${edge.reason ? `\n${edge.reason}` : ''}`}</title>
            </g>
          })}
          {lens.activation && view.visibleLinks.map((link) => {
            if (hiddenRoots.has(link.offeredRun?.split('/')[0] ?? '')) return null
            const rowLaneY = view.rowY.get(link.knowledgeId)
            const runY = view.runLaneY.get(link.usedRun ?? '')
            if (rowLaneY === undefined || runY === undefined) return null
            const x1 = x(link.offeredAt)
            const x2 = x(link.usedAt ?? link.offeredAt)
            if (x1 < GUTTER || x1 > GUTTER + track) return null
            const failed = link.usedRunStatus === 'failed'
            return <g key={link.hintId} className={`activation-link ${failed ? 'failed' : ''}`}>
              <line x1={x1} y1={rowLaneY} x2={x2} y2={runY} stroke={failed ? '#f7768e' : '#bb9af7'} strokeWidth={1} strokeDasharray={failed ? '2 4' : '3 3'} opacity={0.8} markerEnd="url(#activation-arrow)" />
              {failed && <g stroke="#f7768e" strokeWidth={1.4}>
                <line x1={x2 - 3} y1={runY - 3} x2={x2 + 3} y2={runY + 3} />
                <line x1={x2 - 3} y1={runY + 3} x2={x2 + 3} y2={runY - 3} />
              </g>}
              <title>{`recall ${link.knowledgeId}\n${link.offeredRun} → ${link.usedRun}${failed ? ` · run ${link.usedRunStatus}` : ''}`}</title>
            </g>
          })}
          {focus && (() => {
            const px = x(focus.at)
            if (px < GUTTER - 12 || px > GUTTER + track + 12) return null
            return <g className="focus-marker">
              <line x1={px} x2={px} y1={18} y2={view.height} />
              <circle cx={px} cy={13} r={3.5} />
              <title>{`${focus.label} · ${focus.at}`}</title>
            </g>
          })()}
          <defs>
            <marker id="activation-arrow" viewBox="0 0 8 8" refX={7} refY={4} markerWidth={6} markerHeight={6} orient="auto">
              <path d="M0,0 L8,4 L0,8 z" fill="#bb9af7" />
            </marker>
            <marker id="lineage-arrow" viewBox="0 0 8 8" refX={7} refY={4} markerWidth={6} markerHeight={6} orient="auto">
              <path d="M0,0 L8,4 L0,8 z" fill="#ff9e64" />
            </marker>
          </defs>
        </svg>
        </div>
        <p className="experience-hint">{t('timeline.hint')}</p>
      </section>
      {selectedRow && <aside className="obs-panel experience-detail">
        <button className="detail-close" title={t('timeline.close_details')} onClick={() => setSelected('')} aria-label="Close details">×</button>
        <RowDetails row={selectedRow} lineage={model.lineage} forensic={forensicOf(selectedRow, model)} onFocus={focusOn} related={selectedRow.relatedIds.map((id) => rowOf.get(id)).filter((row): row is KnowledgeRow => Boolean(row))} project={project} userNameOf={userNameOf} />
      </aside>}
    </main>
  </div>
}



function Header({ project, load, loading }: { project: string; load: (project: string) => Promise<void> | void; loading: boolean }) {
  return null
}

function RowDetails({ row, lineage, forensic, onFocus, related, project, userNameOf }: { row: KnowledgeRow; lineage: KnowledgeLineage[]; forensic: ForensicRecord; onFocus: (at: string, eventId: string, label: string) => void; related: KnowledgeRow[]; project: string; userNameOf: (id: string | undefined) => string }) {
  const t = useT()
  const counts = LIFECYCLE_KINDS.map((kind) => {
    const count = row.points.filter((point) => point.kind === kind).length
    return count ? `${t(`timeline.kind.${kind}`)} ×${count}` : ''
  }).filter(Boolean).join(' · ') || t('timeline.no_lifecycle_points')
  const supersedes = lineage.filter((edge) => edge.fromId === row.knowledgeId)
  const supersededBy = lineage.filter((edge) => edge.toId === row.knowledgeId)
  const stateColor = STATE_COLORS[row.state] ?? '#7aa2f7'
  return <div className="cluster-details row-details">
    <header>
      <span className="eyebrow">{row.policy ? `EXECUTION · ${row.scopes.primary}` : `CLAIM · ${row.scopes.primary}${row.scopes.secondary.length ? ` +${row.scopes.secondary.join(', ')}` : ''}`}</span>
      <strong title={row.knowledgeId}>{shortKnowledge(row.knowledgeId)}</strong>
    </header>
    <div className="cluster-stats">
      <span>{t('timeline.state_label')} <strong style={{ color: stateColor }}>{row.state}</strong></span>
      <span>{t('timeline.runs_label')} {row.runs.length}</span>
      <span>{t('timeline.roles')} {row.roles.join(', ') || '—'}</span>
      <span>{t('timeline.episodes')} {row.episodes.length}</span>
      <span>{row.terminal ? `${t('timeline.died')} ${row.terminal.at}` : t('timeline.alive')}</span>
    </div>
    <div className="strength-meter" title={t('timeline.strength_title')}>
      <span>{t('timeline.strength_label')}</span>
      <div className="strength-track"><div style={{ width: `${Math.round(row.strength * 100)}%`, background: stateColor }} /></div>
      <data>{row.strength.toFixed(2)}</data>
    </div>
    <p className="row-proposition">{row.proposition}</p>
    {row.command && <p className="cluster-variants">{t('timeline.command')} {row.command}</p>}
    <section>
      <h4>{t('timeline.forensics')}</h4>
      {forensic.formed && <div className="forensic-block">
        <p className="forensic-head clickable" title={t('timeline.locate')} onClick={() => onFocus(forensic.formed!.at, row.points.find((point) => point.kind === 'appeared')?.eventId ?? '', `${t('timeline.formed')} · ${shortKnowledge(row.knowledgeId)}`)}>{t('timeline.formed')} <time>{clock(forensic.formed.at)}</time>{forensic.formed.run ? ` · ${shortRun(forensic.formed.run)}` : ''}{forensic.formed.role ? ` · ${forensic.formed.role}` : ''}{forensic.formed.actor ? ` · by ${userNameOf(forensic.formed.actor)}` : ''}</p>
        {forensic.formed.evidence.length > 0 && <ul className="forensic-evidence">
          {forensic.formed.evidence.map((item, index) => <li key={index} className="clickable" title={t('timeline.locate')} onClick={() => onFocus(item.at, '', `evidence · ${item.ref}`)}>{item.ref}{item.run ? <small> · {shortRun(item.run)}</small> : null}</li>)}
        </ul>}
        {forensic.formed.commands.length > 0 && <details className="forensic-commands">
          <summary>{t('timeline.prior_commands')} · {forensic.formed.commands.length}</summary>
          <ol>{forensic.formed.commands.map((command) => <li key={command.eventId}><code>{command.command}</code></li>)}</ol>
        </details>}
      </div>}
      {forensic.activations.length > 0 && <div className="forensic-block">
        <p className="forensic-head">{t('timeline.activations_label')} · {forensic.activations.length}</p>
        <ul className="forensic-activations">
          {forensic.activations.map((activation) => <li key={`${activation.offeredAt}-${activation.usedRun ?? 'unused'}`} data-status={activation.usedRunStatus} title={t('timeline.locate')} onClick={() => onFocus(activation.usedAt ?? activation.offeredAt, '', `activation → ${activation.usedRun ?? t('timeline.not_used')}`)}>
            <span>{activation.usedRun ? shortRun(activation.usedRun) : t('timeline.not_used')}</span>
            <small>{activation.usedAt ? clock(activation.usedAt) : clock(activation.offeredAt)}{activation.usedRunStatus ? ` · run ${activation.usedRunStatus}` : ''}</small>
            {activation.commands.length > 0 && <details>
              <summary>+{activation.commands.length} {t('timeline.commands')}</summary>
              <ol>{activation.commands.map((command) => <li key={command.eventId}><code>{command.command}</code></li>)}</ol>
            </details>}
          </li>)}
        </ul>
      </div>}
      {forensic.deaths.map((death) => <div className="forensic-block forensic-death" key={death.eventId}>
        <p className="forensic-head clickable" title={t('timeline.locate')} onClick={() => onFocus(death.at, death.eventId, `${death.kind} · ${shortKnowledge(row.knowledgeId)}`)}>{death.kind} <time>{clock(death.at)}</time>{death.actor ? ` · by ${userNameOf(death.actor)}` : ''}{death.run ? ` · ${shortRun(death.run)}` : ` · ${t('timeline.manual')}`}</p>
        {death.reason && <p className="forensic-reason" title={death.reason}>{death.reason}</p>}
        {death.supersededBy.length > 0 && <p className="forensic-successor">{t('timeline.superseded_by')} → {death.supersededBy.map(shortKnowledge).join(', ')}</p>}
      </div>)}
      {!forensic.formed && forensic.activations.length === 0 && forensic.deaths.length === 0 && <p className="obs-empty">{t('timeline.insufficient_events')}</p>}
    </section>
    <section>
      <h4>{t('timeline.lifecycle_heading')}</h4>
      <p className="member-counts">{counts}</p>
      <ol className="cluster-points">
        {row.points.map((point) => <li key={point.eventId} data-kind={point.kind} title={t('timeline.locate')} onClick={() => onFocus(point.at, point.eventId, `${point.kind} · ${shortKnowledge(row.knowledgeId)}`)}>
          <span className="point-dot" style={{ background: LIFECYCLE_COLORS[point.kind] }} />
          <time>{point.at}</time>
          <strong>{t(`timeline.kind.${point.kind}`) !== `timeline.kind.${point.kind}` ? t(`timeline.kind.${point.kind}`) : point.kind}</strong>
          <small>{point.run ?? '—'}{point.role ? ` · ${point.role}` : ''}{point.rule ? ` · ${point.rule}` : ''}</small>
        </li>)}
      </ol>
    </section>
    {row.episodes.length > 0 && <section>
      <h4>{t('timeline.episodes')}</h4>
      <ul className="cluster-episodes">
        {row.episodes.map((episode, index) => <li key={`${episode.ref}-${index}`} className="clickable" title={t('timeline.locate')} onClick={() => onFocus(episode.at, '', `episode · ${episode.ref}`)}><span className={`episode-kind ${episode.kind}`} />{episode.ref}<small>{episode.run ? `${shortRun(episode.run)} · ` : ''}{episode.at}</small></li>)}
      </ul>
    </section>}
    {(supersedes.length > 0 || supersededBy.length > 0) && <section>
      <h4>{t('timeline.lineage')}</h4>
      <ul className="lineage-list">
        {supersedes.map((edge) => <li key={`out-${edge.eventId}`}>{t('timeline.supersedes')} <code>{edge.toId}</code>{edge.inferred ? ` · ${t('timeline.inferred')}` : ''}{edge.reason ? <small>{edge.reason}</small> : null}</li>)}
        {supersededBy.map((edge) => <li key={`in-${edge.eventId}`}>{t('timeline.superseded_by')} <code>{edge.fromId}</code>{edge.inferred ? ` · ${t('timeline.inferred')}` : ''}{edge.reason ? <small>{edge.reason}</small> : null}</li>)}
      </ul>
    </section>}
    {related.length > 0 && <RelatedExperiences related={related} />}
    <section style={{ marginTop: '0.75rem', paddingTop: '0.5rem', borderTop: '1px solid #202a38' }}>
      <h4>{t('timeline.investigate')}</h4>
      <div style={{ display: 'flex', gap: '0.35rem', flexWrap: 'wrap', marginTop: '0.35rem' }}>
        <a href={`/knowledge?project=${encodeURIComponent(project)}&dossier=${encodeURIComponent(row.knowledgeId)}`} style={{ color: '#57d7e8', fontSize: '0.7rem', textDecoration: 'none', padding: '0.2rem 0.5rem', border: '1px solid #344258', borderRadius: '4px' }}>{t('timeline.knowledge_page')}</a>
        {row.runs[0] && <a href={`/agents?project=${encodeURIComponent(project)}&run=${encodeURIComponent(row.runs[0])}`} style={{ color: '#57d7e8', fontSize: '0.7rem', textDecoration: 'none', padding: '0.2rem 0.5rem', border: '1px solid #344258', borderRadius: '4px' }}>{t('timeline.first_run_trace')}</a>}
        {row.runs.length > 1 && <a href={`/agents?project=${encodeURIComponent(project)}&run=${encodeURIComponent(row.runs[row.runs.length - 1])}`} style={{ color: '#57d7e8', fontSize: '0.7rem', textDecoration: 'none', padding: '0.2rem 0.5rem', border: '1px solid #344258', borderRadius: '4px' }}>{t('timeline.last_run_trace')}</a>}
      </div>
    </section>
  </div>
}

// RelatedExperiences folds the hundreds of semantically-adjacent rows into a
// five-row preview: a wall of bare hash ids helped nobody. Expanding shows
// everything; the most alive rows (activations on top) lead the preview.
const RELATED_PREVIEW = 5
function RelatedExperiences({ related }: { related: KnowledgeRow[] }) {
  const t = useT()
  const [expanded, setExpanded] = useState(false)
  const ordered = useMemo(() => {
    const alive = related.filter((item) => item.points.some((point) => ['recalled', 'injected', 'reused'].includes(point.kind)))
    const rest = related.filter((item) => !alive.includes(item))
    return [...alive, ...rest]
  }, [related])
  const shown = expanded ? ordered : ordered.slice(0, RELATED_PREVIEW)
  return (
    <section>
      <h4>
        {t('timeline.related_experiences')}
        {ordered.length > RELATED_PREVIEW && (
          <button
            onClick={() => setExpanded((prev) => !prev)}
            style={{ background: 'none', border: 'none', color: '#57d7e8', cursor: 'pointer', padding: '0 0.35rem', fontSize: '0.7rem' }}
          >
            {expanded ? t('timeline.related_collapse') ?? 'collapse' : `+${ordered.length - RELATED_PREVIEW}`}
          </button>
        )}
      </h4>
      <ul className="related-list">
        {shown.map((item) => <li key={item.knowledgeId}><code>{shortKnowledge(item.knowledgeId)}</code><span className={`member-state ${item.state}`}>{stateLabel(item.state, t)}</span><small>{item.scopes.primary}</small></li>)}
      </ul>
    </section>
  )
}
