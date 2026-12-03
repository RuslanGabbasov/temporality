import {
  DEADLINE_TYPES, WORK_TASK_PRIORITIES, WORK_TASK_STATUSES,
  type DeadlineType, type InboxItem, type InboxProposal, type ProposalField,
  type ReviewRow, type WorkTag,
  type WorkTask, type WorkTaskPriority, type WorkTaskStatus, type WorkTaskQuery,
} from '../kernelApi'
import { clockMinutes, zonedDayKey, zonedMinuteOfDay, zonedToISO } from './dayTime'
import type { TaskFilters } from './types'

// Pure helpers for the Personal Work OS areas (docs/personal-work-os.md §3,
// §12). Unit-tested — components stay about rendering and API wiring.

// ---- Time & timeline (the calendar contract window: 09:00–18:00 UTC) ----

export const WORK_WINDOW_START_H = 9
export const WORK_WINDOW_END_H = 18

/** Local calendar-day key (YYYY-MM-DD) — the list's «today» for deadline
 *  chips (same semantics as brief/gtd.ts todayKey). */
export function todayKey(now = new Date()): string {
  const y = now.getFullYear()
  const m = String(now.getMonth() + 1).padStart(2, '0')
  const d = String(now.getDate()).padStart(2, '0')
  return `${y}-${m}-${d}`
}

/** «5:30» — hours:minutes of a minute count (the load chip). */
export function formatHM(minutes: number | null | undefined): string {
  if (minutes == null || !Number.isFinite(minutes) || minutes < 0) return '0:00'
  const h = Math.floor(minutes / 60)
  const m = Math.round(minutes % 60)
  return `${h}:${String(m).padStart(2, '0')}`
}

/** «09:30» — clock label of an ISO timestamp in the display zone `tz`
 *  (the timeline gutter; tz=UTC keeps the historical contract). */
export function clockLabel(iso: string | null | undefined, tz = 'UTC'): string {
  if (!iso) return ''
  const min = zonedMinuteOfDay(iso, tz)
  if (!Number.isFinite(min)) return ''
  return `${String(Math.floor(min / 60)).padStart(2, '0')}:${String(min % 60).padStart(2, '0')}`
}

export interface TimelineSlot {
  top: string
  height: string
}

/** Position a [start, end] interval inside the 09:00–18:00 window of the
 *  display zone `tz` as percentages, clamped to the window; degenerate
 *  intervals keep a sliver. */
export function timelineSlot(startISO: string | null | undefined, endISO: string | null | undefined, tz = 'UTC'): TimelineSlot | null {
  const start = startISO ? new Date(startISO) : null
  const end = endISO ? new Date(endISO) : null
  if (!start || !end || Number.isNaN(start.getTime()) || Number.isNaN(end.getTime())) return null
  const winStart = WORK_WINDOW_START_H * 60
  const winSpan = (WORK_WINDOW_END_H - WORK_WINDOW_START_H) * 60
  const startMin = zonedMinuteOfDay(startISO!, tz)
  const endMin = zonedMinuteOfDay(endISO!, tz)
  if (!Number.isFinite(startMin) || !Number.isFinite(endMin)) return null
  const from = Math.min(Math.max(startMin, winStart), winStart + winSpan)
  const to = Math.min(Math.max(Math.max(endMin, startMin + 15), winStart), winStart + winSpan)
  const top = ((from - winStart) / winSpan) * 100
  const height = Math.max(((to - from) / winSpan) * 100, 1.5)
  return { top: `${top.toFixed(2)}%`, height: `${height.toFixed(2)}%` }
}

/** Vertical position (%) of the «now» line inside the 09:00–18:00 window of
 *  the display zone `tz`, or null when `now` is outside the window or on
 *  another day — a line pinned to an edge would lie about «сейчас». The day
 *  key is the zoned one, matching the timeline's grid (not the raw UTC key). */
export function nowLineTop(now: Date, dateKey: string, tz = 'UTC'): number | null {
  if (dateKey !== zonedDayKey(now.toISOString(), tz)) return null
  const min = zonedMinuteOfDay(now.toISOString(), tz)
  const winStart = WORK_WINDOW_START_H * 60
  const winSpan = (WORK_WINDOW_END_H - WORK_WINDOW_START_H) * 60
  if (!Number.isFinite(min) || min < winStart || min > winStart + winSpan) return null
  return ((min - winStart) / winSpan) * 100
}

/** Hour gutter labels for the timeline (09..18). */
export function windowHours(): number[] {
  const out: number[] = []
  for (let h = WORK_WINDOW_START_H; h <= WORK_WINDOW_END_H; h++) out.push(h)
  return out
}

// ---- Vocabulary normalizers (unknown server values never crash a chip) ----

export function normalizeStatus(value: string | undefined): WorkTaskStatus {
  const s = (value ?? '').trim().toLowerCase() as WorkTaskStatus
  return WORK_TASK_STATUSES.includes(s) ? s : 'inbox'
}

export function normalizePriority(value: string | undefined): WorkTaskPriority {
  const p = (value ?? '').trim().toLowerCase() as WorkTaskPriority
  return WORK_TASK_PRIORITIES.includes(p) ? p : 'medium'
}

export function normalizeDeadlineType(value: string | undefined): DeadlineType {
  const d = (value ?? '').trim().toLowerCase() as DeadlineType
  return DEADLINE_TYPES.includes(d) ? d : 'none'
}

/** Statuses that count as «open work» (the task picker pool, «не завершена»). */
export const OPEN_STATUSES: WorkTaskStatus[] = ['inbox', 'proposed', 'ready', 'scheduled', 'in_progress', 'waiting', 'blocked', 'review']

export function isDoneStatus(value: string | undefined): boolean {
  const s = normalizeStatus(value)
  return s === 'done' || s === 'cancelled' || s === 'archived'
}

// ---- Task folding & sorting (the «Задачи» section) ----

/** Active-first display order: what the user does now floats to the top. */
export const ACTIVE_STATUS_ORDER: WorkTaskStatus[] = [
  'in_progress', 'ready', 'scheduled', 'waiting', 'blocked', 'review', 'inbox', 'proposed',
]

const PRIORITY_ORDER: WorkTaskPriority[] = ['critical', 'high', 'medium', 'low']

/** Split the loaded rows into active and completed (done / cancelled /
 *  archived) — completed fold behind an expander in the list. Client-side
 *  only: the server query semantics stay untouched. */
export function splitDoneTasks(tasks: WorkTask[] | null | undefined): { active: WorkTask[]; done: WorkTask[] } {
  const active: WorkTask[] = []
  const done: WorkTask[] = []
  for (const task of tasks ?? []) (isDoneStatus(task.status) ? done : active).push(task)
  return { active, done }
}

/** Active tasks sorted for display: first by the status order above, then by
 *  the earliest deadline (undated last), then by priority. Ties keep the
 *  server order (the sort is stable). */
export function sortActiveTasks(tasks: WorkTask[]): WorkTask[] {
  return [...tasks].sort((a, b) => {
    const sa = ACTIVE_STATUS_ORDER.indexOf(normalizeStatus(a.status))
    const sb = ACTIVE_STATUS_ORDER.indexOf(normalizeStatus(b.status))
    if (sa !== sb) return (sa < 0 ? ACTIVE_STATUS_ORDER.length : sa) - (sb < 0 ? ACTIVE_STATUS_ORDER.length : sb)
    const da = a.deadline ? new Date(a.deadline).getTime() : Number.POSITIVE_INFINITY
    const db = b.deadline ? new Date(b.deadline).getTime() : Number.POSITIVE_INFINITY
    if (da !== db) return da - db
    const pa = PRIORITY_ORDER.indexOf(normalizePriority(a.priority))
    const pb = PRIORITY_ORDER.indexOf(normalizePriority(b.priority))
    return (pa < 0 ? PRIORITY_ORDER.length : pa) - (pb < 0 ? PRIORITY_ORDER.length : pb)
  })
}

// ---- Deadlines ----

export type DeadlineState = 'overdue' | 'today' | 'future'

/** Deadline vs the «today» day key (YYYY-MM-DD); null when undated or done.
 *  Timestamps read their calendar day in `tz` (the viewer's zone); a bare
 *  date key IS the day — converting it would shift date-only deadlines. */
export function deadlineState(deadline: string | null | undefined, done: boolean, today: string, tz = 'UTC'): DeadlineState | null {
  if (!deadline || done) return null
  const key = /^\d{4}-\d{2}-\d{2}$/.test(deadline) ? deadline.slice(0, 10) : zonedDayKey(deadline, tz)
  if (!key) return null
  if (key < today) return 'overdue'
  if (key === today) return 'today'
  return 'future'
}

/** «+1 день» postpone: +24h on an existing deadline, else null stays null. */
export function shiftDeadline(deadline: string | null | undefined, days = 1): string | null {
  if (!deadline) return null
  const d = new Date(deadline)
  if (Number.isNaN(d.getTime())) return null
  d.setTime(d.getTime() + days * 24 * 60 * 60 * 1000)
  return d.toISOString()
}

/** Build the time input value «HH:MM» for a task's scheduled start, read in
 *  the display zone `tz`. */
export function scheduledStartClock(task: WorkTask, tz = 'UTC'): string {
  return clockLabel(task.scheduled_start, tz) || '09:00'
}

/** duration minutes → the scheduled_end ISO for a date+clock start, where the
 *  clock reads wall time in the display zone `tz`. */
export function scheduledEndISO(date: string, startClock: string, minutes: number, tz = 'UTC'): string | null {
  const startISO = zonedToISO(date, clockMinutes(startClock || '09:00'), tz)
  if (!startISO || !Number.isFinite(minutes) || minutes <= 0) return null
  return new Date(new Date(startISO).getTime() + minutes * 60 * 1000).toISOString()
}

// ---- Inbox grouping & proposal provenance ----

export interface InboxGroup {
  key: string
  items: InboxItem[]
}

export interface InboxSections {
  groups: InboxGroup[]
  flat: InboxItem[]
}

/** Items with a group_key collapse into one group per key («одно обсуждение —
 *  одна пачка»); the rest stay a flat list of open items. Groups keep the
 *  first-seen order; items keep the server order. */
export function groupInboxItems(items: InboxItem[] | null | undefined): InboxSections {
  const groups: InboxGroup[] = []
  const byKey = new Map<string, InboxGroup>()
  const flat: InboxItem[] = []
  for (const item of items ?? []) {
    const key = (item.group_key ?? '').trim()
    if (!key) {
      flat.push(item)
      continue
    }
    let group = byKey.get(key)
    if (!group) {
      group = { key, items: [] }
      byKey.set(key, group)
      groups.push(group)
    }
    group.items.push(item)
  }
  return { groups, flat }
}

/** Provenance record for a suggested attribute (proposal.fields[] match by
 *  field name) — absent means no explicit provenance, treated as an AI
 *  assumption downstream. */
export function findFieldMeta(proposal: InboxProposal | null | undefined, field: string): ProposalField | undefined {
  return proposal?.fields?.find((f) => f.field === field)
}

// ---- Task filtering (the TaskList filter bar) ----

/** Filters → the GET /v1/dashboard/tasks query (audit §4 «Задачи»). The tag
 *  filter joins with commas — the backend ANDs them (§7.1). */
export function buildTaskQuery(filters: TaskFilters, limit = 50, offset = 0): WorkTaskQuery {
  const query: WorkTaskQuery = { limit, offset }
  if (filters.statuses.length > 0) query.status = filters.statuses.join(',')
  if (filters.quick) query.due = filters.quick
  if (filters.project) query.project = filters.project
  if (filters.q.trim()) query.q = filters.q.trim()
  if (filters.tags && filters.tags.length > 0) query.tag = filters.tags.join(',')
  if (filters.participant) query.participant = filters.participant
  return query
}

// ---- Calendar keys (week grid, переносы) ----

/** Mon..Sun day keys of the ISO week containing `dateKey`. */
export function weekDays(dateKey: string): string[] {
  const d = new Date(`${dateKey}T00:00:00Z`)
  if (Number.isNaN(d.getTime())) return []
  const dow = (d.getUTCDay() + 6) % 7 // Mon = 0 … Sun = 6
  const monday = new Date(d.getTime() - dow * 24 * 60 * 60 * 1000)
  const out: string[] = []
  for (let i = 0; i < 7; i++) {
    out.push(new Date(monday.getTime() + i * 24 * 60 * 60 * 1000).toISOString().slice(0, 10))
  }
  return out
}

/** Shift a YYYY-MM-DD day key by whole days («На завтра», «+1 неделя»). */
export function shiftDateKey(dateKey: string, days: number): string {
  const d = new Date(`${dateKey}T00:00:00Z`)
  if (Number.isNaN(d.getTime())) return dateKey
  d.setUTCDate(d.getUTCDate() + days)
  return d.toISOString().slice(0, 10)
}

// ---- Tag catalogs (§7.1) ----

/** Merge tag catalogs (task tags + artifact tags) — deduped, counts summed,
 *  most-used first (alpha as the tiebreak). */
export function mergeTagCatalogs(...sources: Array<Array<{ tag: string; count: number }> | null | undefined>): WorkTag[] {
  const byTag = new Map<string, number>()
  for (const source of sources) {
    for (const row of source ?? []) {
      const tag = (row.tag ?? '').trim()
      if (!tag) continue
      byTag.set(tag, (byTag.get(tag) ?? 0) + (Number.isFinite(row.count) ? row.count : 0))
    }
  }
  return [...byTag.entries()]
    .map(([tag, count]) => ({ tag, count }))
    .sort((a, b) => b.count - a.count || a.tag.localeCompare(b.tag))
}

// ---- Collaborative views (§7.6) ----

export interface ParticipantGroup {
  user_id: string
  name: string
  tasks: WorkTask[]
}

/** «По участникам» grouping: rows under participant headers. The list rows
 *  carry the owner (and creator) only — no per-task participant arrays — so
 *  the header key is owner_id (fallback created_by); the `firstUserID`
 *  group (the current viewer) renders first, the rest keep first-seen order. */
export function groupTasksByParticipant(tasks: WorkTask[], firstUserID?: string): ParticipantGroup[] {
  const byUser = new Map<string, ParticipantGroup>()
  for (const task of tasks ?? []) {
    const userID = task.owner_id || task.created_by || ''
    let group = byUser.get(userID)
    if (!group) {
      group = { user_id: userID, name: task.owner_name || userID, tasks: [] }
      byUser.set(userID, group)
    }
    group.tasks.push(task)
  }
  const groups = [...byUser.values()]
  if (firstUserID) {
    groups.sort((a, b) => (a.user_id === firstUserID ? -1 : b.user_id === firstUserID ? 1 : 0))
  }
  return groups
}

// ---- Daily review digest (§7.3) ----

export interface ReviewSection {
  count: number
  items: ReviewRow[]
}

/** Normalize a review section: the contract leaves done/remaining/to_move/
 *  new_commitments row shapes open — accept a row list, a bare count or
 *  absence and degrade to a count-only section. */
export function reviewSection(value: unknown): ReviewSection {
  if (Array.isArray(value)) {
    const items: ReviewRow[] = value
      .map((row) => {
        if (row && typeof row === 'object') {
          const r = row as Record<string, unknown>
          const taskID = typeof r.task_id === 'string' ? r.task_id : typeof r.id === 'string' ? r.id : ''
          const title = typeof r.title === 'string' ? r.title : taskID
          return { task_id: taskID, title, status: typeof r.status === 'string' ? r.status : undefined, reason: typeof r.reason === 'string' ? r.reason : undefined } as ReviewRow
        }
        return { task_id: '', title: String(row ?? '') } as ReviewRow
      })
      .filter((row) => row.title !== '' || row.task_id !== '')
    return { count: items.length, items }
  }
  if (typeof value === 'number' && Number.isFinite(value)) return { count: value, items: [] }
  return { count: 0, items: [] }
}
