import { useCallback, useEffect, useRef, useState } from 'react'
import { Calendar, CheckmarkOutline, Close, Connect, OverflowMenuVertical, Renew, SplitScreen, Timeline as TimelineIcon, TrashCan } from '@carbon/icons-react'
import {
  createWorkTaskBlock, deleteWorkTaskBlock, updateWorkTask, updateWorkTaskBlock,
  workday as fetchWorkday, workdayReplan, workdayReplanApply,
  type ReplanProposal, type WorkConflict, type WorkTask, type WorkdayBlock,
  type WorkdayCalendarEvent, type WorkdayDayView, type WorkdayFree, type WorkdayLoad,
} from '../kernelApi'
import { useI18n } from '../i18n'
import { clockMinutes, zonedToMinuteISO } from './dayTime'
import { clockLabel, formatHM, nowLineTop, scheduledEndISO, scheduledStartClock, shiftDateKey, shiftDeadline, timelineSlot, windowHours } from './helpers'
import { utcOffsetLabel } from './timezones'
import {
  dayDropWindow, decodeDrag, dropDurationMinutes, dropWindow, encodeDrag, mergeWindows,
  ratioFromOffset, resizeWindow, shiftWindow, splitWindow, SNAP_MINUTES, BLOCK_COLOR,
  type DragPayload,
} from './blocks'
import { allDayEvents, busyEventsMissingFromBlocks, eventForBlock, freeEvents, isMeetingBlock } from './calendarView'
import { Chip, LoadBar } from './Chips'
import Conflicts from './Conflicts'
import WeekView from './WeekView'
import Popover, { MenuField, MenuRow } from './Popover'
import { cardStyle, checkboxStyle, errorStyle, iconButtonStyle, linkStyle, mutedStyle, rowCompactStyle, rowTitleStyle, sectionHeadStyle, sectionIconStyle, subHeadStyle, tinyInputStyle } from './styles'

// План дня (ТЗ §3.2/§6.3/§7.2/§7.3): the 09:00–18:00 timeline of the task
// blocks and free intervals with drag & drop (create / move / resize), block
// quick actions («Разделить»/«Объединить»/«Убрать», duration, переносы), the
// conflicts card, the day/week toggle, the load panel and the replan
// proposals. Blocks come from work_task_block (§7.2); a task scheduled
// without blocks renders one synthetic block (no id — its moves go through
// the task's scheduled_* mirror). The timeline reads wall clocks in `tz`
// (the display zone — WorkDay passes the browser zone; UTC is the contract
// default so the wire format of drops and labels stays deterministic).

function actionLabelKey(action: string): string {
  return `workday.replan_action_${action}`
}

function replanTarget(proposal: ReplanProposal): string {
  return [proposal.to_date, proposal.to_start, proposal.to_end].filter(Boolean).join(' ')
}

function minutesBetween(start: string, end: string): number {
  return Math.max(SNAP_MINUTES, Math.round((new Date(end).getTime() - new Date(start).getTime()) / 60000))
}

/** Rows shown in «Не распределено» before «ещё N». */
const UNSCHEDULED_LIMIT = 5

export default function DayPlan({ date, blocks, free, unscheduled, load, conflicts, calendar, tz = 'UTC', onChanged, onSelectDate, onOpenTask, titleOf }: {
  date: string
  blocks: WorkdayBlock[]
  free: WorkdayFree[]
  unscheduled: WorkTask[]
  load: WorkdayLoad
  conflicts?: WorkConflict[]
  /** Calendar events of the day (§8.4): busy ones render as read-only meeting
   *  blocks, free ones as hatched markers, all-day ones as a banner. */
  calendar?: WorkdayCalendarEvent[]
  /** Display timezone (IANA) of the timeline: gutter labels, positions, drops
   *  and the schedule input read wall clocks in it. UTC by contract default. */
  tz?: string
  onChanged?: () => void
  /** Week-grid day click → switch the day view to that date. */
  onSelectDate?: (date: string) => void
  /** Conflict / review links → scroll to + expand the task card. */
  onOpenTask?: (taskID: string) => void
  titleOf?: (taskID: string) => string | undefined
}) {
  const { t } = useI18n()
  const [span, setSpan] = useState<'day' | 'week'>('day')
  const [weekDaysData, setWeekDaysData] = useState<WorkdayDayView[]>([])
  const [schedulingId, setSchedulingId] = useState('')
  const [startClock, setStartClock] = useState('09:00')
  const [minutes, setMinutes] = useState(60)
  const [proposals, setProposals] = useState<ReplanProposal[] | null>(null)
  const [checked, setChecked] = useState<Record<string, boolean>>({})
  const [busy, setBusy] = useState('')
  const [selectedBlock, setSelectedBlock] = useState(-1)
  const [durationDraft, setDurationDraft] = useState(0)
  const [dragOver, setDragOver] = useState(false)
  const [error, setError] = useState('')
  const [unscheduledLimit, setUnscheduledLimit] = useState(UNSCHEDULED_LIMIT)
  const [now, setNow] = useState(() => new Date())
  const timelineRef = useRef<HTMLDivElement | null>(null)

  // The «now» line ticks every 30 s so the marker never goes stale mid-session.
  useEffect(() => {
    const timer = setInterval(() => setNow(new Date()), 30000)
    return () => { clearInterval(timer) }
  }, [])

  // Week grid data (пн–вс) — fetched lazily when the «Неделя» chip opens.
  useEffect(() => {
    if (span !== 'week') return
    let alive = true
    fetchWorkday(date, 'week', tz)
      .then((page) => { if (alive) setWeekDaysData(page.days ?? []) })
      .catch(() => { if (alive) setWeekDaysData([]) })
    return () => { alive = false }
  }, [span, date, tz])

  const openSchedule = useCallback((task: WorkTask) => {
    setSchedulingId(task.id)
    setStartClock(scheduledStartClock(task, tz))
    setMinutes(task.estimated_minutes && task.estimated_minutes > 0 ? task.estimated_minutes : 60)
  }, [tz])

  const applySchedule = useCallback(async (task: WorkTask) => {
    const start = zonedToMinuteISO(date, clockMinutes(startClock || '09:00'), tz)
    const end = scheduledEndISO(date, startClock, minutes, tz)
    if (!start || !end) return
    setBusy(task.id)
    try {
      // Blocks are the source of truth (§7.2) — scheduling creates one; the
      // task's scheduled_* mirror follows the first block server-side.
      await createWorkTaskBlock(task.id, {
        start,
        end,
        kind: 'task',
      })
      setSchedulingId('')
      onChanged?.()
    } catch (e) {
      // Inline control stays open for a retry; the reason is shown.
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }, [date, startClock, minutes, tz, onChanged])

  // ---- Block quick actions (§7.2) ----

  const runBlockOp = useCallback(async (fn: () => Promise<void>) => {
    setBusy('block')
    setError('')
    try {
      await fn()
      setSelectedBlock(-1)
      onChanged?.()
    } catch (e) {
      // The timeline keeps the previous truth; the reason is shown so the
      // click does not look ignored (retry is a new click).
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }, [onChanged])

  const selectBlock = useCallback((index: number) => {
    setSelectedBlock(index)
    const block = blocks[index]
    if (block) setDurationDraft(minutesBetween(block.start, block.end))
  }, [blocks])

  /** «Разделить»: PATCH the first half onto this block + POST the second. */
  const splitBlock = useCallback((block: WorkdayBlock) => {
    if (!block.id) return
    void runBlockOp(async () => {
      const halves = splitWindow({ start: block.start, end: block.end }, tz)
      if (!halves) return
      await updateWorkTaskBlock(block.id!, { start: halves[0].start, end: halves[0].end })
      await createWorkTaskBlock(block.task_id, { start: halves[1].start, end: halves[1].end, kind: block.kind, note: block.note })
    })
  }, [runBlockOp])

  /** «Объединить»: union with the task's next block — PATCH one + DELETE other. */
  const mergeBlock = useCallback((block: WorkdayBlock) => {
    if (!block.id) return
    const next = blocks
      .filter((b) => b.task_id === block.task_id && b.id && b.id !== block.id && new Date(b.start).getTime() >= new Date(block.end).getTime())
      .sort((a, b) => new Date(a.start).getTime() - new Date(b.start).getTime())[0]
    if (!next?.id) return
    void runBlockOp(async () => {
      const union = mergeWindows({ start: block.start, end: block.end }, { start: next.start, end: next.end })
      await updateWorkTaskBlock(block.id!, { start: union.start, end: union.end })
      await deleteWorkTaskBlock(next.id!)
    })
  }, [blocks, runBlockOp])

  /** «Убрать»: DELETE the block; a synthetic block clears the task mirror. */
  const removeBlock = useCallback((block: WorkdayBlock) => {
    void runBlockOp(async () => {
      if (block.id) await deleteWorkTaskBlock(block.id)
      else await updateWorkTask(block.task_id, { scheduled_start: null, scheduled_end: null })
    })
  }, [runBlockOp])

  /** Duration edit: PATCH the block's end (task mirror for synthetic). */
  const applyBlockDuration = useCallback((block: WorkdayBlock, mins: number) => {
    if (!Number.isFinite(mins) || mins <= 0) return
    const end = new Date(new Date(block.start).getTime() + mins * 60000).toISOString()
    void runBlockOp(async () => {
      if (block.id) await updateWorkTaskBlock(block.id, { end })
      else await updateWorkTask(block.task_id, { scheduled_start: block.start, scheduled_end: end })
    })
  }, [runBlockOp])

  /** Переносы for a block: «На завтра» / «+1 неделя» — block dates shift. */
  const postponeBlock = useCallback((block: WorkdayBlock, days: number) => {
    const win = shiftWindow({ start: block.start, end: block.end }, days)
    void runBlockOp(async () => {
      if (block.id) await updateWorkTaskBlock(block.id, { start: win.start, end: win.end })
      else await updateWorkTask(block.task_id, { scheduled_start: win.start, scheduled_end: win.end })
    })
  }, [runBlockOp])

  /** Переносы for a task row: deadline (and only the deadline) moves. */
  const postponeTask = useCallback((task: WorkTask, days: number) => {
    const deadline = shiftDeadline(task.deadline, days) ?? zonedToMinuteISO(shiftDateKey(date, days), 18 * 60, tz)
    const keepType = task.deadline_type && task.deadline_type !== 'none' && task.deadline_type !== 'suggested'
    void runBlockOp(() => updateWorkTask(task.id, {
      deadline,
      deadline_type: keepType ? task.deadline_type : 'target',
    }).then(() => undefined))
  }, [date, tz, runBlockOp])

  // ---- Drag & drop (native HTML5) ----

  const dropAt = useCallback(async (payload: DragPayload, targetDate: string, ratio: number) => {
    setBusy('drop')
    try {
      if (payload.kind === 'task') {
        const win = dropWindow(targetDate, ratio, payload.durationMinutes, tz)
        await createWorkTaskBlock(payload.taskId, { start: win.start, end: win.end, kind: 'task' })
      } else if (payload.kind === 'move') {
        const win = dropWindow(targetDate, ratio, minutesBetween(payload.start, payload.end), tz)
        if (payload.blockId) await updateWorkTaskBlock(payload.blockId, { start: win.start, end: win.end })
        else await updateWorkTask(payload.taskId, { scheduled_start: win.start, scheduled_end: win.end })
      } else if (payload.kind === 'resize') {
        const to = dropWindow(targetDate, ratio, SNAP_MINUTES, tz).start
        const win = resizeWindow({ start: payload.start, end: payload.end }, payload.edge, to, tz)
        if (payload.blockId) await updateWorkTaskBlock(payload.blockId, { start: win.start, end: win.end })
        else await updateWorkTask(payload.taskId, { scheduled_start: win.start, scheduled_end: win.end })
      }
      onChanged?.()
    } catch {
      // The row keeps its old slot; the drag can be retried.
    } finally {
      setBusy('')
    }
  }, [tz, onChanged])

  const onTimelineDrop = useCallback((e: React.DragEvent) => {
    e.preventDefault()
    setDragOver(false)
    const payload = decodeDrag(e.dataTransfer.getData('text/plain'))
    if (!payload) return
    const rect = timelineRef.current?.getBoundingClientRect()
    const ratio = ratioFromOffset(e.clientY, rect?.top ?? 0, rect?.height ?? 1)
    void dropAt(payload, date, ratio)
  }, [dropAt, date])

  const onDropDay = useCallback((dayDate: string, payload: DragPayload) => {
    void (async () => {
      setBusy('drop')
      try {
        if (payload.kind === 'resize') return
        const win = dayDropWindow(dayDate, payload.kind === 'task' ? payload.durationMinutes : minutesBetween(payload.start, payload.end), tz)
        if (payload.kind === 'task') {
          await createWorkTaskBlock(payload.taskId, { start: win.start, end: win.end, kind: 'task' })
        } else {
          if (payload.blockId) await updateWorkTaskBlock(payload.blockId, { start: win.start, end: win.end })
          else await updateWorkTask(payload.taskId, { scheduled_start: win.start, scheduled_end: win.end })
        }
        onChanged?.()
      } catch {
        // Retry is a new drop.
      } finally {
        setBusy('')
      }
    })()
  }, [tz, onChanged])

  const runReplan = useCallback(async () => {
    setBusy('replan')
    try {
      const { proposals: next } = await workdayReplan(date, tz)
      setProposals(next ?? [])
      setChecked(Object.fromEntries((next ?? []).map((p) => [p.id, true])))
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
      setProposals([])
    } finally {
      setBusy('')
    }
  }, [date, tz])

  const applyProposals = useCallback(async (chosen: ReplanProposal[]) => {
    if (chosen.length === 0) return
    setBusy('apply')
    try {
      await workdayReplanApply(chosen)
      setProposals((prev) => (prev ?? []).filter((p) => !chosen.some((c) => c.id === p.id)))
      onChanged?.()
    } catch (e) {
      // Keep the proposals listed — apply is idempotent, retry is safe.
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }, [])

  const hours = windowHours()
  const spanH = hours.length - 1
  const nowTop = nowLineTop(now, date, tz)
  const calEvents = calendar ?? []
  const allDay = allDayEvents(calEvents)
  const freeEv = freeEvents(calEvents)
  // Busy events the aggregate did not mirror as blocks — rendered read-only
  // too (deduped), so occupancy never disappears from the timeline.
  const extraMeetings = busyEventsMissingFromBlocks(blocks, calEvents)
  const selected = selectedBlock >= 0 ? blocks[selectedBlock] : undefined
  const selectedNext = selected
    ? blocks
        .filter((b) => b.task_id === selected.task_id && b.id && b.id !== selected.id && new Date(b.start).getTime() >= new Date(selected.end).getTime())
        .sort((a, b) => new Date(a.start).getTime() - new Date(b.start).getTime())[0]
    : undefined
  // An empty day (no blocks, no meetings) swaps the 09:00–18:00 timeline for
  // ONE compact line — the line stays a drop target, so dragging a task out of
  // «Не распределено» still creates its block.
  const dayEmpty = blocks.length === 0 && extraMeetings.length === 0

  return (
    <section style={cardStyle}>
      <div style={sectionHeadStyle}>
        <TimelineIcon size={15} style={sectionIconStyle} />
        {t('workday.plan_title')}
        <span
          data-testid="plan-tz"
          title={t('workday.plan_tz_hint')}
          style={{ fontSize: '0.62rem', fontWeight: 500, color: 'var(--tm-text-3)', border: '1px solid var(--tm-border)', borderRadius: 999, padding: '0 0.45rem', marginLeft: '0.25rem', whiteSpace: 'nowrap' }}
        >
          {utcOffsetLabel(tz) || tz}
        </span>
        <span style={{ display: 'inline-flex', gap: '0.3rem', marginLeft: '0.45rem' }}>
          <button type="button" data-testid="span-day" onClick={() => setSpan('day')} style={linkStyle}>
            <Chip tone={span === 'day' ? 'teal' : 'muted'}>{t('workday.plan_day')}</Chip>
          </button>
          <button type="button" data-testid="span-week" onClick={() => setSpan('week')} style={linkStyle}>
            <Chip tone={span === 'week' ? 'teal' : 'muted'}>{t('workday.plan_week')}</Chip>
          </button>
        </span>
        <span style={{ flex: 1 }} />
        <button
          type="button"
          data-testid="replan-run"
          disabled={busy !== ''}
          title={t('workday.replan')}
          onClick={() => void runReplan()}
          style={iconButtonStyle}
        >
          {busy === 'replan' ? <span className="spinner spinner-sm" /> : <Renew size={14} />}
        </button>
      </div>

      {error && <div style={errorStyle}>{error}</div>}

      {/* Conflicts (§7.3) — warnings above the timeline with task links and
          the replan action (the proposals themselves render below). */}
      <Conflicts conflicts={conflicts ?? []} date={date} onOpenTask={onOpenTask} titleOf={titleOf} onReplan={runReplan} replanBusy={busy === 'replan'} />

      {span === 'week' ? (
        <WeekView
          days={weekDaysData}
          selectedDate={date}
          onSelectDate={(d) => onSelectDate?.(d)}
          onDropDay={onDropDay}
        />
      ) : (
        <>
          {/* All-day events (§8.4): a slim banner above the timeline — outside
              the free/busy math. */}
          {allDay.length > 0 && (
            <div
              data-testid="all-day-banner"
              style={{ display: 'flex', alignItems: 'center', gap: '0.45rem', flexWrap: 'wrap', marginBottom: '0.35rem', padding: '0.2rem 0.5rem', border: '1px solid var(--tm-border)', borderRadius: 6, background: 'var(--tm-raised)', fontSize: '0.72rem' }}
            >
              <Chip tone="muted">{t('workday.all_day')}</Chip>
              {allDay.map((ev) => (
                <span key={ev.id} data-testid="all-day-event" style={{ color: 'var(--tm-text-2)' }}>{ev.title}</span>
              ))}
            </div>
          )}
          {/* The working window timeline: hour lines, free intervals, blocks —
              or the one-line empty state (still a drop target). */}
          {dayEmpty ? (
            <div
              ref={timelineRef}
              data-testid="plan-empty"
              onDragOver={(e) => { e.preventDefault(); setDragOver(true) }}
              onDragLeave={() => setDragOver(false)}
              onDrop={onTimelineDrop}
              style={{ display: 'flex', alignItems: 'center', gap: '0.6rem', flexWrap: 'wrap', padding: '0.42rem 0.6rem', border: `1px solid ${dragOver ? 'var(--tm-teal, #4fbdba)' : 'var(--tm-border)'}`, borderRadius: 8, background: 'var(--tm-raised)', fontSize: '0.78rem' }}
            >
              <span style={{ color: 'var(--tm-text-3)' }}>{t('workday.plan_empty')}</span>
              <span style={{ flex: 1 }} />
              <button type="button" data-testid="replan-empty" disabled={busy !== ''} onClick={() => void runReplan()} style={linkStyle}>
                {t('workday.replan')}
              </button>
            </div>
          ) : (
          <>
          <div
            ref={timelineRef}
            data-testid="day-timeline"
            onDragOver={(e) => { e.preventDefault(); setDragOver(true) }}
            onDragLeave={() => setDragOver(false)}
            onDrop={onTimelineDrop}
            style={{ position: 'relative', height: 320, border: `1px solid ${dragOver ? 'var(--tm-teal, #4fbdba)' : 'var(--tm-border)'}`, borderRadius: 8, background: 'var(--tm-raised)', overflow: 'hidden' }}
          >
            {hours.map((h) => (
              <div key={h} style={{ position: 'absolute', top: `${((h - hours[0]) / spanH) * 100}%`, left: 0, right: 0, borderTop: '1px solid var(--tm-border)' }}>
                <span style={{ fontSize: '0.62rem', color: 'var(--tm-text-3)', marginLeft: 4 }}>{String(h).padStart(2, '0')}:00</span>
              </div>
            ))}
            {free.map((interval, i) => {
              const slot = timelineSlot(interval.start, interval.end, tz)
              if (!slot) return null
              return (
                <div
                  key={`free-${i}`}
                  title={`${t('workday.plan_free')} ${clockLabel(interval.start, tz)}–${clockLabel(interval.end, tz)}`}
                  style={{ position: 'absolute', ...slot, left: 44, right: 6, border: '1px dashed var(--tm-border)', borderRadius: 4, background: 'var(--tm-surface-2)' }}
                />
              )
            })}
            {/* Free calendar events (busy: false, §8.2): hatched markers in
                the gap — clearly not occupancy. */}
            {freeEv.map((ev, i) => {
              const slot = timelineSlot(ev.start, ev.end, tz)
              if (!slot) return null
              return (
                <div
                  key={`cal-free-${ev.id || i}`}
                  data-testid={`free-event-${i}`}
                  data-free-event="true"
                  title={`${ev.title} · ${clockLabel(ev.start, tz)}–${clockLabel(ev.end, tz)} · ${t('workday.calendar_free_event')}`}
                  style={{
                    position: 'absolute', ...slot, left: 44, right: 6,
                    border: '1px dashed var(--tm-text-3)', borderRadius: 4,
                    background: 'repeating-linear-gradient(45deg, transparent, transparent 4px, var(--tm-surface-2) 4px, var(--tm-surface-2) 8px)',
                    display: 'flex', alignItems: 'center', padding: '0 0.35rem',
                    fontSize: '0.62rem', color: 'var(--tm-text-3)', opacity: 0.75,
                    overflow: 'hidden', whiteSpace: 'nowrap', textOverflow: 'ellipsis',
                  }}
                >
                  {ev.title}
                </div>
              )
            })}
            {blocks.map((block, i) => {
              const slot = timelineSlot(block.start, block.end, tz)
              if (!slot) return null
              // Calendar meetings (§8.4) are read-only: no drag, no resize,
              // no delete — just the accent block, the «встреча» chip and the
              // location of the underlying calendar event.
              const meeting = isMeetingBlock(block)
              const location = meeting ? eventForBlock(block, calEvents)?.location : undefined
              return (
                <div
                  key={block.id || block.task_id || `block-${i}`}
                  data-testid={`timeline-block-${i}`}
                  {...(meeting ? { 'data-meeting': 'true' } : {
                    draggable: true,
                    onDragStart: (e: React.DragEvent) => {
                      e.dataTransfer.setData('text/plain', encodeDrag({
                        kind: 'move', blockId: block.id, taskId: block.task_id, start: block.start, end: block.end,
                      }))
                    },
                    onClick: () => selectBlock(i),
                  })}
                  title={meeting
                    ? `${block.title} · ${clockLabel(block.start, tz)}–${clockLabel(block.end, tz)} · ${t('workday.meeting_readonly')}`
                    : `${block.title} · ${clockLabel(block.start, tz)}–${clockLabel(block.end, tz)}`}
                  style={{
                    position: 'absolute', ...slot, left: 44, right: 6,
                    background: BLOCK_COLOR[block.kind] ?? 'var(--tm-info)',
                    opacity: 0.85, borderRadius: 4, padding: '0.12rem 0.35rem',
                    fontSize: '0.68rem', color: 'var(--tm-white)', overflow: 'hidden',
                    whiteSpace: 'nowrap', textOverflow: 'ellipsis',
                    cursor: meeting ? 'default' : 'grab',
                    outline: !meeting && selectedBlock === i ? '2px solid var(--tm-text)' : undefined,
                  }}
                >
                  <span style={{ opacity: 0.85, marginRight: '0.3rem' }}>{clockLabel(block.start, tz)}</span>
                  {block.title}
                  {meeting && (
                    <span style={{ marginLeft: '0.35rem', fontSize: '0.58rem', fontWeight: 600, borderRadius: 999, padding: '0.02rem 0.4rem', background: 'rgba(255,255,255,0.28)', color: 'var(--tm-white)' }}>
                      {t('workday.meeting_chip')}
                    </span>
                  )}
                  {meeting && location && (
                    <span style={{ opacity: 0.85, marginLeft: '0.35rem' }}>{location}</span>
                  )}
                  {/* Edge resize handles (§7.2: PATCH start / end) — task
                      blocks only, meetings are read-only. */}
                  {!meeting && (
                    <>
                      <div
                        data-testid="resize-handle"
                        draggable
                        onDragStart={(e) => {
                          e.stopPropagation()
                          e.dataTransfer.setData('text/plain', encodeDrag({
                            kind: 'resize', blockId: block.id, taskId: block.task_id, start: block.start, end: block.end, edge: 'start',
                          }))
                        }}
                        title={t('workday.block_resize')}
                        style={{ position: 'absolute', top: 0, left: 0, right: 0, height: 5, cursor: 'ns-resize' }}
                      />
                      <div
                        data-testid="resize-handle"
                        draggable
                        onDragStart={(e) => {
                          e.stopPropagation()
                          e.dataTransfer.setData('text/plain', encodeDrag({
                            kind: 'resize', blockId: block.id, taskId: block.task_id, start: block.start, end: block.end, edge: 'end',
                          }))
                        }}
                        title={t('workday.block_resize')}
                        style={{ position: 'absolute', bottom: 0, left: 0, right: 0, height: 5, cursor: 'ns-resize' }}
                      />
                    </>
                  )}
                </div>
              )
            })}
            {/* Busy calendar events with no meeting block yet (§8.4) — the
                same read-only meeting material. */}
            {extraMeetings.map((ev) => {
              const slot = timelineSlot(ev.start, ev.end, tz)
              if (!slot) return null
              return (
                <div
                  key={`cal-${ev.id}`}
                  data-testid={`timeline-meeting-${ev.id}`}
                  data-meeting="true"
                  title={`${ev.title} · ${clockLabel(ev.start, tz)}–${clockLabel(ev.end, tz)} · ${t('workday.meeting_readonly')}`}
                  style={{
                    position: 'absolute', ...slot, left: 44, right: 6,
                    background: BLOCK_COLOR.meeting,
                    opacity: 0.85, borderRadius: 4, padding: '0.12rem 0.35rem',
                    fontSize: '0.68rem', color: 'var(--tm-white)', overflow: 'hidden',
                    whiteSpace: 'nowrap', textOverflow: 'ellipsis', cursor: 'default',
                  }}
                >
                  <span style={{ opacity: 0.85, marginRight: '0.3rem' }}>{clockLabel(ev.start, tz)}</span>
                  {ev.title}
                  <span style={{ marginLeft: '0.35rem', fontSize: '0.58rem', fontWeight: 600, borderRadius: 999, padding: '0.02rem 0.4rem', background: 'rgba(255,255,255,0.28)', color: 'var(--tm-white)' }}>
                    {t('workday.meeting_chip')}
                  </span>
                  {ev.location && <span style={{ opacity: 0.85, marginLeft: '0.35rem' }}>{ev.location}</span>}
                </div>
              )
            })}
            {/* «Сейчас» (Google-Calendar style): a red line + time chip over
                the gutter, so it's clear what should be happening right now.
                Hidden outside the shown day / working window; click/drag-safe
                (pointerEvents: none). */}
            {nowTop !== null && (
              <div
                data-testid="now-line"
                style={{ position: 'absolute', top: `${nowTop.toFixed(2)}%`, left: 0, right: 0, borderTop: '2px solid var(--tm-danger, #da1e28)', pointerEvents: 'none' }}
              >
                <span style={{ position: 'absolute', left: 2, top: 0, transform: 'translateY(-50%)', fontSize: '0.58rem', fontWeight: 600, color: 'var(--tm-white)', background: 'var(--tm-danger, #da1e28)', borderRadius: 999, padding: '0 0.3rem', lineHeight: 1.4 }}>
                  {clockLabel(now.toISOString(), tz)}
                </span>
              </div>
            )}
          </div>
          <LoadBar load={load} />

          {/* Block quick actions (§7.2): one compact strip — title, clock,
              icon buttons (split / merge / duration / remove) and the переносы
              in a «⋯» popover. Tooltips carry the labels. */}
          {selected && (
            <div data-testid="block-actions" style={{ display: 'flex', alignItems: 'center', gap: '0.35rem', margin: '0.45rem 0', padding: '0.3rem 0.5rem', border: '1px solid var(--tm-border)', borderRadius: 6, background: 'var(--tm-raised)', fontSize: '0.78rem' }}>
              <span style={{ fontWeight: 600, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', minWidth: 0 }}>{selected.title}</span>
              <span style={{ ...mutedStyle, flexShrink: 0 }}>{clockLabel(selected.start, tz)}–{clockLabel(selected.end, tz)}</span>
              <span style={{ flex: 1 }} />
              <button
                type="button"
                data-testid="block-split"
                disabled={busy !== '' || !selected.id || minutesBetween(selected.start, selected.end) < SNAP_MINUTES * 2}
                title={t('workday.block_split_hint')}
                onClick={() => splitBlock(selected)}
                style={iconButtonStyle}
              >
                <SplitScreen size={15} />
              </button>
              <button
                type="button"
                data-testid="block-merge"
                disabled={busy !== '' || !selected.id || !selectedNext?.id}
                title={t('workday.block_merge_hint')}
                onClick={() => mergeBlock(selected)}
                style={iconButtonStyle}
              >
                <Connect size={15} />
              </button>
              <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.2rem' }}>
                <input
                  type="number" min={5} step={5}
                  value={durationDraft}
                  onChange={(e) => setDurationDraft(Number(e.target.value))}
                  aria-label={t('workday.plan_duration')}
                  title={t('workday.plan_duration')}
                  style={{ ...tinyInputStyle, width: '3.6rem', padding: '0.1rem 0.25rem' }}
                />
                <button
                  type="button"
                  data-testid="block-duration"
                  disabled={busy !== '' || durationDraft <= 0}
                  title={t('workday.block_duration_apply')}
                  onClick={() => applyBlockDuration(selected, durationDraft)}
                  style={iconButtonStyle}
                >
                  {busy === 'block' ? <span className="spinner spinner-sm" /> : <CheckmarkOutline size={15} />}
                </button>
              </span>
              <Popover
                testId="block-postpone"
                trigger={({ onClick }) => (
                  <button type="button" data-testid="block-postpone-toggle" disabled={busy !== ''} title={t('workday.task_postpone')} onClick={onClick} style={iconButtonStyle}>
                    <Calendar size={15} />
                  </button>
                )}
              >
                {(close) => (
                  <div onClick={(e) => e.stopPropagation()}>
                    <MenuRow testId="block-tomorrow" disabled={busy !== ''} onClick={() => { postponeBlock(selected, 1); close() }}>
                      <Calendar size={13} /> {t('workday.postpone_tomorrow')}
                    </MenuRow>
                    <MenuRow testId="block-next-week" disabled={busy !== ''} onClick={() => { postponeBlock(selected, 7); close() }}>
                      <Renew size={13} /> {t('workday.postpone_week')}
                    </MenuRow>
                  </div>
                )}
              </Popover>
              <button
                type="button"
                data-testid="block-remove"
                disabled={busy !== ''}
                title={t('workday.block_remove')}
                onClick={() => removeBlock(selected)}
                style={{ ...iconButtonStyle, color: 'var(--tm-danger)' }}
              >
                <TrashCan size={15} />
              </button>
              <button type="button" title={t('action.cancel')} onClick={() => setSelectedBlock(-1)} style={iconButtonStyle}>
                <Close size={15} />
              </button>
            </div>
          )}
          </>
          )}

          {/* Unscheduled work: drag a row onto the timeline, or schedule inline. */}
          <div style={{ marginTop: '0.8rem' }}>
            <div style={{ ...subHeadStyle, marginBottom: '0.25rem' }}>
              {t('workday.plan_unscheduled')}
              {unscheduled.length > 0 && <span style={{ color: 'var(--tm-text-2)' }}> {unscheduled.length}</span>}
            </div>
            {unscheduled.length === 0 && <div style={mutedStyle}>{t('workday.plan_scheduled_all')}</div>}
            {unscheduled.slice(0, UNSCHEDULED_LIMIT).map((task) => (
              <div
                key={task.id}
                draggable={schedulingId !== task.id}
                onDragStart={(e) => {
                  e.dataTransfer.setData('text/plain', encodeDrag({
                    kind: 'task', taskId: task.id, durationMinutes: dropDurationMinutes(task),
                  }))
                }}
                style={{ ...rowCompactStyle, cursor: schedulingId === task.id ? 'default' : 'grab', borderBottom: 'none', padding: '0.18rem 0' }}
              >
                <Calendar size={13} style={{ color: 'var(--tm-text-3)', flexShrink: 0 }} />
                <span style={{ ...rowTitleStyle, cursor: 'inherit' }}>{task.title}</span>
                {task.estimated_minutes != null && <Chip tone="muted">{formatHM(task.estimated_minutes)}</Chip>}
                {schedulingId === task.id ? (
                  <>
                    <input type="time" value={startClock} onChange={(e) => setStartClock(e.target.value)} aria-label={t('workday.plan_start')} style={{ ...tinyInputStyle, width: '4.5rem' }} />
                    <input
                      type="number" min={5} step={5} value={minutes}
                      onChange={(e) => setMinutes(Number(e.target.value))}
                      aria-label={t('workday.plan_duration')}
                      title={t('workday.plan_duration')}
                      style={{ ...tinyInputStyle, width: '3.6rem' }}
                    />
                    <button
                      type="button"
                      data-testid="unscheduled-apply"
                      disabled={busy === task.id}
                      title={t('workday.plan_apply')}
                      onClick={() => void applySchedule(task)}
                      style={iconButtonStyle}
                    >
                      {busy === task.id ? <span className="spinner spinner-sm" /> : <CheckmarkOutline size={15} />}
                    </button>
                    <button type="button" title={t('action.cancel')} onClick={() => setSchedulingId('')} style={iconButtonStyle}>
                      <Close size={15} />
                    </button>
                  </>
                ) : (
                  <Popover
                    testId={`unscheduled-menu-${task.id}`}
                    trigger={({ onClick }) => (
                      <button type="button" data-testid={`unscheduled-menu-${task.id}`} aria-label={t('workday.task_settings')} onClick={onClick} style={iconButtonStyle}>
                        <OverflowMenuVertical size={15} />
                      </button>
                    )}
                  >
                    {(close) => (
                      <div onClick={(e) => e.stopPropagation()}>
                        <MenuRow testId="unscheduled-schedule" onClick={() => { openSchedule(task); close() }}>
                          <Calendar size={13} /> {t('workday.plan_schedule')}
                        </MenuRow>
                        <MenuRow testId={`task-tomorrow-${task.id}`} disabled={busy !== ''} onClick={() => { postponeTask(task, 1); close() }}>
                          <Calendar size={13} /> {t('workday.postpone_tomorrow')}
                        </MenuRow>
                        <MenuRow testId={`task-next-week-${task.id}`} disabled={busy !== ''} onClick={() => { postponeTask(task, 7); close() }}>
                          <Renew size={13} /> {t('workday.postpone_week')}
                        </MenuRow>
                      </div>
                    )}
                  </Popover>
                )}
              </div>
            ))}
            {unscheduled.length > UNSCHEDULED_LIMIT && (
              <button type="button" onClick={() => setUnscheduledLimit((n) => n + UNSCHEDULED_LIMIT)} style={{ ...linkStyle, color: 'var(--tm-text-3)', fontSize: '0.78rem', padding: '0.15rem 0' }}>
                {t('workday.show_more_n', { n: String(unscheduled.length - unscheduledLimit) })}
              </button>
            )}
          </div>
        </>
      )}

      {/* Replan proposals: apply individually or all the chosen ones — a plain
          section with spacing, never a card inside the card. */}
      {proposals && proposals.length === 0 && <div style={{ ...mutedStyle, marginTop: '0.55rem' }}>{t('workday.replan_empty')}</div>}
      {proposals && proposals.length > 0 && (
        <div data-testid="replan-proposals" style={{ marginTop: '0.55rem', paddingTop: '0.55rem', borderTop: '1px solid var(--tm-border)' }}>
          {proposals.map((proposal) => (
            <div key={proposal.id} style={{ display: 'flex', alignItems: 'flex-start', gap: '0.45rem', padding: '0.22rem 0', fontSize: '0.8rem' }}>
              <button
                type="button"
                style={{ ...checkboxStyle(checked[proposal.id] !== false), marginTop: '0.15rem' }}
                title={t('workday.replan_pick')}
                onClick={() => setChecked((prev) => ({ ...prev, [proposal.id]: prev[proposal.id] === false }))}
              >
                {checked[proposal.id] !== false && <CheckmarkOutline size={11} />}
              </button>
              <div style={{ flex: 1, minWidth: 0 }}>
                <div style={{ display: 'flex', alignItems: 'center', gap: '0.35rem', flexWrap: 'wrap' }}>
                  <span>{proposal.title || proposal.task_id}</span>
                  <Chip tone="teal">{t(actionLabelKey(proposal.action))}</Chip>
                  {replanTarget(proposal) && <Chip tone="muted">{replanTarget(proposal)}</Chip>}
                </div>
                {proposal.reason && <div style={{ ...mutedStyle, marginTop: '0.1rem' }}>{proposal.reason}</div>}
              </div>
              <button
                type="button"
                disabled={busy !== ''}
                onClick={() => void applyProposals([proposal])}
                style={{ ...linkStyle, flexShrink: 0 }}
              >
                {t('workday.replan_apply')}
              </button>
            </div>
          ))}
          <button
            type="button"
            disabled={busy !== '' || proposals.every((p) => checked[p.id] === false)}
            onClick={() => void applyProposals(proposals.filter((p) => checked[p.id] !== false))}
            style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem', marginTop: '0.3rem' }}
          >
            {busy === 'apply' && <span className="spinner spinner-sm" />}
            {t('workday.replan_apply_all')}
          </button>
        </div>
      )}
    </section>
  )
}
