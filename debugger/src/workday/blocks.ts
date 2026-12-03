// Pure time-block math for the timeline drag & drop (§3.2, §7.2). Everything
// here is deterministic and unit-tested — the components own only the DOM
// event wiring and the API calls. The contract window is 09:00–18:00 in the
// display zone `tz` (helpers.ts WORK_WINDOW_*; tz=UTC keeps the historical
// wire format).

import { WORK_WINDOW_END_H, WORK_WINDOW_START_H } from './helpers'
import { zonedDayKey, zonedMinuteOfDay, zonedToMinuteISO } from './dayTime'

export const SNAP_MINUTES = 15
export const DEFAULT_DROP_MINUTES = 60

/** Timeline / week-grid block colors by kind. Meetings get their own accent
 *  so calendar material is instantly distinct from planned task blocks. */
export const BLOCK_COLOR: Record<string, string> = {
  task: 'var(--tm-teal, #4fbdba)',
  meeting: 'var(--tm-violet, #8f7be8)',
  focus: 'var(--tm-amber)',
  buffer: 'var(--tm-muted)',
}

export interface BlockWindow {
  start: string // ISO (UTC)
  end: string // ISO (UTC)
}

export type DragPayload =
  | { kind: 'task'; taskId: string; durationMinutes: number }
  | { kind: 'move'; blockId?: string; taskId: string; start: string; end: string }
  | { kind: 'resize'; blockId?: string; taskId: string; start: string; end: string; edge: 'start' | 'end' }

/** Snap a minute-of-day onto the grid (default 15 min, rounded down). */
export function snapMinuteOfDay(minuteOfDay: number, step = SNAP_MINUTES): number {
  if (!Number.isFinite(minuteOfDay)) return WORK_WINDOW_START_H * 60
  return Math.floor(minuteOfDay / step) * step
}

/** Clamp a minute-of-day into the working window [09:00, 18:00]. */
export function clampToWindow(minuteOfDay: number): number {
  const lo = WORK_WINDOW_START_H * 60
  const hi = WORK_WINDOW_END_H * 60
  return Math.min(Math.max(minuteOfDay, lo), hi)
}

function isoAt(dateKey: string, minuteOfDay: number, tz = 'UTC'): string {
  return zonedToMinuteISO(dateKey, minuteOfDay, tz)
}

function minuteOfDayOf(iso: string, tz = 'UTC'): number {
  const min = zonedMinuteOfDay(iso, tz)
  return Number.isFinite(min) ? min : WORK_WINDOW_START_H * 60
}

function durationOf(w: BlockWindow): number {
  return Math.max(0, new Date(w.end).getTime() - new Date(w.start).getTime()) / 60000
}

/** Dropped task duration: the estimate when sane, else the 60 min default. */
export function dropDurationMinutes(task: { estimated_minutes?: number | null }): number {
  const est = task.estimated_minutes
  return est != null && Number.isFinite(est) && est > 0 ? Math.round(est) : DEFAULT_DROP_MINUTES
}

/** The block window for a drop at timeline position `ratio` (0..1 of the
 *  working window in `tz`): start snapped to 15 min, duration kept, clamped
 *  inside the window (a full window end shifts the start back instead of
 *  clipping the session short). */
export function dropWindow(dateKey: string, ratio: number, durationMinutes: number, tz = 'UTC'): BlockWindow {
  const lo = WORK_WINDOW_START_H * 60
  const span = (WORK_WINDOW_END_H - WORK_WINDOW_START_H) * 60
  const r = Number.isFinite(ratio) ? Math.min(Math.max(ratio, 0), 1) : 0
  const duration = Math.max(SNAP_MINUTES, Math.round(durationMinutes))
  let start = snapMinuteOfDay(lo + r * span)
  let end = start + duration
  if (end > lo + span) {
    end = lo + span
    start = Math.max(lo, end - duration)
    start = snapMinuteOfDay(start)
    if (end - start < SNAP_MINUTES) start = Math.max(lo, end - SNAP_MINUTES)
  }
  return { start: isoAt(dateKey, start, tz), end: isoAt(dateKey, end, tz) }
}

/** Whole-day drop (week column): the same window math at the window start —
 *  the day column carries no intra-day position (contract gap, see report). */
export function dayDropWindow(dateKey: string, durationMinutes: number, tz = 'UTC'): BlockWindow {
  return dropWindow(dateKey, 0, durationMinutes, tz)
}

/** Split a window into two halves; each half is at least SNAP_MINUTES. */
export function splitWindow(w: BlockWindow, tz = 'UTC'): [BlockWindow, BlockWindow] | null {
  const total = durationOf(w)
  if (total < SNAP_MINUTES * 2) return null
  const start = minuteOfDayOf(w.start, tz)
  const half = Math.floor(total / 2 / SNAP_MINUTES) * SNAP_MINUTES
  const mid = start + Math.max(SNAP_MINUTES, half)
  const dateKey = zonedDayKey(w.start, tz) || w.start.slice(0, 10)
  return [
    { start: w.start, end: isoAt(dateKey, mid, tz) },
    { start: isoAt(dateKey, mid, tz), end: w.end },
  ]
}

/** Merge window: the union of the two intervals («Объединить» with the task's
 *  next block — the session spans both). */
export function mergeWindows(a: BlockWindow, b: BlockWindow): BlockWindow {
  const start = new Date(a.start).getTime() <= new Date(b.start).getTime() ? a.start : b.start
  const end = new Date(a.end).getTime() >= new Date(b.end).getTime() ? a.end : b.end
  return { start, end }
}

/** Edge resize: move one edge to `to` (an instant; its wall clock reads in
 *  `tz`), keeping ≥ SNAP_MINUTES and the working window. Returns the original
 *  window when the edit degenerates. */
export function resizeWindow(w: BlockWindow, edge: 'start' | 'end', to: string, tz = 'UTC'): BlockWindow {
  const dateKey = zonedDayKey(w.start, tz) || w.start.slice(0, 10)
  const toMin = clampToWindow(snapMinuteOfDay(minuteOfDayOf(to, tz)))
  const startMin = minuteOfDayOf(w.start, tz)
  const endMin = minuteOfDayOf(w.end, tz)
  if (edge === 'start') {
    const nextStart = Math.min(toMin, endMin - SNAP_MINUTES)
    return { start: isoAt(dateKey, nextStart, tz), end: w.end }
  }
  const nextEnd = Math.max(toMin, startMin + SNAP_MINUTES)
  return { start: w.start, end: isoAt(dateKey, nextEnd, tz) }
}

/** Переносы: shift a window by whole days («На завтра», «+1 неделя»). */
export function shiftWindow(w: BlockWindow, days: number): BlockWindow {
  const shift = days * 24 * 60 * 60 * 1000
  return {
    start: new Date(new Date(w.start).getTime() + shift).toISOString(),
    end: new Date(new Date(w.end).getTime() + shift).toISOString(),
  }
}

/** Window of an arbitrary task/block row (synthetic blocks included). */
export function windowOf(row: { start?: string | null; end?: string | null; scheduled_start?: string | null; scheduled_end?: string | null }): BlockWindow | null {
  const start = row.start ?? row.scheduled_start
  const end = row.end ?? row.scheduled_end
  if (!start || !end) return null
  return { start, end }
}

// ---- HTML5 drag payload (plain strings over dataTransfer) ----

export function encodeDrag(payload: DragPayload): string {
  return JSON.stringify(payload)
}

export function decodeDrag(raw: string | null | undefined): DragPayload | null {
  if (!raw) return null
  try {
    const parsed = JSON.parse(raw) as DragPayload
    if (!parsed || typeof parsed !== 'object' || !('kind' in parsed)) return null
    if (parsed.kind === 'task' && typeof parsed.taskId === 'string') return parsed
    if ((parsed.kind === 'move' || parsed.kind === 'resize') && typeof parsed.taskId === 'string' && typeof parsed.start === 'string') return parsed
    return null
  } catch {
    return null
  }
}

/** Ratio (0..1) of a client-Y inside a timeline element — the drop position. */
export function ratioFromOffset(clientY: number, rectTop: number, rectHeight: number): number {
  if (!Number.isFinite(rectHeight) || rectHeight <= 0) return 0
  return Math.min(Math.max((clientY - rectTop) / rectHeight, 0), 1)
}
