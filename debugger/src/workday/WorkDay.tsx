import { useCallback, useEffect, useState } from 'react'
import { workday as fetchWorkday, type Workday } from '../kernelApi'
import { useT } from '../i18n'
import QuickAdd from './QuickAdd'
import FocusDay from './FocusDay'
import CalendarPanel from './CalendarPanel'
import DayPlan from './DayPlan'
import DayReview from './DayReview'
import Inbox from './Inbox'
import Expectations from './Expectations'
import TaskList from './TaskList'
import NotificationsBell from './NotificationsBell'
import { cardStyle, linkStyle, mutedStyle } from './styles'
import { SkeletonLines } from '../Skeleton'

// «Мой день» composition (ТЗ §3): QuickAdd on top (with the notifications
// bell and the «Обзор дня» action in the header row), then Фокус дня, План дня
// (day/week, time blocks, conflicts), the inline day review panel, Inbox,
// Ожидания and Задачи. The workday aggregate feeds focus/plan/expectations;
// the task list and inbox own their fetches and signal back on mutations.
// Notification / conflict links land here and jump to the task card (expanded)
// or the inbox item.

function scrollTo(selector: string) {
  window.setTimeout(() => {
    document.querySelector(selector)?.scrollIntoView({ behavior: 'smooth', block: 'center' })
  }, 60)
}

export default function WorkDay({ summary }: { summary?: string[] }) {
  const t = useT()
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
      const page = await fetchWorkday(date || undefined)
      setDay(page)
      setError('')
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setLoading(false)
    }
  }, [date])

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

  return (
    <div data-testid="work-day">
      <QuickAdd
        onInboxAdded={() => setInboxSignal((n) => n + 1)}
        onTaskCreated={() => setTasksSignal((n) => n + 1)}
        trailing={(
          <>
            <button
              type="button"
              data-testid="workday-review-toggle"
              onClick={() => setReviewOpen((prev) => !prev)}
              style={{ ...linkStyle, color: 'var(--tm-text-2)', whiteSpace: 'nowrap' }}
            >
              {t('workday.review_title')}
            </button>
            <NotificationsBell onOpenTask={openTask} onOpenItem={openItem} />
          </>
        )}
      />

      {error && (
        <div style={{ ...cardStyle, borderColor: 'var(--tm-danger)', color: 'var(--tm-danger)', fontSize: '0.82rem' }}>
          {t('workday.error')}: {error}
        </div>
      )}
      {loading && !day && (
        <div style={{ ...cardStyle }}>
          <SkeletonLines lines={4} />
        </div>
      )}

      {reviewOpen && <DayReview date={day?.date ?? date} onOpenTask={openTask} onOpenItem={openItem} />}

      {day && (
        <>
          <FocusDay date={day.date} summary={summary} focus={day.focus ?? []} load={day.load} onChanged={onDayChanged} />
          {/* «Календарь» (§8.5): the collapsible connections panel — a sync or
              an edit refetches the day aggregate below. */}
          <CalendarPanel onChanged={onDayChanged} />
          <DayPlan
            date={day.date}
            blocks={day.blocks ?? []}
            free={day.free ?? []}
            unscheduled={day.unscheduled ?? []}
            load={day.load}
            conflicts={day.conflicts ?? []}
            calendar={day.calendar ?? []}
            onChanged={onDayChanged}
            onSelectDate={(next) => setDate(next)}
            onOpenTask={openTask}
            onReview={() => setReviewOpen(true)}
            titleOf={titleOf}
          />
        </>
      )}

      <Inbox refreshSignal={inboxSignal} highlightItemID={highlightItemID} onTaskCreated={() => setTasksSignal((n) => n + 1)} onOpenTask={openTask} />

      {day && <Expectations expectations={day.expectations ?? []} />}

      <TaskList refreshSignal={tasksSignal} expandTaskID={expandTaskID} />

      {!day && !loading && !error && <div style={mutedStyle}>{t('workday.empty')}</div>}
    </div>
  )
}
