import { useCallback, useEffect, useMemo, useRef, useState, type CSSProperties, type KeyboardEvent, type RefObject } from 'react'
import { workspaceApi } from './workspaceApi'
import { observationApi, type ObservationEvent } from './observationApi'
import { storageListDir } from './kernelApi'
import { cacheGet, cacheSet } from './tabCache'
import { useT } from './i18n'
import {
  buildMentionRows,
  insertMentionText,
  mentionInsertText,
  mentionTokenAt,
  mentionTokenKey,
  mergeMentionOptions,
  type MentionOption,
  type MentionRow,
  type MentionToken,
} from './mentions'

/** Cap per source: the menu is a recall aid, not a registry browser — the
 *  kernel resolves any id regardless of whether the menu knew it. */
const OPTIONS_PER_SOURCE = 200

const clip = (text: string, n = 120) => (text.length > n ? text.slice(0, n - 1) + '…' : text)

// Saga lifecycle events feed the live-registry fold below. The journal pages
// from the oldest event, so cursors are followed like the kernel's
// fetchSagaEvents (kernel/agent/sagatools.go); the cap only bounds a
// pathological stream — it cannot stall the menu forever.
const SAGA_EVENT_CAP = 5000

async function sagaLifecycleEvents(project: string): Promise<ObservationEvent[]> {
  const collected: ObservationEvent[] = []
  let cursor: string | undefined
  do {
    const page = await observationApi.events(project, cursor, undefined, undefined, {
      types: ['saga.registered', 'saga.renamed', 'saga.merged', 'saga.deleted'], limit: 500,
    })
    collected.push(...(page.events ?? []))
    cursor = page.next_cursor
  } while (cursor && collected.length < SAGA_EVENT_CAP)
  return collected
}

// Sagas: the LIVE registry only (docs/sagas.md §8). A merged-into-another saga
// is a retraction (its rows are redirect rows the UI keeps out of every list),
// and a deleted one is a tombstone — the kernel resolves only live sagas, so
// the picker offering them would insert dead references. The fold mirrors the
// kernel's own (liveSagas): compared by event timestamps, because journal
// pages are not globally chronological; a re-registration after a delete or a
// merge revives the saga. Source stays the bounded journal query — not the
// project cost rollup, which rescans the whole project.
export async function loadSagaOptions(project: string): Promise<MentionOption[]> {
  const titles = new Map<string, { title: string; at: number }>()
  const registeredAt = new Map<string, number>()
  const retractedAt = new Map<string, number>()
  const stamp = (event: ObservationEvent) => Date.parse(event.occurred_at) || 0
  for (const event of await sagaLifecycleEvents(project)) {
    const sagaID = typeof event.data?.saga_id === 'string' ? event.data.saga_id : ''
    if (!sagaID) continue
    const at = stamp(event)
    if (event.type === 'saga.registered' || event.type === 'saga.renamed') {
      registeredAt.set(sagaID, Math.max(registeredAt.get(sagaID) ?? 0, event.type === 'saga.registered' ? at : 0))
      const title = typeof event.data?.title === 'string' ? event.data.title : ''
      const prev = titles.get(sagaID)
      if (title && (!prev || at > prev.at)) titles.set(sagaID, { title, at })
      continue
    }
    if (event.type === 'saga.deleted') {
      retractedAt.set(sagaID, Math.max(retractedAt.get(sagaID) ?? 0, at))
      continue
    }
    // saga.merged: data.saga_id is the TARGET, the retired sagas ride in
    // source_saga_ids — exactly what the kernel's sagaEvent fold reads.
    const sources = Array.isArray(event.data?.source_saga_ids) ? event.data.source_saga_ids : []
    for (const source of sources) {
      if (typeof source === 'string' && source) retractedAt.set(source, Math.max(retractedAt.get(source) ?? 0, at))
    }
  }
  const options: MentionOption[] = []
  for (const [sagaID, registered] of registeredAt) {
    const retracted = retractedAt.get(sagaID) ?? 0
    if (retracted && registered <= retracted) continue // deleted or merged away after the last registration
    options.push({ kind: 'saga', id: sagaID, title: titles.get(sagaID)?.title || sagaID })
  }
  return options
}

/** Workspace folders for the `@folder:` kind (docs/chat-mentions.md): the
 *  directories of the project workspace root — the recall aid for «работай в
 *  папке X». The menu is not a path browser: nested paths are typed by hand,
 *  and the kernel resolves any path regardless of whether the menu knew it. */
export async function loadFolderOptions(project: string): Promise<MentionOption[]> {
  try {
    const page = await storageListDir(project, 'workspace', '')
    return (page.entries ?? [])
      .filter((entry) => entry.dir)
      .map((entry) => ({
        kind: 'folder' as const,
        id: entry.path.replace(/^\/workspace\//, '').replace(/^\//, '') || entry.name,
        title: entry.name,
        detail: entry.entries !== undefined ? `${entry.entries}` : undefined,
      }))
  } catch {
    // Storage needs KERNEL_SANDBOX_ROOT and reader access — a failure simply
    // leaves the menu without folder suggestions; typed paths still resolve.
    return []
  }
}

/** Lazy, streaming registry load: every source emits its batch the moment it
 *  lands, so the menu never waits for the slowest one — a slow source simply
 *  shows up later. All sources are metadata-only and bounded (docs/chat-
 *  mentions.md): tasks take brief rows (prompts carry whole chat transcripts),
 *  sagas take the live slice of the bounded saga lifecycle query. Returns the
 *  union of all batches so the caller can stamp the session cache. */
async function loadMentionOptions(project: string, onBatch: (options: MentionOption[]) => void): Promise<MentionOption[]> {
  const fetched: MentionOption[] = []
  const emit = (options: MentionOption[]) => {
    if (!options.length) return
    fetched.push(...options)
    onBatch(options)
  }
  await Promise.allSettled([
    workspaceApi.listArtifacts({ limit: OPTIONS_PER_SOURCE }).then((page) => emit((page.artifacts ?? []).map((a) => ({
      kind: 'artifact' as const, id: a.id, title: a.title || a.id, detail: a.status,
    })))),
    workspaceApi.listSkills().then((page) => emit((page.skills ?? []).map((s) => ({
      kind: 'skill' as const, id: s.id, title: s.name || s.id, detail: s.enabled === false ? 'disabled' : undefined,
    })))),
    workspaceApi.listTeams().then((page) => emit((page.teams ?? []).map((tm) => ({
      kind: 'team' as const, id: tm.id, title: tm.name || tm.id, detail: tm.enabled === false ? 'disabled' : undefined,
    })))),
    workspaceApi.listAllAgents().then((page) => emit((page.agents ?? []).map((a) => ({
      kind: 'agent' as const, id: a.id, title: a.name || a.id, detail: a.enabled === false ? 'disabled' : undefined,
    })))),
    workspaceApi.listTasks(project, true).then((page) => emit((page.tasks ?? []).map((task) => ({
      kind: 'task' as const, id: task.id, title: task.title || task.id,
    })))),
    loadSagaOptions(project).then(emit),
    loadFolderOptions(project).then(emit),
    observationApi.knowledge(project, undefined, undefined, { limit: OPTIONS_PER_SOURCE }).then((page) => emit((page.knowledge ?? []).map((k) => ({
      kind: 'knowledge' as const, id: k.id, title: clip(k.proposition || k.id), detail: k.state,
    })))),
  ])
  return fetched
}

const mentionCacheKey = (project: string) => `mention-registry:${project}`

/** Session-cached registry load (the tabCache pattern — pages remount on every
 *  tab switch and each registry fetch takes seconds): the cached registry
 *  paints instantly, the network refresh streams in as merged batches (the
 *  fresh row wins over the cached one) and the merged result stamps the cache.
 *  A source that fails the refresh keeps its cached rows — the refresh only
 *  updates what it actually fetched. Display state, not a source of truth. */
export function loadMentionRegistry(project: string, onBatch: (options: MentionOption[]) => void): Promise<void> {
  const cached = cacheGet<MentionOption[]>(mentionCacheKey(project)) ?? []
  if (cached.length) onBatch(cached)
  return loadMentionOptions(project, onBatch).then((fetched) => {
    if (fetched.length) cacheSet(mentionCacheKey(project), mergeMentionOptions(cached, fetched))
  })
}

export interface MentionComposer {
  rows: MentionRow[]
  activeIndex: number
  loading: boolean
  open: boolean
  setActiveIndex: (index: number) => void
  /** Pick the active/pointed row. Returns true when the key was consumed. */
  selectRow: (row: MentionRow) => void
  /** Re-derive the token from text + caret (input, caret moves, mouse). */
  sync: (text?: string, caret?: number) => void
  /** Enter/arrows/Escape while the menu is open; call before send-on-Enter. */
  onKeyDown: (event: KeyboardEvent) => boolean
}

/** The composer side of @-mentions: watches the textarea for an `@token`,
 *  lazy-loads the entity registry on first open and edits the token span on
 *  pick. The dropdown itself is the MentionMenu component. */
export function useMentionMenu({ value, textareaRef, setValue, project }: {
  value: string
  textareaRef: RefObject<HTMLTextAreaElement | null>
  /** Apply the edited text and move the caret on the next frame. */
  setValue: (text: string, caret: number) => void
  project: string
}): MentionComposer {
  const [token, setToken] = useState<MentionToken | null>(null)
  const [options, setOptions] = useState<MentionOption[] | null>(null)
  const [loading, setLoading] = useState(false)
  const [activeIndex, setActiveIndex] = useState(0)

  const valueRef = useRef(value)
  valueRef.current = value
  const startedRef = useRef(false)
  const dismissedRef = useRef('')

  const rows = useMemo(() => (token ? buildMentionRows(token.query, options ?? []) : []), [token, options])
  // Fresh token or fresh rows: start at the top again.
  useEffect(() => { setActiveIndex(0) }, [token, rows])

  const sync = useCallback((text?: string, caret?: number) => {
    const full = text ?? valueRef.current
    const pos = caret ?? textareaRef.current?.selectionStart ?? full.length
    const found = mentionTokenAt(full, pos)
    const usable = found && mentionTokenKey(found) !== dismissedRef.current ? found : null
    setToken((prev) => {
      if (prev && usable && mentionTokenKey(prev) === mentionTokenKey(usable)) return prev
      return usable
    })
    // The bare `@` shows kind scaffolds only and needs no registry data — the
    // menu opens instantly. The load starts once the user narrows (any query
    // text) and streams batches in as the sources land.
    if (usable && usable.query !== '' && !startedRef.current) {
      startedRef.current = true
      setLoading(true)
      void loadMentionRegistry(project, (batch) => {
        setOptions((prev) => mergeMentionOptions(prev ?? [], batch))
      }).finally(() => setLoading(false))
    }
  }, [project, textareaRef])

  const selectRow = useCallback((row: MentionRow) => {
    const current = token
    if (!current) return
    const insert = mentionInsertText(row)
    const { text, caret } = insertMentionText(valueRef.current, current, insert)
    valueRef.current = text
    if (row.type === 'entity') {
      // Closed token (`@artifact:id `) — no menu until a new `@` appears.
      dismissedRef.current = mentionTokenKey(current)
      setToken(null)
    } else {
      // The scaffold keeps the menu open, now narrowed to the picked kind.
      setToken({ start: current.start, end: current.start + insert.length, query: `${row.kind}:` })
    }
    setValue(text, caret)
  }, [token, setValue])

  const onKeyDown = useCallback((event: KeyboardEvent) => {
    if (!token || rows.length === 0) return false
    if (event.key === 'ArrowDown') {
      event.preventDefault()
      setActiveIndex((i) => (i + 1) % rows.length)
      return true
    }
    if (event.key === 'ArrowUp') {
      event.preventDefault()
      setActiveIndex((i) => (i - 1 + rows.length) % rows.length)
      return true
    }
    if (event.key === 'Enter' || event.key === 'Tab') {
      event.preventDefault()
      selectRow(rows[Math.min(activeIndex, rows.length - 1)] ?? rows[0])
      return true
    }
    if (event.key === 'Escape') {
      event.preventDefault()
      dismissedRef.current = mentionTokenKey(token)
      setToken(null)
      return true
    }
    return false
  }, [token, rows, activeIndex, selectRow])

  return {
    rows,
    activeIndex,
    loading,
    open: token !== null && (rows.length > 0 || loading),
    setActiveIndex,
    selectRow,
    sync,
    onKeyDown,
  }
}

/** The dropdown itself: kinds and entities, hover + click pick (mousedown so
 *  the textarea keeps focus), opens upward from the composer. */
export function MentionMenu({ rows, activeIndex, loading, onSelect, onHover }: {
  rows: MentionRow[]
  activeIndex: number
  loading: boolean
  onSelect: (row: MentionRow) => void
  onHover: (index: number) => void
}) {
  const t = useT()
  return (
    <div
      role="listbox"
      style={{
        position: 'absolute', bottom: 'calc(100% + 6px)', left: 0, right: 0, zIndex: 30,
        maxHeight: '17rem', overflowY: 'auto', padding: '0.25rem',
        background: 'var(--tm-elevated, #1a1a1a)', border: '1px solid var(--tm-border)',
        borderRadius: '8px', boxShadow: '0 8px 24px rgba(0,0,0,.3)',
      }}
    >
      {loading && rows.length === 0 && (
        <div style={{ padding: '0.45rem 0.7rem', fontSize: '0.78rem', color: 'var(--tm-text-3)' }}>
          {t('mentions.loading') ?? 'Loading…'}
        </div>
      )}
      {rows.map((row, i) => {
        const active = i === activeIndex
        const style: CSSProperties = {
          display: 'flex', alignItems: 'center', gap: '0.5rem', width: '100%',
          padding: '0.35rem 0.7rem', cursor: 'pointer', border: 0, textAlign: 'left',
          color: 'inherit', fontFamily: 'inherit', fontSize: '0.85rem',
          background: active ? 'rgba(127,127,127,.14)' : 'transparent',
        }
        if (row.type === 'kind') {
          return (
            <button
              key={`kind:${row.kind}`}
              type="button"
              role="option"
              aria-selected={active}
              onMouseDown={(e) => { e.preventDefault(); onSelect(row) }}
              onMouseEnter={() => onHover(i)}
              style={style}
            >
              <span style={{ fontFamily: 'monospace', fontSize: '0.78rem', color: 'var(--tm-accent, #78a9ff)' }}>@{row.kind}</span>
              <span style={{ fontSize: '0.78rem', color: 'var(--tm-text-3)' }}>{t(`mentions.kind.${row.kind}`) ?? row.kind}</span>
            </button>
          )
        }
        const { option } = row
        return (
          <button
            key={`${option.kind}:${option.id}`}
            type="button"
            role="option"
            aria-selected={active}
            onMouseDown={(e) => { e.preventDefault(); onSelect(row) }}
            onMouseEnter={() => onHover(i)}
            style={style}
          >
            <span style={{ display: 'flex', flexDirection: 'column', minWidth: 0, flex: 1 }}>
              <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{option.title}</span>
              <span style={{ fontSize: '0.7rem', color: 'var(--tm-text-3)', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                {t(`mentions.kind.${option.kind}`) ?? option.kind}{option.detail ? ` · ${option.detail}` : ''}
              </span>
            </span>
            <span style={{ fontSize: '0.7rem', color: 'var(--tm-text-3)', fontFamily: 'monospace', flexShrink: 0 }}>
              @{option.kind}:{option.id}
            </span>
          </button>
        )
      })}
    </div>
  )
}
