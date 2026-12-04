// The experience timeline's time axis must never overlap tick labels: steps
// adapt from seconds through days and weeks to calendar months/years (the old
// implementation capped at a 1-day step, so a multi-month window drew «Mon DD»
// labels on top of each other).
import { describe, expect, it } from 'vitest'
import { axisTicks, formatTick } from './ExperienceTimeline'

const DAY = 86400e3
const WIDTH = 1100
const MIN_PX = 90

/** No two adjacent labels may sit closer than the collision threshold —
 *  month grids have 28–31-day months, so a 10% tolerance is honest. */
function expectNoOverlap(ticks: number[], t0: number, t1: number) {
  const px = (ms: number) => ((ms - t0) / (t1 - t0)) * WIDTH
  for (let i = 1; i < ticks.length; i++) {
    expect(px(ticks[i]) - px(ticks[i - 1])).toBeGreaterThanOrEqual(MIN_PX * 0.9)
  }
}

describe('axisTicks step ladder', () => {
  it('sub-month windows keep day-level steps and never overlap', () => {
    const t0 = Date.UTC(2026, 8, 1)
    const t1 = t0 + 30 * DAY
    const { ticks, stepMonths } = axisTicks(t0, t1, WIDTH)
    expect(stepMonths).toBe(0)
    expect(ticks.length).toBeGreaterThanOrEqual(8)
    expect(ticks.length).toBeLessThanOrEqual(12)
    expectNoOverlap(ticks, t0, t1)
    expect(ticks.every((t) => t >= t0 && t <= t1)).toBe(true)
  })

  it('a two-month window steps in weeks aligned to Mondays', () => {
    const t0 = Date.UTC(2026, 8, 1)
    const t1 = t0 + 60 * DAY
    const { ticks, stepMonths } = axisTicks(t0, t1, WIDTH)
    expect(stepMonths).toBe(0)
    expect(ticks.length).toBeGreaterThanOrEqual(6)
    expectNoOverlap(ticks, t0, t1)
    // −3d shift from the Thursday epoch: every 7-day tick lands on a Monday
    // (UTC midnight), never mid-week.
    for (const tick of ticks) {
      expect(new Date(tick).getUTCDay()).toBe(1)
    }
  })

  it('multi-year windows switch to the calendar-month grid and never overlap', () => {
    const t0 = Date.UTC(2025, 0, 15)
    const t1 = Date.UTC(2026, 6, 20)
    const { ticks, stepMonths } = axisTicks(t0, t1, WIDTH)
    expect(stepMonths).toBeGreaterThan(0)
    expect(ticks.length).toBeGreaterThan(1)
    expectNoOverlap(ticks, t0, t1)
    // Month grid ticks are the 1st of the month, local calendar.
    for (const tick of ticks) {
      const d = new Date(tick)
      expect(d.getDate()).toBe(1)
    }
  })

  it('a year window labels every month (or wider) with no collisions', () => {
    const t0 = Date.UTC(2026, 0, 1)
    const t1 = Date.UTC(2026, 11, 31, 23)
    const { ticks, stepMonths } = axisTicks(t0, t1, WIDTH)
    expect(stepMonths).toBeGreaterThan(0)
    expect(ticks.length).toBeLessThanOrEqual(13)
    expectNoOverlap(ticks, t0, t1)
  })

  it('decade windows fall through to year-only labels', () => {
    const t0 = Date.UTC(2015, 0, 1)
    const t1 = Date.UTC(2026, 0, 1)
    const { ticks, stepMonths } = axisTicks(t0, t1, WIDTH)
    expect(stepMonths).toBeGreaterThanOrEqual(12)
    expect(ticks.length).toBeLessThanOrEqual(WIDTH / MIN_PX + 1)
    expectNoOverlap(ticks, t0, t1)
  })
})

describe('formatTick labels', () => {
  it('day steps render «Mon DD» without a year', () => {
    const stamp = new Date(2026, 8, 14, 12, 0).getTime()
    expect(formatTick(stamp, 30 * DAY)).toBe(`Sep 14`)
  })

  it('month steps render the month name and add the year past ~10 months', () => {
    const stamp = new Date(2026, 8, 1, 3).getTime() // 03:00 keeps the month in any sane TZ
    expect(formatTick(stamp, 300 * DAY, 1)).toBe('Sep')
    expect(formatTick(stamp, 400 * DAY, 1)).toBe(`Sep '26`)
  })

  it('year steps render the year only', () => {
    const stamp = new Date(2027, 5, 1, 3).getTime()
    expect(formatTick(stamp, 5 * 365 * DAY, 24)).toBe('2027')
  })
})
