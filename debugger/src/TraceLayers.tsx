import { Fragment, useMemo, useState } from 'react'
import { ToolOutputView } from '@temporality/ui-core'
import '@temporality/ui-core/trace/toolOutput.css'
import type { ObservationEvent } from './observationApi'
import { eventDetails, timelineRow, rawEnvelope } from './eventPresentation'
import { shortTime } from './eventSummary'
import { TimeHint } from './timeHint'
import { collapseRouteMarkers, foldTrace, foldTraceTree, groupSummary, matchesChip, operationKey, type TraceChip, type TraceItem, type TurnNode } from './traceModel'
import { filterTraceItems, isTraceStateEmpty, searchItems, type TraceUrlState } from './traceFilters'
import TraceFiltersPanel, { consoleSearchIndex, type ConsoleStateLike } from './TraceFiltersPanel'
import type { ConsoleState } from './consoleStream'
import type { Locale } from './locales'
import Markdown, { linkifyWorkspacePaths } from './Markdown'
import MediaViewer, { type MediaViewerPayload } from './MediaViewer'
import { loadWorkspaceFilePreview, isWorkspaceDirectoryPath, storageBrowseUrl } from './filePreview'
import { workspaceApi } from './workspaceApi'
import ConsoleOutput from './ConsoleOutput'
import TracePreview, { tracePreviewOf } from './TracePreview'
import { highlightCode } from './syntax'
import { ChevronDown, ChevronRight } from '@carbon/icons-react'

/** The flat (filtered) list renders at most this many rows: a deep link or a
 *  broad filter can match thousands of events, and mounting all of them is a
 *  multi-second commit. Beyond the cap a «+N hidden» hint tells the reader to
 *  refine. The unfiltered turn tree is unaffected — its turns fold. */
const FLAT_RENDER_CAP = 400

/**
 * The three-layer trace renderer (T2, v2-consolidated.md §4–§5, DoD-1/2/3/9).
 *
 * Layer 1 — the timeline row: semantic category icon/color, a human title
 * (the event type is never shown), one key fact, duration, status.
 * Layer 2 — inline details: human-form arguments, result, the failure cause,
 * links, the run_command console slot (console://, T4's ConsoleOutput).
 * Layer 3 — the collapsed raw envelope «Сырое событие (JSON)», the only
 * place technical payloads render (K-1); secret events expose the name only
 * (P-2).
 *
 * The old «Детализация» button is gone (DoD-3): disclosure is inline and
 * keyboard-operable with aria-expanded/aria-label (DoD-9).
 */

type TFn = (key: string, vars?: Record<string, string>) => string

/** Turn node duration: completed.occurred_at − started.occurred_at, human
 *  short form (the same style the rows use). */
function formatTurnDuration(startedAt: string, completedAt: string): string {
  const ms = Date.parse(completedAt) - Date.parse(startedAt)
  if (!Number.isFinite(ms) || ms < 0) return ''
  const seconds = ms / 1000
  if (seconds < 60) return `${seconds.toFixed(seconds < 10 ? 1 : 0)}s`
  const minutes = Math.floor(seconds / 60)
  const rest = Math.round(seconds % 60)
  return `${minutes}m ${rest}s`
}

export interface EventRowVisualProps {
  event: ObservationEvent
  locale: Locale
  t: TFn
  project: string
  response?: string
  reasoning?: string
  knowledgeDoubt?: React.ReactNode
  live?: boolean
  /** Running run_command: the live console tail mounts directly under the
   *  row header — the reader watches output without expanding anything. */
  showLiveConsole?: boolean
  /** §8/NFR-9 (T4): receive each loaded console buffer of this row so the
   *  owner can index it for the text search (no fetches in the search). */
  onConsoleState?: (state: ConsoleState) => void
}

/** Layers 2 + 3 of one event, rendered inline in the expanded row: the human
 *  details, the run_command console as a small always-visible block, and —
 *  toggled by the {} icon in the row header — the raw envelope. */
function EventLayeredDetails({ event, t, project, response, reasoning, knowledgeDoubt, live, onConsoleState, rawOpen, onRawToggle, hideConsole }: Omit<EventRowVisualProps, 'locale'> & { rawOpen: boolean; onRawToggle: () => void; hideConsole?: boolean }) {
  const d = event.data ?? {}
  // Inline preview for workspace documents the answer references — the
  // fullscreen viewer is a fixed overlay, so it can live inside this row.
  const [fileViewer, setFileViewer] = useState<MediaViewerPayload | null>(null)
  const closeFileViewer = () => setFileViewer((current) => {
    if (current?.kind === 'image') URL.revokeObjectURL(current.src)
    return null
  })
  const details = eventDetails(event, t)
  const knowledgeID = typeof d.knowledge_id === 'string' && d.knowledge_id
    && (event.type.startsWith('knowledge.') || event.type.startsWith('hint.')) ? d.knowledge_id : ''
  const hasExplanation = Boolean(details.failureCause)
    || details.argumentLines.length > 0
    || details.links.length > 0
    || Boolean(response)
    || Boolean(reasoning)
    || (Boolean(details.result) && event.type !== 'agent.summary')

  return (
    <div>
      {details.failureCause && (
        <div className="run-failure-cause">
          <div className="run-failure-cause-title">{t('errors.cause')}</div>
          <div className="run-failure-cause-text">{details.failureCause}</div>
          {details.timeout && <div className="run-failure-cause-hint">{t('errors.model_timeout_hint')}</div>}
        </div>
      )}
      {details.links.map((link) => (
        <a
          key={`${link.kind}:${link.label}`}
          href={link.url}
          onClick={(e) => {
            e.preventDefault()
            window.history.pushState(null, '', link.url)
            window.dispatchEvent(new PopStateEvent('popstate'))
          }}
          style={{ display: 'block', fontSize: '0.72rem', color: 'var(--tm-teal)', overflowWrap: 'anywhere' }}
        >
          {link.kind === 'child_run' ? `↗ ${t('runs.layers.child.open')} — ` : link.kind === 'artifact' ? '📄 ' : '📚 '}
          {link.label}
        </a>
      ))}
      {/* run_command console slot (§6) as a small always-visible block: the
          row expansion is the reader's intent signal, so the console mounts
          right here (one subscription per expanded event, NFR-9) instead of
          hiding behind a second discloser. */}
      {details.consoleOperationId && !hideConsole && (
        <ConsoleOutput
          operationId={details.consoleOperationId}
          project={project}
          runId={event.context?.run}
          live={Boolean(live)}
          onStateLoaded={onConsoleState}
        />          )}
      {/* The «what did the agent actually see» layer: image tool thumbnails
          (click → the zoom/pan viewer) and file-tool content fragments. */}
      {(() => {
        const previewRequest = tracePreviewOf(event)
        return previewRequest ? <TracePreview project={project} request={previewRequest} /> : null
      })()}
      {response && (
        <div className="run-model-response">
          {/* Workspace documents in the answer open as an inline preview
              (image/text-like) or download — the same affordance the chat
              gives its /workspace/... links. */}
          <Markdown
            content={linkifyWorkspacePaths(response, project)}
            onFile={(path) => {
              if (isWorkspaceDirectoryPath(path)) {
                window.location.assign(storageBrowseUrl(project, path))
                return
              }
              void loadWorkspaceFilePreview(project, path)
                .then((preview) => {
                  if (preview) { setFileViewer(preview); return }
                  return workspaceApi.downloadFile(project, path)
                })
                .catch((err) => console.error(err))
            }}
          />
        </div>
      )}
      {fileViewer && <MediaViewer payload={fileViewer} onClose={closeFileViewer} project={project} />}
      {reasoning && (
        <details className="run-model-reasoning">
          <summary>💭 {t('runs.reasoning')}</summary>
          <div className="run-model-reasoning-content">{reasoning}</div>
        </details>
      )}
      {details.argumentLines.length > 0 && (
        <div style={{ padding: '0.5rem', background: 'var(--tm-raised)', borderRadius: '4px', fontSize: '0.72rem' }}>
          {details.argumentLines.map((line) => (
            <div key={line.key} style={{ marginBottom: '0.2rem', overflowWrap: 'anywhere' }}>
              <span style={{ color: 'var(--tm-text-3)' }}>{line.key}: </span>
              <span style={{ color: 'var(--tm-text)' }}>{line.value}</span>
            </div>
          ))}
        </div>
      )}
      {details.result && !details.failureCause && !response && !(details.consoleOperationId && !hideConsole) && (
        // A run_command with a console slot renders its ConsoleOutput panel
        // above — a second block here would show the same output twice.
        <ToolOutputView
          text={details.result}
          labels={{
            console: t('runs.console.output_label'),
            exitCode: (code) => t('runs.console.exit_code', { code: String(code) }),
            json: 'JSON',
          }}
          highlightJson={(json) => highlightCode(json, 'json')}
          renderMarkdown={(content) => <Markdown content={content} />}
        />
      )}
      {knowledgeID && knowledgeDoubt}
      {rawOpen && (
        <pre style={{ padding: '0.5rem', background: 'var(--tm-raised)', color: 'var(--tm-text-2)', fontSize: '0.68rem', fontFamily: '"SFMono-Regular", Consolas, monospace', maxHeight: '260px', overflow: 'auto', borderRadius: '4px', whiteSpace: 'pre-wrap', overflowWrap: 'anywhere', marginTop: '0.35rem' }}>{rawEnvelope(event)}</pre>
      )}
    </div>
  )
}

/** One standalone timeline row (layer 1) + its expandable layers. The raw
 *  JSON envelope is the {} icon in the row's right corner — one click, not a
 *  full-width discloser button. */
export function TraceEventRow({ event, locale, t, project, response, reasoning, knowledgeDoubt, live, showLiveConsole, onConsoleState }: EventRowVisualProps) {
  const [open, setOpen] = useState(false)
  const [rawOpen, setRawOpen] = useState(false)
  const row = timelineRow(event, locale, t)
  const details = eventDetails(event, t)
  const statusDot = row.status === 'error' ? '#f7768e'
    : row.status === 'ok' ? '#9ece6a'
      : row.status === 'running' ? 'var(--tm-teal)'
        : row.status === 'cancelled' ? 'var(--tm-text-3)'
          : ''
  return (
    <div style={{ padding: '0.4rem 0.5rem', borderLeft: `3px solid ${row.color}`, marginBottom: '0.15rem', background: 'var(--tm-surface)', borderRadius: '0 4px 4px 0', minWidth: 0, overflow: 'hidden' }}>
      {/* The whole header line toggles the details — the reader clicks the
          row, not a 12px chevron. The {} and chevron buttons stop the
          propagation and keep their own a11y contracts. */}
      <div
        onClick={row.hasDetails ? () => setOpen((value) => !value) : undefined}
        style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', fontSize: '0.8rem', cursor: row.hasDetails ? 'pointer' : 'default', minWidth: 0 }}
      >
        <span style={{ color: row.color, width: '1.2rem', textAlign: 'center', flexShrink: 0 }}>{row.icon}</span>
        <strong style={{ color: row.color, flexShrink: 0 }}>{row.title}</strong>
        {row.fact && <span style={{ color: 'var(--tm-text-3)', flex: 1, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', minWidth: 0 }}>{row.fact}</span>}
        {row.duration && <span style={{ color: 'var(--tm-muted)', fontSize: '0.7rem', flexShrink: 0 }}>{row.duration}</span>}
        {statusDot && <span aria-hidden title={row.status} style={{ width: '0.5rem', height: '0.5rem', borderRadius: '50%', background: statusDot, flexShrink: 0 }} />}
        {(
          <span style={{ color: 'var(--tm-muted)', fontSize: '0.65rem', flexShrink: 0, marginLeft: 'auto' }}><TimeHint value={event.occurred_at}>{shortTime(event.occurred_at)}</TimeHint></span>
        )}
        {(
          <button
            type="button"
            onClick={(e) => { e.stopPropagation(); setRawOpen((value) => !value) }}
            aria-expanded={rawOpen}
            aria-label={`${t('runs.layers.raw_summary')}: ${row.title}`}
            title={t('runs.layers.raw_summary')}
            style={{ background: rawOpen ? 'var(--tm-raised)' : 'none', border: '1px solid var(--tm-border)', color: 'var(--tm-text-3)', cursor: 'pointer', fontSize: '0.62rem', fontFamily: 'monospace', padding: '0.05rem 0.28rem', lineHeight: 1.4, borderRadius: '4px', flexShrink: 0, marginLeft: '0.35rem' }}
          >
            {'{}'}
          </button>
        )}
        {row.hasDetails && (
          <button
            type="button"
            onClick={(e) => { e.stopPropagation(); setOpen((value) => !value) }}
            aria-expanded={open}
            aria-label={`${t('runs.layers.toggle_details')}: ${row.title}`}
            style={{ background: 'none', border: 'none', color: 'var(--tm-text-3)', cursor: 'pointer', fontSize: '0.75rem', padding: '0.1rem 0.35rem', lineHeight: 1, borderRadius: '4px', flexShrink: 0 }}
          >
            {open ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
          </button>
        )}
      </div>
      {/* A running run_command streams its console tail right under the
          header — no second click; once the tool completes the block moves
          into the expanded details of tool.completed. */}
      {showLiveConsole && details.consoleOperationId && (
        <div style={{ marginLeft: '1.7rem', marginTop: '0.15rem' }}>
          <ConsoleOutput operationId={details.consoleOperationId} project={project} runId={event.context?.run} live={Boolean(live)} onStateLoaded={onConsoleState} />
        </div>
      )}
      {(open || rawOpen) && (
        <div style={{ marginLeft: '1.7rem', marginTop: '0.15rem' }}>
          <EventLayeredDetails event={event} t={t} project={project} response={response} reasoning={reasoning} knowledgeDoubt={knowledgeDoubt} live={live} onConsoleState={onConsoleState} rawOpen={rawOpen} onRawToggle={() => setRawOpen((value) => !value)} hideConsole={Boolean(showLiveConsole)} />
        </div>
      )}
    </div>
  )
}

/** §8 quick chips over the folded items. */
function TraceChips({ chip, onChip, items, t }: { chip: TraceChip; onChip: (chip: TraceChip) => void; items: TraceItem[]; t: TFn }) {
  const chips: Array<{ key: TraceChip; label: string; title: string }> = [
    { key: 'all', label: t('runs.layers.timeline.length', { count: String(items.length) }), title: t('runs.layers.timeline.length', { count: String(items.length) }) },
    { key: 'errors', label: '⚠', title: t('runs.chip.errors') },
    { key: 'tools', label: '🔧', title: t('runs.chip.tools') },
    { key: 'human', label: '✋', title: t('runs.chip.human') },
  ]
  return (
    <div style={{ display: 'flex', gap: '0.3rem', flexWrap: 'wrap', marginBottom: '0.4rem' }} role="toolbar" aria-label={t('runs.layers.chips')}>
      {chips.map((entry) => (
        <button
          key={entry.key}
          type="button"
          title={entry.title}
          aria-pressed={chip === entry.key}
          onClick={() => onChip(entry.key)}
          style={{ background: chip === entry.key ? 'rgba(122,162,247,0.15)' : 'none', border: `1px solid ${chip === entry.key ? 'var(--tm-teal)' : 'var(--tm-border)'}`, color: 'var(--tm-text-2)', cursor: 'pointer', fontSize: '0.72rem', padding: '0.1rem 0.45rem', borderRadius: '4px', lineHeight: 1.4 }}
        >
          {entry.label}
        </button>
      ))}
    </div>
  )
}

/** Grouped trace: the §5 folded timeline with the three-layer rows, the §8
 *  filter panel (category/type/status/participant/duration, quick chips,
 *  text search — all URL-backed) above it. */
export default function TraceLayers({ events, locale, t, project, responsesByTurn, reasoningsByTurn, knowledgeDoubtOf, live, emptyHint, filterState, onFilterState, consoleStates, onConsoleState, liveModelParts, completedOps, pendingTool, newestFirst, liveModelTurn, onNudgeTurn }: {
  events: ObservationEvent[]
  locale: Locale
  t: TFn
  project: string
  /** model.text_delta/model.reasoning joined by `${runId}:${turn}` — the
   *  streaming types never render as rows (§5.2). */
  responsesByTurn?: Map<string, string>
  reasoningsByTurn?: Map<string, string>
  knowledgeDoubtOf?: (event: ObservationEvent) => React.ReactNode
  live?: boolean
  emptyHint?: string
  /** §8 controlled filter/search state (URL-backed by the owner). When
   *  absent the panel renders nothing and the trace shows unfiltered. */
  filterState?: TraceUrlState
  onFilterState?: (state: TraceUrlState) => void
  /** Loaded console buffers by operation id (T4 ConsoleOutput) — the text
   *  search covers exactly these, never the network (§8, NFR-9). */
  consoleStates?: ReadonlyMap<string, ConsoleStateLike>
  /** §8/NFR-9 (T4): receive each console buffer loaded by an expanded row
   *  so the owner can index it for the text search (by operation id). */
  onConsoleState?: (state: ConsoleState) => void
  /** Parts of the in-flight model-call row (elapsed · tokens · rate ·
   *  channel state), assembled by the owner from the ephemeral token stream.
   *  Non-empty renders as the first timeline row — the live call is the most
   *  recent thing in the trace. */
  liveModelParts?: string[]
  /** The in-flight call's turn and the owner's nudge callback: the ↻ button
   *  cancels the stuck request and retries the turn immediately. */
  liveModelTurn?: number
  onNudgeTurn?: (turn: number) => void
  /** Display order of the turn tree: newest segment first (the running turn
   *  opens the view). The segment EVENTS stay chronological — a turn reads
   *  top-down like a log regardless of the spine's direction. */
  newestFirst?: boolean
  /** Operations whose tool.completed has landed, over the owner's FULL
   *  timeline. The render window may not reach an old tool.completed, so the
   *  window-local fallback below is only for bare renders (tests). */
  completedOps?: ReadonlySet<string>
  /** The tool call the model is currently STREAMING (parsed from the token
   *  stream): renders as a pending step inside the running turn — visible
   *  while the command has not started yet, with the args fragment the
   *  human can actually read. */
  pendingTool?: { tool: string; argsTail?: string }
}) {
  // Turn tree expansion (§5.1 reworked): a turn node is expanded while it is
  // the running one and collapses when it completes; the reader's manual
  // toggle pins a turn open/closed until they toggle it back.
  const [chip, setChip] = useState<TraceChip>('all')
  const [openGroups, setOpenGroups] = useState<Set<string>>(new Set())
  const [pinnedTurns, setPinnedTurns] = useState<Map<number, boolean>>(new Map())
  // Route markers repeat per model call; the run pins its model/provider,
  // so identical repeats are noise. Collapsing BEFORE any folding keeps both
  // the flat list and the per-turn tree on the same run-wide rule: one marker
  // per route, re-shown only when the route changes.
  const traceEvents = useMemo(() => collapseRouteMarkers(events), [events])
  // foldTrace over a multi-thousand-event window costs real time — without the
  // memo every unrelated render (the owner's 1 Hz live tick, every debounced
  // keystroke anywhere on the page) re-folded the whole trace. The per-turn
  // folds share a WeakMap keyed by the events array: foldTraceTree recreates
  // the arrays only when the window changes, so live re-renders hit the cache.
  const allItems = useMemo(() => foldTrace(traceEvents, locale, t), [traceEvents, locale, t])
  const tree = useMemo(() => foldTraceTree(traceEvents), [traceEvents])
  const foldCache = useMemo(() => new WeakMap<ObservationEvent[], TraceItem[]>(), [locale, t])
  const foldTurn = (turnEvents: ObservationEvent[]): TraceItem[] => {
    let folded = foldCache.get(turnEvents)
    if (!folded) {
      folded = foldTrace(turnEvents, locale, t)
      foldCache.set(turnEvents, folded)
    }
    return folded
  }
  // Alias for the legacy chips row and the render loop below.
  const items = allItems
  // §8: with no filter state the trace renders as the turn tree (the spine of
  // the run); with one, it renders flat — filtering works over the folded
  // items with turn interiors flattened into them.
  // A filter/search state object is ALWAYS passed by the owner (URL-backed),
  // so "activeFilter" means the state actually constrains something — an
  // empty state renders the turn tree, not the flat folded list.
  const activeFilter = Boolean(filterState && onFilterState) && filterState ? !isTraceStateEmpty(filterState) : false
  // Both passes walk the whole folded window, so they sit behind memos keyed
  // to the COMMITTED state: the owner re-renders on every keystroke (the
  // uncommitted draft lives in the panel), and none of that may re-filter —
  // only a committed change re-runs these.
  const visibleItems = useMemo(() => (activeFilter && filterState
    ? filterTraceItems(allItems, filterState.filter, filterState.chips, locale, t)
    : items.filter((item) => matchesChip(item, chip))
  ), [activeFilter, filterState, allItems, chip, locale, t])
  const searchEntries = useMemo(() => (
    activeFilter && filterState && filterState.query.trim()
      ? searchItems(visibleItems, filterState.query, locale, t, consoleSearchIndex(consoleStates, allItems))
      : []
  ), [activeFilter, filterState, visibleItems, consoleStates, allItems, locale, t])
  const keyOf = (item: TraceItem): string => {
    switch (item.kind) {
      case 'event': return `${item.event.source.id}:${item.event.event_id}`
      case 'approvalPair': return `pair:${item.requested.event_id}`
      case 'saga': return `saga:${item.sagaId}`
      // Groups are keyed by their first member: the same group kind can
      // appear twice (hints before the turns, extraction after) and each
      // instance must toggle independently.
      case 'group': return `group:${item.group}:${item.events[0]?.event_id ?? ''}`
    }
  }
  const turnProps = (event: ObservationEvent) => {
    const turn = event.data?.turn
    const turnKey = event.type === 'model.completed' ? `${event.context?.run ?? ''}:${turn}` : undefined
    return {
      response: turnKey ? responsesByTurn?.get(turnKey) : undefined,
      reasoning: turnKey ? reasoningsByTurn?.get(turnKey) : undefined,
    }
  }
  const turnNodes = tree.filter((segment) => segment.turn !== null).map((segment) => segment.turn!)
  // While the run is live every still-open turn stays expanded (a merged team
  // trace can run several at once) and the most recently completed turn stays
  // open too: collapsing on turn.completed yanked the interior — the tool
  // steps and the live console the reader was watching — the instant a turn
  // ended. A finished turn folds away only when a newer turn completes.
  const latestCompletedAt = turnNodes.reduce(
    (latest, turn) => (turn.completed && turn.started.occurred_at > latest ? turn.started.occurred_at : latest),
    '',
  )
  const turnExpanded = (turn: TurnNode): boolean => {
    const pin = pinnedTurns.get(turn.number)
    if (pin !== undefined) return pin
    if (!live) return false
    return !turn.completed || turn.started.occurred_at === latestCompletedAt
  }
  // Operations whose tool.completed has landed: a tool.started row of such an
  // operation is finished, so its always-on console block switches off (the
  // completed row carries the output in its details). The owner's full-
  // timeline set wins; the window-local set covers bare renders (tests).
  const windowCompletedOps = useMemo(() => {
    const ids = new Set<string>()
    for (const event of events) {
      if (event.type === 'tool.completed') ids.add(operationKey(event))
    }
    return ids
  }, [events])
  const finishedOps = completedOps ?? windowCompletedOps
  const pinTurn = (number: number, open: boolean) => {
    setPinnedTurns((prev) => {
      const next = new Map(prev)
      next.set(number, open)
      return next
    })
  }
  const renderSegment = (segment: { turn: TurnNode | null; events: ObservationEvent[] }, index: number): React.ReactNode => {
    if (segment.turn) {
      const turn = segment.turn
    const innerItems = foldTurn(turn.events)
      const expanded = turnExpanded(turn)
      const duration = turn.completed
        ? formatTurnDuration(turn.started.occurred_at, turn.completed.occurred_at)
        : ''
      const tools = turn.events.filter((e) => e.type === 'tool.completed').length
      const tokens = turn.events
        .filter((e) => e.type === 'model.completed')
        .reduce((sum, e) => sum + (Number(e.data?.total_tokens) || 0), 0)
      const response = responsesByTurn?.get(`${turn.runId}:${turn.number}`) ?? ''
      // The collapsed header carries the turn's own summary: tool count,
      // token spend and up to two lines of the model's intermediate answer —
      // the reader skims turns by these without expanding anything.
      const preview = response.replace(/\s+/g, ' ').trim().slice(0, 320)
      const responseBlock = response ? (
        <div style={{ marginTop: '0.25rem', padding: '0.35rem 0.5rem', background: 'var(--tm-raised)', borderRadius: '4px', fontSize: '0.78rem', overflowWrap: 'anywhere' }}>
          <Markdown content={response} />
        </div>
      ) : null
      const running = Boolean(live) && !turn.completed
      const statusDot = turn.hasError ? '#f7768e' : running ? 'var(--tm-teal)' : turn.completed ? '#9ece6a' : ''
      return (
        <div key={`turn:${turn.runId}:${turn.number}`} style={{ margin: '0.2rem 0', border: '1px solid var(--tm-border)', borderRadius: '6px', minWidth: 0, overflow: 'hidden' }}>
          <button
            type="button"
            aria-expanded={expanded}
            aria-label={t('runs.layers.group.turns') + ' ' + turn.number}
            onClick={() => pinTurn(turn.number, !expanded)}
            style={{ background: 'var(--tm-raised)', border: 'none', cursor: 'pointer', width: '100%', textAlign: 'left', padding: '0.35rem 0.5rem', display: 'flex', alignItems: 'flex-start', gap: '0.5rem', fontSize: '0.78rem', minWidth: 0, color: 'var(--tm-text)' }}
          >
            {expanded ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
            <strong style={{ flexShrink: 0, color: 'var(--tm-text)' }}>{t('runs.layers.turn_n', { n: String(turn.number) })}</strong>
            {tools > 0 && <span style={{ color: 'var(--tm-text-3)', fontSize: '0.7rem', flexShrink: 0 }}>⚙ {tools}</span>}
            {tokens > 0 && <span style={{ color: 'var(--tm-text-3)', fontSize: '0.7rem', flexShrink: 0 }}>{tokens.toLocaleString()} tok</span>}
            {preview
              ? <span style={{ color: 'var(--tm-text-3)', flex: 1, minWidth: 0, fontSize: '0.72rem', lineHeight: 1.35, display: '-webkit-box', WebkitLineClamp: 2, WebkitBoxOrient: 'vertical', overflow: 'hidden' }}>{preview}</span>
              : <span style={{ flex: 1 }} />}
            {duration && <span style={{ color: 'var(--tm-muted)', fontSize: '0.7rem', flexShrink: 0 }}>{duration}</span>}
            <span style={{ color: 'var(--tm-muted)', fontSize: '0.65rem', flexShrink: 0 }}><TimeHint value={turn.started.occurred_at}>{shortTime(turn.started.occurred_at)}</TimeHint></span>
            {statusDot && <span aria-hidden title={running ? 'running' : turn.hasError ? 'error' : 'completed'} style={{ width: '0.5rem', height: '0.5rem', borderRadius: '50%', background: statusDot, flexShrink: 0 }} />}
          </button>
          {expanded && (
            <div style={{ padding: '0.25rem 0.4rem 0.35rem 0.6rem' }}>
              {innerItems.length === 0 && !pendingTool && <div style={{ color: 'var(--tm-text-3)', fontSize: '0.72rem', padding: '0.15rem 0' }}>{t('runs.layers.turn_empty')}</div>}
              {/* The model is streaming a tool call RIGHT NOW: show the step
                  before it exists as an event — this is exactly the gap where
                  the human used to stare at «стрим идёт» seeing no step.
                  Newest position (top) — it is the most recent activity.
                  ONLY in the turn the stream belongs to (liveModelTurn, or
                  the still-running turn as fallback): before the turn guard
                  this block duplicated into every expanded turn. */}
              {pendingTool && (liveModelTurn === undefined ? running : liveModelTurn === turn.number) && (
                <div style={{ padding: '0.4rem 0.5rem', borderLeft: '3px dashed var(--tm-teal)', marginBottom: '0.15rem', background: 'var(--tm-raised)', borderRadius: '0 4px 4px 0', minWidth: 0 }}>
                  <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', fontSize: '0.8rem' }}>
                    <span style={{ color: 'var(--tm-teal)', width: '1.2rem', textAlign: 'center', flexShrink: 0 }}>⚙</span>
                    <strong style={{ flexShrink: 0 }}>{pendingTool.tool}</strong>
                    <span style={{ color: 'var(--tm-text-3)', fontSize: '0.72rem' }}>{t('runs.event.pending_tool_hint') ?? 'формируется — выполнится сразу после ответа модели'}</span>
                  </div>
                  {pendingTool.argsTail && (
                    <pre style={{ margin: '0.25rem 0 0', fontSize: '0.68rem', color: 'var(--tm-text-3)', fontFamily: 'monospace', whiteSpace: 'pre-wrap', overflowWrap: 'anywhere', maxHeight: '4.5rem', overflowY: 'auto' }}>{pendingTool.argsTail}</pre>
                  )}
                </div>
              )}
              {/* Newest-first: the turn's answer (the newest content) leads
                  the node and the rows read newest→oldest, matching the
                  spine; chronological mode keeps the log reading. */}
              {/* The in-flight model call lives INSIDE its turn: the human
                  reads the streaming progress where the turn is, not in a
                  floating top-level row. */}
              {liveModelParts && liveModelParts.length > 0 && liveModelTurn === turn.number && (
                <div style={{ padding: '0.4rem 0.5rem', marginBottom: '0.15rem', background: 'var(--tm-surface)', borderRadius: '0 4px 4px 0', borderLeft: '3px solid var(--tm-teal)', minWidth: 0, display: 'flex', alignItems: 'center', gap: '0.5rem', fontSize: '0.8rem' }}>
                  <span style={{ color: 'var(--tm-teal)', width: '1.2rem', textAlign: 'center', flexShrink: 0 }}>⏳</span>
                  <strong style={{ minWidth: '100px', color: 'var(--tm-text)' }}>{t('runs.event.model_call')}</strong>
                  <span style={{ color: 'var(--tm-text-3)', flex: 1, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{liveModelParts.join(' · ')}</span>
                  {liveModelTurn !== undefined && onNudgeTurn && (
                    <button
                      type="button"
                      onClick={() => onNudgeTurn(liveModelTurn)}
                      title={t('runs.nudge_hint') ?? 'Cancel the stuck model call and retry immediately'}
                      aria-label={t('runs.nudge') ?? 'Nudge model call'}
                      style={{ background: 'none', border: '1px solid var(--tm-border)', color: 'var(--tm-text-2)', cursor: 'pointer', fontSize: '0.75rem', padding: '0.1rem 0.35rem', lineHeight: 1, borderRadius: '4px', flexShrink: 0 }}
                    >↻</button>
                  )}
                </div>
              )}
              {newestFirst && responseBlock}
              {(newestFirst ? [...innerItems].reverse() : innerItems).map((item) => renderFolded(item, `turn${turn.number}:`))}
              {!newestFirst && responseBlock}
            </div>
          )}
        </div>
      )
    }
    const plainItems = foldTurn(segment.events)
    return <Fragment key={`plain:${index}`}>{(newestFirst ? [...plainItems].reverse() : plainItems).map((item, itemIndex) => renderFolded(item, `plain${index}:${itemIndex}:`))}</Fragment>
  }
  const renderFolded = (item: TraceItem, keyPrefix: string): React.ReactNode => {
    // A finished run_command leaves TWO rows (started + completed) with the
    // same payload — the completed one carries duration/exit/output, so the
    // started row folds away once its operation is done (flat and in-turn).
    if (item.kind === 'event' && item.event.type === 'tool.started' && finishedOps.has(operationKey(item.event))) {
      return null
    }
    const key = keyPrefix + keyOf(item)
    if (item.kind === 'group') {
      const open = openGroups.has(key)
      const summary = groupSummary(item, t)
      // The whole header block toggles: the button keeps the keyboard/a11y
      // contract, the container onClick makes every pixel of the header —
      // padding included — clickable the way a reader expects.
      const toggle = () => setOpenGroups((prev) => {
        const next = new Set(prev)
        if (next.has(key)) next.delete(key)
        else next.add(key)
        return next
      })
      const lastSeen = item.events.length > 0 ? shortTime(item.events[item.events.length - 1].occurred_at) : ''
      return (
        <div
          key={key}
          onClick={toggle}
          style={{ padding: '0.35rem 0.5rem', marginBottom: '0.15rem', background: 'var(--tm-raised)', borderRadius: '4px', borderLeft: `3px solid ${item.hasError ? '#f7768e' : 'var(--tm-border)'}`, cursor: 'pointer' }}
        >
          <button
            type="button"
            onClick={(e) => { e.stopPropagation(); toggle() }}
            aria-expanded={open}
            aria-label={summary.label}
            style={{ background: 'none', border: 'none', color: 'var(--tm-text-2)', cursor: 'pointer', fontSize: '0.78rem', padding: 0, display: 'flex', alignItems: 'center', gap: '0.35rem', width: '100%', textAlign: 'left' }}
          >
            {open ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
            <strong>{summary.label}</strong>
            <span style={{ color: 'var(--tm-text-3)', fontWeight: 400 }}>{summary.detail}</span>
            {lastSeen && <span style={{ color: 'var(--tm-muted)', fontSize: '0.65rem', marginLeft: 'auto', flexShrink: 0 }}><TimeHint value={item.events[item.events.length - 1].occurred_at}>{lastSeen}</TimeHint></span>}
          </button>
          {open && (
            <div style={{ marginTop: '0.35rem', display: 'flex', flexDirection: 'column', gap: '0.15rem' }} onClick={(e) => e.stopPropagation()}>
              {item.events.map((event) => (
                <TraceEventRow key={`${event.source.id}:${event.event_id}`} event={event} locale={locale} t={t} project={project} knowledgeDoubt={knowledgeDoubtOf?.(event)} live={live} onConsoleState={onConsoleState} />
              ))}
            </div>
          )}
        </div>
      )
    }
    if (item.kind === 'approvalPair') {
      const row = item.row
      const outcomeRow = item.outcome ? timelineRow(item.outcome, locale, t) : null
      const title = t('runs.layers.approval_pair', { action: `${row.title} — ${outcomeRow ? outcomeRow.title : t('runs.layers.approval_requested')}` }).slice(0, 120)
      return (
        <div key={key} style={{ padding: '0.4rem 0.5rem', borderLeft: `3px solid ${outcomeRow?.color ?? row.color}`, marginBottom: '0.15rem', background: 'var(--tm-surface)', borderRadius: '0 4px 4px 0', minWidth: 0 }}>
          <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', fontSize: '0.8rem' }}>
            <span style={{ color: row.color, width: '1.2rem', textAlign: 'center', flexShrink: 0 }}>{row.icon}</span>
            <strong style={{ color: row.color, minWidth: '100px' }}>{title}</strong>
            {outcomeRow?.fact && <span style={{ color: 'var(--tm-text-3)', flex: 1, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{outcomeRow.fact}</span>}
          </div>
        </div>
      )
    }
    if (item.kind === 'saga') {
      const row = item.row
      return (
        <div key={key} style={{ padding: '0.4rem 0.5rem', borderLeft: `3px solid ${row.color}`, marginBottom: '0.15rem', background: 'var(--tm-surface)', borderRadius: '0 4px 4px 0', minWidth: 0 }}>
          <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', fontSize: '0.8rem' }}>
            <span style={{ color: row.color, width: '1.2rem', textAlign: 'center', flexShrink: 0 }}>{row.icon}</span>
            <strong style={{ color: row.color, minWidth: '100px' }}>{row.title}</strong>
            {row.fact && <span style={{ color: 'var(--tm-text-3)', flex: 1, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{row.fact}</span>}
            <span style={{ color: 'var(--tm-muted)', fontSize: '0.7rem', flexShrink: 0 }}>{item.events.length}</span>
          </div>
        </div>
      )
    }
    const { response, reasoning } = turnProps(item.event)
    return (
      <TraceEventRow
        key={key}
        event={item.event}
        locale={locale}
        t={t}
        project={project}
        response={response}
        reasoning={reasoning}
        knowledgeDoubt={knowledgeDoubtOf?.(item.event)}
        live={live}
        showLiveConsole={Boolean(live) && item.event.type === 'tool.started' && !finishedOps.has(operationKey(item.event))}
        onConsoleState={onConsoleState}
      />
    )
  }
  return (
    <div>
      {/* The compact control bar renders always; without a URL-backed state
          (the only test/path that renders TraceLayers bare) the quick chips
          fall back to the local chip state, everything else hides. */}
      {filterState && onFilterState ? (
        <TraceFiltersPanel
          state={filterState}
          onState={onFilterState}
          items={allItems}
          consoleStates={consoleStates}
          locale={locale}
          t={t}
        />
      ) : (
        <div style={{ display: 'flex', gap: '0.3rem', marginBottom: '0.5rem' }} role="toolbar" aria-label={t('runs.layers.chips')}>
          {[
            { key: 'errors' as TraceChip, label: '⚠', title: t('runs.chip.errors') },
            { key: 'tools' as TraceChip, label: '🔧', title: t('runs.chip.tools') },
            { key: 'human' as TraceChip, label: '✋', title: t('runs.chip.human') },
          ].map((entry) => (
            <button
              key={entry.key}
              type="button"
              title={entry.title}
              aria-pressed={chip === entry.key}
              onClick={() => setChip(chip === entry.key ? 'all' : entry.key)}
              style={{ background: chip === entry.key ? 'rgba(122,162,247,0.15)' : 'none', border: `1px solid ${chip === entry.key ? 'var(--tm-teal)' : 'var(--tm-border)'}`, color: 'var(--tm-text-2)', cursor: 'pointer', fontSize: '0.72rem', padding: '0.1rem 0.45rem', borderRadius: '4px', lineHeight: 1.4 }}
            >
              {entry.label}
            </button>
          ))}
        </div>
      )}
      {searchEntries.length > 0 && (
        <div style={{ marginBottom: '0.4rem', border: '1px solid var(--tm-border)', borderRadius: '4px', padding: '0.35rem 0.5rem' }}>
          <div style={{ fontSize: '0.72rem', color: 'var(--tm-text-3)', marginBottom: '0.2rem' }}>
            {t('runs.filters.results', { count: String(searchEntries.length) })}
          </div>
          {searchEntries.slice(0, 20).map((entry, index) => (
            <div key={`${entry.event.event_id}:${index}`} style={{ fontSize: '0.72rem', color: 'var(--tm-text-2)', overflowWrap: 'anywhere' }}>
              <span aria-hidden>🔍 </span>{entry.snippet}
            </div>
          ))}
          {searchEntries.length > 20 && (
            <div style={{ fontSize: '0.68rem', color: 'var(--tm-text-3)' }}>… +{searchEntries.length - 20}</div>
          )}
        </div>
      )}
      {/* Newest-first: the in-flight call is the newest event, so its live
          row opens the timeline. */}
      {/* Newest-first: the in-flight model call renders INSIDE its running
          turn (the turn is where the human reads the progress). The
          top-level fallback below covers the rare pre-first-turn call. */}
      {liveModelParts && liveModelParts.length > 0 && turnNodes.length === 0 && (
        <div style={{ padding: '0.4rem 0.5rem', marginBottom: '0.15rem', background: 'var(--tm-surface)', borderRadius: '0 4px 4px 0', borderLeft: '3px solid var(--tm-teal)', minWidth: 0, display: 'flex', alignItems: 'center', gap: '0.5rem', fontSize: '0.8rem' }}>
          <span style={{ color: 'var(--tm-teal)', width: '1.2rem', textAlign: 'center', flexShrink: 0 }}>⏳</span>
          <strong style={{ minWidth: '100px' }}>{t('runs.event.model_call')}</strong>
          <span style={{ color: 'var(--tm-text-3)', flex: 1, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{liveModelParts.join(' · ')}</span>
          {liveModelTurn !== undefined && onNudgeTurn && (
            <button
              type="button"
              onClick={() => onNudgeTurn(liveModelTurn)}
              title={t('runs.nudge_hint') ?? 'Cancel the stuck model call and retry immediately'}
              aria-label={t('runs.nudge') ?? 'Nudge model call'}
              style={{ background: 'none', border: '1px solid var(--tm-border)', color: 'var(--tm-text-2)', cursor: 'pointer', fontSize: '0.75rem', padding: '0.1rem 0.35rem', lineHeight: 1, borderRadius: '4px', flexShrink: 0 }}
            >↻</button>
          )}
        </div>
      )}
      {visibleItems.length === 0 && !activeFilter && <div style={{ color: 'var(--tm-text-3)', fontSize: '0.8rem', padding: '0.5rem 0' }}>{emptyHint ?? t('runs.layers.timeline.empty')}</div>}
      {activeFilter && visibleItems.length === 0 && (
        // A valid-but-empty dim filter (a stale deep link's traceType, a
        // category with no events in the window) must say so and offer the
        // way out — not render a silently blank list.
        <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', color: 'var(--tm-text-3)', fontSize: '0.8rem', padding: '0.5rem 0' }}>
          <span>{t('runs.filters.no_matches')}</span>
          <button
            type="button"
            onClick={() => onFilterState?.({ filter: { category: '', type: '', status: '', participant: '', minMs: 0 }, query: '', chips: new Set() })}
            style={{ background: 'none', border: '1px solid var(--tm-border)', color: 'var(--tm-text-2)', cursor: 'pointer', fontSize: '0.72rem', padding: '0.1rem 0.45rem', borderRadius: '4px', lineHeight: 1.4 }}
          >{t('runs.filters.reset')}</button>
        </div>
      )}
      {activeFilter ? (
        <>
          {visibleItems.slice(0, FLAT_RENDER_CAP).map((item) => renderFolded(item, 'flat:'))}
          {visibleItems.length > FLAT_RENDER_CAP && (
            <div style={{ color: 'var(--tm-text-3)', fontSize: '0.72rem', padding: '0.35rem 0' }}>{t('runs.filters.more', { count: String(visibleItems.length - FLAT_RENDER_CAP) })}</div>
          )}
        </>
      ) : (
        (newestFirst ? [...tree].reverse() : tree).map((segment, index) => renderSegment(segment, index))
      )}
    </div>
  )
}
