// Timezone picker for the calendar dialog: IANA names (what the Go side
// resolves via time.LoadLocation), shown with the current UTC offset so the
// user picks by «GMT+5» and not by recalling a city name. The browser zone
// becomes the draft default instead of UTC — the user's «Мой день» is where
// the events actually happen.

export interface TimezoneOption {
  name: string
  /** «UTC+05:00» at the current instant — zones with DST move, so this is a
   *  hint, not a contract. */
  offset: string
}

/** Common zones first; the rest of the browser list follows alphabetically. */
const COMMON = [
  'UTC', 'Europe/Moscow', 'Europe/Paris', 'Europe/London', 'Europe/Berlin', 'Europe/Istanbul',
  'Asia/Yekaterinburg', 'Asia/Tashkent', 'Asia/Almaty', 'Asia/Novosibirsk', 'Asia/Krasnoyarsk',
  'Asia/Vladivostok', 'Asia/Dubai', 'Asia/Tbilisi', 'Asia/Yerevan', 'Asia/Baku', 'Asia/Kolkata',
  'Asia/Shanghai', 'Asia/Tokyo', 'Asia/Singapore', 'Asia/Jakarta', 'America/New_York',
  'America/Chicago', 'America/Denver', 'America/Los_Angeles', 'America/Sao_Paulo',
  'Australia/Sydney',
]

export function utcOffsetLabel(tz: string, at: Date = new Date()): string {
  try {
    const parts = new Intl.DateTimeFormat('en-US', { timeZone: tz, timeZoneName: 'longOffset' })
      .formatToParts(at)
      .find((p) => p.type === 'timeZoneName')?.value ?? ''
    // "GMT+05:00" / "GMT-03:30" / "GMT" → "UTC+05:00" / "UTC-03:30" / "UTC±00:00".
    if (parts === 'GMT') return 'UTC±00:00'
    return parts.replace(/^GMT/, 'UTC')
  } catch {
    return ''
  }
}

function zoneName(tz: string): string {
  return tz.split('/').pop() ?? tz
}

/** Options for the select: browser zone first (it is the default), then the
 *  common list, then the browser's full IANA table — deduplicated, each with
 *  its offset label. An unknown stored zone (not in Intl) is kept so an edit
 *  never silently drops it. */
export function timezoneOptions(extra: string[] = [], browserZones: string[] = supportedTimezones()): TimezoneOption[] {
  const preferred = [
    ...extra.filter((z) => z && z !== 'UTC'),
    browserTimeZone(),
    ...COMMON,
    ...browserZones,
  ]
  const seen = new Set<string>()
  const out: TimezoneOption[] = []
  for (const name of preferred) {
    if (seen.has(name)) continue
    seen.add(name)
    out.push({ name, offset: utcOffsetLabel(name) })
  }
  return out
}

export function browserTimeZone(): string {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC'
  } catch {
    return 'UTC'
  }
}

function supportedTimezones(): string[] {
  const cal = (Intl as unknown as { supportedValuesOf?: (key: string) => string[] }).supportedValuesOf
  if (typeof cal !== 'function') return []
  try {
    return cal('timeZone') ?? []
  } catch {
    return []
  }
}

/** Select label: «UTC+05:00 · Yekaterinburg» (city only; the region is noise
 *  for the common case, the full name stays in the option value). */
export function timezoneLabel(opt: TimezoneOption): string {
  const city = zoneName(opt.name).replace(/_/g, ' ')
  return opt.offset ? `${opt.offset} · ${city}` : city
}

/** True when the zone is unknown to Intl — the picker must still show it. */
export function isUnknownTimezone(tz: string): boolean {
  if (!tz) return false
  return utcOffsetLabel(tz) === ''
}
