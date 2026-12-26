import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { Add, Calendar, CheckmarkOutline, Tag, Time, Warning } from '@carbon/icons-react'
import {
  createWorkInbox, workProjects, workTasks, WORK_TASK_PRIORITIES,
  type InboxItem, type DeadlineType, type WorkTask, type WorkTaskPriority,
} from '../kernelApi'
import { useI18n } from '../i18n'
import AppModal from '../Modal'
import TaskForm, { type TaskFormValues } from './TaskForm'
import { loadTagCatalog } from './TagEditor'
import {
  describeDay, parseSmartInput, similarTasks, suggestTokens, tokenAtCaret,
  type ParsedDraft,
} from './smartInput'
import { todayKey } from './helpers'
import { chipStyle, errorStyle, inputStyle, linkStyle, mutedStyle } from './styles'

// QuickAdd (ТЗ §9.1, «одно поле вместо полусотни контролов»): ONE text line —
// the smart ENTRY to the task card. Everything we can infer is inferred live
// (tags #, priority !, project @, duration 2ч / 45мин, date завтра / в
// пятницу / 25 дек, clock в 15:00) and shown as chips under the input; the
// token under the caret autocompletes from the catalogs; a near-duplicate open
// task shows up as «Похоже на». Enter (or «Добавить задачу») opens the
// CREATE CARD (TaskForm) prefilled from the parse — «Что мы определили» keeps
// the provenance of every guess inside the card, each chip droppable there.

export default function QuickAdd({ onInboxAdded, onTaskCreated, onOpenTask, trailing }: {
  onInboxAdded?: (item: InboxItem) => void
  onTaskCreated?: (task: WorkTask) => void
  /** «Похоже на» → expand that task in the list instead of creating a copy. */
  onOpenTask?: (taskID: string) => void
  trailing?: ReactNode
}) {
  const { t, locale } = useI18n()
  const [text, setText] = useState('')
  const [error, setError] = useState('')
  const [tags, setTags] = useState<string[]>([])
  const [projects, setProjects] = useState<{ id: string; name: string }[]>([])
  const [openTasks, setOpenTasks] = useState<{ id: string; title: string; status: string }[]>([])
  const [suggest, setSuggest] = useState<{ start: number; items: string[]; index: number } | null>(null)
  const [drops, setDrops] = useState<Set<keyof ParsedDraft>>(new Set())
  const [form, setForm] = useState<{ initial: Partial<TaskFormValues>; suggestions: ParsedDraft } | null>(null)
  const inputRef = useRef<HTMLInputElement>(null)
  const today = useMemo(() => todayKey(), [])

  // Catalogs for autocomplete; open tasks for «Похоже на».
  useEffect(() => {
    loadTagCatalog().then((catalog) => setTags(catalog.map((row) => row.tag))).catch(() => {})
    workProjects().then((page) => setProjects(page.projects ?? [])).catch(() => {})
  }, [])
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
      if (key === 'folder') d.folder = null
      if (key === 'minutes') d.minutes = null
      if (key === 'deadline') { d.deadline = null; d.deadlineType = null }
    }
    return d
  }, [draft, drops])
  const enriched = !!applied.tags.length || !!applied.priority || !!applied.project || !!applied.folder || applied.minutes != null || !!applied.deadline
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

  // Enter / «Добавить задачу» — open the create card prefilled from the parse.
  const openForm = useCallback(() => {
    const title = applied.title.trim()
    if (!title) return
    setForm({
      initial: {
        title,
        // The agent's working folder rides the description: delegation builds
        // the run prompt from the title AND the description, so `@folder:`
        // reaches the executing agent verbatim (docs/chat-mentions.md).
        description: applied.folder ? `@folder:${applied.folder}` : '',
        deadline: applied.deadline ? applied.deadline.slice(0, 10) : '',
        deadline_type: (applied.deadline ? (applied.deadlineType ?? 'target') : 'none') as DeadlineType,
        estimated_minutes: applied.minutes ?? 0,
        project_id: projects.find((p) => p.name === applied.project)?.id ?? '',
        priority: (applied.priority ?? 'medium') as WorkTaskPriority,
        tags: [...applied.tags],
      },
      suggestions: applied,
    })
  }, [applied, projects])

  const onKeyDown = useCallback((e: React.KeyboardEvent<HTMLInputElement>) => {
    if (suggest) {
      if (e.key === 'ArrowDown') { e.preventDefault(); setSuggest({ ...suggest, index: (suggest.index + 1) % suggest.items.length }); return }
      if (e.key === 'ArrowUp') { e.preventDefault(); setSuggest({ ...suggest, index: (suggest.index - 1 + suggest.items.length) % suggest.items.length }); return }
      if (e.key === 'Tab' || (e.key === 'Enter' && suggest.items.length > 0)) { e.preventDefault(); applySuggestion(suggest.index); return }
      if (e.key === 'Escape') { setSuggest(null); return }
    }
    if (e.key === 'Enter') openForm()
  }, [suggest, applySuggestion, openForm])

  const drop = (key: keyof ParsedDraft) => setDrops((prev) => new Set(prev).add(key))

  const reset = () => { setText(''); setDrops(new Set()) }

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
          disabled={!applied.title}
          onClick={openForm}
          title={enriched ? t('workday.quickadd_direct_hint') : t('workday.quickadd_hint')}
          style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem', fontSize: '0.84rem' }}
        >
          <Add size={15} />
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

      {/* Live preview of what we inferred — click ✕ to drop a guess before the
       *  card opens; «Что мы определили» repeats the provenance inside it. */}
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
          {applied.folder && !drops.has('folder') && (
            <span data-testid="chip-folder" style={{ ...chipStyle('neutral'), display: 'inline-flex', alignItems: 'center', gap: '0.25rem', padding: '0.1rem 0.3rem 0.1rem 0.5rem' }}>
              {t('workday.chip_folder')}: {applied.folder}
              <button type="button" onClick={() => drop('folder')} aria-label={t('action.cancel')} style={{ background: 'none', border: 'none', padding: 0, color: 'var(--tm-text-3)', cursor: 'pointer', lineHeight: 1 }}>✕</button>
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
            <button key={s.id} type="button" onClick={() => { reset(); onOpenTask?.(s.id) }} style={linkStyle}>
              {s.title}
            </button>
          ))}
        </div>
      )}

      {error && <div style={errorStyle}>{error}</div>}

      {/* The create card («Создание задачи») — the smart parse becomes fields. */}
      {form && (
        <AppModal onClose={() => setForm(null)} panelStyle={{ width: 'min(54rem, 96vw)', maxHeight: '92vh', overflowY: 'auto', padding: '1rem' }}>
          <TaskForm
            mode="create"
            projects={projects}
            initial={form.initial}
            suggestions={form.suggestions}
            onCreated={(task) => { setForm(null); reset(); onTaskCreated?.(task) }}
            onCancel={() => setForm(null)}
            onInbox={(title) => {
              void createWorkInbox({ text: title })
                .then(({ item }) => { setForm(null); reset(); onInboxAdded?.(item) })
                .catch((e) => setError(e instanceof Error ? e.message : String(e)))
            }}
          />
        </AppModal>
      )}
    </div>
  )
}
