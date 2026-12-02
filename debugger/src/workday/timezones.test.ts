import { describe, expect, it } from 'vitest'
import {
  browserTimeZone, isUnknownTimezone, timezoneLabel, timezoneOptions, utcOffsetLabel,
} from './timezones'

// The calendar timezone is an IANA name on the wire (Go: time.LoadLocation);
// the picker must make «GMT+5» findable without knowing the city name.

describe('utcOffsetLabel', () => {
  it('formats the offset at the current instant, UTC as ±00:00, unknown zones as empty', () => {
    expect(utcOffsetLabel('Asia/Yekaterinburg', new Date('2026-06-01T00:00:00Z'))).toBe('UTC+05:00')
    expect(utcOffsetLabel('Asia/Yekaterinburg', new Date('2026-12-01T00:00:00Z'))).toBe('UTC+05:00')
    expect(utcOffsetLabel('Europe/Moscow', new Date('2026-06-01T00:00:00Z'))).toBe('UTC+03:00')
    expect(utcOffsetLabel('UTC', new Date('2026-06-01T00:00:00Z'))).toBe('UTC±00:00')
    // Half-hour zones keep their minutes.
    expect(utcOffsetLabel('Asia/Kolkata', new Date('2026-06-01T00:00:00Z'))).toBe('UTC+05:30')
    expect(utcOffsetLabel('Mars/Olympus_Mons')).toBe('')
  })
})

describe('timezoneOptions', () => {
  it('puts the browser zone and any extra (stored) zone first, then the common list, without duplicates', () => {
    const opts = timezoneOptions(['Asia/Tashkent'], ['Asia/Yekaterinburg', 'Europe/Moscow', 'Asia/Yekaterinburg'])
    const names = opts.map((o) => o.name)
    expect(names[0]).toBe('Asia/Tashkent')
    // Deduplicated: Yekaterinburg appears once despite being in COMMON and in the table.
    expect(names.filter((n) => n === 'Asia/Yekaterinburg')).toHaveLength(1)
    expect(names).toContain('UTC')
    expect(names).toContain('Europe/Moscow')
    // The header offset is what the user searches by.
    expect(opts.find((o) => o.name === 'Asia/Yekaterinburg')?.offset).toMatch(/^UTC\+05:00$/)
  })

  it('keeps an unknown stored zone as an option without an offset so an edit never drops it', () => {
    const opts = timezoneOptions(['Etc/Not_A_Zone'], [])
    expect(opts[0]).toEqual({ name: 'Etc/Not_A_Zone', offset: '' })
    expect(isUnknownTimezone('Etc/Not_A_Zone')).toBe(true)
    expect(isUnknownTimezone('Asia/Yekaterinburg')).toBe(false)
  })

  it('survives without Intl.supportedValuesOf (older browsers) — the common list still fills the select', () => {
    const intl = Intl as unknown as { supportedValuesOf?: unknown }
    const saved = intl.supportedValuesOf
    intl.supportedValuesOf = undefined
    try {
      const opts = timezoneOptions([], [])
      expect(opts.length).toBeGreaterThan(20)
      expect(opts.map((o) => o.name)).toContain('Asia/Yekaterinburg')
    } finally {
      intl.supportedValuesOf = saved
    }
  })
})

describe('labels and default', () => {
  it('labels with the offset and the bare city, underscores as spaces', () => {
    expect(timezoneLabel({ name: 'Asia/Yekaterinburg', offset: 'UTC+05:00' })).toBe('UTC+05:00 · Yekaterinburg')
    expect(timezoneLabel({ name: 'America/Argentina/Buenos_Aires', offset: 'UTC-03:00' })).toBe('UTC-03:00 · Buenos Aires')
    expect(timezoneLabel({ name: 'Etc/Weird', offset: '' })).toBe('Weird')
  })

  it('returns an IANA name or the UTC fallback — never an empty string (Go: time.LoadLocation)', () => {
    // An IANA name (possibly Region/City) or the UTC fallback.
    expect(browserTimeZone()).toMatch(/^[A-Za-z0-9_]+([/][A-Za-z0-9_]+)?$|^UTC$/)
  })
})
