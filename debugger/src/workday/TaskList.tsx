import { useCallback, useEffect, useMemo, useState } from 'react'
import { Filter, Task as TaskIcon } from '@carbon/icons-react'
import { projectPickerLabel, whoami, workProjects, workTasks, type WorkProject, type WorkTask } from '../kernelApi'
import { workspaceApi } from '../workspaceApi'
import { useT } from '../i18n'
import { useDebouncedValue } from '../useDebouncedValue'
import { buildTaskQuery, groupTasksByParticipant, isDoneStatus, sortActiveTasks, splitDoneTasks, todayKey } from './helpers'
import { EMPTY_TASK_FILTERS, type TaskFilters } from './types'
import { loadTagCatalog } from './TagEditor'
import ProjectTags from './ProjectTags'
import TaskCard from './TaskCard'
import Popover, { MenuDivider, MenuField, MenuRow } from './Popover'
import { cardStyle, chipStyle, inputStyle, linkStyle, mutedStyle, scrollBodyStyle, sectionHeadStyle, sectionIconStyle, tinyInputStyle } from './styles'
import { WORK_TASK_STATUSES } from '../kernelApi'
import { SkeletonTiles } from '../Skeleton'

// Задачи (ТЗ §3.5/§7.1/§7.6): the work list in the right column — the header
// row carries the total, the search and ONE «Фильтры» popover (status chips,
// quick deadline filters, project, participant, tags, «По участникам»). The
// body scrolls inside the card so the page stays one screen.
// GET /v1/dashboard/tasks returns {tasks, total}; total is always shown.

const QUICK_FILTERS: { key: TaskFilters['quick']; labelKey: string; due: 'overdue' | 'today' | 'none' }[] = [
  { key: 'overdue', labelKey: 'workday.filter_overdue', due: 'overdue' },
  { key: 'today', labelKey: 'workday.filter_today', due: 'today' },
  { key: 'none', labelKey: 'workday.filter_nodate', due: 'none' },
]

export default function TaskList({ refreshSignal = 0, expandTaskID = '' }: { refreshSignal?: number; expandTaskID?: string }) {
  const t = useT()
  const today = useMemo(() => todayKey(), [])
  const [filters, setFilters] = useState<TaskFilters>(EMPTY_TASK_FILTERS)
  const [tasks, setTasks] = useState<WorkTask[]>([])
  const [total, setTotal] = useState(0)
  const [projects, setProjects] = useState<WorkProject[]>([])
  const [tagOptions, setTagOptions] = useState<Array<{ tag: string; count: number }>>([])
  const [users, setUsers] = useState<{ id: string; name: string }[]>([])
  const [myUserID, setMyUserID] = useState('')
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [limit, setLimit] = useState(50)
  // Cards with an open inline editor. While any is open the body stops being a
  // scroll box: the full-size TaskDetail would otherwise be squeezed into
  // 20rem. The page grows instead — the editor is the thing the user does now.
  const [openIDs, setOpenIDs] = useState<Set<string>>(() => new Set())
  // Completed tasks fold behind an expander — the list shows active work first.
  const [showDone, setShowDone] = useState(false)
  const q = useDebouncedValue(filters.q)

  const load = useCallback(async () => {
    setLoading(true)
    try {
      const page = await workTasks(buildTaskQuery({ ...filters, q }, limit))
      setTasks(page.tasks ?? [])
      setTotal(page.total ?? (page.tasks ?? []).length)
      setError('')
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setLoading(false)
    }
  }, [filters, q, limit])

  useEffect(() => {
    void load()
  }, [load, refreshSignal])

  useEffect(() => {
    workProjects()
      .then((page) => setProjects(page.projects ?? []))
      .catch(() => {})
    workspaceApi.listUsers()
      .then((page) => setUsers((page.users ?? []).map((u) => ({ id: u.id, name: u.name }))))
      .catch(() => {})
    whoami()
      .then((me) => setMyUserID(me.user_id ?? ''))
      .catch(() => {})
    loadTagCatalog()
      .then((tags) => setTagOptions(tags))
      .catch(() => {})
  }, [])

  const toggleStatus = useCallback((status: string) => {
    setFilters((prev) => ({
      ...prev,
      statuses: prev.statuses.includes(status)
        ? prev.statuses.filter((s) => s !== status)
        : [...prev.statuses, status],
    }))
  }, [])

  const toggleTag = useCallback((tag: string) => {
    setFilters((prev) => ({
      ...prev,
      tags: prev.tags.includes(tag) ? prev.tags.filter((x) => x !== tag) : [...prev.tags, tag],
    }))
  }, [])

  const selectedProject = projects.find((p) => p.id === filters.project)
  const hasFilters = filters.statuses.length > 0 || !!filters.quick || !!filters.project || !!filters.q || filters.tags.length > 0 || !!filters.participant

  // Actives sort first (status order → deadline → priority); completed fold
  // behind the expander unless the filter explicitly asks for them.
  const { active, done } = splitDoneTasks(tasks)
  const activeSorted = useMemo(() => sortActiveTasks(active), [active])
  const foldDone = !(filters.statuses.length > 0 && filters.statuses.every((s) => isDoneStatus(s)))

  // A deep link to a completed task must find it — unfold first.
  useEffect(() => {
    if (expandTaskID && done.some((task) => task.id === expandTaskID)) setShowDone(true)
  }, [expandTaskID, done])

  // Active filter summary in the header (status chips stay compact: «3»).
  const activeSummary = useMemo(() => {
    const out: string[] = []
    if (filters.statuses.length === 1) out.push(t(`workday.status_${filters.statuses[0]}`))
    if (filters.statuses.length > 1) out.push(`${t('workday.field_status')}: ${filters.statuses.length}`)
    if (filters.quick) out.push(t(QUICK_FILTERS.find((f) => f.key === filters.quick)?.labelKey ?? ''))
    if (filters.project) out.push(selectedProject?.name ?? filters.project)
    if (filters.participant) out.push(users.find((u) => u.id === filters.participant)?.name ?? filters.participant)
    for (const tag of filters.tags) out.push(`#${tag}`)
    return out
  }, [filters, t, selectedProject, users])

  const onExpandChange = useCallback((taskID: string, expanded: boolean) => {
    setOpenIDs((prev) => {
      if (prev.has(taskID) === expanded) return prev
      const next = new Set(prev)
      if (expanded) next.add(taskID)
      else next.delete(taskID)
      return next
    })
  }, [])

  const renderCard = (task: WorkTask) => (
    <TaskCard
      key={task.id}
      task={task}
      projects={projects}
      defaultProjectID={filters.project || undefined}
      today={today}
      autoExpand={expandTaskID === task.id}
      onExpandChange={onExpandChange}
      onUpdated={(next) => setTasks((prev) => prev.map((x) => (x.id === next.id ? next : x)))}
      onDeleted={(id) => {
        setTasks((prev) => prev.filter((x) => x.id !== id))
        setTotal((prev) => Math.max(0, prev - 1))
      }}
    />
  )

  return (
    <section data-testid="task-list" style={cardStyle}>
      <div style={sectionHeadStyle}>
        <TaskIcon size={15} style={sectionIconStyle} />
        {t('workday.tasks_title')}
        <span style={{ color: 'var(--tm-text-2)', fontSize: '0.75rem' }}>
          · {t('workday.tasks_active_n', { n: String(activeSorted.length) })}
          {foldDone && !showDone && done.length > 0 && ` · ${t('workday.tasks_done_n', { n: String(done.length) })}`}
        </span>
        <span style={{ flex: 1 }} />
        <input
          value={filters.q}
          onChange={(e) => setFilters((prev) => ({ ...prev, q: e.target.value }))}
          placeholder={t('workday.filter_search')}
          aria-label={t('workday.filter_search')}
          style={{ ...inputStyle, width: '8.5rem', fontSize: '0.76rem', padding: '0.2rem 0.45rem' }}
        />
        <Popover
          testId="task-filters"
          trigger={({ onClick, 'aria-expanded': open }) => (
            <button
              type="button"
              data-testid="task-filters-toggle"
              aria-expanded={open}
              onClick={onClick}
              title={t('workday.filters_title')}
              style={{ ...chipStyle(hasFilters || open ? 'teal' : 'muted'), cursor: 'pointer', display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }}
            >
              <Filter size={12} />
              {t('workday.filters_title')}{hasFilters && ` · ${activeSummary.length}`}
            </button>
          )}
        >
          {() => (
            <div onClick={(e) => e.stopPropagation()} data-testid="task-filters-body">
              <div style={{ display: 'flex', flexWrap: 'wrap', gap: '0.3rem', padding: '0.25rem 0.45rem' }}>
                {WORK_TASK_STATUSES.map((status) => (
                  <button
                    key={status}
                    type="button"
                    data-testid={`filter-status-${status}`}
                    onClick={() => toggleStatus(status)}
                    style={{ ...chipStyle(filters.statuses.includes(status) ? 'teal' : 'muted'), cursor: 'pointer' }}
                  >
                    {t(`workday.status_${status}`)}
                  </button>
                ))}
              </div>
              <div style={{ display: 'flex', flexWrap: 'wrap', gap: '0.3rem', padding: '0.15rem 0.45rem 0.3rem' }}>
                {QUICK_FILTERS.map((quick) => (
                  <button
                    key={quick.key}
                    type="button"
                    data-testid={`filter-quick-${quick.key}`}
                    onClick={() => setFilters((prev) => ({ ...prev, quick: prev.quick === quick.key ? '' : quick.key }))}
                    style={{ ...chipStyle(filters.quick === quick.key ? 'warn' : 'muted'), cursor: 'pointer' }}
                  >
                    {t(quick.labelKey)}
                  </button>
                ))}
              </div>
              <MenuDivider />
              <MenuField label={t('workday.filter_project')}>
                <select
                  data-testid="filter-project"
                  value={filters.project}
                  onChange={(e) => setFilters((prev) => ({ ...prev, project: e.target.value }))}
                  style={tinyInputStyle}
                >
                  <option value="">{t('workday.filter_project_all')}</option>
                  {projects.map((p) => <option key={p.id} value={p.id}>{projectPickerLabel(p)}</option>)}
                </select>
              </MenuField>
              <MenuField label={t('workday.filter_participant')}>
                <select
                  data-testid="filter-participant"
                  value={filters.participant}
                  onChange={(e) => setFilters((prev) => ({ ...prev, participant: e.target.value }))}
                  style={tinyInputStyle}
                >
                  <option value="">{t('workday.filter_participant_all')}</option>
                  {users.map((u) => <option key={u.id} value={u.id}>{u.name || u.id}</option>)}
                </select>
              </MenuField>
              <MenuField label={t('workday.filter_tags')}>
                <select
                  data-testid="filter-tag-add"
                  value=""
                  onChange={(e) => { if (e.target.value) toggleTag(e.target.value) }}
                  style={tinyInputStyle}
                >
                  <option value="">{filters.tags.length > 0 ? `+${filters.tags.length}` : t('workday.filter_tags')}</option>
                  {tagOptions.filter(({ tag }) => !filters.tags.includes(tag)).map(({ tag, count }) => (
                    <option key={tag} value={tag}>#{tag} ({count})</option>
                  ))}
                </select>
              </MenuField>
              {filters.tags.map((tag) => (
                <button key={tag} type="button" onClick={() => toggleTag(tag)} data-testid={`tag-filter-${tag}`} style={{ ...chipStyle('teal'), cursor: 'pointer', margin: '0.1rem 0 0 0.45rem' }}>
                  #{tag} ✕
                </button>
              ))}
              <MenuDivider />
              <MenuRow testId="group-toggle" onClick={() => setFilters((prev) => ({ ...prev, group: prev.group === 'participant' ? '' : 'participant' }))}>
                <span style={{ ...chipStyle(filters.group === 'participant' ? 'teal' : 'muted') }}>{t('workday.group_by_participants')}</span>
              </MenuRow>
              {hasFilters && (
                <MenuRow testId="filters-clear" onClick={() => setFilters((prev) => ({ ...prev, ...EMPTY_TASK_FILTERS, group: prev.group }))}>
                  {t('common.clear_filters')}
                </MenuRow>
              )}
            </div>
          )}
        </Popover>
      </div>

      {/* Compact project tag editor next to the project filter (§7.1). */}
      {selectedProject && (
        <div style={{ marginBottom: '0.35rem' }}>
          <ProjectTags project={selectedProject} onSaved={(updated) => setProjects((prev) => prev.map((p) => (p.id === updated.id ? updated : p)))} />
        </div>
      )}

      {error && <div style={{ ...mutedStyle, color: 'var(--tm-danger)' }}>{t('common.error')}: {error}</div>}
      {loading && tasks.length === 0 && <SkeletonTiles rows={4} height="2.2rem" />}
      {!loading && tasks.length === 0 && !error && <div style={mutedStyle}>{t('workday.tasks_empty')}</div>}

      <div style={openIDs.size > 0 ? { ...scrollBodyStyle('none'), overflowY: 'visible' } : scrollBodyStyle('20rem')} data-testid="task-list-body" data-expanded={openIDs.size > 0 || undefined}>
        {filters.group === 'participant'
          ? groupTasksByParticipant(activeSorted, myUserID || undefined).map((group) => (
            <div key={group.user_id || group.name} data-testid={`participant-group-${group.user_id}`} style={{ marginBottom: '0.55rem' }}>
              <div style={{ display: 'flex', alignItems: 'center', gap: '0.35rem', fontSize: '0.72rem', textTransform: 'uppercase', letterSpacing: '0.04em', color: 'var(--tm-text-3)', padding: '0.25rem 0' }}>
                {t('workday.group_participant')}
                <span style={{ color: 'var(--tm-text-2)', textTransform: 'none', letterSpacing: 0, fontSize: '0.8rem' }}>{group.name || group.user_id}</span>
                <span style={{ color: 'var(--tm-text-2)' }}>{group.tasks.length}</span>
              </div>
              {group.tasks.map(renderCard)}
            </div>
          ))
          : activeSorted.map(renderCard)}
        {/* Completed work folds away from the active list; «Показать завершённые»
            unfolds it, and a done-status filter shows it directly. */}
        {foldDone && done.length > 0 && (
          <button
            type="button"
            data-testid="task-done-toggle"
            onClick={() => setShowDone((prev) => !prev)}
            style={{ ...linkStyle, color: 'var(--tm-text-3)', marginTop: '0.4rem', display: 'inline-block' }}
          >
            {showDone ? t('workday.tasks_hide_done') : t('workday.tasks_show_done', { n: String(done.length) })}
          </button>
        )}
        {(showDone || !foldDone) && done.map(renderCard)}
        {!loading && total > tasks.length && (
          <button type="button" onClick={() => setLimit((l) => l + 50)} style={{ ...linkStyle, marginTop: '0.4rem', display: 'inline-block' }}>
            {t('workday.show_more_n', { n: String(total - tasks.length) })}
          </button>
        )}
      </div>
    </section>
  )
}
