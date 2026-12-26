// Smart input (ТЗ §9.1, «несколько полей — один текст»): the composer parses
// ONE free-text line into a task draft. Everything we can infer is inferred —
// tags, priority, project, agent working folder, duration, deadline (date +
// clock), the rest is the title. Pure functions, no React, unit-tested
// (smartInput.test.ts).

import type { DeadlineType, WorkTaskPriority } from '../kernelApi'

export interface ParsedDraft {
  /** Title with every recognised token removed, trimmed, capitalised. */
  title: string
  tags: string[]
  priority: WorkTaskPriority | null
  project: string | null
  /** Agent working folder from `@folder:<path>` (docs/chat-mentions.md) — the
   *  path as the user wrote it; null when the line names none. */
  folder: string | null
  /** Estimated minutes (2ч / 45мин / 90м / 1.5h). */
  minutes: number | null
  deadline: string | null
  deadlineType: DeadlineType | null
  /** Unrecognised «!»-like tokens kept in the title (no false positives). */
  warnings: string[]
}

export const EMPTY_DRAFT: ParsedDraft = {
  title: '', tags: [], priority: null, project: null, folder: null, minutes: null, deadline: null, deadlineType: null, warnings: [],
}

const PRIORITY_ALIAS: Record<string, WorkTaskPriority> = {
  critical: 'critical', crit: 'critical', blocker: 'critical',
  high: 'high', hi: 'high', important: 'high',
  medium: 'medium', med: 'medium', normal: 'medium',
  low: 'low', minor: 'low',
  // ru
  крит: 'critical', критический: 'critical', блокер: 'critical',
  высокий: 'high', важно: 'high', срочно: 'high',
  средний: 'medium', обычно: 'medium',
  низкий: 'low', низко: 'low', потом: 'low',
}

/** Token prefixes the parser recognises. Order matters: longer first. */
export const TOKEN_PREFIX = { tag: '#', project: '@', priority: '!' } as const

const CLOCK_RE = /^(?:в\s+)?(\d{1,2})[:.](\d{2})$/i
const DURATION_RE = /^(\d+(?:[.,]\d+)?)\s*(ч|час(?:а|ов)?|мин(?:ут)?|м|h|hr|hrs|min|m)$/i
const DATE_ONLY_RE = /^(\d{1,2})[./](\d{1,2})(?:[./](\d{2,4}))?$/
// `@folder:<путь>` — путь workspace-относимый (`src/backend`) или на машине
// пользователя (`~/Projects/foo`, `/Users/me/foo`): слэш, точка, тире и `~`
// принадлежат токену.
const FOLDER_RE = /^@folder:([A-Za-z0-9~./_-]+)$/i

// ---- Natural dates (ru + en) ----

const WEEKDAYS: Record<string, number> = {
  // Mon = 1 … Sun = 7 (ISO)
  пн: 1, вт: 2, ср: 3, чт: 4, пт: 5, сб: 6, вс: 7,
  понедельник: 1, вторник: 2, среда: 3, четверг: 4, пятница: 5, суббота: 6, воскресенье: 7,
  mon: 1, tue: 2, tues: 2, wed: 3, thu: 4, thur: 4, thurs: 4, fri: 5, sat: 6, sun: 7,
  monday: 1, tuesday: 2, wednesday: 3, thursday: 4, friday: 5, saturday: 6, sunday: 7,
}

const MONTHS: Record<string, number> = {
  янв: 1, фев: 2, мар: 3, апр: 4, май: 5, мая: 5, июн: 6, июл: 7, авг: 8, сен: 9, окт: 10, ноя: 11, дек: 12,
  январь: 1, февраль: 2, март: 3, апрель: 4, июнь: 6, июль: 7, август: 8, сентябрь: 9, октябрь: 10, ноябрь: 11, декабрь: 12,
  jan: 1, feb: 2, mar: 3, apr: 4, may: 5, jun: 6, jul: 7, aug: 8, sep: 9, sept: 9, oct: 10, nov: 11, dec: 12,
  january: 1, february: 2, march: 3, april: 4, june: 6, july: 7, august: 8, september: 9, october: 10, november: 11, december: 12,
}

const RELATIVE: Record<string, number> = {
  сегодня: 0, сейчас: 0, today: 0,
  завтра: 1, tomorrow: 1, tmrw: 1,
  послезавтра: 2, 'после завтра': 2,
  'в конце недели': 5, 'конец недели': 5, eow: 5,
  'на следующей неделе': 7, 'через неделю': 7, 'next week': 7, 'in a week': 7,
  'в начале месяца': 0, 'начало месяца': 0,
}

const IN_N_RE = /^(?:через|in)\s+(\d+)\s*(дн(?:я|ей)?|day(?:s)?|нед(?:еля|ели|ель)?|week(?:s)?|мес(?:яц|яца|яцев)?|month(?:s)?)$/

export interface DateGuess {
  /** ISO timestamp at 18:00 UTC of the day (the app's default deadline clock)
   *  unless a clock token was given. */
  iso: string
  /** Day key YYYY-MM-DD. */
  day: string
  kind: 'today' | 'tomorrow' | 'weekday' | 'date' | 'relative'
}

function dayKey(d: Date): string {
  return d.toISOString().slice(0, 10)
}

function atClock(day: Date, hour: number, minute: number): string {
  return new Date(Date.UTC(day.getUTCFullYear(), day.getUTCMonth(), day.getUTCDate(), hour, minute)).toISOString()
}

/** Parse a natural date token (or a two-word phrase like «в пятницу»). Returns
 *  null when the word is not a date. `today` is a YYYY-MM-DD anchor. */
export function parseNaturalDate(raw: string, today: string): DateGuess | null {
  const s = raw.trim().toLowerCase().replace(/^(?:во?|в|on)\s+/, '')
  if (!s) return null
  const base = new Date(`${today}T00:00:00Z`)
  if (Number.isNaN(base.getTime())) return null

  if (s in RELATIVE) {
    const d = new Date(base.getTime() + RELATIVE[s] * 86400000)
    return { iso: atClock(d, 18, 0), day: dayKey(d), kind: RELATIVE[s] === 0 ? 'today' : 'relative' }
  }
  // «через N дней/недель»
  const inN = IN_N_RE.exec(s)
  if (inN) {
    const n = Number(inN[1])
    const unit = inN[2]
    const mult = unit.startsWith('нед') || unit.startsWith('week') ? 7 : unit.startsWith('мес') || unit.startsWith('month') ? 30 : 1
    const d = new Date(base.getTime() + n * mult * 86400000)
    return { iso: atClock(d, 18, 0), day: dayKey(d), kind: 'relative' }
  }
  // «пятницу» / «friday» — the next such weekday (today counts as today).
  // Russian accusative endings are stripped before the lookup.
  const bare = s.replace(/(?:у|ю|а|я|е|ый|ой|ий)$/i, '')
  const wd = WEEKDAYS[s] ?? WEEKDAYS[bare] ?? WEEKDAYS[`${bare}а`]
  if (wd) {
    const cur = base.getUTCDay() === 0 ? 7 : base.getUTCDay()
    const diff = (wd - cur + 7) % 7
    const d = new Date(base.getTime() + diff * 86400000)
    return { iso: atClock(d, 18, 0), day: dayKey(d), kind: 'weekday' }
  }
  // «25 дек» / «25 дек 2026» / «dec 25» / «25.12» / «25.12.26»
  const words = s.split(/[\s,]+/).filter(Boolean)
  for (let i = 0; i < words.length; i++) {
    const month = MONTHS[words[i]]
    if (!month) continue
    const numWord = words[i - 1] ?? words[i + 1]
    const m = /^(\d{1,2})$/.exec(numWord ?? '')
    if (!m) continue
    const day = Number(m[1])
    if (day < 1 || day > 31) continue
    let year = base.getUTCFullYear()
    const y = /\d{2,4}/.exec(words[i + 1] ?? '')
    if (y && words[i + 1] !== numWord) year = Number(y[0].length === 2 ? `20${y[0]}` : y[0])
    let d = new Date(Date.UTC(year, month - 1, day))
    if (d.getTime() < base.getTime() - 86400000 && !(y && words[i + 1] !== numWord)) d = new Date(Date.UTC(year + 1, month - 1, day))
    return { iso: atClock(d, 18, 0), day: dayKey(d), kind: 'date' }
  }
  // Numeric «25.12» / «25.12.2026» / «12/25» — day-first (ru convention);
  // unambiguous when the first number > 12.
  const num = DATE_ONLY_RE.exec(s)
  if (num) {
    const a = Number(num[1]), b = Number(num[2])
    const year = num[3] ? (num[3].length === 2 ? 2000 + Number(num[3]) : Number(num[3])) : base.getUTCFullYear()
    const day = a > 12 ? a : b > 12 ? b : a
    const month = a > 12 ? b : b > 12 ? a : b
    const d = new Date(Date.UTC(year, month - 1, day))
    if (!Number.isNaN(d.getTime())) return { iso: atClock(d, 18, 0), day: dayKey(d), kind: 'date' }
  }
  return null
}

/** ISO day key → human label («завтра», «пт, 25 дек») for the preview chip. */
export function describeDay(day: string, today: string, locale: string): string {
  const diff = Math.round((new Date(`${day}T00:00:00Z`).getTime() - new Date(`${today}T00:00:00Z`).getTime()) / 86400000)
  if (diff === 0) return locale.startsWith('ru') ? 'сегодня' : 'today'
  if (diff === 1) return locale.startsWith('ru') ? 'завтра' : 'tomorrow'
  if (diff === 2) return locale.startsWith('ru') ? 'послезавтра' : 'in 2 days'
  if (diff === -1) return locale.startsWith('ru') ? 'вчера' : 'yesterday'
  return new Intl.DateTimeFormat(locale, { weekday: 'short', day: 'numeric', month: 'short' }).format(new Date(`${day}T00:00:00Z`))
}

// ---- The line parser ----

/** Parse the composer text into a draft. Tokens are whitespace-separated;
 *  multi-word dates («в пятницу», «через 3 дня») are joined greedily. The
 *  deadline clock («в 15:00») only applies when a date token exists. */
export function parseSmartInput(text: string, today: string): ParsedDraft {
  const draft: ParsedDraft = { ...EMPTY_DRAFT, tags: [] }
  const words = text.trim().split(/\s+/).filter(Boolean)
  const title: string[] = []
  let clock: { h: number; m: number } | null = null
  let pendingClock: { h: number; m: number } | null = null
  let i = 0

  while (i < words.length) {
    const w = words[i]
    const lower = w.toLowerCase()
    const next = words[i + 1]

    // A lone preposition before a time / date is glue, not a title word.
    if ((lower === 'в' || lower === 'во' || lower === 'on') && next && (/^\d{1,2}[:.]\d{2}$/.test(next) || parseNaturalDate(next, today))) {
      i++
      continue
    }
    // #тег
    if (w.startsWith('#') && w.length > 1) {
      draft.tags.push(w.slice(1))
      i++
      continue
    }
    // @folder:<путь> — рабочая папка агента, а НЕ проект: разбирается до
    // `@`-проекта, иначе `@folder:src/backend` становился бы проектом с
    // именем «folder:src/backend» (docs/chat-mentions.md).
    const folderMatch = FOLDER_RE.exec(w)
    if (folderMatch) {
      draft.folder = folderMatch[1].replace(/\.+$/, '') || draft.folder
      i++
      continue
    }
    // @проект
    if (w.startsWith('@') && w.length > 1) {
      draft.project = w.slice(1)
      i++
      continue
    }
    // !high / !!  → priority
    if (w.startsWith('!') && w.length > 1) {
      const key = w.replace(/^!+/, '').toLowerCase()
      if (key === '' ) { draft.priority = 'high'; i++; continue }
      const p = PRIORITY_ALIAS[key]
      if (p) { draft.priority = p; i++; continue }
      // Unknown «!word» — treat as «high» and keep the word in the title.
      draft.priority = draft.priority ?? 'high'
      title.push(w.slice(1))
      i++
      continue
    }
    // 2ч / 45мин
    const dur = DURATION_RE.exec(w)
    if (dur) {
      const n = Number(dur[1].replace(',', '.'))
      const unit = dur[2].toLowerCase()
      draft.minutes = Math.round(unit.startsWith('ч') || unit.startsWith('h') ? n * 60 : n)
      i++
      continue
    }
    // 15:00 / в 15:00 (the «в» is consumed as a title word below when alone)
    if (/^\d{1,2}[:.]\d{2}$/.test(lower)) {
      const [h, m] = lower.split(/[:.]/).map(Number)
      if (h <= 23 && m <= 59) { pendingClock = { h, m }; i++; continue }
    }
    // A lone «в» / «on» right before a date word is glued to it below.
    // Dates: strip trailing punctuation so «завтра.» still parses.
    const wClean = w.replace(/[.,;:!?]+$/, '')
    const nextClean = next?.replace(/[.,;:!?]+$/, '') ?? ''
    // Three-word relative dates: «через 3 дня», «in 2 weeks».
    const three = next && words[i + 2] ? `${wClean} ${nextClean} ${words[i + 2].replace(/[.,;:!?]+$/, '')}` : ''
    const guessThree = three ? parseNaturalDate(three, today) : null
    if (guessThree) {
      draft.deadline = guessThree.iso
      draft.deadlineType = draft.deadlineType ?? 'target'
      if (pendingClock) clock = pendingClock
      i += 3
      continue
    }
    // Two-word dates: «в пятницу», «25 дек», «после завтра»
    const two = next ? `${wClean} ${nextClean}` : ''
    const guessTwo = two ? parseNaturalDate(two, today) : null
    if (guessTwo && !/^\d{1,2}[:.]\d{2}$/.test(next.toLowerCase())) {
      draft.deadline = guessTwo.iso
      draft.deadlineType = draft.deadlineType ?? 'target'
      if (pendingClock) clock = pendingClock
      i += 2
      continue
    }
    // One-word dates: «завтра», «сегодня», «пятницу», «25.12»
    const guessOne = parseNaturalDate(wClean, today)
    if (guessOne) {
      draft.deadline = guessOne.iso
      draft.deadlineType = draft.deadlineType ?? 'target'
      if (pendingClock) clock = pendingClock
      i++
      continue
    }
    title.push(wClean)
    i++
  }

  // Apply a trailing clock («завтра в 15:00») to the date.
  if (clock && draft.deadline) {
    const d = new Date(draft.deadline)
    draft.deadline = atClock(d, clock.h, clock.m)
  } else if (pendingClock && draft.deadline) {
    const d = new Date(draft.deadline)
    draft.deadline = atClock(d, pendingClock.h, pendingClock.m)
  }

  // Past day → warn but keep (the user may mean it).
  if (draft.deadline && draft.deadline.slice(0, 10) < today) {
    draft.warnings.push('past')
  }

  let clean = title.join(' ').replace(/\s+/g, ' ').trim()
  clean = clean.replace(/[,.:;]+$/, '')
  draft.title = clean ? clean.charAt(0).toUpperCase() + clean.slice(1) : ''
  return draft
}

/** Suggestions for the token being typed («#фин» → [#финансы, #формирование]). */
export function suggestTokens(prefix: string, tags: string[], projects: { id: string; name: string }[], priorities: string[]): string[] {
  if (!prefix) return []
  const kind = prefix[0]
  const rest = prefix.slice(1).toLowerCase()
  if (kind === '#') return tags.filter((t) => t.toLowerCase().startsWith(rest)).slice(0, 6).map((t) => `#${t}`)
  if (kind === '@') return projects.filter((p) => p.name.toLowerCase().startsWith(rest) || p.id.toLowerCase().startsWith(rest)).slice(0, 6).map((p) => `@${p.name}`)
  if (kind === '!') return priorities.filter((p) => p.startsWith(rest)).slice(0, 4).map((p) => `!${p}`)
  return []
}

/** Is the caret on a completable token? Returns the token start index. */
export function tokenAtCaret(text: string, caret: number): { start: number; token: string } | null {
  const before = text.slice(0, caret)
  const m = /(?:^|\s)([#@!]\S*)$/.exec(before)
  if (!m) return null
  return { start: caret - m[1].length, token: m[1] }
}

/** «Похоже на»: open tasks whose normalised title shares ≥ 60 % of words. */
export function similarTasks(draftTitle: string, tasks: { id: string; title: string; status: string }[], limit = 3): typeof tasks {
  const norm = (s: string) => s.toLowerCase().replace(/[^\p{L}\p{N}\s]/gu, '').split(/\s+/).filter((w) => w.length > 2)
  const a = new Set(norm(draftTitle))
  if (a.size === 0) return []
  const out: typeof tasks = []
  for (const task of tasks) {
    const b = norm(task.title)
    if (b.length === 0) continue
    const hits = b.filter((w) => a.has(w)).length
    if (hits / Math.max(a.size, b.length) >= 0.6) out.push(task)
    if (out.length >= limit) break
  }
  return out
}

export const PRIORITY_WORDS: Record<WorkTaskPriority, string> = {
  critical: 'critical', high: 'high', medium: 'medium', low: 'low',
}
