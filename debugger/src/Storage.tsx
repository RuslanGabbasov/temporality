import { Fragment, useEffect, useState, useCallback, useRef, type ChangeEvent, type CSSProperties, type ReactNode } from 'react'
import { Button, Checkbox, Heading, InlineNotification, Tag } from '@carbon/react'
import { Copy, Download, Renew, Settings, TrashCan, Upload, ChevronRight, ChevronDown, Checkbox as CheckboxIcon, ArrowsVertical, Close, Archive } from '@carbon/icons-react'
import ProjectRequired from './ProjectRequired'
import Markdown from './Markdown'
import { useConfirm } from './ConfirmDialog'
import AppModal from './Modal'
import { useT } from './i18n'
import { useDebouncedValue } from './useDebouncedValue'
import {
  storageListDir,
  storageFileContent,
  storageDownloadFile,
  storageDeleteFile,
  storageUploadFile,
  storageDownloadArchive,
  storageUploadArchive,
  storageSearch,
  storageOverview,
  storageSweep,
  storageGetPolicies,
  storagePutPolicies,
  dockerStore,
  dockerPrune,
  storageFileHistory,
  storageRunFiles,
  storageDirSizes,
  type StorageFileEntry,
  type StorageFileChange,
  type StorageRunFile,
  type StorageSearchHit,
  type StorageSearchResponse,
  type StorageSweepBody,
  type StorageSweepResult,
  type StorageScratchRun,
  type StoragePolicies,
  type DockerStoreInfo,
  type DockerPruneBody,
  type DockerPruneResult,
} from './kernelApi'
import { fmtBytes } from './format'
import { highlightCode, languageForFile } from './syntax'
import { formatDuration } from '@temporality/ui-core'

type AreaName = 'workspace' | 'cache'
/** Sweep-only area union: run scratch and regenerable build output are
 *  clean-up targets but are not browsable in the file tree. */
type SweepArea = AreaName | 'scratch' | 'artifacts' | 'worktrees'
type TreeSort = 'name' | 'size' | 'date'
type SweepAge = '7d' | '30d' | 'any'

const TEXT_EXT = /\.(md|txt|log|json|ya?ml|toml|go|ts|tsx|js|py|sh|sql|css|html|csv|env|conf|ini|xml|svg)$/i
const MARKDOWN_EXT = /\.(md|markdown)$/i
const IMAGE_EXT = /\.(png|jpe?g|gif|webp|svg)$/i

/** The search endpoint refuses shorter queries — the UI mirrors that. */
const SEARCH_MIN_CHARS = 2
/** How many plan paths the sweep dialog lists before the "…and N more" tail. */
const SWEEP_PLAN_SHOWN = 20
const AGE_HOURS: Record<SweepAge, number | undefined> = { '7d': 168, '30d': 720, any: undefined }

interface BatchItem { area: AreaName; path: string; name: string; bytes: number; dir: boolean }

interface SearchState {
  status: 'idle' | 'loading' | 'ready' | 'error'
  res?: StorageSearchResponse
  error?: string
}

// ── Attribution (file.changed): the card's change history and the run's
// file list — both degrade to nothing when the journal endpoint is missing
// on an older deployment, never to a page-level error. ──
interface HistoryState {
  status: 'idle' | 'loading' | 'ready' | 'error'
  changes: StorageFileChange[]
}

interface RunFilesState {
  run: string
  status: 'loading' | 'ready' | 'error'
  files: StorageRunFile[]
  error?: string
}

interface SweepState {
  step: 'form' | 'plan' | 'done'
  areas: Record<SweepArea, boolean>
  age: SweepAge
  plan: StorageSweepResult | null
  result: StorageSweepResult | null
  busy: boolean
  err: string
}

interface PoliciesState {
  loading: boolean
  form: { enabled: boolean; cache_ttl_hours: string; workspace_stale_hours: string; scratch_ttl_hours: string; workspace_artifact_ttl_hours: string; workspace_worktree_ttl_hours: string; docker_container_ttl_hours: string; docker_build_cache_hours: string; quota_bytes: string } | null
  busy: boolean
  err: string
}

// Docker store prune (docs/sandbox-storage.md §3.5): the same dry-run → plan
// → real flow as the filesystem sweep, over finished sandbox containers and
// the docker build cache — the stores outside KERNEL_SANDBOX_ROOT.
interface DockerPruneState {
  step: 'form' | 'plan' | 'done'
  containers: boolean
  buildCache: boolean
  containerHours: string
  buildCacheHours: string
  plan: DockerPruneResult | null
  result: DockerPruneResult | null
  busy: boolean
  err: string
}

function message(error: unknown) { return error instanceof Error ? error.message : 'Request failed' }

function initialSweep(): SweepState {
  return { step: 'form', areas: { cache: true, workspace: false, scratch: false, artifacts: false, worktrees: false }, age: '30d', plan: null, result: null, busy: false, err: '' }
}

function initialDockerPrune(): DockerPruneState {
  // Conservative starting points, not defaults: a day for finished containers
  // (their writable layer goes stale when the run ends), a week for the build
  // cache. Everything is editable before the plan.
  return { step: 'form', containers: true, buildCache: true, containerHours: '24', buildCacheHours: '168', plan: null, result: null, busy: false, err: '' }
}

/** Client-side ordering for the lazily loaded tree. Dirs always come first:
 *  the dir API exposes only entry counts, so «size» orders folders by that. */
function sortEntries(list: StorageFileEntry[], sort: TreeSort): StorageFileEntry[] {
  const copy = [...list]
  const dirsFirst = (a: StorageFileEntry, b: StorageFileEntry) => (b.dir ? 1 : 0) - (a.dir ? 1 : 0)
  if (sort === 'size') {
    copy.sort((a, b) => dirsFirst(a, b) || (b.dir ? (b.entries ?? 0) - (a.entries ?? 0) : b.bytes - a.bytes))
  } else if (sort === 'date') {
    copy.sort((a, b) => dirsFirst(a, b) || (Date.parse(b.mod_at ?? '') || 0) - (Date.parse(a.mod_at ?? '') || 0))
  } else {
    copy.sort((a, b) => dirsFirst(a, b) || a.name.localeCompare(b.name))
  }
  return copy
}

/** Quota fill colour: green below 70 %, yellow below 90 %, red above. */
function quotaColor(ratio: number): string {
  if (ratio < 0.7) return 'var(--tm-success)'
  if (ratio < 0.9) return 'var(--tm-warning)'
  return 'var(--tm-danger)'
}

/** Disk fill colour (inverted thresholds on free space): healthy ≥30 % free,
 *  warning ≥10 %, critical below. */
function diskColor(freeRatio: number): string {
  if (freeRatio >= 0.3) return 'var(--tm-success)'
  if (freeRatio >= 0.1) return 'var(--tm-warning)'
  return 'var(--tm-danger)'
}

function entryFromHit(hit: StorageSearchHit): StorageFileEntry {
  return {
    name: hit.path.split('/').pop() ?? hit.path,
    path: hit.path,
    dir: hit.dir,
    bytes: hit.bytes,
    mod_at: hit.mod_at,
  }
}

/** Carbon tag colour per recorded mutation — delete reads red, write blue. */
function opTagType(op: string): 'gray' | 'blue' | 'purple' | 'teal' | 'red' {
  switch (op) {
    case 'write': return 'blue'
    case 'edit': return 'purple'
    case 'upload': return 'teal'
    case 'delete': return 'red'
    default: return 'gray'
  }
}

/** Case-insensitive substring highlight for search results. */
function highlightMatch(text: string, query: string): ReactNode {
  const idx = text.toLowerCase().indexOf(query.toLowerCase())
  if (idx < 0 || !query) return text
  return (
    <>
      {text.slice(0, idx)}
      <mark style={{ background: 'var(--tm-chart-3)', color: '#161616', padding: 0 }}>{text.slice(idx, idx + query.length)}</mark>
      {text.slice(idx + query.length)}
    </>
  )
}

const inputStyle = {
  padding: '0.3rem 0.45rem',
  border: '1px solid var(--tm-border)',
  borderRadius: '4px',
  background: 'var(--tm-surface)',
  color: 'var(--tm-text)',
  fontSize: '0.78rem',
  width: '100%',
  boxSizing: 'border-box',
} as const

const fieldLabelStyle = { fontSize: '0.7rem', textTransform: 'uppercase', letterSpacing: '0.05em', color: 'var(--tm-text-3)', marginBottom: '0.3rem' } as const

const dialogTitleStyle = { margin: '0 0 0.75rem', fontSize: '1rem', fontWeight: 600 } as const

const meterTrackStyle = { height: '6px', borderRadius: '3px', background: 'var(--tm-border)', overflow: 'hidden', flex: '1 1 90px', minWidth: '70px' } as const
const meterFillStyle = { height: '100%', borderRadius: '3px' } as const

/** Storage page (docs/sandbox-storage.md §7.2): inventory dashboard on top,
 *  a lazy Finder-style tree or a flat debounced search below, and bulk
 *  operations (select → delete/download, sweep with dry-run, retention
 *  policies). Reads need reader rights; sweep/policies are operator-gated
 *  server-side — permission errors surface as plain notifications here. */
export default function Storage({ project }: { project: string }) {
  const t = useT()
  const { confirmDialog, dialog: confirmDialogNode } = useConfirm()

  // ── Tree ──
  const [areas, setAreas] = useState<Record<AreaName, StorageFileEntry[] | null>>({ workspace: null, cache: null })
  const [children, setChildren] = useState<Record<string, StorageFileEntry[]>>({})
  const [expanded, setExpanded] = useState<Set<string>>(new Set())
  const [loadingDir, setLoadingDir] = useState<string | null>(null)
  const [treeSort, setTreeSort] = useState<TreeSort>('name')
  const [error, setError] = useState('')

  // ── Preview / selection ──
  const [selected, setSelected] = useState<{ area: AreaName; entry: StorageFileEntry } | null>(null)
  const [preview, setPreview] = useState<{ kind: 'text' | 'markdown' | 'image'; content: string; html?: string } | null>(null)
  const [previewError, setPreviewError] = useState('')
  const [busy, setBusy] = useState(false)
  const [copied, setCopied] = useState(false)
  const copiedTimer = useRef<number | null>(null)
  const uploadTarget = useRef<{ area: AreaName; dir: string }>({ area: 'workspace', dir: '' })
  const uploadInput = useRef<HTMLInputElement | null>(null)
  const archiveTarget = useRef<{ area: AreaName; dir: string }>({ area: 'workspace', dir: '' })
  const archiveInput = useRef<HTMLInputElement | null>(null)
  const [archiveNote, setArchiveNote] = useState('')

  // ── Search ──
  const [query, setQuery] = useState('')
  const searchQ = useDebouncedValue(query)
  const [search, setSearch] = useState<SearchState>({ status: 'idle' })
  const searchSeq = useRef(0)

  // ── Attribution ──
  const [history, setHistory] = useState<HistoryState>({ status: 'idle', changes: [] })
  const historySeq = useRef(0)
  const [runFiles, setRunFiles] = useState<RunFilesState | null>(null)
  const runFilesSeq = useRef(0)

  // ── Bulk selection ──
  const [selectMode, setSelectMode] = useState(false)
  const [batch, setBatch] = useState<Record<string, BatchItem>>({})
  const [deleteProgress, setDeleteProgress] = useState<{ done: number; total: number } | null>(null)
  const [batchNote, setBatchNote] = useState('')

  // Shared refresh trigger: refreshAll bumps it and the debounced search
  // re-fetches its current query.
  const [refreshTick, setRefreshTick] = useState(0)

  // ── Area header stats: the workspace total + free disk, shown in the
  // workspace row where the header has room. Read-only numbers from the
  // hourly snapshot; a failed fetch hides them instead of failing the page.
  // The same snapshot carries the project's run-scratch breakdown. The
  // honesty flags matter as much as the numbers: a zero from a walk that ran
  // out of budget is NOT «пусто», and rendering it as such is how the scratch
  // tab looked empty while the disk held gigabytes of it. ──
  const [areaStats, setAreaStats] = useState<{
    wsBytes?: number
    wsTruncated?: boolean
    free?: number
    /** The whole-snapshot truncation flag — the fallback signal for kernels
     *  that do not yet send per-area flags. */
    snapshotTruncated?: boolean
    scratch?: { bytes: number; files: number; runs: StorageScratchRun[]; truncated: boolean; unreadable: boolean }
  } | null>(null)
  // Per-run scratch breakdown: collapsed by default — scratch is disposable,
  // its detail stays subordinate to the persistent areas.
  const [scratchOpen, setScratchOpen] = useState(false)

  // ── Dialogs ──
  const [sweep, setSweep] = useState<SweepState | null>(null)
  const [policies, setPolicies] = useState<PoliciesState | null>(null)
  // Docker store (outside the sandbox root): fetched best-effort — an
  // unreachable daemon or an older kernel hides the section, never breaks the
  // page.
  const [docker, setDocker] = useState<DockerStoreInfo | null>(null)
  const [dockerOpen, setDockerOpen] = useState(false)
  const [dockerPruneState, setDockerPruneState] = useState<DockerPruneState | null>(null)

  const key = (area: AreaName, path: string) => `${area}:${path}`
  const searchMode = query.trim().length >= SEARCH_MIN_CHARS
  const areaLabel = (area: AreaName) => (area === 'workspace' ? t('storage.area_workspace') : t('storage.area_cache'))

  const fetchRoots = useCallback(async (): Promise<Record<AreaName, StorageFileEntry[]>> => {
    const [ws, cache] = await Promise.all([
      storageListDir(project.trim(), 'workspace', ''),
      storageListDir(project.trim(), 'cache', ''),
    ])
    return { workspace: ws.entries, cache: cache.entries }
  }, [project])

  // loadSizes fills directory sizes AFTER the cheap listing painted: the
  // first walk over a multi-million-file workspace runs in this background
  // request (its result is cached server-side), never in front of the tree.
  const loadSizes = useCallback(async (area: AreaName, dirPath: string) => {
    try {
      const res = await storageDirSizes(project.trim(), area, dirPath)
      const byPath = new Map((res.sizes ?? []).map((s) => [s.path, s.bytes]))
      if (byPath.size === 0) return
      const patch = (entries: StorageFileEntry[]): StorageFileEntry[] =>
        entries.map((entry) => (entry.dir && byPath.has(entry.path) ? { ...entry, bytes: byPath.get(entry.path) as number } : entry))
      if (dirPath === '') {
        setAreas((prev) => (prev[area] ? { ...prev, [area]: patch(prev[area]) } : prev))
      } else {
        const k = `${area}:${dirPath}`
        setChildren((prev) => (prev[k] ? { ...prev, [k]: patch(prev[k]) } : prev))
      }
    } catch { /* background fill — a missing sizes answer keeps the count fallback */ }
  }, [project])

  const load = useCallback(async () => {
    if (!project.trim()) return
    setError('')
    try {
      const roots = await fetchRoots()
      setAreas(roots)
      setChildren({})
      setExpanded(new Set())
      setSelected(null)
      setPreview(null)
      setPreviewError('')
      setBatch({})
      setBatchNote('')
      void loadSizes('workspace', '')
      void loadSizes('cache', '')
    } catch (f) { setError(message(f)) }
  }, [project, fetchRoots, loadSizes])

  useEffect(() => {
    setQuery('')
    setSelectMode(false)
    void load()
  }, [load])

  // Deep link support: /storage?path=reports/x expands the workspace tree to
  // that folder (awareness/answer links to artifact DIRECTORIES land here).
  // Walks the path segment by segment on the real listings (loadChildren
  // returns them), expanding each level and selecting the folder card.
  const deepLinkAppliedFor = useRef('')
  useEffect(() => {
    if (!project.trim() || !areas.workspace) return
    const wanted = new URLSearchParams(window.location.search).get('path')?.trim() ?? ''
    if (!wanted || wanted.includes('..')) return
    const stamp = `${project}:${wanted}`
    if (deepLinkAppliedFor.current === stamp) return // already walked on this render
    deepLinkAppliedFor.current = stamp
    let cancelled = false
    void (async () => {
      const segments = wanted.replace(/^\/+|\/+$/g, '').split('/').filter(Boolean)
      let current = ''
      let entries = areas.workspace ?? undefined
      let lastEntry: StorageFileEntry | undefined
      for (const segment of segments) {
        if (!entries) entries = await loadChildren('workspace', current)
        if (cancelled || !entries) return // segment not found — stop at what expanded
        const prefix = current ? `${current}/` : ''
        const entry = entries.find((e) => e.dir && (e.path === `${prefix}${segment}` || e.name === segment))
        if (!entry) return
        current = entry.path
        lastEntry = entry
        entries = await loadChildren('workspace', current)
        if (cancelled) return
        const k = key('workspace', current)
        setExpanded((prev) => (prev.has(k) ? prev : new Set(prev).add(k)))
      }
      if (lastEntry) setSelected({ area: 'workspace', entry: lastEntry })
    })()
    return () => { cancelled = true }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [project, areas.workspace])

  // Refresh = full tree reload + re-fetch of search results and overview.
  const refreshAll = useCallback(async () => {
    await load()
    setRefreshTick((n) => n + 1)
  }, [load])

  // Docker store accounting rides the same refresh cycle as the overview
  // snapshot: after a prune, refreshAll re-fetches both.
  useEffect(() => {
    let alive = true
    dockerStore()
      .then((res) => { if (alive) setDocker(res) })
      .catch(() => { if (alive) setDocker(null) })
    return () => { alive = false }
  }, [project, refreshTick])

  // ── Area header stats: workspace total + free disk from the hourly
  // snapshot; a failed fetch hides the numbers, never the page. ──
  useEffect(() => {
    const pid = project.trim()
    if (!pid) { setAreaStats(null); return }
    let alive = true
    storageOverview()
      .then((snap) => {
        if (!alive) return
        const row = snap.projects.find((p) => p.project === pid)
        setAreaStats({
          wsBytes: row?.workspace_bytes,
          wsTruncated: row?.workspace_truncated ?? false,
          free: snap.disk?.free_bytes,
          snapshotTruncated: snap.truncated ?? false,
          scratch: row ? {
            bytes: row.scratch_bytes,
            files: row.scratch_files,
            runs: row.scratch_runs ?? [],
            truncated: row.scratch_truncated ?? false,
            unreadable: row.scratch_unreadable ?? false,
          } : undefined,
        })
      })
      .catch(() => { if (alive) setAreaStats(null) })
    return () => { alive = false }
  }, [project, refreshTick])

  // ── Search: debounced (300 ms) flat query; only the latest request wins. ──
  useEffect(() => {
    const q = searchQ.trim()
    if (q.length < SEARCH_MIN_CHARS) { setSearch({ status: 'idle' }); return }
    const seq = ++searchSeq.current
    let alive = true
    setSearch({ status: 'loading' })
    storageSearch(project.trim(), q)
      .then((res) => { if (alive && seq === searchSeq.current) setSearch({ status: 'ready', res }) })
      .catch((f) => { if (alive && seq === searchSeq.current) setSearch({ status: 'error', error: message(f) }) })
    return () => { alive = false }
  }, [searchQ, project, refreshTick])

  // Returns the fetched listing so async walkers (the deep-link expander)
  // don't wait on the React commit to see it.
  const loadChildren = async (area: AreaName, dirPath: string): Promise<StorageFileEntry[] | undefined> => {
    const k = key(area, dirPath)
    setLoadingDir(k)
    setError('')
    try {
      const page = await storageListDir(project.trim(), area, dirPath)
      setChildren((current) => ({ ...current, [k]: page.entries }))
      void loadSizes(area, dirPath)
      return page.entries
    } catch (f) { setError(message(f)); return undefined }
    finally { setLoadingDir(null) }
  }

  const toggleDir = (area: AreaName, entry: StorageFileEntry) => {
    setSelected({ area, entry })
    setPreview(null)
    setPreviewError('')
    const k = key(area, entry.path)
    setExpanded((current) => {
      const next = new Set(current)
      if (next.has(k)) next.delete(k)
      else {
        next.add(k)
        if (!children[k]) void loadChildren(area, entry.path)
      }
      return next
    })
  }

  // loadHistory fetches the file's change attribution; a journal without the
  // endpoint (older deployment) leaves the card without the section instead
  // of failing the preview.
  const loadHistory = async (area: AreaName, path: string) => {
    const seq = ++historySeq.current
    setHistory({ status: 'loading', changes: [] })
    try {
      const res = await storageFileHistory(project.trim(), area, path, 10)
      if (seq !== historySeq.current) return
      setHistory({ status: 'ready', changes: res.changes ?? [] })
    } catch (f) {
      if (seq !== historySeq.current) return
      setHistory({ status: 'error', changes: [] })
      void f
    }
  }

  // openRunFiles switches the left pane to «files of this run» — the other
  // half of attribution: from one changed file to everything the run touched.
  const openRunFiles = async (run: string) => {
    const seq = ++runFilesSeq.current
    setRunFiles({ run, status: 'loading', files: [] })
    try {
      const res = await storageRunFiles(project.trim(), run, 100)
      if (seq !== runFilesSeq.current) return
      setRunFiles({ run, status: 'ready', files: res.files ?? [] })
    } catch (f) {
      if (seq !== runFilesSeq.current) return
      setRunFiles({ run, status: 'error', files: [], error: message(f) })
    }
  }

  const openFile = async (area: AreaName, entry: StorageFileEntry) => {
    setSelected({ area, entry })
    setPreview(null)
    setPreviewError('')
    if (entry.dir) return
    void loadHistory(area, entry.path)
    if (entry.bytes > 2 << 20) { setPreviewError(t('storage.files_too_big')); return }
    try {
      const response = await storageFileContent(project.trim(), area, entry.path)
      if (IMAGE_EXT.test(entry.name)) {
        const blob = await response.blob()
        setPreview({ kind: 'image', content: URL.createObjectURL(blob) })
        return
      }
      const text = await response.text()
      // Binary payload smuggled as text shows garbage — a NUL byte in the
      // first chunk is the cheap detector.
      if (text.slice(0, 2048).includes('\u0000')) {
        setPreviewError(t('storage.files_binary'))
        return
      }
      const kind = MARKDOWN_EXT.test(entry.name) ? 'markdown' : 'text'
      const trimmed = text.length > 256 << 10 ? text.slice(0, 256 << 10) : text
      // Syntax highlighting for known code extensions; everything else stays
      // escaped plain text.
      const language = kind === 'text' ? languageForFile(entry.name) : ''
      setPreview({ kind, content: trimmed, html: highlightCode(trimmed, language) })
    } catch (f) { setPreviewError(message(f)) }
  }

  const download = async (area: AreaName, entry: StorageFileEntry) => {
    try { await storageDownloadFile(project.trim(), area, entry.path) } catch (f) { setError(message(f)) }
  }

  const remove = async (area: AreaName, entry: StorageFileEntry) => {
    const ok = await confirmDialog({
      title: t('storage.files_delete_title', { name: entry.name }),
      body: t('storage.files_delete_body'),
      danger: true,
    })
    if (!ok) return
    setBusy(true); setError('')
    try {
      await storageDeleteFile(project.trim(), area, entry.path)
      const parent = parentOf(entry.path)
      if (parent === '') await load()
      else await loadChildren(area, parent)
      setSelected(null); setPreview(null)
      setRefreshTick((n) => n + 1)
    } catch (f) { setError(message(f)) }
    finally { setBusy(false) }
  }

  const startUpload = (area: AreaName, dirPath: string) => {
    uploadTarget.current = { area, dir: dirPath }
    uploadInput.current?.click()
  }

  const startArchiveUpload = (area: AreaName, dirPath: string) => {
    archiveTarget.current = { area, dir: dirPath }
    archiveInput.current?.click()
  }

  const downloadArchive = async (area: AreaName, entry: StorageFileEntry) => {
    setBusy(true); setError(''); setArchiveNote('')
    try {
      await storageDownloadArchive(project.trim(), area, entry.path)
    } catch (f) { setError(message(f)) }
    finally { setBusy(false) }
  }

  const onArchivePicked = async (event: ChangeEvent<HTMLInputElement>) => {
    const file = event.target.files?.[0]
    const target = archiveTarget.current
    event.target.value = ''
    if (!file) return
    setBusy(true); setError(''); setArchiveNote('')
    try {
      const result = await storageUploadArchive(project.trim(), target.area, target.dir, file)
      if (target.dir) await loadChildren(target.area, target.dir)
      else await load()
      setRefreshTick((n) => n + 1)
      setArchiveNote(t('storage.files_archive_done', { files: String(result.files), skipped: String(result.skipped) }))
    } catch (f) { setError(message(f)) }
    finally { setBusy(false) }
  }

  const onUploadPicked = async (event: ChangeEvent<HTMLInputElement>) => {
    const files = event.target.files
    const target = uploadTarget.current
    event.target.value = ''
    if (!files || files.length === 0) return
    setBusy(true); setError('')
    try {
      for (const file of Array.from(files)) {
        const path = target.dir ? `${target.dir}/${file.name}` : file.name
        await storageUploadFile(project.trim(), target.area, path, file)
      }
      if (target.dir) await loadChildren(target.area, target.dir)
      else await load()
      setRefreshTick((n) => n + 1)
    } catch (f) { setError(message(f)) }
    finally { setBusy(false) }
  }

  // ── Navigation: expand every ancestor of a path so a top-path or a
  // breadcrumb click lands on it inside the lazy tree. ──
  const revealInTree = async (area: AreaName, path: string, isDir: boolean) => {
    const parts = path.split('/').filter(Boolean)
    const dirParts = isDir ? parts : parts.slice(0, -1)
    const missing: string[] = []
    let acc = ''
    for (const part of dirParts) {
      acc = acc ? `${acc}/${part}` : part
      if (!children[key(area, acc)]) missing.push(acc)
    }
    setError('')
    try {
      const fetched = await Promise.all(missing.map(async (p) => ({ p, page: await storageListDir(project.trim(), area, p) })))
      setChildren((prev) => {
        const next = { ...prev }
        for (const { p, page } of fetched) next[key(area, p)] = page.entries
        return next
      })
      setExpanded((prev) => {
        const next = new Set(prev)
        let a = ''
        for (const part of dirParts) { a = a ? `${a}/${part}` : part; next.add(key(area, a)) }
        return next
      })
    } catch (f) { setError(message(f)) }
  }

  /** Breadcrumb / top-path entry point: leave the search view, reveal the
   *  path in the tree. */
  const revealFrom = (area: AreaName, path: string, isDir: boolean) => {
    setQuery('')
    void revealInTree(area, path, isDir)
  }

  const refreshRoot = async (area: AreaName) => {
    setError('')
    try {
      const page = await storageListDir(project.trim(), area, '')
      setAreas((prev) => ({ ...prev, [area]: page.entries }))
    } catch (f) { setError(message(f)) }
  }

  // ── Bulk selection ──
  const batchItems = Object.values(batch)
  const batchBytes = batchItems.reduce((sum, item) => sum + (item.dir ? 0 : item.bytes), 0)

  const toggleBatch = (item: BatchItem) => {
    setBatchNote('')
    setBatch((prev) => {
      const next = { ...prev }
      const k = key(item.area, item.path)
      if (next[k]) delete next[k]
      else next[k] = item
      return next
    })
  }

  const enterSelect = () => { setSelectMode(true); setBatch({}); setBatchNote('') }
  const exitSelect = () => { setSelectMode(false); setBatch({}); setBatchNote(''); setDeleteProgress(null) }

  /** After a bulk delete, reload exactly the touched listings (roots and
   *  distinct parents) instead of resetting the whole tree. */
  const reloadAfterDelete = async (items: BatchItem[]) => {
    const deleted = new Set(items.map((item) => key(item.area, item.path)))
    const rootAreas = new Set<AreaName>()
    const parents: { area: AreaName; path: string }[] = []
    for (const item of items) {
      const parent = parentOf(item.path)
      if (parent === '') rootAreas.add(item.area)
      else if (!deleted.has(key(item.area, parent))) parents.push({ area: item.area, path: parent })
    }
    const fetched = await Promise.all(parents.map(async (p) => ({ ...p, entries: (await storageListDir(project.trim(), p.area, p.path)).entries })))
    setChildren((prev) => {
      const next = { ...prev }
      for (const f of fetched) next[key(f.area, f.path)] = f.entries
      return next
    })
    if (rootAreas.size > 0) {
      const roots = await Promise.all([...rootAreas].map(async (a) => ({ area: a, entries: (await storageListDir(project.trim(), a, '')).entries })))
      setAreas((prev) => {
        const next = { ...prev }
        for (const r of roots) next[r.area] = r.entries
        return next
      })
    }
  }

  const deleteSelected = async () => {
    const items = batchItems
    if (items.length === 0) return
    const deleted = new Set(items.map((item) => key(item.area, item.path)))
    const ok = await confirmDialog({
      title: t('storage.bulk_delete_title', { count: String(items.length) }),
      body: t('storage.bulk_delete_body', { count: String(items.length), size: fmtBytes(batchBytes) }),
      danger: true,
    })
    if (!ok) return
    setBusy(true); setError(''); setBatchNote('')
    setDeleteProgress({ done: 0, total: items.length })
    let removed = 0
    let freed = 0
    let firstError = ''
    try {
      for (const item of items) {
        try {
          await storageDeleteFile(project.trim(), item.area, item.path)
          removed++
          if (!item.dir) freed += item.bytes
        } catch (f) { if (!firstError) firstError = message(f) }
        setDeleteProgress((p) => (p ? { ...p, done: p.done + 1 } : p))
      }
      try { await reloadAfterDelete(items) } catch (f) { if (!firstError) firstError = message(f) }
      if (selected) {
        const selectedKey = key(selected.area, selected.entry.path)
        if (deleted.has(selectedKey)) { setSelected(null); setPreview(null); setPreviewError('') }
      }
      setBatch({})
      setBatchNote(t('storage.bulk_deleted', { count: String(removed), size: fmtBytes(freed) }))
      setRefreshTick((n) => n + 1)
      if (firstError) setError(firstError)
    } finally {
      setDeleteProgress(null)
      setBusy(false)
    }
  }

  const downloadSelected = async () => {
    const items = batchItems.filter((item) => !item.dir)
    if (items.length === 0) return
    setBusy(true); setError('')
    try {
      for (const item of items) {
        try { await storageDownloadFile(project.trim(), item.area, item.path) }
        catch (f) { setError(message(f)); break }
      }
    } finally { setBusy(false) }
  }

  const copyPath = async () => {
    if (!selected) return
    try {
      await navigator.clipboard.writeText(`${selected.area}/${selected.entry.path}`)
      setCopied(true)
      if (copiedTimer.current !== null) window.clearTimeout(copiedTimer.current)
      copiedTimer.current = window.setTimeout(() => setCopied(false), 1500)
    } catch (f) { setError(message(f)) }
  }

  useEffect(() => () => { if (copiedTimer.current !== null) window.clearTimeout(copiedTimer.current) }, [])

  // ── Sweep dialog (dry-run plan → confirmed run → result) ──
  const runSweep = async (dryRun: boolean) => {
    const st = sweep
    if (!st) return
    const areasPicked = (['cache', 'workspace', 'scratch', 'artifacts', 'worktrees'] as SweepArea[]).filter((a) => st.areas[a])
    if (areasPicked.length === 0) { setSweep({ ...st, err: t('storage.sweep_need_area') }); return }
    const hours = AGE_HOURS[st.age]
    const body: StorageSweepBody = hours === undefined
      ? { dry_run: dryRun, areas: areasPicked }
      : { dry_run: dryRun, areas: areasPicked, older_than_hours: hours }
    setSweep({ ...st, busy: true, err: '' })
    try {
      const res = await storageSweep(project.trim(), body)
      setSweep((prev) => (prev ? {
        ...prev,
        busy: false,
        err: '',
        step: dryRun ? 'plan' : 'done',
        plan: dryRun ? res : prev.plan,
        result: dryRun ? prev.result : res,
      } : prev))
      if (!dryRun) void refreshAll()
    } catch (f) {
      setSweep((prev) => (prev ? { ...prev, busy: false, err: message(f) } : prev))
    }
  }

  // ── Policies dialog (GET on open, PUT on save) ──
  const openPolicies = async () => {
    setPolicies({ loading: true, form: null, busy: false, err: '' })
    try {
      const p: StoragePolicies = await storageGetPolicies()
      setPolicies({
        loading: false,
        form: {
          enabled: p.enabled,
          cache_ttl_hours: String(p.cache_ttl_hours),
          workspace_stale_hours: String(p.workspace_stale_hours),
          scratch_ttl_hours: String(p.scratch_ttl_hours ?? 72),
          workspace_artifact_ttl_hours: String(p.workspace_artifact_ttl_hours ?? 0),
          workspace_worktree_ttl_hours: String(p.workspace_worktree_ttl_hours ?? 0),
          docker_container_ttl_hours: String(p.docker_container_ttl_hours ?? 0),
          docker_build_cache_hours: String(p.docker_build_cache_hours ?? 0),
          quota_bytes: String(p.quota_bytes),
        },
        busy: false, err: '',
      })
    } catch (f) {
      setPolicies({ loading: false, form: null, busy: false, err: message(f) })
    }
  }

  const savePolicies = async () => {
    const st = policies
    if (!st?.form) return
    const cacheTtl = Number(st.form.cache_ttl_hours)
    const stale = Number(st.form.workspace_stale_hours)
    const scratchTtl = Number(st.form.scratch_ttl_hours)
    const artifactTtl = Number(st.form.workspace_artifact_ttl_hours)
    const worktreeTtl = Number(st.form.workspace_worktree_ttl_hours)
    const dockerContainers = Number(st.form.docker_container_ttl_hours)
    const dockerBuildCache = Number(st.form.docker_build_cache_hours)
    const quota = Number(st.form.quota_bytes)
    if (!Number.isInteger(cacheTtl) || cacheTtl < 0 || !Number.isInteger(stale) || stale < 0 || !Number.isInteger(scratchTtl) || scratchTtl < 0 || !Number.isInteger(artifactTtl) || artifactTtl < 0 || !Number.isInteger(worktreeTtl) || worktreeTtl < 0 || !Number.isInteger(dockerContainers) || dockerContainers < 0 || !Number.isInteger(dockerBuildCache) || dockerBuildCache < 0 || !Number.isInteger(quota) || quota < 0) {
      setPolicies({ ...st, err: t('storage.policies_invalid') })
      return
    }
    const body: StoragePolicies = { enabled: st.form.enabled, cache_ttl_hours: cacheTtl, workspace_stale_hours: stale, scratch_ttl_hours: scratchTtl, workspace_artifact_ttl_hours: artifactTtl, workspace_worktree_ttl_hours: worktreeTtl, docker_container_ttl_hours: dockerContainers, docker_build_cache_hours: dockerBuildCache, quota_bytes: quota }
    setPolicies({ ...st, busy: true, err: '' })
    try {
      await storagePutPolicies(body)
      setPolicies(null)
    } catch (f) {
      setPolicies((prev) => (prev ? { ...prev, busy: false, err: message(f) } : prev))
    }
  }

  // ── Docker store prune: same flow as the filesystem sweep. ──
  const runDockerPrune = async (dryRun: boolean) => {
    const st = dockerPruneState
    if (!st) return
    if (!st.containers && !st.buildCache) { setDockerPruneState({ ...st, err: t('storage.docker_need_target') }); return }
    const containerHours = Number(st.containerHours)
    const buildCacheHours = Number(st.buildCacheHours)
    if (!Number.isInteger(containerHours) || containerHours < 1 || !Number.isInteger(buildCacheHours) || buildCacheHours < 1) {
      setDockerPruneState({ ...st, err: t('storage.policies_invalid') })
      return
    }
    const body: DockerPruneBody = { dry_run: dryRun, containers: st.containers, build_cache: st.buildCache, container_ttl_hours: containerHours, build_cache_ttl_hours: buildCacheHours }
    setDockerPruneState({ ...st, busy: true, err: '' })
    try {
      const res = await dockerPrune(body)
      setDockerPruneState((prev) => (prev ? {
        ...prev,
        busy: false,
        err: '',
        step: dryRun ? 'plan' : 'done',
        plan: dryRun ? res : prev.plan,
        result: dryRun ? prev.result : res,
      } : prev))
      if (!dryRun) void refreshAll()
    } catch (f) {
      setDockerPruneState((prev) => (prev ? { ...prev, busy: false, err: message(f) } : prev))
    }
  }

  // ── Renderers ──
  const row = (area: AreaName, entry: StorageFileEntry, depth: number): ReactNode => {
    const k = key(area, entry.path)
    const open = expanded.has(k)
    const selectedHere = selected?.area === area && selected.entry.path === entry.path
    const batched = Boolean(batch[k])
    const item: BatchItem = { area, path: entry.path, name: entry.name, bytes: entry.bytes, dir: entry.dir }
    const activate = () => {
      if (selectMode) { toggleBatch(item); return }
      if (entry.dir) toggleDir(area, entry)
      else void openFile(area, entry)
    }
    return (
      <div key={k}>
        <div
          role="button" tabIndex={0}
          onClick={activate}
          onKeyDown={(e) => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); activate() } }}
          title={`${area}/${entry.path}${entry.mod_at ? ` · ${new Date(entry.mod_at).toLocaleString()}` : ''}`}
          style={{
            display: 'flex', alignItems: 'center', gap: '0.35rem', padding: '0.16rem 0.3rem', cursor: 'pointer', borderRadius: '4px',
            fontSize: '0.78rem', paddingLeft: `${0.3 + depth * 0.9}rem`,
            background: selectedHere || batched ? 'var(--tm-elevated)' : 'transparent',
          }}
        >
          {selectMode && (
            <input
              type="checkbox" checked={batched} aria-label={entry.name}
              onClick={(e) => e.stopPropagation()}
              onChange={() => toggleBatch(item)}
              style={{ flexShrink: 0, cursor: 'pointer' }}
            />
          )}
          <span
            className="chevron-hit"
            onClick={(e) => { if (entry.dir) { e.stopPropagation(); toggleDir(area, entry) } }}
          >
            {entry.dir && (loadingDir === k ? <span style={{ fontSize: '0.7rem' }}>…</span> : open ? <ChevronDown size={14} /> : <ChevronRight size={14} />)}
          </span>
          <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', flex: 1 }}>{entry.name}</span>
          <span style={{ color: 'var(--tm-text-3)', fontSize: '0.66rem', whiteSpace: 'nowrap', flexShrink: 0 }}>
            {entry.dir ? (entry.bytes > 0 ? fmtBytes(entry.bytes) : `${entry.entries ?? 0}`) : fmtBytes(entry.bytes)}
          </span>
        </div>
        {entry.dir && open && sortEntries(children[k] ?? [], treeSort).map((child) => row(area, child, depth + 1))}
      </div>
    )
  }

  const areaSection = (area: AreaName) => {
    const entries = areas[area]
    const label = areaLabel(area)
    return (
      <div style={{ marginBottom: '1rem' }}>
        <div style={{ display: 'flex', alignItems: 'center', gap: '0.4rem', marginBottom: '0.25rem' }}>
          <span style={{ fontSize: '0.7rem', textTransform: 'uppercase', letterSpacing: '0.05em', color: 'var(--tm-text-3)' }}>{label}</span>
          {area === 'workspace' && (areaStats?.wsBytes !== undefined || areaStats?.free !== undefined) && (
            <span
              title={areaStats?.wsTruncated ? t('storage.area_workspace_partial_hint') : undefined}
              style={{ marginLeft: 'auto', fontSize: '0.66rem', color: areaStats?.wsTruncated ? 'var(--tm-warning)' : 'var(--tm-text-3)', whiteSpace: 'nowrap', overflow: 'hidden', textOverflow: 'ellipsis' }}
            >
              {areaStats?.wsTruncated
                ? t('storage.area_workspace_stats_partial', {
                    size: areaStats?.wsBytes !== undefined ? fmtBytes(areaStats.wsBytes) : '—',
                    free: areaStats?.free !== undefined ? fmtBytes(areaStats.free) : '—',
                  })
                : t('storage.area_workspace_stats', {
                    size: areaStats?.wsBytes !== undefined ? fmtBytes(areaStats.wsBytes) : '—',
                    free: areaStats?.free !== undefined ? fmtBytes(areaStats.free) : '—',
                  })}
            </span>
          )}
          <button
            title={t('storage.files_upload')}
            onClick={() => startUpload(area, '')}
            style={{ background: 'none', border: 'none', color: 'var(--tm-text-3)', cursor: 'pointer', fontSize: '0.8rem', padding: '0 0.25rem', lineHeight: 1 }}
          >＋</button>
        </div>
        {entries === null ? (
          <div style={{ fontSize: '0.72rem', color: 'var(--tm-muted)', padding: '0.2rem 0' }}>…</div>
        ) : entries.length === 0 ? (
          <div style={{ fontSize: '0.72rem', color: 'var(--tm-muted)', padding: '0.2rem 0' }}>{t('storage.files_empty')}</div>
        ) : (
          sortEntries(entries, treeSort).map((entry) => row(area, entry, 0))
        )}
      </div>
    )
  }

  // ── Run scratch (from the overview snapshot): the disposable per-run trees
  // under <sandbox-root>/scratch/<project>/<run>/. Visually subordinate to the
  // persistent areas — one muted line with totals and a toggleable per-run
  // breakdown (run id, size, files, relative age).
  //
  // A zero here used to mean three different things and was always rendered as
  // «пусто»: the area really is empty, the walk ran out of budget, or the
  // directory could not be read. The latter two now say so — that is the whole
  // «в интерфейсе scratch всегда пусто» complaint, because the inventory walk
  // was starved by the workspace and reported a gigabyte-scale area as 0 B.
  const scratch = areaStats?.scratch
  const scratchNotCounted = Boolean(
    scratch && (scratch.truncated || (areaStats?.snapshotTruncated && scratch.bytes === 0 && scratch.runs.length === 0)),
  )
  const scratchSection = scratch && (
    <div style={{ marginTop: '1rem', opacity: 0.85 }}>
      <div style={{ display: 'flex', alignItems: 'center', gap: '0.35rem', marginBottom: '0.15rem' }}>
        <button
          type="button"
          onClick={() => setScratchOpen((open) => !open)}
          title={t('storage.scratch_runs_toggle')}
          style={{ background: 'none', border: 'none', padding: 0, font: 'inherit', cursor: 'pointer', color: 'var(--tm-text-3)', display: 'flex', alignItems: 'center', gap: '0.2rem' }}
        >
          {scratchOpen ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
          <span style={{ fontSize: '0.66rem', textTransform: 'uppercase', letterSpacing: '0.05em' }}>{t('storage.area_scratch')}</span>
        </button>
        <span style={{ marginLeft: 'auto', fontSize: '0.64rem', color: scratch.unreadable || scratchNotCounted ? 'var(--tm-warning)' : 'var(--tm-text-3)', whiteSpace: 'nowrap', overflow: 'hidden', textOverflow: 'ellipsis' }}>
          {scratch.unreadable
            ? t('storage.scratch_unreadable')
            : scratchNotCounted
              ? t('storage.scratch_not_counted')
              : t('storage.scratch_stats', {
                  size: fmtBytes(scratch.bytes),
                  files: scratch.files.toLocaleString(),
                  runs: scratch.runs.length.toLocaleString(),
                })}
        </span>
      </div>
      {scratchOpen && (scratch.unreadable ? (
        <div style={{ fontSize: '0.68rem', color: 'var(--tm-muted)', padding: '0.15rem 0.3rem' }}>{t('storage.scratch_runs_unreadable')}</div>
      ) : scratch.runs.length === 0 ? (
        <div style={{ fontSize: '0.68rem', color: 'var(--tm-muted)', padding: '0.15rem 0.3rem' }}>
          {scratchNotCounted ? t('storage.scratch_runs_not_counted') : t('storage.scratch_runs_empty')}
        </div>
      ) : (
        <>
          {scratchNotCounted && (
            <div style={{ fontSize: '0.66rem', color: 'var(--tm-warning)', padding: '0.15rem 0.3rem' }}>{t('storage.scratch_partial_note')}</div>
          )}
          {scratch.runs.map((run) => {
            const ageMs = Date.parse(run.mod_at ?? '')
            return (
              <div
                key={run.run}
                title={`${run.run}${run.mod_at ? ` · ${new Date(run.mod_at).toLocaleString()}` : ''}`}
                style={{ display: 'flex', alignItems: 'center', gap: '0.4rem', padding: '0.12rem 0.3rem 0.12rem 1.1rem', fontSize: '0.7rem', color: 'var(--tm-text-3)' }}
              >
                <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', flex: 1, minWidth: 0 }}>{run.run}</span>
                <span style={{ whiteSpace: 'nowrap', flexShrink: 0 }}>{fmtBytes(run.bytes)}</span>
                <span style={{ whiteSpace: 'nowrap', flexShrink: 0 }}>{t('storage.scratch_run_files', { n: run.files.toLocaleString() })}</span>
                <span style={{ whiteSpace: 'nowrap', flexShrink: 0 }}>
                  {Number.isFinite(ageMs) ? t('storage.scratch_run_ago', { age: formatDuration(Date.now() - ageMs, t) }) : ''}
                </span>
              </div>
            )
          })}
        </>
      ))}
    </div>
  )

  // ── Docker store (§3.5): the stores outside KERNEL_SANDBOX_ROOT — the
  // writable layers of finished sandbox containers and the build cache. On a
  // busy install this is most of the disk, while the .sandbox inventory above
  // sees only a slice of it. Same subordinate rendering as scratch. ──
  const dockerRowLabel = (type: string) =>
    type === 'Images' ? t('storage.docker_row_images')
    : type === 'Containers' ? t('storage.docker_row_containers')
    : type === 'Local Volumes' ? t('storage.docker_row_volumes')
    : type === 'Build Cache' ? t('storage.docker_row_build_cache')
    : type
  const dfRow = (type: string) => docker?.rows?.find((r) => r.type === type)
  const dockerImages = dfRow('Images')
  const dockerContainersRow = dfRow('Containers')
  const dockerBuildCacheRow = dfRow('Build Cache')
  const dockerStatsLine = docker?.available
    ? t('storage.docker_stats', {
        images: dockerImages ? fmtBytes(dockerImages.size_bytes) : '—',
        containers: dockerContainersRow ? fmtBytes(dockerContainersRow.size_bytes) : '—',
        build: dockerBuildCacheRow ? fmtBytes(dockerBuildCacheRow.size_bytes) : '—',
      })
    : docker
      ? t('storage.docker_unavailable')
      : ''
  const dockerSection = docker && (
    <div style={{ marginTop: '1rem', opacity: 0.85 }}>
      <div style={{ display: 'flex', alignItems: 'center', gap: '0.35rem', marginBottom: '0.15rem' }}>
        <button
          type="button"
          onClick={() => setDockerOpen((open) => !open)}
          title={t('storage.docker_toggle')}
          style={{ background: 'none', border: 'none', padding: 0, font: 'inherit', cursor: 'pointer', color: 'var(--tm-text-3)', display: 'flex', alignItems: 'center', gap: '0.2rem' }}
        >
          {dockerOpen ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
          <span style={{ fontSize: '0.66rem', textTransform: 'uppercase', letterSpacing: '0.05em' }}>{t('storage.docker_title')}</span>
        </button>
        <span style={{ marginLeft: 'auto', fontSize: '0.64rem', color: docker.available ? 'var(--tm-text-3)' : 'var(--tm-warning)', whiteSpace: 'nowrap', overflow: 'hidden', textOverflow: 'ellipsis' }}>
          {dockerStatsLine}
        </span>
      </div>
      {dockerOpen && (
        <div style={{ padding: '0.15rem 0.3rem 0.15rem 1.1rem' }}>
          {!docker.available && (
            <div style={{ fontSize: '0.68rem', color: 'var(--tm-muted)', padding: '0.1rem 0' }}>
              {docker.error ? `${t('storage.docker_unavailable')}: ${docker.error}` : t('storage.docker_unavailable')}
            </div>
          )}
          {docker.available && (
            <>
              {(docker.rows ?? []).map((r) => (
                <div key={r.type} style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', padding: '0.1rem 0', fontSize: '0.7rem', color: 'var(--tm-text-3)' }}>
                  <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', flex: 1, minWidth: 0 }}>{dockerRowLabel(r.type)}</span>
                  <span style={{ whiteSpace: 'nowrap', flexShrink: 0 }}>{fmtBytes(r.size_bytes)}</span>
                  <span style={{ whiteSpace: 'nowrap', flexShrink: 0, color: r.reclaimable_bytes > 0 ? 'var(--tm-warning)' : 'var(--tm-text-3)', minWidth: '7rem', textAlign: 'right' }}>
                    {r.reclaimable_bytes > 0 ? t('storage.docker_reclaimable', { size: fmtBytes(r.reclaimable_bytes) }) : ''}
                  </span>
                </div>
              ))}
              <div style={{ fontSize: '0.64rem', color: 'var(--tm-text-3)', textTransform: 'uppercase', letterSpacing: '0.05em', margin: '0.5rem 0 0.15rem' }}>{t('storage.docker_containers_title')}</div>
              {(docker.containers ?? []).length === 0 ? (
                <div style={{ fontSize: '0.68rem', color: 'var(--tm-muted)', padding: '0.1rem 0' }}>{t('storage.docker_containers_empty')}</div>
              ) : (
                (docker.containers ?? []).map((c) => {
                  const finishedMs = c.finished_at ? Date.parse(c.finished_at) : NaN
                  return (
                    <div
                      key={c.name}
                      title={`${c.name} · ${c.status}`}
                      style={{ display: 'flex', alignItems: 'center', gap: '0.4rem', padding: '0.1rem 0', fontSize: '0.7rem', color: 'var(--tm-text-3)' }}
                    >
                      <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', flex: 1, minWidth: 0 }}>{c.name}</span>
                      <span style={{ whiteSpace: 'nowrap', flexShrink: 0, color: c.state === 'running' ? 'var(--tm-success)' : undefined }}>{c.state}</span>
                      <span style={{ whiteSpace: 'nowrap', flexShrink: 0 }}>{fmtBytes(c.size_rw_bytes)}</span>
                      <span style={{ whiteSpace: 'nowrap', flexShrink: 0 }}>
                        {Number.isFinite(finishedMs)
                          ? t('storage.scratch_run_ago', { age: formatDuration(Date.now() - finishedMs, t) })
                          : ''}
                      </span>
                    </div>
                  )
                })
              )}
              <div style={{ marginTop: '0.5rem' }}>
                <Button size="sm" kind="ghost" renderIcon={TrashCan} disabled={busy} onClick={() => setDockerPruneState(initialDockerPrune())}>
                  {t('storage.docker_prune_open')}
                </Button>
              </div>
            </>
          )}
        </div>
      )}
    </div>
  )

  const searchRow = (hit: StorageSearchHit): ReactNode => {
    const k = key(hit.area, hit.path)
    const batched = Boolean(batch[k])
    const selectedHere = selected?.area === hit.area && selected.entry.path === hit.path
    const item: BatchItem = { area: hit.area, path: hit.path, name: hit.path.split('/').pop() ?? hit.path, bytes: hit.bytes, dir: hit.dir }
    const activate = () => {
      if (selectMode) { toggleBatch(item); return }
      void openFile(hit.area, entryFromHit(hit))
    }
    return (
      <div
        key={k}
        role="button" tabIndex={0}
        onClick={activate}
        onKeyDown={(e) => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); activate() } }}
        title={`${hit.area}/${hit.path}`}
        style={{
          display: 'flex', alignItems: 'center', gap: '0.4rem', padding: '0.18rem 0.3rem', cursor: 'pointer', borderRadius: '4px',
          fontSize: '0.78rem', background: selectedHere || batched ? 'var(--tm-elevated)' : 'transparent',
        }}
      >
        {selectMode && (
          <input
            type="checkbox" checked={batched} aria-label={hit.path}
            onClick={(e) => e.stopPropagation()}
            onChange={() => toggleBatch(item)}
            style={{ flexShrink: 0, cursor: 'pointer' }}
          />
        )}
        <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', flex: 1 }}>
          {highlightMatch(hit.path, searchQ.trim())}
        </span>
        <Tag type={hit.area === 'workspace' ? 'blue' : 'gray'} size="sm">{areaLabel(hit.area)}</Tag>
        <span style={{ color: 'var(--tm-text-3)', fontSize: '0.66rem', whiteSpace: 'nowrap', flexShrink: 0 }}>
          {hit.dir ? t('storage.files_dir') : fmtBytes(hit.bytes)}
        </span>
        <span style={{ color: 'var(--tm-text-3)', fontSize: '0.66rem', whiteSpace: 'nowrap', flexShrink: 0 }}>
          {hit.mod_at ? new Date(hit.mod_at).toLocaleDateString() : ''}
        </span>
      </div>
    )
  }

  const searchPane = (): ReactNode => {
    if (search.status === 'error') {
      return <div style={{ fontSize: '0.75rem', color: 'var(--tm-danger)' }}>{t('storage.search_failed', { error: search.error ?? '' })}</div>
    }
    if (search.status === 'ready' && search.res) {
      const { results, truncated, elapsed_ms } = search.res
      return (
        <>
          <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', flexWrap: 'wrap', marginBottom: '0.4rem' }}>
            <span style={{ fontSize: '0.7rem', color: 'var(--tm-text-3)' }}>
              {t('storage.search_count', { n: results.length.toLocaleString() })}
              {' · '}
              {t('storage.search_elapsed', { ms: String(elapsed_ms) })}
              {truncated ? ` · ${t('storage.search_truncated')}` : ''}
            </span>
            <span style={{ marginLeft: 'auto' }}>
              <Button size="sm" kind="ghost" onClick={() => setQuery('')}>{t('storage.search_back')}</Button>
            </span>
          </div>
          {results.length === 0 ? (
            <div style={{ fontSize: '0.75rem', color: 'var(--tm-muted)', padding: '0.2rem 0' }}>{t('storage.search_none')}</div>
          ) : (
            results.map((hit) => searchRow(hit))
          )}
        </>
      )
    }
    // idle (debounce still catching up) and loading share the "…" state.
    return <div style={{ fontSize: '0.75rem', color: 'var(--tm-muted)', padding: '0.2rem 0' }}>…</div>
  }

  // runFilesPane is the attribution counterpart of the search pane: every
  // file one run touched, click-to-preview like the search rows.
  const runFilesPane = (): ReactNode => {
    if (!runFiles) return null
    const header = (
      <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', marginBottom: '0.4rem' }}>
        <span style={{ fontSize: '0.72rem', color: 'var(--tm-text-2)', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
          {t('storage.run_files_title', { id: runFiles.run })}
        </span>
        <span style={{ marginLeft: 'auto' }}>
          <Button size="sm" kind="ghost" onClick={() => setRunFiles(null)}>{t('storage.search_back')}</Button>
        </span>
      </div>
    )
    if (runFiles.status === 'loading') {
      return <>{header}<div style={{ fontSize: '0.75rem', color: 'var(--tm-muted)', padding: '0.2rem 0' }}>…</div></>
    }
    if (runFiles.status === 'error') {
      return <>{header}<div style={{ fontSize: '0.75rem', color: 'var(--tm-danger)' }}>{t('storage.run_files_failed', { error: runFiles.error ?? '' })}</div></>
    }
    if (runFiles.files.length === 0) {
      return <>{header}<div style={{ fontSize: '0.75rem', color: 'var(--tm-muted)', padding: '0.2rem 0' }}>{t('storage.run_files_empty')}</div></>
    }
    return (
      <>
        {header}
        {runFiles.files.map((file) => {
          const k = key(file.area as AreaName, file.path)
          const batched = Boolean(batch[k])
          const item: BatchItem = { area: file.area as AreaName, path: file.path, name: file.path.split('/').pop() ?? file.path, bytes: 0, dir: false }
          const activate = () => {
            if (selectMode) { toggleBatch(item); return }
            void openFile(item.area, { name: item.name, path: file.path, dir: false, bytes: 0, mod_at: file.last_at })
          }
          return (
            <div
              key={k}
              role="button" tabIndex={0}
              onClick={activate}
              onKeyDown={(e) => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); activate() } }}
              title={`${file.area}/${file.path}`}
              style={{
                display: 'flex', alignItems: 'center', gap: '0.4rem', padding: '0.18rem 0.3rem', cursor: 'pointer', borderRadius: '4px',
                fontSize: '0.78rem', background: batched ? 'var(--tm-elevated)' : 'transparent',
              }}
            >
              {selectMode && (
                <input
                  type="checkbox" checked={batched} aria-label={file.path}
                  onClick={(e) => e.stopPropagation()}
                  onChange={() => toggleBatch(item)}
                  style={{ flexShrink: 0, cursor: 'pointer' }}
                />
              )}
              <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', flex: 1 }}>{file.path}</span>
              <Tag type={file.area === 'workspace' ? 'blue' : 'gray'} size="sm">
                {file.area === 'workspace' || file.area === 'cache' ? areaLabel(file.area as AreaName) : file.area}
              </Tag>
              <span style={{ color: 'var(--tm-text-3)', fontSize: '0.66rem', whiteSpace: 'nowrap', flexShrink: 0 }}>
                {t('storage.run_files_count', { n: String(file.changes) })}
              </span>
              <span style={{ color: 'var(--tm-text-3)', fontSize: '0.66rem', whiteSpace: 'nowrap', flexShrink: 0 }}>
                {file.last_at ? new Date(file.last_at).toLocaleDateString() : ''}
              </span>
            </div>
          )
        })}
      </>
    )
  }

  const breadcrumb = selected && (() => {
    const parts = selected.entry.path.split('/').filter(Boolean)
    const isDir = selected.entry.dir
    const dirs = isDir ? parts : parts.slice(0, -1)
    const current = parts[parts.length - 1] ?? ''
    return (
      <nav
        aria-label={t('storage.title')}
        style={{ display: 'flex', alignItems: 'center', gap: '0.25rem', flexWrap: 'wrap', fontSize: '0.72rem', color: 'var(--tm-text-3)', marginBottom: '0.5rem', overflowWrap: 'anywhere' }}
      >
        <button
          onClick={() => { setQuery(''); void refreshRoot(selected.area) }}
          style={{ background: 'none', border: 'none', padding: 0, font: 'inherit', color: 'var(--tm-text-2)', cursor: 'pointer' }}
        >{areaLabel(selected.area)}</button>
        {dirs.map((seg, i) => {
          const prefix = dirs.slice(0, i + 1).join('/')
          const isCurrent = i === dirs.length - 1 && isDir
          return (
            <Fragment key={prefix}>
              <span> / </span>
              <button
                onClick={() => revealFrom(selected.area, prefix, true)}
                style={{
                  background: 'none', border: 'none', padding: 0, font: 'inherit', cursor: 'pointer',
                  color: isCurrent ? 'var(--tm-text)' : 'var(--tm-text-2)',
                  fontWeight: isCurrent ? 600 : 400,
                }}
              >{seg}</button>
            </Fragment>
          )
        })}
        {!isDir && (
          <>
            <span> / </span>
            <span style={{ color: 'var(--tm-text)', fontWeight: 600 }}>{current}</span>
          </>
        )}
      </nav>
    )
  })()

  const selectBar = selectMode && (
    <div style={{ display: 'flex', alignItems: 'center', gap: '0.4rem', marginBottom: '0.4rem' }}>
      <span style={{ fontSize: '0.7rem', color: 'var(--tm-text)', whiteSpace: 'nowrap', overflow: 'hidden', textOverflow: 'ellipsis' }}>
        {t('storage.select_count', { n: String(batchItems.length) })} · {fmtBytes(batchBytes)}
      </span>
      {deleteProgress && (
        <span style={{ fontSize: '0.7rem', color: 'var(--tm-warning)', whiteSpace: 'nowrap' }}>
          {t('storage.bulk_progress', { done: String(deleteProgress.done), total: String(deleteProgress.total) })}
        </span>
      )}
      {batchNote && <span style={{ fontSize: '0.7rem', color: 'var(--tm-success)', whiteSpace: 'nowrap' }}>{batchNote}</span>}
      <span style={{ marginLeft: 'auto', display: 'flex', gap: '0.25rem', flexShrink: 0 }}>
        <Button
          size="sm" kind="danger--ghost" hasIconOnly renderIcon={TrashCan}
          iconDescription={t('storage.bulk_delete')} tooltipPosition="bottom"
          disabled={busy || deleteProgress !== null || batchItems.length === 0}
          onClick={() => void deleteSelected()}
        />
        <Button
          size="sm" kind="ghost" hasIconOnly renderIcon={Download}
          iconDescription={t('storage.bulk_download')} tooltipPosition="bottom"
          disabled={busy || batchItems.length === 0}
          onClick={() => void downloadSelected()}
        />
        <Button
          size="sm" kind="ghost" hasIconOnly renderIcon={Close}
          iconDescription={t('storage.select_exit')} tooltipPosition="bottom"
          disabled={busy} onClick={exitSelect}
        />
      </span>
    </div>
  )

  const sweepDialog = sweep && (
    <AppModal onClose={() => setSweep(null)} panelStyle={{ width: '540px' }}>
      <h2 style={dialogTitleStyle}>{t('storage.sweep_title')}</h2>
      {sweep.step === 'form' && (
        <div style={{ display: 'flex', flexDirection: 'column', gap: '0.7rem' }}>
          <div>
            <div style={fieldLabelStyle}>{t('storage.sweep_areas')}</div>
            <div style={{ display: 'flex', gap: '1.25rem', flexWrap: 'wrap' }}>
              <Checkbox
                id="storage-sweep-cache" labelText={t('storage.area_cache')}
                checked={sweep.areas.cache}
                onChange={(_, { checked }) => setSweep({ ...sweep, areas: { ...sweep.areas, cache: checked }, err: '' })}
              />
              <Checkbox
                id="storage-sweep-ws" labelText={t('storage.area_workspace')}
                checked={sweep.areas.workspace}
                onChange={(_, { checked }) => setSweep({ ...sweep, areas: { ...sweep.areas, workspace: checked }, err: '' })}
              />
              <Checkbox
                id="storage-sweep-scratch" labelText={t('storage.sweep_area_scratch')}
                checked={sweep.areas.scratch}
                onChange={(_, { checked }) => setSweep({ ...sweep, areas: { ...sweep.areas, scratch: checked }, err: '' })}
              />
              <Checkbox
                id="storage-sweep-artifacts" labelText={t('storage.sweep_area_artifacts')}
                checked={sweep.areas.artifacts}
                onChange={(_, { checked }) => setSweep({ ...sweep, areas: { ...sweep.areas, artifacts: checked }, err: '' })}
              />
              <Checkbox
                id="storage-sweep-worktrees" labelText={t('storage.sweep_area_worktrees')}
                checked={sweep.areas.worktrees}
                onChange={(_, { checked }) => setSweep({ ...sweep, areas: { ...sweep.areas, worktrees: checked }, err: '' })}
              />
            </div>
            {sweep.areas.artifacts && (
              <div style={{ fontSize: '0.68rem', color: 'var(--tm-text-3)', marginTop: '0.35rem' }}>{t('storage.sweep_area_artifacts_hint')}</div>
            )}
            {sweep.areas.worktrees && (
              <div style={{ fontSize: '0.68rem', color: 'var(--tm-text-3)', marginTop: '0.35rem' }}>{t('storage.sweep_area_worktrees_hint')}</div>
            )}
          </div>
          <div>
            <div style={fieldLabelStyle}>{t('storage.sweep_older')}</div>
            <div style={{ display: 'flex', gap: '0.4rem' }}>
              {(['7d', '30d', 'any'] as SweepAge[]).map((age) => (
                <Button
                  key={age} size="sm" kind={sweep.age === age ? 'primary' : 'tertiary'}
                  onClick={() => setSweep({ ...sweep, age, err: '' })}
                >
                  {age === '7d' ? t('storage.sweep_age_7d') : age === '30d' ? t('storage.sweep_age_30d') : t('storage.sweep_age_any')}
                </Button>
              ))}
            </div>
          </div>
          {sweep.err && <div style={{ fontSize: '0.75rem', color: 'var(--tm-danger)' }}>{sweep.err}</div>}
          <div className="form-actions" style={{ marginTop: 0 }}>
            <Button size="sm" kind="secondary" onClick={() => setSweep(null)}>{t('action.cancel')}</Button>
            <Button size="sm" kind="primary" disabled={sweep.busy} onClick={() => void runSweep(true)}>
              {sweep.busy ? '…' : t('storage.sweep_plan_btn')}
            </Button>
          </div>
        </div>
      )}
      {sweep.step === 'plan' && sweep.plan && (() => {
        const plan = sweep.plan!
        const planPaths = plan.plan ?? []
        const shown = Math.min(planPaths.length, SWEEP_PLAN_SHOWN)
        const total = Math.max(plan.removed, planPaths.length)
        return (
          <div style={{ display: 'flex', flexDirection: 'column', gap: '0.6rem' }}>
            <div style={fieldLabelStyle}>{t('storage.sweep_plan_title')}</div>
            {plan.truncated && (
              <div style={{ fontSize: '0.72rem', color: 'var(--tm-warning)' }}>{t('storage.sweep_truncated')}</div>
            )}
            {plan.removed === 0 ? (
              <div style={{ fontSize: '0.78rem', color: 'var(--tm-muted)' }}>{t('storage.sweep_nothing')}</div>
            ) : (
              <>
                <div style={{ fontSize: '0.8rem' }}>{t('storage.sweep_objects', { n: plan.removed.toLocaleString() })}</div>
                <div style={{ fontSize: '0.8rem' }}>{t('storage.sweep_freed', { size: fmtBytes(plan.freed_bytes) })}</div>
                <div style={{ maxHeight: '200px', overflowY: 'auto', border: '1px solid var(--tm-border)', borderRadius: '4px', padding: '0.4rem 0.5rem', fontSize: '0.72rem', background: 'var(--tm-surface)' }}>
                  {planPaths.slice(0, shown).map((p) => (
                    <div key={p.path} style={{ display: 'flex', justifyContent: 'space-between', gap: '0.6rem' }}>
                      <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{p.path}</span>
                      <span style={{ color: 'var(--tm-text-3)', flexShrink: 0 }}>{fmtBytes(p.bytes)}</span>
                    </div>
                  ))}
                </div>
                {total > shown && (
                  <div style={{ fontSize: '0.72rem', color: 'var(--tm-text-3)' }}>{t('storage.sweep_more', { n: (total - shown).toLocaleString() })}</div>
                )}
              </>
            )}
            {sweep.err && <div style={{ fontSize: '0.75rem', color: 'var(--tm-danger)' }}>{sweep.err}</div>}
            <div className="form-actions" style={{ marginTop: 0 }}>
              <Button size="sm" kind="secondary" disabled={sweep.busy} onClick={() => setSweep({ ...sweep, step: 'form', plan: null, err: '' })}>
                {t('storage.sweep_back')}
              </Button>
              <Button size="sm" kind="danger" disabled={sweep.busy || plan.removed === 0} onClick={() => void runSweep(false)}>
                {sweep.busy ? '…' : t('storage.sweep_apply')}
              </Button>
              <Button size="sm" kind="secondary" disabled={sweep.busy} onClick={() => setSweep(null)}>{t('action.close')}</Button>
            </div>
          </div>
        )
      })()}
      {sweep.step === 'done' && sweep.result && (() => {
        const r = sweep.result
        return (
          <div style={{ display: 'flex', flexDirection: 'column', gap: '0.5rem' }}>
            {r.async ? (
              <>
                <div style={{ fontSize: '0.8rem', color: 'var(--tm-success)' }}>{t('storage.sweep_async_title')}</div>
                <div style={{ fontSize: '0.8rem' }}>{t('storage.sweep_async_planned', { n: r.removed.toLocaleString(), size: fmtBytes(r.freed_bytes) })}</div>
                <div style={{ fontSize: '0.72rem', color: 'var(--tm-text-3)' }}>{t('storage.sweep_async_hint')}</div>
              </>
            ) : (
              <>
                <div style={{ fontSize: '0.8rem', color: 'var(--tm-success)' }}>{t('storage.sweep_done_title')}</div>
                <div style={{ fontSize: '0.8rem' }}>{t('storage.sweep_removed', { n: r.removed.toLocaleString() })}</div>
                <div style={{ fontSize: '0.8rem' }}>{t('storage.sweep_freed_actual', { size: fmtBytes(r.freed_bytes) })}</div>
              </>
            )}
            {r.truncated && (
              <div style={{ fontSize: '0.72rem', color: 'var(--tm-warning)' }}>{t('storage.sweep_truncated')}</div>
            )}
            <div className="form-actions" style={{ marginTop: 0 }}>
              <Button size="sm" kind="primary" onClick={() => setSweep(null)}>{t('action.close')}</Button>
            </div>
          </div>
        )
      })()}
    </AppModal>
  )

  const dockerPruneDialog = dockerPruneState && (
    <AppModal onClose={() => setDockerPruneState(null)} panelStyle={{ width: '540px' }}>
      <h2 style={dialogTitleStyle}>{t('storage.docker_prune_title')}</h2>
      {dockerPruneState.step === 'form' && (
        <div style={{ display: 'flex', flexDirection: 'column', gap: '0.7rem' }}>
          <div>
            <Checkbox
              id="docker-prune-containers" labelText={t('storage.docker_prune_containers')}
              checked={dockerPruneState.containers}
              onChange={(_, { checked }) => setDockerPruneState({ ...dockerPruneState, containers: checked, err: '' })}
            />
            {dockerPruneState.containers && (
              <div style={{ fontSize: '0.68rem', color: 'var(--tm-text-3)', marginTop: '0.25rem' }}>{t('storage.docker_prune_containers_hint')}</div>
            )}
          </div>
          <label style={{ display: 'flex', flexDirection: 'column', gap: '0.2rem', fontSize: '0.75rem', color: 'var(--tm-text-2)' }}>
            {t('storage.docker_ttl_hours')}
            <input
              id="docker-prune-container-hours"
              type="number" min={1} step={1} value={dockerPruneState.containerHours} style={inputStyle}
              disabled={!dockerPruneState.containers}
              onChange={(e) => setDockerPruneState({ ...dockerPruneState, containerHours: e.target.value, err: '' })}
            />
          </label>
          <div>
            <Checkbox
              id="docker-prune-buildcache" labelText={t('storage.docker_prune_build_cache')}
              checked={dockerPruneState.buildCache}
              onChange={(_, { checked }) => setDockerPruneState({ ...dockerPruneState, buildCache: checked, err: '' })}
            />
            {dockerPruneState.buildCache && (
              <div style={{ fontSize: '0.68rem', color: 'var(--tm-text-3)', marginTop: '0.25rem' }}>{t('storage.docker_prune_build_cache_hint')}</div>
            )}
          </div>
          <label style={{ display: 'flex', flexDirection: 'column', gap: '0.2rem', fontSize: '0.75rem', color: 'var(--tm-text-2)' }}>
            {t('storage.docker_ttl_hours')}
            <input
              id="docker-prune-buildcache-hours"
              type="number" min={1} step={1} value={dockerPruneState.buildCacheHours} style={inputStyle}
              disabled={!dockerPruneState.buildCache}
              onChange={(e) => setDockerPruneState({ ...dockerPruneState, buildCacheHours: e.target.value, err: '' })}
            />
          </label>
          {dockerPruneState.err && <div style={{ fontSize: '0.75rem', color: 'var(--tm-danger)' }}>{dockerPruneState.err}</div>}
          <div className="form-actions" style={{ marginTop: 0 }}>
            <Button size="sm" kind="secondary" onClick={() => setDockerPruneState(null)}>{t('action.cancel')}</Button>
            <Button size="sm" kind="primary" disabled={dockerPruneState.busy} onClick={() => void runDockerPrune(true)}>
              {dockerPruneState.busy ? '…' : t('storage.sweep_plan_btn')}
            </Button>
          </div>
        </div>
      )}
      {dockerPruneState.step === 'plan' && dockerPruneState.plan && (() => {
        const plan = dockerPruneState.plan
        const entries = plan.plan ?? []
        const shown = Math.min(entries.length, SWEEP_PLAN_SHOWN)
        return (
          <div style={{ display: 'flex', flexDirection: 'column', gap: '0.6rem' }}>
            <div style={fieldLabelStyle}>{t('storage.docker_prune_plan_title')}</div>
            {plan.removed === 0 ? (
              <div style={{ fontSize: '0.78rem', color: 'var(--tm-muted)' }}>{t('storage.sweep_nothing')}</div>
            ) : (
              <>
                <div style={{ fontSize: '0.8rem' }}>{t('storage.sweep_objects', { n: plan.removed.toLocaleString() })}</div>
                <div style={{ fontSize: '0.8rem' }}>{t('storage.sweep_freed', { size: fmtBytes(plan.freed_bytes) })}</div>
                <div style={{ maxHeight: '200px', overflowY: 'auto', border: '1px solid var(--tm-border)', borderRadius: '4px', padding: '0.4rem 0.5rem', fontSize: '0.72rem', background: 'var(--tm-surface)' }}>
                  {entries.slice(0, shown).map((e) => (
                    <div key={`${e.kind}:${e.name}`} style={{ display: 'flex', justifyContent: 'space-between', gap: '0.6rem' }}>
                      <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{e.name}</span>
                      <span style={{ color: 'var(--tm-text-3)', flexShrink: 0 }}>{fmtBytes(e.bytes)}</span>
                    </div>
                  ))}
                </div>
                {entries.length > shown && (
                  <div style={{ fontSize: '0.72rem', color: 'var(--tm-text-3)' }}>{t('storage.sweep_more', { n: (entries.length - shown).toLocaleString() })}</div>
                )}
                {(dockerPruneState.plan.plan ?? []).some((e) => e.kind === 'build_cache') && (
                  <div style={{ fontSize: '0.72rem', color: 'var(--tm-text-3)' }}>{t('storage.docker_prune_estimate')}</div>
                )}
              </>
            )}
            {dockerPruneState.err && <div style={{ fontSize: '0.75rem', color: 'var(--tm-danger)' }}>{dockerPruneState.err}</div>}
            <div className="form-actions" style={{ marginTop: 0 }}>
              <Button size="sm" kind="secondary" disabled={dockerPruneState.busy} onClick={() => setDockerPruneState({ ...dockerPruneState, step: 'form', plan: null, err: '' })}>
                {t('storage.sweep_back')}
              </Button>
              <Button size="sm" kind="danger" disabled={dockerPruneState.busy || plan.removed === 0} onClick={() => void runDockerPrune(false)}>
                {dockerPruneState.busy ? '…' : t('storage.sweep_apply')}
              </Button>
              <Button size="sm" kind="secondary" disabled={dockerPruneState.busy} onClick={() => setDockerPruneState(null)}>{t('action.close')}</Button>
            </div>
          </div>
        )
      })()}
      {dockerPruneState.step === 'done' && dockerPruneState.result && (() => {
        const r = dockerPruneState.result
        return (
          <div style={{ display: 'flex', flexDirection: 'column', gap: '0.5rem' }}>
            {r.async ? (
              <>
                <div style={{ fontSize: '0.8rem', color: 'var(--tm-success)' }}>{t('storage.docker_prune_async_title')}</div>
                <div style={{ fontSize: '0.8rem' }}>{t('storage.sweep_async_planned', { n: r.removed.toLocaleString(), size: fmtBytes(r.freed_bytes) })}</div>
                <div style={{ fontSize: '0.72rem', color: 'var(--tm-text-3)' }}>{t('storage.docker_prune_async_hint')}</div>
              </>
            ) : (
              <>
                <div style={{ fontSize: '0.8rem', color: 'var(--tm-success)' }}>{t('storage.docker_prune_done_title')}</div>
                <div style={{ fontSize: '0.8rem' }}>{t('storage.sweep_removed', { n: r.removed.toLocaleString() })}</div>
                <div style={{ fontSize: '0.8rem' }}>{t('storage.sweep_freed_actual', { size: fmtBytes(r.freed_bytes) })}</div>
              </>
            )}
            <div className="form-actions" style={{ marginTop: 0 }}>
              <Button size="sm" kind="primary" onClick={() => setDockerPruneState(null)}>{t('action.close')}</Button>
            </div>
          </div>
        )
      })()}
    </AppModal>
  )

  const policiesDialog = policies && (
    <AppModal onClose={() => setPolicies(null)} panelStyle={{ width: '460px' }}>
      <h2 style={dialogTitleStyle}>{t('storage.policies_title')}</h2>
      {policies.loading ? (
        <div style={{ fontSize: '0.78rem', color: 'var(--tm-muted)' }}>…</div>
      ) : !policies.form ? (
        <div style={{ display: 'flex', flexDirection: 'column', gap: '0.6rem' }}>
          <div style={{ fontSize: '0.78rem', color: 'var(--tm-danger)' }}>{policies.err || t('storage.overview_unavailable')}</div>
          <div className="form-actions" style={{ marginTop: 0 }}>
            <Button size="sm" kind="secondary" onClick={() => setPolicies(null)}>{t('action.close')}</Button>
            <Button size="sm" kind="primary" onClick={() => void openPolicies()}>{t('action.retry')}</Button>
          </div>
        </div>
      ) : (() => {
        const form = policies.form!
        const quotaPreview = Number(form.quota_bytes)
        return (
          <div style={{ display: 'flex', flexDirection: 'column', gap: '0.7rem' }}>
            <Checkbox
              id="storage-policies-enabled" labelText={t('storage.policies_enabled')}
              checked={form.enabled}
              onChange={(_, { checked }) => setPolicies({ ...policies, form: { ...form, enabled: checked }, err: '' })}
            />
            <label style={{ display: 'flex', flexDirection: 'column', gap: '0.2rem', fontSize: '0.75rem', color: 'var(--tm-text-2)' }}>
              {t('storage.policies_cache_ttl')}
              <input
                type="number" min={0} step={1} value={form.cache_ttl_hours} style={inputStyle}
                onChange={(e) => setPolicies({ ...policies, form: { ...form, cache_ttl_hours: e.target.value }, err: '' })}
              />
            </label>
            <label style={{ display: 'flex', flexDirection: 'column', gap: '0.2rem', fontSize: '0.75rem', color: 'var(--tm-text-2)' }}>
              {t('storage.policies_stale')}
              <input
                type="number" min={0} step={1} value={form.workspace_stale_hours} style={inputStyle}
                onChange={(e) => setPolicies({ ...policies, form: { ...form, workspace_stale_hours: e.target.value }, err: '' })}
              />
            </label>
            <label style={{ display: 'flex', flexDirection: 'column', gap: '0.2rem', fontSize: '0.75rem', color: 'var(--tm-text-2)' }}>
              {t('storage.policies_scratch_ttl')}
              <input
                type="number" min={0} step={1} value={form.scratch_ttl_hours} style={inputStyle}
                onChange={(e) => setPolicies({ ...policies, form: { ...form, scratch_ttl_hours: e.target.value }, err: '' })}
              />
              <span style={{ fontSize: '0.68rem', color: 'var(--tm-text-3)' }}>{t('storage.policies_scratch_ttl_hint')}</span>
            </label>
            <label style={{ display: 'flex', flexDirection: 'column', gap: '0.2rem', fontSize: '0.75rem', color: 'var(--tm-text-2)' }}>
              {t('storage.policies_artifact_ttl')}
              <input
                type="number" min={0} step={1} value={form.workspace_artifact_ttl_hours} style={inputStyle}
                onChange={(e) => setPolicies({ ...policies, form: { ...form, workspace_artifact_ttl_hours: e.target.value }, err: '' })}
              />
              <span style={{ fontSize: '0.68rem', color: 'var(--tm-text-3)' }}>{t('storage.policies_artifact_ttl_hint')}</span>
            </label>
            <label style={{ display: 'flex', flexDirection: 'column', gap: '0.2rem', fontSize: '0.75rem', color: 'var(--tm-text-2)' }}>
              {t('storage.policies_worktree_ttl')}
              <input
                type="number" min={0} step={1} value={form.workspace_worktree_ttl_hours} style={inputStyle}
                onChange={(e) => setPolicies({ ...policies, form: { ...form, workspace_worktree_ttl_hours: e.target.value }, err: '' })}
              />
              <span style={{ fontSize: '0.68rem', color: 'var(--tm-text-3)' }}>{t('storage.policies_worktree_ttl_hint')}</span>
            </label>
            <label style={{ display: 'flex', flexDirection: 'column', gap: '0.2rem', fontSize: '0.75rem', color: 'var(--tm-text-2)' }}>
              {t('storage.policies_docker_containers')}
              <input
                type="number" min={0} step={1} value={form.docker_container_ttl_hours} style={inputStyle}
                onChange={(e) => setPolicies({ ...policies, form: { ...form, docker_container_ttl_hours: e.target.value }, err: '' })}
              />
              <span style={{ fontSize: '0.68rem', color: 'var(--tm-text-3)' }}>{t('storage.policies_docker_containers_hint')}</span>
            </label>
            <label style={{ display: 'flex', flexDirection: 'column', gap: '0.2rem', fontSize: '0.75rem', color: 'var(--tm-text-2)' }}>
              {t('storage.policies_docker_build_cache')}
              <input
                type="number" min={0} step={1} value={form.docker_build_cache_hours} style={inputStyle}
                onChange={(e) => setPolicies({ ...policies, form: { ...form, docker_build_cache_hours: e.target.value }, err: '' })}
              />
              <span style={{ fontSize: '0.68rem', color: 'var(--tm-text-3)' }}>{t('storage.policies_docker_build_cache_hint')}</span>
            </label>
            <label style={{ display: 'flex', flexDirection: 'column', gap: '0.2rem', fontSize: '0.75rem', color: 'var(--tm-text-2)' }}>
              {t('storage.policies_quota')}
              <input
                type="number" min={0} step={1} value={form.quota_bytes} style={inputStyle}
                onChange={(e) => setPolicies({ ...policies, form: { ...form, quota_bytes: e.target.value }, err: '' })}
              />
              <span style={{ fontSize: '0.68rem', color: 'var(--tm-text-3)' }}>
                {Number.isFinite(quotaPreview) && quotaPreview >= 0 ? fmtBytes(quotaPreview) : '—'}
              </span>
            </label>
            {policies.err && <div style={{ fontSize: '0.75rem', color: 'var(--tm-danger)' }}>{policies.err}</div>}
            <div className="form-actions" style={{ marginTop: 0 }}>
              <Button size="sm" kind="secondary" onClick={() => setPolicies(null)}>{t('action.cancel')}</Button>
              <Button size="sm" kind="primary" disabled={policies.busy} onClick={() => void savePolicies()}>
                {policies.busy ? t('action.saving') : t('action.save')}
              </Button>
            </div>
          </div>
        )
      })()}
    </AppModal>
  )

  if (!project.trim()) return <ProjectRequired what={t('storage.title')} />

  return (
    <div data-learn="page.storage" style={{ padding: '1rem', height: 'calc(100vh - 3rem)', display: 'flex', flexDirection: 'column', boxSizing: 'border-box' }}>
      {confirmDialogNode}
      {sweepDialog}
      {dockerPruneDialog}
      {policiesDialog}
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '0.75rem', flexShrink: 0, gap: '0.5rem', flexWrap: 'wrap' }}>
        <div>
          <Heading style={{ fontSize: '1.1rem' }}>{t('storage.title')}</Heading>
          <p style={{ color: 'var(--tm-text-3)', fontSize: '0.8rem', marginTop: '0.25rem' }}>{t('storage.subtitle')}</p>
        </div>
        <div style={{ display: 'flex', gap: '0.3rem', flexShrink: 0, flexWrap: 'wrap' }}>
          <Button size="sm" kind="ghost" renderIcon={Renew} disabled={loadingDir !== null || busy} onClick={() => void refreshAll()}>
            {t('common.refresh')}
          </Button>
          <Button size="sm" kind="ghost" renderIcon={TrashCan} disabled={busy} onClick={() => setSweep(initialSweep())}>
            {t('storage.sweep_open')}
          </Button>
          <Button
            size="sm" kind="ghost" hasIconOnly renderIcon={Settings}
            iconDescription={t('storage.policies_open')} disabled={busy}
            onClick={() => void openPolicies()}
          />
        </div>
      </div>
      <input ref={uploadInput} type="file" multiple hidden onChange={(e) => void onUploadPicked(e)} />
      <input ref={archiveInput} type="file" accept=".tar.gz,.tgz,.tar" hidden onChange={(e) => void onArchivePicked(e)} />
      {error && <InlineNotification kind="error" lowContrast title={t('action.error')} subtitle={error} onCloseButtonClick={() => setError('')} style={{ marginBottom: '0.75rem' }} />}
      {archiveNote && <InlineNotification kind="success" lowContrast title={archiveNote} onCloseButtonClick={() => setArchiveNote('')} style={{ marginBottom: '0.75rem' }} />}
      <div style={{ display: 'grid', gridTemplateColumns: 'minmax(280px, 380px) 1fr', gap: '1rem', flex: 1, minHeight: 0 }}>
        {/* Left: search input + «select» toggle, then results or the lazy tree */}
        <div style={{ border: '1px solid var(--tm-border)', borderRadius: '6px', padding: '0.6rem 0.75rem', overflowY: 'auto', minHeight: 0 }}>
          <div style={{ display: 'flex', alignItems: 'center', gap: '0.4rem', marginBottom: '0.4rem' }}>
            <Button
              size="sm" kind={selectMode ? 'secondary' : 'ghost'} hasIconOnly
              renderIcon={CheckboxIcon}
              iconDescription={selectMode ? t('storage.select_exit') : t('storage.select_mode')}
              tooltipPosition="bottom"
              style={{ flexShrink: 0 }}
              onClick={() => (selectMode ? exitSelect() : enterSelect())}
            />
            <div style={{ minWidth: 0, flex: 1 }}>
              <input
                className="toolbar-search"
                type="search"
                style={{ width: '100%' }}
                placeholder={t('storage.search_placeholder')}
                aria-label={t('storage.search_placeholder')}
                value={query}
                onChange={(e: ChangeEvent<HTMLInputElement>) => setQuery(e.target.value)}
              />
            </div>
            {!runFiles && !searchMode && (
              <span style={{ display: 'flex', alignItems: 'center', gap: '0.3rem', flexShrink: 0 }}>
                <ArrowsVertical size={14} aria-label={t('storage.sort_label')} style={{ color: 'var(--tm-text-3)', flexShrink: 0 }} />
                <select
                  aria-label={t('storage.sort_label')}
                  value={treeSort}
                  onChange={(e) => setTreeSort(e.target.value as TreeSort)}
                  style={{ ...inputStyle, width: 'auto', padding: '0.15rem 0.3rem', fontSize: '0.72rem' }}
                >
                  <option value="name">{t('storage.sort_name')}</option>
                  <option value="size">{t('storage.sort_size')}</option>
                  <option value="date">{t('storage.sort_date')}</option>
                </select>
              </span>
            )}
          </div>
          {selectBar}
          {runFiles ? runFilesPane() : searchMode ? searchPane() : (
            <>
              {areaSection('workspace')}
              {areaSection('cache')}
              {scratchSection}
              {dockerSection}
            </>
          )}
        </div>
        {/* Right: details / preview */}
        <div style={{ border: '1px solid var(--tm-border)', borderRadius: '6px', padding: '0.6rem 0.75rem', overflowY: 'auto', minHeight: 0 }}>
          {!selected ? (
            <div style={{ color: 'var(--tm-muted)', fontSize: '0.78rem', padding: '1rem 0' }}>{t('storage.files_pick')}</div>
          ) : (
            <>
              {breadcrumb}
              <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', flexWrap: 'wrap', marginBottom: '0.5rem' }}>
                <strong style={{ fontSize: '0.85rem', overflowWrap: 'anywhere' }}>{selected.entry.name}</strong>
                {selected.entry.dir
                  ? <Tag type="blue" size="sm">{t('storage.files_dir')}</Tag>
                  : <Tag type="gray" size="sm">{fmtBytes(selected.entry.bytes)}</Tag>}
                {selected.entry.mod_at && <span style={{ color: 'var(--tm-text-3)', fontSize: '0.7rem' }}>{new Date(selected.entry.mod_at).toLocaleString()}</span>}
                <span style={{ marginLeft: 'auto', display: 'flex', gap: '0.4rem', flexShrink: 0 }}>
                  <Button size="sm" kind="ghost" hasIconOnly renderIcon={Upload} iconDescription={selected.entry.dir ? t('storage.files_archive_upload') : t('storage.files_upload')} aria-label={selected.entry.dir ? t('storage.files_archive_upload') : t('storage.files_upload')} tooltipPosition="bottom" onClick={() => { if (selected.entry.dir) startArchiveUpload(selected.area, selected.entry.path); else startUpload(selected.area, selected.entry.dir ? selected.entry.path : parentOf(selected.entry.path)) }} />
                  <Button size="sm" kind="ghost" hasIconOnly renderIcon={selected.entry.dir ? Archive : Download} iconDescription={selected.entry.dir ? t('storage.files_archive_download') : t('storage.files_download')} aria-label={selected.entry.dir ? t('storage.files_archive_download') : t('storage.files_download')} tooltipPosition="bottom" disabled={busy} onClick={() => { if (selected.entry.dir) void downloadArchive(selected.area, selected.entry); else void download(selected.area, selected.entry) }} />
                  <Button size="sm" kind="ghost" hasIconOnly renderIcon={Copy} iconDescription={copied ? t('storage.copied') : t('storage.copy_path')} tooltipPosition="bottom" disabled={busy} onClick={() => void copyPath()} />
                  <Button size="sm" kind="danger--ghost" hasIconOnly renderIcon={TrashCan} iconDescription={t('action.delete')} tooltipPosition="bottom" disabled={busy} onClick={() => void remove(selected.area, selected.entry)} />
                </span>
              </div>
              {!selected.entry.dir && history.status === 'ready' && history.changes.length > 0 && (
                <div style={{ marginBottom: '0.6rem' }}>
                  {history.changes.map((change, i) => (
                    <div
                      key={`${change.occurred_at}-${i}`}
                      style={{
                        display: 'flex', alignItems: 'center', gap: '0.5rem', fontSize: '0.72rem', padding: '0.15rem 0', minWidth: 0,
                        borderBottom: i < history.changes.length - 1 ? '1px solid var(--tm-border)' : 'none',
                      }}
                    >
                      <span style={{ color: 'var(--tm-text-3)', whiteSpace: 'nowrap' }}>{new Date(change.occurred_at).toLocaleString()}</span>
                      <Tag type={opTagType(change.op)} size="sm">
                        {change.op === 'write' || change.op === 'edit' || change.op === 'upload' || change.op === 'delete'
                          ? t(`storage.op_${change.op}`) : change.op}
                      </Tag>
                      {change.bytes > 0 && <span style={{ color: 'var(--tm-text-3)', whiteSpace: 'nowrap' }}>{fmtBytes(change.bytes)}</span>}
                      {change.run && (
                        <button
                          type="button"
                          onClick={() => void openRunFiles(change.run)}
                          title={t('storage.history_run_hint', { run: change.run })}
                          style={{
                            marginLeft: 'auto', background: 'none', border: 'none', padding: 0, font: 'inherit',
                            color: 'var(--tm-chart-3)', cursor: 'pointer', fontSize: '0.72rem',
                            overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', maxWidth: '9rem', flexShrink: 1,
                          }}
                        >{t('storage.history_run', { id: change.run.slice(-8) })}</button>
                      )}
                    </div>
                  ))}
                </div>
              )}
              {selected.entry.dir ? (
                <div style={{ color: 'var(--tm-muted)', fontSize: '0.78rem' }}>
                  {children[key(selected.area, selected.entry.path)]?.length ?? selected.entry.entries ?? 0} {t('storage.files_items')} — {t('storage.files_expand')}
                </div>
              ) : previewError ? (
                <div style={{ color: 'var(--tm-muted)', fontSize: '0.78rem' }}>{previewError}</div>
              ) : !preview ? (
                <div style={{ color: 'var(--tm-muted)', fontSize: '0.78rem' }}>…</div>
              ) : preview.kind === 'image' ? (
                <img src={preview.content} alt={selected.entry.name} style={{ maxWidth: '100%', borderRadius: '4px', border: '1px solid var(--tm-border)' }} />
              ) : preview.kind === 'markdown' ? (
                <div style={{ border: '1px solid var(--tm-border)', borderRadius: '4px', padding: '0.75rem', background: 'var(--tm-surface)' }}>
                  <Markdown content={preview.content} />
                </div>
              ) : (
                <pre
                  className="code-preview hljs"
                  style={{ margin: 0, padding: '0.5rem', background: 'var(--tm-surface)', border: '1px solid var(--tm-border)', borderRadius: '4px', fontSize: '0.72rem', lineHeight: 1.45, whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}
                  dangerouslySetInnerHTML={{ __html: preview.html ?? '' }}
                />
              )}
            </>
          )}
        </div>
      </div>
    </div>
  )
}

function parentOf(path: string): string {
  return path.includes('/') ? path.slice(0, path.lastIndexOf('/')) : ''
}
