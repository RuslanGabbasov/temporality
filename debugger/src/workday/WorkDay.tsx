import { useCallback, useEffect, useState, type ReactNode } from 'react'
import { ChevronLeft, ChevronRight, Settings } from '@carbon/icons-react'
import { workday as fetchWorkday, type Workday } from '../kernelApi'
import { useI18n } from '../i18n'
import QuickAdd from './QuickAdd'
import FocusDay from './FocusDay'
import CalendarPanel from './CalendarPanel'
import DayPlan from './DayPlan'
import DayReview from './DayReview'
import Inbox from './Inbox'
import Expectations from './Expectations'
import TaskList from './TaskList'
import NotificationsBell from './NotificationsBell'
import { LoadChip } from './Chips'
import Popover from './Popover'
import { cardStyle, columnsStyle, columnStyle, errorStyle, iconButtonStyle, linkStyle, mutedStyle } from './styles'
import { SkeletonLines } from '../Skeleton'
import { browserTimeZone } from './timezones'
import { shiftDateKey } from './helpers'

// «Мой день» (ТЗ §3), two columns ordered by importance. LEFT (the plan, ~3fr):
// Фокус дня → Задачи → План дня — the task list sits ABOVE the calendar (the
// day timeline / week grid), the plan card closes the column. RIGHT (the
// context, ~2fr): Входящие → Ожидания → the fact cards (Согласования / Запуски /
// Метрики / Обучение, passed in as `aside` by brief/PersonalBrief). One compact
// header: the date with ◄ ►, the load chip, the supervisor summary, «Обзор
// дня», the calendar gear and the notifications bell; QuickAdd sits right under
// it (capture first). Обзор дня (DayReview) is the end-of-day ritual: full-width
// at the very bottom, collapsed until the header toggle opens it.
// Notification / conflict links land here and jump to the task card (expanded)
// or the inbox item.

function scrollTo(selector: string) {
  window.setTimeout(() => {
    document.querySelector(selector)?.scrollIntoView({ behavior: 'smooth', block: 'center' })
  }, 60)
}

export default function WorkDay({ summary, headerExtra, aside }: { summary?: string[]; headerExtra?: ReactNode; aside?: ReactNode }) {
  const { t, locale } = useI18n()
  // The day is drawn and scoped in the viewer's zone — the same zone goes to
  // the backend (day bounds / the 09:00–18:00 window) and into the timeline.
  const tz = browserTimeZone()
  const [date, setDate] = useState('')
  const [day, setDay] = useState<Workday | null>(null)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [inboxSignal, setInboxSignal] = useState(0)
  const [tasksSignal, setTasksSignal] = useState(0)
  const [reviewOpen, setReviewOpen] = useState(false)
  const [expandTaskID, setExpandTaskID] = useState('')
  const [highlightItemID, setHighlightItemID] = useState('')

  const load = useCallback(async () => {
    try {
      const page = await fetchWorkday(date || undefined, undefined, tz)
      setDay(page)
      setError('')
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setLoading(false)
    }
  }, [date, tz])

  useEffect(() => { void load() }, [load])

  // Any day-level mutation (scheduling, status changes, replan) refetches the
  // aggregate and nudges the task list to re-read its rows.
  const onDayChanged = useCallback(() => {
    void load()
    setTasksSignal((n) => n + 1)
  }, [load])

  // Notification / conflict deep links: expand the task card in the list.
  const openTask = useCallback((taskID: string) => {
    if (!taskID) return
    setExpandTaskID(taskID)
    setTasksSignal((n) => n + 1)
    scrollTo(`#task-${taskID}`)
  }, [])

  const openItem = useCallback((itemID: string) => {
    if (!itemID) return
    setHighlightItemID(itemID)
    setInboxSignal((n) => n + 1)
    scrollTo(`[data-inbox-item="${itemID}"]`)
  }, [])

  // Title lookup for conflict links (task rows already loaded in the day).
  const titleOf = useCallback((taskID: string): string | undefined => {
    for (const list of [day?.today, day?.unscheduled, day?.overdue]) {
      const hit = (list ?? []).find((task) => task.id === taskID)
      if (hit) return hit.title
    }
    return undefined
  }, [day])

  const shownDate = day?.date ?? date
  const dayTitle = (() => {
    if (!shownDate) return ''
    const d = new Date(`${shownDate}T00:00:00Z`)
    return Number.isNaN(d.getTime()) ? shownDate : new Intl.DateTimeFormat(locale, { weekday: 'long', day: 'numeric', month: 'long', timeZone: 'UTC' }).format(d)
  })()

  return (
    <div data-testid="work-day">
      {/* One header: date navigation + load + smart add + day-level actions.
          `headerExtra` lets the «Мой день» tab fold its own line (the brief's
          source label and «Обновить») into this row — one heading, not two. */}
      <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', flexWrap: 'wrap', marginBottom: '0.8rem' }}>
        <span style={{ fontSize: '0.95rem', color: 'var(--tm-text-2)', textTransform: 'capitalize' }}>{dayTitle}</span>
        <span style={{ display: 'inline-flex', gap: '0.1rem' }}>
          <button type="button" data-testid="day-prev" title={t('workday.prev_day')} onClick={() => setDate(shiftDateKey(shownDate, -1))} style={iconButtonStyle}><ChevronLeft size={15} /></button>
          <button type="button" data-testid="day-next" title={t('workday.next_day')} onClick={() => setDate(shiftDateKey(shownDate, 1))} style={iconButtonStyle}><ChevronRight size={15} /></button>
        </span>
        {day && <LoadChip load={day.load} />}
        {headerExtra}
        <span style={{ flex: 1 }} />
        <button
          type="button"
          data-testid="workday-review-toggle"
          onClick={() => setReviewOpen((prev) => !prev)}
          style={{ ...linkStyle, color: reviewOpen ? 'var(--tm-teal, #4fbdba)' : 'var(--tm-text-2)', whiteSpace: 'nowrap' }}
        >
          {t('workday.review_title')}
        </button>
        <Popover
          testId="calendar-popover"
          trigger={({ onClick, 'aria-expanded': open }) => (
            <button type="button" data-testid="calendar-toggle" aria-expanded={open} onClick={onClick} title={t('workday.calendar_open_hint')} style={{ ...iconButtonStyle, color: open ? 'var(--tm-teal, #4fbdba)' : undefined }}>
              <Settings size={15} />
            </button>
          )}
        >
          {() => (
            <div onClick={(e) => e.stopPropagation()} style={{ minWidth: '20rem' }}>
              <CalendarPanel onChanged={onDayChanged} bare />
            </div>
          )}
        </Popover>
        <NotificationsBell onOpenTask={openTask} onOpenItem={openItem} />
      </div>

      <QuickAdd
        onInboxAdded={() => setInboxSignal((n) => n + 1)}
        onTaskCreated={() => setTasksSignal((n) => n + 1)}
        onOpenTask={openTask}
      />

      {error && <div style={{ ...errorStyle, marginBottom: '0.4rem' }}>{t('workday.error')}: {error}</div>}
      {loading && !day && (
        <div style={cardStyle}>
          <SkeletonLines lines={4} />
        </div>
      )}

      <div style={columnsStyle}>
        {/* Left: the plan — focus first, then the TASK LIST above the calendar
            (the day timeline / week grid): work list before the time grid. */}
        <div style={columnStyle}>
          {day && (
            <FocusDay date={day.date} summary={summary} focus={day.focus ?? []} load={day.load} onChanged={onDayChanged} />
          )}
          <TaskList refreshSignal={tasksSignal} expandTaskID={expandTaskID} />
          {day && (
            <DayPlan
              date={day.date}
              blocks={day.blocks ?? []}
              free={day.free ?? []}
              unscheduled={day.unscheduled ?? []}
              load={day.load}
              conflicts={day.conflicts ?? []}
              calendar={day.calendar ?? []}
              tz={tz}
              onChanged={onDayChanged}
              onSelectDate={(next) => setDate(next)}
              onOpenTask={openTask}
              titleOf={titleOf}
            />
          )}
        </div>

        {/* Right: the context — inbox, expectations, then the fact cards. */}
        <div style={columnStyle}>
          <Inbox refreshSignal={inboxSignal} highlightItemID={highlightItemID} onTaskCreated={() => setTasksSignal((n) => n + 1)} onOpenTask={openTask} />
          {day && <Expectations expectations={day.expectations ?? []} />}
          {aside}
        </div>
      </div>

      {/* Обзор дня — the end-of-day ritual, full-width at the very bottom,
          collapsed until the header toggle opens it. */}
      {reviewOpen && <DayReview date={shownDate} onOpenTask={openTask} onOpenItem={openItem} />}

      {!day && !loading && !error && <div style={mutedStyle}>{t('workday.empty')}</div>}
    </div>
  )
}
