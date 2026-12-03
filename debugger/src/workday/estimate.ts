// The «Оценка» vocabulary: a text control reads human durations — «90»,
// «90м», «45 мин», «1ч», «1ч 30м», «1ч30м», «1:30», «1.5ч», «2h» — and the
// stored value is always minutes. Pure functions, unit-tested; EstimateInput
// stays about rendering.

const UNIT_RE = /(\d+(?:\.\d+)?)\s*(час[а-яё]*|ч|минут[а-яё]*|мин[а-яё]*|м|hours?|hrs?|h|minutes?|mins?|min|m)(?![a-zа-яё])/gi

/** Parse a human duration into minutes. Bare numbers are minutes, «1:30» is
 *  hours:minutes, units sum («1ч 30м» = 90). Null when nothing parses. */
export function parseEstimate(text: string): number | null {
  const s = text.trim().toLowerCase().replace(',', '.')
  if (!s) return null
  const clock = /^(\d{1,3}):(\d{2})$/.exec(s)
  if (clock) return Number(clock[1]) * 60 + Number(clock[2])
  let total = 0
  let matched = false
  for (const m of s.matchAll(UNIT_RE)) {
    matched = true
    const n = Number(m[1])
    if (!Number.isFinite(n) || n < 0) return null
    const unit = m[2]
    total += unit.startsWith('ч') || unit.startsWith('h') ? Math.round(n * 60) : Math.round(n)
  }
  if (matched) return total
  if (/^\d+(?:\.\d+)?$/.test(s)) return Math.round(Number(s))
  return null
}

/** «1ч 30м» — the canonical human form (the inverse display of parseEstimate). */
export function formatEstimate(minutes: number): string {
  if (!Number.isFinite(minutes) || minutes <= 0) return ''
  const h = Math.floor(minutes / 60)
  const m = Math.round(minutes % 60)
  const parts: string[] = []
  if (h > 0) parts.push(`${h}ч`)
  if (m > 0) parts.push(`${m}м`)
  return parts.join(' ')
}

/** The common durations the suggestion list offers when the field is empty. */
export const COMMON_ESTIMATES = [15, 30, 45, 60, 90, 120, 180, 240]

/** What the dropdown offers: what the typed text parsed to first, then the
 *  common set — one click commits either. */
export function suggestEstimates(text: string, common: number[] = COMMON_ESTIMATES): number[] {
  const parsed = parseEstimate(text)
  const list = parsed != null && parsed > 0 ? [parsed, ...common.filter((c) => c !== parsed)] : [...common]
  return list.slice(0, 8)
}
