import { describe, expect, it } from 'vitest'
import { clockMinutes, tzOffsetMs, wallToISO, zonedDayKey, zonedMinuteOfDay, zonedToISO, zonedToMinuteISO, zonedWallOf } from './dayTime'

// Asia/Yekaterinburg is a fixed UTC+05:00 with no DST — deterministic in any
// season, which makes the +05 zone the canonical fixture for the display-tz
// math («Мой день» рисует день в зоне пользователя, а не в UTC).

const YEK = 'Asia/Yekaterinburg'

describe('zonedDayKey / zonedMinuteOfDay', () => {
  it('reads the wall clock of an instant in the zone', () => {
    // 09:00 in Yekaterinburg = 04:00Z.
    expect(zonedDayKey('2026-12-04T04:00:00Z', YEK)).toBe('2026-12-04')
    expect(zonedMinuteOfDay('2026-12-04T04:00:00Z', YEK)).toBe(9 * 60)
    // Late-evening UTC already belongs to the next day in +05.
    expect(zonedDayKey('2026-12-03T20:00:00Z', YEK)).toBe('2026-12-04')
    expect(zonedDayKey('2026-12-03T18:59:00Z', YEK)).toBe('2026-12-03')
  })

  it('UTC stays the historical default contract', () => {
    expect(zonedDayKey('2026-12-03T20:00:00Z', 'UTC')).toBe('2026-12-03')
    expect(zonedMinuteOfDay('2026-12-03T09:30:00Z', 'UTC')).toBe(570)
  })

  it('an unknown zone degrades to UTC; invalid input is empty/NaN', () => {
    expect(zonedDayKey('2026-12-03T20:00:00Z', 'Mars/Olympus')).toBe('2026-12-03')
    expect(zonedDayKey('not-a-date', YEK)).toBe('')
    expect(Number.isNaN(zonedMinuteOfDay('nope', YEK))).toBe(true)
  })
})

describe('zonedWallOf / zonedToISO', () => {
  it('round-trips an instant through the zone wall clock', () => {
    const wall = zonedWallOf('2026-12-04T04:00:00Z', YEK)
    expect(wall).toBe('2026-12-04T09:00')
    expect(zonedToMinuteISO('2026-12-04', 9 * 60, YEK)).toBe('2026-12-04T04:00:00Z')
    expect(zonedToISO('2026-12-04', 9 * 60, YEK)).toBe('2026-12-04T04:00:00.000Z')
  })

  it('converts wall time to the correct instant', () => {
    // 14:00 local (+05) is stored as 09:00Z — the meeting the user sees at 14:00.
    expect(zonedToMinuteISO('2026-12-04', 14 * 60, YEK)).toBe('2026-12-04T09:00:00Z')
    expect(zonedToMinuteISO('2026-12-04', 18 * 60, YEK)).toBe('2026-12-04T13:00:00Z')
  })

  it('rejects invalid input', () => {
    expect(zonedToMinuteISO('bad-day', 60, YEK)).toBe('')
    expect(zonedToISO('2026-12-04', Number.NaN, YEK)).toBe('')
    expect(zonedWallOf(null, YEK)).toBe('')
  })

  it('tzOffsetMs reports +05:00 for Yekaterinburg', () => {
    expect(tzOffsetMs(YEK, new Date('2026-12-04T04:00:00Z'))).toBe(5 * 60 * 60000)
    expect(tzOffsetMs('UTC', new Date('2026-12-04T04:00:00Z'))).toBe(0)
    expect(tzOffsetMs('Mars/Olympus', new Date('2026-12-04T04:00:00Z'))).toBe(0)
  })
})

describe('clockMinutes / wallToISO', () => {
  it('parses HH:MM', () => {
    expect(clockMinutes('09:30')).toBe(570)
    expect(clockMinutes('9:05')).toBe(545)
    expect(clockMinutes('25:00')).toBe(Number.NaN)
    expect(clockMinutes('nope')).toBe(Number.NaN)
  })

  it('wallToISO interprets the picker value in the zone (the save-side)', () => {
    // The user picks 10:00 on 04.12 — in +05 that is 05:00Z, not 10:00Z.
    expect(wallToISO('2026-12-04T10:00', YEK)).toBe('2026-12-04T05:00:00Z')
    expect(wallToISO('2026-12-04T10:00', 'UTC')).toBe('2026-12-04T10:00:00Z')
    expect(wallToISO('', YEK)).toBe('')
    expect(wallToISO('2026-12-04', YEK)).toBe('')
  })
})
