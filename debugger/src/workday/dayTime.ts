// Wall-clock math in an explicit IANA timezone — the display zone of «Мой
// день». The API contract is UTC instants; every wall-clock reading (gutter
// labels, block positions, picker values) converts through Intl so «14:00»
// means the user's 14:00, not the server's. Pure and unit-tested; an unknown
// zone degrades to UTC instead of crashing a chip.

export interface ZonedParts {
  year: number
  month: number
  day: number
  hour: number
  minute: number
}

const formatters = new Map<string, Intl.DateTimeFormat>()

function zoneFormatter(tz: string): Intl.DateTimeFormat | null {
  const cached = formatters.get(tz)
  if (cached) return cached
  try {
    const fmt = new Intl.DateTimeFormat('en-US', {
      timeZone: tz === 'UTC' ? 'UTC' : tz, hourCycle: 'h23',
      year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit',
    })
    formatters.set(tz, fmt)
    return fmt
  } catch {
    // Unknown zone: fall back to UTC (the historical contract) — a stale
    // stored setting must not blank the whole plan.
    if (tz === 'UTC') return null
    return zoneFormatter('UTC')
  }
}

function pad(n: number): string {
  return String(n).padStart(2, '0')
}

/** Calendar parts of an instant as seen in `tz`; null for invalid input. */
export function zonedParts(iso: string, tz: string): ZonedParts | null {
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return null
  const fmt = zoneFormatter(tz)
  if (!fmt) return null
  const get = (type: string) => Number(fmt.formatToParts(d).find((p) => p.type === type)?.value)
  const parts = { year: get('year'), month: get('month'), day: get('day'), hour: get('hour'), minute: get('minute') }
  if (!Number.isFinite(parts.year) || !Number.isFinite(parts.minute)) return null
  return parts
}

/** YYYY-MM-DD of an instant in `tz` ('' when invalid). */
export function zonedDayKey(iso: string, tz: string): string {
  const p = zonedParts(iso, tz)
  return p ? `${p.year}-${pad(p.month)}-${pad(p.day)}` : ''
}

/** Minutes since local midnight in `tz` (NaN when invalid). */
export function zonedMinuteOfDay(iso: string, tz: string): number {
  const p = zonedParts(iso, tz)
  return p ? p.hour * 60 + p.minute : Number.NaN
}

/** «YYYY-MM-DDTHH:MM» — the picker/wall contract of an instant in `tz`. */
export function zonedWallOf(iso: string | null | undefined, tz: string): string {
  const p = zonedParts(iso ?? '', tz)
  return p ? `${p.year}-${pad(p.month)}-${pad(p.day)}T${pad(p.hour)}:${pad(p.minute)}` : ''
}

/** Offset of `tz` at the instant, ms (east of UTC is positive). */
export function tzOffsetMs(tz: string, at: Date): number {
  const p = zonedParts(at.toISOString(), tz)
  if (!p) return 0
  const wall = Date.UTC(p.year, p.month - 1, p.day, p.hour, p.minute)
  return wall - Math.floor(at.getTime() / 60000) * 60000
}

/** The instant whose wall clock in `tz` reads dateKey + minuteOfDay.
 *  Two rounds of offset resolution — enough for real zones (DST moves an
 *  hour once, not twice). Invalid input yields ''. */
export function zonedToISO(dateKey: string, minuteOfDay: number, tz: string): string {
  const dayMs = Date.parse(`${dateKey}T00:00:00Z`)
  const minutes = Math.round(minuteOfDay)
  if (Number.isNaN(dayMs) || !Number.isFinite(minutes)) return ''
  let guess = dayMs + minutes * 60000
  for (let i = 0; i < 2; i++) {
    guess = dayMs + minutes * 60000 - tzOffsetMs(tz, new Date(guess))
  }
  return new Date(guess).toISOString()
}

/** Same as zonedToISO but second-precision «…:SSZ» — the block API's
 *  wire format (no millisecond noise in payloads and tests). */
export function zonedToMinuteISO(dateKey: string, minuteOfDay: number, tz: string): string {
  const iso = zonedToISO(dateKey, minuteOfDay, tz)
  return iso ? iso.replace(/\.\d{3}Z$/, 'Z') : ''
}

/** «HH:MM» → minutes since midnight (NaN when malformed). */
export function clockMinutes(clock: string): number {
  const m = /^(\d{1,2}):(\d{2})$/.exec((clock ?? '').trim())
  if (!m) return Number.NaN
  const h = Number(m[1])
  const min = Number(m[2])
  if (h > 23 || min > 59) return Number.NaN
  return h * 60 + min
}

/** A picker value «YYYY-MM-DDTHH:MM» in `tz` → the UTC instant («…:SSZ»);
 *  '' when the value is malformed. This is the save-side of zonedWallOf. */
export function wallToISO(wall: string, tz: string): string {
  const text = (wall ?? '').trim()
  if (!/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}/.test(text)) return ''
  return zonedToMinuteISO(text.slice(0, 10), clockMinutes(text.slice(11, 16)), tz)
}
