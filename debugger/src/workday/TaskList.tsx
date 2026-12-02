import { useCallback, useEffect, useMemo, useState } from 'react'
import { Task as TaskIcon } from '@carbon/icons-react'
import { whoami, workProjects, workTasks, type WorkProject, type WorkTask } from '../kernelApi'
import { workspaceApi } from '../workspaceApi'
import { useT } from '../i18n'
import { useDebouncedValue } from '../useDebouncedValue'
import { buildTaskQuery, groupTasksByParticipant, todayKey } from './helpers'
import { EMPTY_TASK_FILTERS, type TaskFilters } from './types'
import { loadTagCatalog } from './TagEditor'
import ProjectTags from './ProjectTags'
import TaskCard from './TaskCard'
import { cardStyle, chipStyle, inputStyle, linkStyle, mutedStyle, sectionHeadStyle, sectionIconStyle, tinyInputStyle } from './styles'
import { WORK_TASK_STATUSES } from '../kernelApi'
import { SkeletonTiles } from '../Skeleton'

// Задачи (ТЗ §3.5/§7.1/§7.6): the full work list under the day areas — status
// chips (multi-select), quick deadline filters, project dropdown (+ compact
// project tag editor), the tag multi-select with AND semantics, search (q),
// the participant filter and the «По участникам» grouping mode.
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
  const hasFilters = filters.statuses.length > 0 || filters.quick || filters.project || filters.q || filters.tags.length > 0 || filters.participant

  return (
    <section data-testid="task-list" style={cardStyle}>
      <div style={sectionHeadStyle}>
        <TaskIcon size={15} style={sectionIconStyle} />
        {t('workday.tasks_title')}
        <span style={{ color: 'var(--tm-text-2)', fontSize: '0.75rem' }}>{t('workday.tasks_total', { total: String(total) })}</span>
        <span style={{ flex: 1 }} />
        <button
          type="button"
          data-testid="group-toggle"
          onClick={() => setFilters((prev) => ({ ...prev, group: prev.group === 'participant' ? '' : 'participant' }))}
          style={{ ...chipStyle(filters.group === 'participant' ? 'teal' : 'muted'), cursor: 'pointer' }}
        >
          {t('workday.group_by_participants')}
        </button>
      </div>

      {/* Filter bar. */}
      <div style={{ display: 'flex', gap: '0.35rem', alignItems: 'center', flexWrap: 'wrap', marginBottom: '0.45rem' }}>
        {WORK_TASK_STATUSES.map((status) => {
          const active = filters.statuses.includes(status)
          return (
            <button
              key={status}
              type="button"
              onClick={() => toggleStatus(status)}
              style={{ ...chipStyle(active ? 'teal' : 'muted'), cursor: 'pointer' }}
            >
              {t(`workday.status_${status}`)}
            </button>
          )
        })}
        <span style={{ width: '0.5rem' }} />
        {QUICK_FILTERS.map((quick) => {
          const active = filters.quick === quick.key
          return (
            <button
              key={quick.key}
              type="button"
              onClick={() => setFilters((prev) => ({ ...prev, quick: active ? '' : quick.key }))}
              style={{ ...chipStyle(active ? 'warn' : 'muted'), cursor: 'pointer' }}
            >
              {t(quick.labelKey)}
            </button>
          )
        })}
        <select
          value={filters.project}
          onChange={(e) => setFilters((prev) => ({ ...prev, project: e.target.value }))}
          style={tinyInputStyle}
        >
          <option value="">{t('workday.filter_project_all')}</option>
          {projects.map((p) => <option key={p.id} value={p.id}>{p.name}</option>)}
        </select>
        {/* Participant filter (§7.6) — options from the workspace user list. */}
        <select
          value={filters.participant}
          onChange={(e) => setFilters((prev) => ({ ...prev, participant: e.target.value }))}
          style={tinyInputStyle}
          aria-label={t('workday.filter_participant')}
        >
          <option value="">{t('workday.filter_participant_all')}</option>
          {users.map((u) => <option key={u.id} value={u.id}>{u.name || u.id}</option>)}
        </select>
        {/* Tag filter (§7.1): AND semantics — every selected tag must match. */}
        <select
          value=""
          onChange={(e) => { if (e.target.value) toggleTag(e.target.value) }}
          style={tinyInputStyle}
          aria-label={t('workday.filter_tags')}
        >
          <option value="">{filters.tags.length > 0 ? `${t('workday.filter_tags')}: +${filters.tags.length}` : t('workday.filter_tags')}</option>
          {tagOptions.filter(({ tag }) => !filters.tags.includes(tag)).map(({ tag, count }) => (
            <option key={tag} value={tag}>#{tag} ({count})</option>
          ))}
        </select>
        {filters.tags.map((tag) => (
          <button key={tag} type="button" onClick={() => toggleTag(tag)} data-testid={`tag-filter-${tag}`} style={{ ...chipStyle('teal'), cursor: 'pointer' }}>
            #{tag} ✕
          </button>
        ))}
        <input
          value={filters.q}
          onChange={(e) => setFilters((prev) => ({ ...prev, q: e.target.value }))}
          placeholder={t('workday.filter_search')}
          aria-label={t('workday.filter_search')}
          style={{ ...inputStyle, width: '10rem' }}
        />
        {hasFilters && (
          <button type="button" onClick={() => setFilters((prev) => ({ ...prev, ...EMPTY_TASK_FILTERS, group: prev.group }))} style={{ ...linkStyle, color: 'var(--tm-text-3)' }}>
            {t('common.clear_filters')}
          </button>
        )}
      </div>

      {/* Compact project tag editor next to the project filter (§7.1). */}
      {selectedProject && (
        <div style={{ marginBottom: '0.45rem' }}>
          <ProjectTags project={selectedProject} onSaved={(updated) => setProjects((prev) => prev.map((p) => (p.id === updated.id ? updated : p)))} />
        </div>
      )}

      {error && <div style={{ ...mutedStyle, color: 'var(--tm-danger)' }}>{t('common.error')}: {error}</div>}
      {loading && tasks.length === 0 && <SkeletonTiles rows={4} height="2.2rem" />}
      {!loading && tasks.length === 0 && !error && <div style={mutedStyle}>{t('workday.tasks_empty')}</div>}

      {filters.group === 'participant'
        ? groupTasksByParticipant(tasks, myUserID || undefined).map((group) => (
            <div key={group.user_id || group.name} data-testid={`participant-group-${group.user_id}`} style={{ marginBottom: '0.55rem' }}>
              <div style={{ display: 'flex', alignItems: 'center', gap: '0.35rem', fontSize: '0.72rem', textTransform: 'uppercase', letterSpacing: '0.04em', color: 'var(--tm-text-3)', padding: '0.25rem 0' }}>
                {t('workday.group_participant')}
                <span style={{ color: 'var(--tm-text-2)', textTransform: 'none', letterSpacing: 0, fontSize: '0.8rem' }}>{group.name || group.user_id}</span>
                <span style={{ color: 'var(--tm-text-2)' }}>{group.tasks.length}</span>
              </div>
              {group.tasks.map((task) => (
                <TaskCard
                  key={task.id}
                  task={task}
                  projects={projects}
                  today={today}
                  autoExpand={expandTaskID === task.id}
                  onUpdated={(next) => setTasks((prev) => prev.map((x) => (x.id === next.id ? next : x)))}
                  onDeleted={(id) => {
                    setTasks((prev) => prev.filter((x) => x.id !== id))
                    setTotal((prev) => Math.max(0, prev - 1))
                  }}
                />
              ))}
            </div>
          ))
        : tasks.map((task) => (
          <TaskCard
            key={task.id}
            task={task}
            projects={projects}
            today={today}
            autoExpand={expandTaskID === task.id}
            onUpdated={(next) => setTasks((prev) => prev.map((x) => (x.id === next.id ? next : x)))}
            onDeleted={(id) => {
              setTasks((prev) => prev.filter((x) => x.id !== id))
              setTotal((prev) => Math.max(0, prev - 1))
            }}
          />
        ))}
      {!loading && total > tasks.length && (
        <button type="button" onClick={() => setLimit((l) => l + 50)} style={{ ...linkStyle, marginTop: '0.4rem', display: 'inline-block' }}>
          {t('workday.tasks_more')}
        </button>
      )}
    </section>
  )
}
