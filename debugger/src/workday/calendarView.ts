import type { WorkdayBlock, WorkdayCalendarEvent } from '../kernelApi'

// Calendar → timeline math for «Мой день» (audit §8.4): which calendar events
// are meetings (read-only blocks), which are free markers, which are all-day
// banner rows, and which busy events still need a bar. Pure and unit-tested —
// DayPlan/WeekView own only the rendering.

/** Meeting blocks are read-only calendar material (§8.4): `kind: "meeting"` or
 *  the «cal-…» id the workday aggregate gives calendar-derived blocks. */
export function isMeetingBlock(block: Pick<WorkdayBlock, 'kind' | 'id'>): boolean {
  return block.kind === 'meeting' || (block.id ?? '').startsWith('cal-')
}

/** The calendar event behind a meeting block (for the location line): the
 *  aggregate ids meeting blocks «cal-<event id>», some servers may pass the
 *  bare event id. */
export function eventForBlock(block: Pick<WorkdayBlock, 'id'>, events: WorkdayCalendarEvent[] | null | undefined): WorkdayCalendarEvent | undefined {
  const id = block.id ?? ''
  if (!id) return undefined
  return (events ?? []).find((ev) => id === `cal-${ev.id}` || id === ev.id)
}

/** All-day events: a banner row above the timeline, outside the free/busy
 *  math (§8.4). */
export function allDayEvents(events: WorkdayCalendarEvent[] | null | undefined): WorkdayCalendarEvent[] {
  return (events ?? []).filter((ev) => ev.all_day === true)
}

/** Timed events that do not occupy time (`busy: false`) — drawn as hatched
 *  free markers, never as blocks (§8.2 «Busy=false … рисуется как свободное
 *  время»). A missing `busy` degrades to occupancy (the safe reading). */
export function freeEvents(events: WorkdayCalendarEvent[] | null | undefined): WorkdayCalendarEvent[] {
  return (events ?? []).filter((ev) => ev.all_day !== true && ev.busy === false)
}

/** Busy timed events not yet mirrored by a meeting block. The aggregate
 *  normally carries them as `kind: "meeting"` blocks (§8.4) — this fills the
 *  gap when it does not, deduped by «cal-<id>»/bare id or the same start. */
export function busyEventsMissingFromBlocks(blocks: WorkdayBlock[] | null | undefined, events: WorkdayCalendarEvent[] | null | undefined): WorkdayCalendarEvent[] {
  const rows = blocks ?? []
  return (events ?? []).filter((ev) => ev.all_day !== true && ev.busy !== false && !rows.some((block) => {
    const id = block.id ?? ''
    return id !== '' && (id === `cal-${ev.id}` || id === ev.id)
      || block.start === ev.start && block.end === ev.end && isMeetingBlock(block)
  }))
}
