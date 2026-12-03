import type { CSSProperties, ReactNode } from 'react'
import { chipInListStyle, chipStyle, type ChipTone } from './styles'
import { deadlineState, formatHM, normalizeDeadlineType, normalizePriority, normalizeStatus, todayKey } from './helpers'
import { zonedDayKey } from './dayTime'
import { browserTimeZone } from './timezones'
import { describeDay } from './smartInput'
import { BLOCK_COLOR } from './blocks'
import type { WorkdayLoad } from './types'
import { useI18n, useT } from '../i18n'

// Compact chip vocabulary shared by FocusDay, DayPlan, Inbox, TaskCard.

export function statusLabelKey(status: string): string {
  return `workday.status_${normalizeStatus(status)}`
}

export function priorityLabelKey(priority: string): string {
  return `workday.priority_${normalizePriority(priority)}`
}

export function deadlineTypeLabelKey(type: string): string {
  return `workday.deadline_type_${normalizeDeadlineType(type)}`
}

export function classLabelKey(classification: string): string {
  return `workday.class_${classification}`
}

export function stateLabelKey(state: string): string {
  return `workday.state_${state}`
}

const STATUS_TONE: Record<string, ChipTone> = {
  inbox: 'neutral',
  proposed: 'muted',
  ready: 'teal',
  scheduled: 'teal',
  in_progress: 'teal',
  waiting: 'warn',
  blocked: 'danger',
  review: 'warn',
  done: 'muted',
  cancelled: 'muted',
  archived: 'muted',
}

const PRIORITY_TONE: Record<string, ChipTone> = {
  critical: 'danger',
  high: 'warn',
  medium: 'neutral',
  low: 'muted',
}

export function Chip({ tone, children, title, style }: { tone?: ChipTone; children: ReactNode; title?: string; style?: CSSProperties }) {
  return <span style={{ ...chipStyle(tone), ...style }} title={title}>{children}</span>
}

export function StatusChip({ status }: { status: string }) {
  const t = useT()
  // Status chips keep their semantic colors at a smaller visual weight in
  // lists — the row's content must out-shine its metadata.
  return <Chip tone={STATUS_TONE[normalizeStatus(status)] ?? 'neutral'} style={chipInListStyle}>{t(statusLabelKey(status))}</Chip>
}

export function PriorityChip({ priority }: { priority: string }) {
  const t = useT()
  return <Chip tone={PRIORITY_TONE[normalizePriority(priority)] ?? 'neutral'}>{t(priorityLabelKey(priority))}</Chip>
}

/** Deadline chip: the date in the UI culture («пт, 5 дек») + the
 *  deadline_type marker (жёсткий/целевой/…); overdue turns red, due today teal.
 *  Timestamp deadlines read their calendar day in the viewer's zone; a bare
 *  date key is shown as-is (it IS the day). */
export function DeadlineChip({ deadline, deadlineType, done, today }: {
  deadline: string | null | undefined
  deadlineType?: string
  done?: boolean
  today: string
}) {
  const t = useT()
  const { locale } = useI18n()
  const tz = browserTimeZone()
  if (!deadline) return null
  const state = deadlineState(deadline, !!done, today, tz)
  const type = normalizeDeadlineType(deadlineType)
  const day = /^\d{4}-\d{2}-\d{2}$/.test(deadline) ? deadline.slice(0, 10) : (zonedDayKey(deadline, tz) || deadline.slice(0, 10))
  return (
    <Chip
      tone={state === 'overdue' ? 'danger' : state === 'today' ? 'teal' : 'neutral'}
      title={`${t('workday.field_deadline')} — ${day}${type !== 'none' ? ` · ${t(deadlineTypeLabelKey(type))}` : ''}`}
    >
      {DAY_KEY_RE.test(day) ? describeDay(day, today || todayKey(), locale) : day}
      {type !== 'none' && <span style={{ marginLeft: '0.25rem', opacity: 0.75 }}>{type === 'hard' ? '⚠' : type === 'target' ? '◎' : '~'}</span>}
    </Chip>
  )
}

const DAY_KEY_RE = /^\d{4}-\d{2}-\d{2}$/

export function ClassChip({ classification }: { classification: string }) {
  const t = useT()
  return <Chip tone="muted">{t(classLabelKey(classification))}</Chip>
}

export function StateChip({ state }: { state: string }) {
  const t = useT()
  const tone: ChipTone =
    state === 'failed' ? 'danger'
    : state === 'processing' ? 'teal'
    : state === 'needs_clarification' ? 'warn'
    : 'neutral'
  return <Chip tone={tone}>{t(stateLabelKey(state))}</Chip>
}

/** «загрузка: 5:30 / 8ч» — compact load summary with the overload warning. */
export function LoadChip({ load }: { load: WorkdayLoad }) {
  const t = useT()
  return (
    <span
      data-load-overloaded={load.overloaded ? 'true' : 'false'}
      title={t('workday.load_hint', {
        scheduled: String(load.scheduled_minutes),
        estimated: String(load.estimated_minutes),
        committed: String(load.committed_minutes),
      })}
      style={{ display: 'inline-flex', alignItems: 'center', gap: '0.35rem', fontSize: '0.72rem', color: load.overloaded ? 'var(--tm-danger)' : 'var(--tm-text-3)' }}
    >
      {t('workday.load_chip', { used: formatHM(load.committed_minutes), cap: t('workday.hours', { h: String(Math.round(load.capacity_minutes / 60)) }) })}
      {load.overloaded && <Chip tone="danger">{t('workday.load_overloaded')}</Chip>}
    </span>
  )
}

/** Day-load bar (DayPlan): planned / estimated / actual vs capacity, red when
 *  overloaded, with the meeting segment (§8.4 meeting_minutes) in the meeting
 *  accent. The headline and the chip above (LoadChip) show the COMMITTED
 *  minutes — sessions + busy meetings + due-work estimates — so a day full of
 *  meetings reads as loaded and every surface shows the same number. */
export function LoadBar({ load }: { load: WorkdayLoad }) {
  const t = useT()
  const meeting = load.meeting_minutes ?? 0
  const pct = load.capacity_minutes > 0 ? Math.min(100, Math.round((100 * load.scheduled_minutes) / load.capacity_minutes)) : 0
  const meetingPct = load.capacity_minutes > 0 ? Math.min(100, Math.round((100 * meeting) / load.capacity_minutes)) : 0
  return (
    <div style={{ marginTop: '0.45rem' }}>
      <div data-testid="load-headline" style={{ fontSize: '0.72rem', color: 'var(--tm-text-3)', marginBottom: '0.2rem' }}>
        {t('workday.load_bar', { used: formatHM(load.committed_minutes), cap: t('workday.hours', { h: String(Math.round(load.capacity_minutes / 60)) }) })}
      </div>
      <div style={{ height: 6, borderRadius: 999, background: 'var(--tm-raised)', overflow: 'hidden', display: 'flex' }}>
        <div style={{ height: '100%', width: `${pct}%`, borderRadius: 999, background: load.overloaded ? 'var(--tm-danger)' : 'var(--tm-teal, #4fbdba)' }} />
        {meetingPct > 0 && (
          <div
            data-testid="load-meetings-segment"
            title={t('workday.load_meetings_hint')}
            style={{ height: '100%', width: `${meetingPct}%`, background: BLOCK_COLOR.meeting, opacity: 0.85 }}
          />
        )}
      </div>
      <div data-testid="load-numbers" style={{ display: 'flex', gap: '0.6rem', flexWrap: 'wrap', fontSize: '0.7rem', color: 'var(--tm-text-2)', marginTop: '0.22rem' }}>
        <span title={t('workday.load_planned_hint')}>{t('workday.load_planned')}: {formatHM(load.scheduled_minutes)}</span>
        <span title={t('workday.load_estimated_hint')}>{t('workday.load_estimated')}: {formatHM(load.estimated_minutes)}</span>
        <span title={t('workday.load_actual_hint')}>{t('workday.load_actual')}: {formatHM(load.actual_minutes ?? null)}</span>
        <span>{t('workday.load_capacity')}: {formatHM(load.capacity_minutes)}</span>
        <span data-testid="load-meetings" title={t('workday.load_meetings_hint')}>{t('workday.load_meetings')}: {formatHM(load.meeting_minutes)}</span>
        {load.overloaded && <Chip tone="danger">{t('workday.load_overloaded')}</Chip>}
      </div>
    </div>
  )
}

/** Human-delegation lifecycle chip (§7.4): pending → accepted | rejected. */
export function DelegationStatusChip({ status }: { status: string | undefined }) {
  const t = useT()
  const tone: ChipTone = status === 'accepted' ? 'teal' : status === 'rejected' ? 'danger' : 'warn'
  return <Chip tone={tone} style={chipInListStyle}>{t(`workday.delegation_status_${status || 'pending'}`)}</Chip>
}

/** «делегирована» / «заблокирована» row indicators (§12.2). */
export function DelegatedChip() {
  const t = useT()
  return <Chip tone="teal" style={chipInListStyle}>{t('workday.delegated')}</Chip>
}

export function BlockedChip() {
  const t = useT()
  return <Chip tone="danger" style={chipInListStyle}>{t('workday.blocked')}</Chip>
}
