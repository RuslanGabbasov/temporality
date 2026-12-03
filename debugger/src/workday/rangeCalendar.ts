// The range-picker vocabulary: the Monday-first month grid, the localized
// labels («декабрь 2026», «пн») and the compact chip text «05.12 09:00 –
// 07.12 11:00». Pure functions, unit-tested — RangePicker stays about
// rendering. All math rides UTC so the grid never depends on the browser's
// timezone, and the value contract stays the draft's «YYYY-MM-DDTHH:MM».

export interface MonthCell {
  /** Canonical day key «YYYY-MM-DD». */
  day: string
  /** False for the leading/trailing days borrowed from the neighbour months. */
  inMonth: boolean
}

const pad2 = (n: number) => String(n).padStart(2, '0')

/** 42 cells (6 weeks) Monday-first covering the month — enough for every
 *  possible month layout, so the grid never reflows while paging. */
export function monthMatrix(year: number, month: number): MonthCell[] {
  const first = new Date(Date.UTC(year, month - 1, 1))
  const lead = (first.getUTCDay() + 6) % 7 // Sunday=0 → Monday=0
  return Array.from({ length: 42 }, (_, i) => {
    const d = new Date(Date.UTC(year, month - 1, 1 - lead + i))
    return { day: `${d.getUTCFullYear()}-${pad2(d.getUTCMonth() + 1)}-${pad2(d.getUTCDate())}`, inMonth: d.getUTCMonth() === month - 1 }
  })
}

/** Page the grid; month is 1–12 and rolls over both edges. */
export function shiftMonth(year: number, month: number, delta: number): { year: number; month: number } {
  const zero = year * 12 + (month - 1) + delta
  return { year: Math.floor(zero / 12), month: (zero % 12) + 1 }
}

/** The grid's header, in the app locale («декабрь 2026» / «December 2026»). */
export function monthLabel(year: number, month: number, locale: 'ru' | 'en'): string {
  const text = new Intl.DateTimeFormat(locale, { month: 'long', year: 'numeric', timeZone: 'UTC' })
    .format(new Date(Date.UTC(year, month - 1, 1)))
  // ru renders «декабрь 2026 г.» — the era tag is noise in a picker header.
  return locale === 'ru' ? text.replace(' г.', '') : text
}

/** The weekday row, Monday-first (2024-01-01 is a fixed Monday). */
export function weekdayLabels(locale: 'ru' | 'en'): string[] {
  const fmt = new Intl.DateTimeFormat(locale, { weekday: 'short', timeZone: 'UTC' })
  return Array.from({ length: 7 }, (_, i) => fmt.format(new Date(Date.UTC(2024, 0, 1 + i))))
}

function dayPart(day: string, withYear: boolean, locale: 'ru' | 'en'): string {
  const d = new Date(`${day}T00:00:00Z`)
  if (Number.isNaN(d.getTime())) return day
  const text = locale === 'ru'
    ? new Intl.DateTimeFormat('ru', { day: '2-digit', month: '2-digit', timeZone: 'UTC' }).format(d)
    : new Intl.DateTimeFormat('en', { day: 'numeric', month: 'short', timeZone: 'UTC' }).format(d)
  return withYear ? `${text} ${day.slice(0, 4)}` : text
}

/** A bare day for chips and titles: «05.12» / «Dec 5», the year only when it
 *  differs from `today`'s. */
export function dayLabel(day: string, today: string, locale: 'ru' | 'en'): string {
  return dayPart(day, day.slice(0, 4) !== today.slice(0, 4), locale)
}

/** The trigger's chip: «05.12 09:00 – 07.12 11:00», «05.12 09:00 – …» while
 *  only the start is picked, '' when nothing is picked. */
export function rangeLabel(start: string, end: string, locale: 'ru' | 'en'): string {
  if (!start) return ''
  const crossYear = !!end && end.slice(0, 4) !== start.slice(0, 4)
  const from = `${dayPart(start.slice(0, 10), crossYear, locale)} ${start.slice(11, 16)}`
  if (!end) return `${from} – …`
  const to = `${dayPart(end.slice(0, 10), crossYear, locale)} ${end.slice(11, 16)}`
  return `${from} – ${to}`
}
