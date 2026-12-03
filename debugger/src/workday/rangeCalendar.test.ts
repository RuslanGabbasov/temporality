import { describe, expect, it } from 'vitest'
import { dayLabel, monthLabel, monthMatrix, rangeLabel, shiftMonth, weekdayLabels } from './rangeCalendar'

// The range-picker math: a Monday-first fixed 6-week grid, localized labels
// and the compact chip text. December 2026 is the fixture: it starts on a
// Tuesday, so the grid borrows Nov 30 in front and ends on Jan 10.

describe('monthMatrix', () => {
  const cells = monthMatrix(2026, 12)

  it('is 42 Monday-first cells that fully cover the month', () => {
    expect(cells).toHaveLength(42)
    expect(cells[0]).toEqual({ day: '2026-11-30', inMonth: false })
    expect(cells[1]).toEqual({ day: '2026-12-01', inMonth: true })
    expect(cells[41]).toEqual({ day: '2027-01-10', inMonth: false })
    expect(cells.filter((c) => c.inMonth)).toHaveLength(31)
  })

  it('walks day by day with no gaps', () => {
    const first = new Date(`${cells[0].day}T00:00:00Z`).getTime()
    const day = 24 * 60 * 60 * 1000
    cells.forEach((c, i) => {
      expect(new Date(first + i * day).toISOString().slice(0, 10)).toBe(c.day)
    })
  })
})

describe('shiftMonth', () => {
  it('rolls over both edges of the year', () => {
    expect(shiftMonth(2026, 1, -1)).toEqual({ year: 2025, month: 12 })
    expect(shiftMonth(2025, 12, 1)).toEqual({ year: 2026, month: 1 })
    expect(shiftMonth(2025, 12, 2)).toEqual({ year: 2026, month: 2 })
  })
})

describe('labels', () => {
  it('monthLabel speaks the app locale', () => {
    expect(monthLabel(2026, 12, 'ru')).toBe('декабрь 2026')
    expect(monthLabel(2026, 12, 'en')).toBe('December 2026')
  })

  it('weekdayLabels are Monday-first', () => {
    expect(weekdayLabels('ru')[0]).toBe('пн')
    expect(weekdayLabels('ru')[6]).toBe('вс')
    expect(weekdayLabels('en')[0]).toBe('Mon')
    expect(weekdayLabels('en')).toHaveLength(7)
  })

  it('dayLabel adds the year only when it differs from today', () => {
    expect(dayLabel('2026-12-05', '2026-12-03', 'ru')).toBe('05.12')
    expect(dayLabel('2027-01-10', '2026-12-03', 'ru')).toBe('10.01 2027')
    expect(dayLabel('2026-12-05', '2026-12-03', 'en')).toBe('Dec 5')
  })
})

describe('rangeLabel', () => {
  it('renders both ends with clocks', () => {
    expect(rangeLabel('2026-12-05T09:00', '2026-12-07T11:00', 'ru')).toBe('05.12 09:00 – 07.12 11:00')
    expect(rangeLabel('2026-12-05T09:00', '2026-12-07T11:00', 'en')).toBe('Dec 5 09:00 – Dec 7 11:00')
  })

  it('keeps an open end visible while only the start is picked', () => {
    expect(rangeLabel('2026-12-05T09:00', '', 'ru')).toBe('05.12 09:00 – …')
    expect(rangeLabel('', '', 'ru')).toBe('')
  })

  it('marks a cross-year range with the year on both parts', () => {
    expect(rangeLabel('2026-12-30T09:00', '2027-01-02T11:00', 'ru')).toBe('30.12 2026 09:00 – 02.01 2027 11:00')
  })
})
