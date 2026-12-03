import { describe, expect, it } from 'vitest'
import {
  clampToWindow, dayDropWindow, decodeDrag, DEFAULT_DROP_MINUTES, dropDurationMinutes,
  dropWindow, encodeDrag, mergeWindows, ratioFromOffset, resizeWindow, shiftWindow,
  snapMinuteOfDay, splitWindow, SNAP_MINUTES,
} from './blocks'

// The drag & drop math is pure (snap / clamp / window bounds) so the browser
// DnD wiring stays a thin shell around it.

describe('snap / clamp', () => {
  it('snaps minutes of day to the 15-min grid', () => {
    expect(snapMinuteOfDay(0)).toBe(0)
    expect(snapMinuteOfDay(14)).toBe(0)
    expect(snapMinuteOfDay(16)).toBe(15)
    expect(snapMinuteOfDay(540)).toBe(540)
    expect(snapMinuteOfDay(812)).toBe(810)
    expect(snapMinuteOfDay(Number.NaN)).toBe(540)
  })

  it('clamps into the 09:00–18:00 window', () => {
    expect(clampToWindow(0)).toBe(540)
    expect(clampToWindow(540)).toBe(540)
    expect(clampToWindow(1080)).toBe(1080)
    expect(clampToWindow(1200)).toBe(1080)
    expect(clampToWindow(-30)).toBe(540)
  })
})

describe('drop windows', () => {
  it('drops at the window start snapped to 15 min', () => {
    const win = dropWindow('2026-12-02', 0, 60)
    expect(win).toEqual({ start: '2026-12-02T09:00:00Z', end: '2026-12-02T10:00:00Z' })
  })

  it('places a mid-timeline drop at the snapped midpoint', () => {
    const win = dropWindow('2026-12-02', 0.5, 45)
    expect(win.start).toBe('2026-12-02T13:30:00Z')
    expect(win.end).toBe('2026-12-02T14:15:00Z')
  })

  it('clamps to the window and shifts the start back near the end', () => {
    const win = dropWindow('2026-12-02', 1, 60)
    expect(win.end).toBe('2026-12-02T18:00:00Z')
    expect(win.start).toBe('2026-12-02T17:00:00Z')
  })

  it('uses the estimate or the 60-min default as the dropped duration', () => {
    expect(dropDurationMinutes({ estimated_minutes: 45 })).toBe(45)
    expect(dropDurationMinutes({ estimated_minutes: null })).toBe(DEFAULT_DROP_MINUTES)
    expect(dropDurationMinutes({ estimated_minutes: 0 })).toBe(DEFAULT_DROP_MINUTES)
    expect(dayDropWindow('2026-12-03', 90)).toEqual({ start: '2026-12-03T09:00:00Z', end: '2026-12-03T10:30:00Z' })
  })

  it('drops into the zone window — 09:00 +05 is stored as 04:00Z', () => {
    expect(dropWindow('2026-12-02', 0, 60, 'Asia/Yekaterinburg')).toEqual({ start: '2026-12-02T04:00:00Z', end: '2026-12-02T05:00:00Z' })
    expect(dayDropWindow('2026-12-02', 90, 'Asia/Yekaterinburg')).toEqual({ start: '2026-12-02T04:00:00Z', end: '2026-12-02T05:30:00Z' })
  })
})

describe('split / merge / resize / shift', () => {
  it('splits a window into two snapped halves', () => {
    const halves = splitWindow({ start: '2026-12-02T09:00:00Z', end: '2026-12-02T11:00:00Z' })!
    expect(halves[0]).toEqual({ start: '2026-12-02T09:00:00Z', end: '2026-12-02T10:00:00Z' })
    expect(halves[1]).toEqual({ start: '2026-12-02T10:00:00Z', end: '2026-12-02T11:00:00Z' })
  })

  it('refuses to split a sliver', () => {
    expect(splitWindow({ start: '2026-12-02T09:00:00Z', end: '2026-12-02T09:20:00Z' })).toBeNull()
  })

  it('merges two windows into their union', () => {
    expect(mergeWindows(
      { start: '2026-12-02T10:00:00Z', end: '2026-12-02T11:00:00Z' },
      { start: '2026-12-02T09:00:00Z', end: '2026-12-02T10:30:00Z' },
    )).toEqual({ start: '2026-12-02T09:00:00Z', end: '2026-12-02T11:00:00Z' })
  })

  it('resizes one edge with a 15-min minimum', () => {
    const w = { start: '2026-12-02T10:00:00Z', end: '2026-12-02T11:00:00Z' }
    expect(resizeWindow(w, 'end', '2026-12-02T12:17:00Z').end).toBe('2026-12-02T12:15:00Z')
    expect(resizeWindow(w, 'start', '2026-12-02T09:20:00Z').start).toBe('2026-12-02T09:15:00Z')
    // Crossing the other edge keeps the minimum block.
    expect(resizeWindow(w, 'start', '2026-12-02T11:30:00Z').start).toBe('2026-12-02T10:45:00Z')
    // Outside the window clamps.
    expect(resizeWindow(w, 'end', '2026-12-02T20:00:00Z').end).toBe('2026-12-02T18:00:00Z')
  })

  it('shifts windows by whole days', () => {
    const w = { start: '2026-12-02T09:00:00Z', end: '2026-12-02T10:00:00Z' }
    expect(shiftWindow(w, 1).start).toBe('2026-12-03T09:00:00.000Z')
    expect(shiftWindow(w, 7).end).toBe('2026-12-09T10:00:00.000Z')
  })

  it('splits and resizes on the zone grid', () => {
    // 09:00–11:00 in +05 = 04:00–06:00Z; the midpoint stays on the local grid.
    const halves = splitWindow({ start: '2026-12-02T04:00:00Z', end: '2026-12-02T06:00:00Z' }, 'Asia/Yekaterinburg')!
    expect(halves[0].end).toBe('2026-12-02T05:00:00Z')
    expect(halves[1].start).toBe('2026-12-02T05:00:00Z')
    const w = { start: '2026-12-02T05:00:00Z', end: '2026-12-02T06:00:00Z' }
    // 10:20 local (+05) snaps down to 10:15 → 05:15Z.
    expect(resizeWindow(w, 'start', '2026-12-02T05:20:00Z', 'Asia/Yekaterinburg').start).toBe('2026-12-02T05:15:00Z')
  })
})

describe('drag payload', () => {
  it('round-trips task / move / resize payloads', () => {
    const payloads = [
      { kind: 'task', taskId: 't-1', durationMinutes: 60 },
      { kind: 'move', blockId: 'b-1', taskId: 't-1', start: '2026-12-02T09:00:00Z', end: '2026-12-02T10:00:00Z' },
      { kind: 'resize', taskId: 't-1', start: '2026-12-02T09:00:00Z', end: '2026-12-02T10:00:00Z', edge: 'end' },
    ] as const
    for (const payload of payloads) {
      expect(decodeDrag(encodeDrag(payload))).toEqual(payload)
    }
  })

  it('rejects garbage and foreign shapes', () => {
    expect(decodeDrag('')).toBeNull()
    expect(decodeDrag(null)).toBeNull()
    expect(decodeDrag('not json')).toBeNull()
    expect(decodeDrag('{"kind":"task"}')).toBeNull()
    expect(decodeDrag('{"kind":"alien","taskId":"t"}')).toBeNull()
  })

  it('computes the drop ratio from the pointer position', () => {
    expect(ratioFromOffset(100, 100, 200)).toBe(0)
    expect(ratioFromOffset(200, 100, 200)).toBe(0.5)
    expect(ratioFromOffset(400, 100, 200)).toBe(1)
    expect(ratioFromOffset(150, 100, 0)).toBe(0)
  })
})
