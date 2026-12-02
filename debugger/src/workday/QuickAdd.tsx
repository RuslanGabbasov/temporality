import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { Add, Calendar, CheckmarkOutline, Tag, Time, Warning } from '@carbon/icons-react'
import {
  createWorkInbox, createWorkTask, workProjects, workTasks, WORK_TASK_PRIORITIES,
  type InboxItem, type WorkProject, type WorkTask,
} from '../kernelApi'
import { useI18n } from '../i18n'
import { loadTagCatalog } from './TagEditor'
import {
  describeDay, parseSmartInput, similarTasks, suggestTokens, tokenAtCaret,
  type ParsedDraft,
} from './smartInput'
import { todayKey } from './helpers'
import { chipStyle, errorStyle, inputStyle, linkStyle, mutedStyle } from './styles'

// QuickAdd (ТЗ §9.1, «одно поле вместо полусотни контролов»): ONE text line.
// Everything we can infer is inferred live — tags (#), priority (!), project
// (@), duration (2ч / 45мин), date (завтра / в пятницу / 25 дек / через 3
// дня) and clock (в 15:00) — and shown as chips under the input, each chip a
// plain display of the parsed draft (click ✕ to drop that inference). The
// token under the caret autocompletes from the tag / project catalogs; a
// near-duplicate open task shows up as «Похоже на» so the user can open it
// instead of creating a copy. Enter creates: with any inferred attribute it
// is a ready task; bare text goes to the inbox for the supervisor.

export default function QuickAdd({ onInboxAdded, onTaskCreated, onOpenTask, trailing }: {
  onInboxAdded?: (item: InboxItem) => void
  onTaskCreated?: (task: WorkTask) => void
  /** «Похоже на» → expand that task in the list instead of creating a copy. */
  onOpenTask?: (taskID: string) => void
  trailing?: ReactNode
}) {
  const { t, locale } = useI18n()
  const [text, setText] = useState('')
  const [busy, setBusy] = useState<'inbox' | 'task' | ''>('')
  const [error, setError] = useState('')
  const [tags, setTags] = useState<string[]>([])
  const [projects, setProjects] = useState<WorkProject[]>([])
  const [openTasks, setOpenTasks] = useState<{ id: string; title: string; status: string }[]>([])
  const [suggest, setSuggest] = useState<{ start: number; items: string[]; index: number } | null>(null)
  const [drops, setDrops] = useState<Set<keyof ParsedDraft>>(new Set())
  const inputRef = useRef<HTMLInputElement>(null)
  const today = useMemo(() => todayKey(), [])

  // Catalogs for autocomplete; open tasks for «Похоже на».
  useEffect(() => {
    loadTagCatalog().then((catalog) => setTags(catalog.map((row) => row.tag))).catch(() => {})
    workProjects().then((page) => setProjects(page.projects ?? [])).catch(() => {})
  }, [])
  // Open tasks of the user — the pool for «Похоже на».
  useEffect(() => {
    workTasks({ scope: 'mine', limit: 60 })
      .then((page) => setOpenTasks((page.tasks ?? []).map((x) => ({ id: x.id, title: x.title, status: x.status }))))
      .catch(() => {})
  }, [])

  const draft = useMemo(() => parseSmartInput(text, today), [text, today])
  const applied = useMemo(() => {
    const d = { ...draft }
    for (const key of drops) {
      if (key === 'tags') d.tags = []
      if (key === 'priority') d.priority = null
      if (key === 'project') d.project = null
      if (key === 'minutes') d.minutes = null
      if (key === 'deadline') { d.deadline = null; d.deadlineType = null }
    }
    return d
  }, [draft, drops])
  const enriched = !!applied.tags.length || !!applied.priority || !!applied.project || applied.minutes != null || !!applied.deadline
  const similar = useMemo(() => similarTasks(applied.title, openTasks).filter((x) => x.title.toLowerCase() !== applied.title.toLowerCase()), [applied.title, openTasks])

  const refreshSuggest = useCallback((value: string, caret: number) => {
    const at = tokenAtCaret(value, caret)
    if (!at) { setSuggest(null); return }
    const items = suggestTokens(at.token, tags, projects, WORK_TASK_PRIORITIES)
    setSuggest(items.length ? { start: at.start, items, index: 0 } : null)
  }, [tags, projects])

  const applySuggestion = useCallback((index: number) => {
    if (!suggest) return
    const pick = suggest.items[index]
    const caret = inputRef.current?.selectionStart ?? text.length
    const before = text.slice(0, suggest.start)
    const after = text.slice(caret)
    const next = `${before}${pick} ${after}`
    setText(next)
    setSuggest(null)
    setDrops(new Set())
    requestAnimationFrame(() => {
      if (inputRef.current) {
        const pos = (before + pick).length + 1
        inputRef.current.focus()
        inputRef.current.setSelectionRange(pos, pos)
      }
    })
  }, [suggest, text])

  const onKeyDown = useCallback((e: React.KeyboardEvent<HTMLInputElement>) => {
    if (suggest) {
      if (e.key === 'ArrowDown') { e.preventDefault(); setSuggest({ ...suggest, index: (suggest.index + 1) % suggest.items.length }); return }
      if (e.key === 'ArrowUp') { e.preventDefault(); setSuggest({ ...suggest, index: (suggest.index - 1 + suggest.items.length) % suggest.items.length }); return }
      if (e.key === 'Tab' || (e.key === 'Enter' && suggest.items.length > 0)) { e.preventDefault(); applySuggestion(suggest.index); return }
      if (e.key === 'Escape') { setSuggest(null); return }
    }
    if (e.key === 'Enter') void submit(enriched ? 'task' : 'inbox')
  }, [suggest, applySuggestion, enriched]) // eslint-disable-line react-hooks/exhaustive-deps

  const submit = useCallback(async (mode: 'inbox' | 'task') => {
    const title = applied.title.trim()
    if (!title || busy) return
    setBusy(mode)
    setError('')
    try {
      if (mode === 'inbox') {
        const { item } = await createWorkInbox({ text: title })
        onInboxAdded?.(item)
      } else {
        const { task } = await createWorkTask({
          title,
          status: 'ready',
          tags: applied.tags,
          priority: applied.priority ?? undefined,
          project_id: applied.project ?? undefined,
          estimated_minutes: applied.minutes ?? undefined,
          deadline: applied.deadline,
          deadline_type: applied.deadline ? (applied.deadlineType ?? 'target') : undefined,
        })
        onTaskCreated?.(task)
      }
      setText('')
      setDrops(new Set())
    } catch (e) {
      // The input keeps the text — a lost capture is the worst outcome; the
      // reason is shown so the click does not look ignored.
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }, [applied, busy, onInboxAdded, onTaskCreated])

  const drop = (key: keyof ParsedDraft) => setDrops((prev) => new Set(prev).add(key))

  return (
    <div style={{ marginBottom: '0.8rem', position: 'relative' }} data-testid="quickadd">
      <div style={{ display: 'flex', gap: '0.3rem', alignItems: 'center' }}>
        <input
          ref={inputRef}
          value={text}
          onChange={(e) => { setText(e.target.value); setDrops(new Set()); refreshSuggest(e.target.value, e.target.selectionStart ?? e.target.value.length) }}
          onKeyDown={onKeyDown}
          onBlur={() => window.setTimeout(() => setSuggest(null), 150)}
          placeholder={t('workday.quickadd_ph')}
          aria-label={t('workday.quickadd_ph')}
          autoComplete="off"
          spellCheck={false}
          style={{ ...inputStyle, flex: 1, minWidth: 0, fontSize: '0.86rem', padding: '0.45rem 0.65rem' }}
        />
        <button
          type="button"
          data-testid="quickadd-add"
          disabled={busy !== '' || !applied.title}
          onClick={() => void submit(enriched ? 'task' : 'inbox')}
          title={enriched ? t('workday.quickadd_direct_hint') : t('workday.quickadd_hint')}
          style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem', fontSize: '0.84rem' }}
        >
          {busy !== '' ? <span className="spinner spinner-sm" /> : <Add size={15} />}
          {enriched ? t('workday.quickadd_direct') : t('workday.quickadd_add')}
        </button>
        {trailing}
      </div>

      {/* A quiet grammar hint while the field is empty: the only «documentation»
       *  of the smart input — no controls, just an example line. */}
      {text.trim().length === 0 && !error && (
        <div data-testid="quickadd-help" style={{ ...mutedStyle, marginTop: '0.25rem', fontSize: '0.72rem' }}>
          {t('workday.quickadd_help')}
        </div>
      )}

      {/* Autocomplete of the token under the caret. */}
      {suggest && (
        <div data-testid="quickadd-suggest" style={{ position: 'absolute', top: '100%', left: 0, zIndex: 20, marginTop: 2, minWidth: '12rem', padding: '0.25rem', border: '1px solid var(--tm-border)', borderRadius: 8, background: 'var(--tm-surface)', boxShadow: '0 8px 24px rgba(0,0,0,0.28)' }}>
          {suggest.items.map((item, index) => (
            <button
              key={item}
              type="button"
              onMouseDown={(e) => { e.preventDefault(); applySuggestion(index) }}
              style={{ display: 'block', width: '100%', textAlign: 'left', padding: '0.2rem 0.45rem', border: 'none', borderRadius: 6, background: index === suggest.index ? 'var(--tm-raised)' : 'transparent', color: 'var(--tm-text)', cursor: 'pointer', fontSize: '0.8rem' }}
            >
              {item}
            </button>
          ))}
        </div>
      )}

      {/* Live preview of what we inferred — click ✕ to drop a guess. */}
      {(text.trim().length > 0 && (enriched || applied.tags.length > 0 || draft.warnings.length > 0)) && (
        <div data-testid="quickadd-preview" style={{ display: 'flex', flexWrap: 'wrap', alignItems: 'center', gap: '0.3rem', marginTop: '0.35rem', fontSize: '0.76rem' }}>
          {applied.deadline && !drops.has('deadline') && (
            <span data-testid="chip-deadline" style={{ ...chipStyle('teal'), display: 'inline-flex', alignItems: 'center', gap: '0.25rem', padding: '0.1rem 0.3rem 0.1rem 0.5rem' }}>
              <Calendar size={11} />
              {describeDay(applied.deadline.slice(0, 10), today, locale)}
              {applied.deadline.slice(11, 16) !== '18:00' && <>{applied.deadline.slice(11, 16)}</>}
              <button type="button" onClick={() => drop('deadline')} aria-label={t('action.cancel')} style={{ background: 'none', border: 'none', padding: 0, color: 'var(--tm-white)', cursor: 'pointer', lineHeight: 1 }}>✕</button>
            </span>
          )}
          {applied.minutes != null && !drops.has('minutes') && (
            <span data-testid="chip-minutes" style={{ ...chipStyle('muted'), display: 'inline-flex', alignItems: 'center', gap: '0.25rem', padding: '0.1rem 0.3rem 0.1rem 0.5rem' }}>
              <Time size={11} /> {applied.minutes} {t('workday.plan_duration').toLowerCase()}
              <button type="button" onClick={() => drop('minutes')} aria-label={t('action.cancel')} style={{ background: 'none', border: 'none', padding: 0, color: 'var(--tm-text-3)', cursor: 'pointer', lineHeight: 1 }}>✕</button>
            </span>
          )}
          {applied.tags.filter((tag) => !drops.has('tags')).map((tag) => (
            <span key={tag} data-testid="chip-tag" style={{ ...chipStyle('neutral'), display: 'inline-flex', alignItems: 'center', gap: '0.25rem', padding: '0.1rem 0.3rem 0.1rem 0.5rem' }}>
              <Tag size={11} /> #{tag}
              <button type="button" onClick={() => drop('tags')} aria-label={t('action.cancel')} style={{ background: 'none', border: 'none', padding: 0, color: 'var(--tm-text-3)', cursor: 'pointer', lineHeight: 1 }}>✕</button>
            </span>
          ))}
          {applied.priority && !drops.has('priority') && (
            <span data-testid="chip-priority" style={{ ...chipStyle(applied.priority === 'critical' ? 'danger' : applied.priority === 'high' ? 'warn' : 'neutral'), display: 'inline-flex', alignItems: 'center', gap: '0.25rem', padding: '0.1rem 0.3rem 0.1rem 0.5rem' }}>
              {t(`workday.priority_${applied.priority}`)}
              <button type="button" onClick={() => drop('priority')} aria-label={t('action.cancel')} style={{ background: 'none', border: 'none', padding: 0, color: 'inherit', cursor: 'pointer', lineHeight: 1, opacity: 0.8 }}>✕</button>
            </span>
          )}
          {applied.project && !drops.has('project') && (
            <span data-testid="chip-project" style={{ ...chipStyle('neutral'), display: 'inline-flex', alignItems: 'center', gap: '0.25rem', padding: '0.1rem 0.3rem 0.1rem 0.5rem' }}>
              @{projects.find((p) => p.name === applied.project)?.name ?? applied.project}
              <button type="button" onClick={() => drop('project')} aria-label={t('action.cancel')} style={{ background: 'none', border: 'none', padding: 0, color: 'var(--tm-text-3)', cursor: 'pointer', lineHeight: 1 }}>✕</button>
            </span>
          )}
          {applied.warnings.includes('past') && !drops.has('deadline') && (
            <span style={{ ...mutedStyle, color: 'var(--tm-warning)', display: 'inline-flex', alignItems: 'center', gap: '0.2rem' }}>
              <Warning size={12} /> {t('workday.quickadd_past')}
            </span>
          )}
        </div>
      )}

      {/* Near-duplicate: open it instead of creating a copy. */}
      {similar.length > 0 && (
        <div data-testid="quickadd-similar" style={{ ...mutedStyle, marginTop: '0.3rem', display: 'flex', alignItems: 'center', gap: '0.3rem', flexWrap: 'wrap' }}>
          <CheckmarkOutline size={12} /> {t('workday.quickadd_similar')}
          {similar.map((s) => (
            <button key={s.id} type="button" onClick={() => { setText(''); onOpenTask?.(s.id) }} style={linkStyle}>
              {s.title}
            </button>
          ))}
        </div>
      )}

      {error && <div style={errorStyle}>{error}</div>}
    </div>
  )
}
