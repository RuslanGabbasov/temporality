/**
 * Activity UI карточки рана (docs/agent-observability.md §9, §12): панель
 * наблюдаемости поверх Unified Activity Events — снапшот §4.3 и события
 * журнала через `/api/v1/observations/runs/activity*`. Общий компонент
 * ActivityView из @temporality/ui-core; здесь — платформенная обвязка web:
 * загрузка, подписка на журнал-стрим (переподключение — забота
 * journalStream) и подписи из i18n.
 */

import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  ActivityView,
  UI_UPDATE_MIN_INTERVAL_MS,
  isCriticalActivityEvent,
  type ActivityConnectionState,
  type ActivityEvent,
  type ActivitySnapshot,
  type ActivityViewLabels,
  type ExecutionGraphData,
  type ExecutionHealth,
  type FocusMapData,
  type SupervisorReport,
} from '@temporality/ui-core'
import '@temporality/ui-core/activity/activity.css'
import { observationApi } from './observationApi'
import { subscribeRunJournal, type EventsLostInfo, type JournalStreamStatus } from './journalStream'
import { useI18n } from './i18n'

/** Потолок ленты: длинные раны не должны тащить в браузер весь журнал. */
const EVENTS_CAP = 2000
/** Резервный поллинг живого рана — страховка от пропущенных кадров. */
const LIVE_POLL_MS = 30_000

export interface RunActivityProps {
  project: string
  runId: string
  /** Ран в полёте: включает подписку на журнал-стрим. */
  live: boolean
  title: string
  executor?: string
  duration?: string
  /** «Открыть полное наблюдение» — в web это вкладка трассировки. */
  onOpenFull?: () => void;
  /** «Перейти к управлению run» (§18.5) — к элементам управления раном. */
  onManage?: () => void;
  onStop?: () => void;
  canViewRaw?: boolean;
  /** Скрыть ленту истории: в режиме «Управление» история принадлежит Trace
   *  (web-desktop-parity-v2 §2.2 — режимы не дублируют друг друга). */
  hideFeed?: boolean;
}

export default function RunActivity({
  project,
  runId,
  live,
  title,
  executor,
  duration,
  onOpenFull,
  onManage,
  onStop,
  canViewRaw = true,
  hideFeed = false,
}: RunActivityProps) {
  const { t, locale } = useI18n()
  const [snapshot, setSnapshot] = useState<ActivitySnapshot | null>(null)
  const [events, setEvents] = useState<ActivityEvent[]>([])
  const [focus, setFocus] = useState<FocusMapData | null>(null)
  const [health, setHealth] = useState<ExecutionHealth | null>(null)
  const [graph, setGraph] = useState<ExecutionGraphData | null>(null)
  const [supervisor, setSupervisor] = useState<SupervisorReport | null>(null)
  const [error, setError] = useState('')
  const [collapsed, setCollapsed] = useState(false)
  // State-бейдж соединения (§9.8 disconnected/reconnecting, §16): пока кадры
  // журнала не доходят — панель честно показывает состояние соединения, а не
  // «застывший» поток событий.
  const [connection, setConnection] = useState<ActivityConnectionState | undefined>(undefined)
  // Честная индикация потери событий (§4.3 S-04/S-10, §8.1): если
  // восстановление подписки перепрыгнуло часть журнала, панель говорит об
  // этом явно, а не молча показывает неполную ленту.
  const [eventsLost, setEventsLost] = useState<EventsLostInfo | null>(null)
  // Снимок с прошлого runId не должен мелькать в новой карточке.
  useEffect(() => {
    setSnapshot(null)
    setEvents([])
    setFocus(null)
    setHealth(null)
    setGraph(null)
    setSupervisor(null)
    setError('')
    setConnection(undefined)
    setEventsLost(null)
  }, [project, runId])

  const inFlight = useRef(false)
  const reload = useCallback(async () => {
    if (inFlight.current) return
    inFlight.current = true
    try {
      // Снапшот и события параллельно: снапшот — агрегат журнала (§4.1),
      // события — лента; каждая сторона падает независимо (§18.1) — сбой
      // одного агрегата не рушит остальные.
      const [nextSnapshot, firstPage, focusData, healthData, graphData, supervisorData] = await Promise.all([
        observationApi.runActivity(project, runId),
        observationApi.runActivityEvents(project, runId, { limit: 500 }),
        observationApi.runActivityFocus(project, runId).catch(() => null),
        observationApi.runActivityHealth(project, runId).catch(() => null),
        observationApi.runActivityGraph(project, runId).catch(() => null),
        observationApi.runActivitySupervisor(project, runId).catch(() => null),
      ])
      const collected = [...firstPage.events]
      let cursor = firstPage.next_cursor
      while (cursor && collected.length < EVENTS_CAP) {
        // Сквозной sequence внутри run (§3.1): сервер нумерует страницу от
        // after_sequence (§12.1) — передаём последнюю позицию полученной
        // страницы, иначе sequence страниц дублируются.
        const afterSequence = collected[collected.length - 1]?.sequence ?? 0
        const page = await observationApi.runActivityEvents(project, runId, { limit: 500, cursor, afterSequence })
        collected.push(...page.events)
        cursor = page.next_cursor
      }
      setSnapshot(nextSnapshot)
      setEvents(collected)
      setFocus(focusData)
      setHealth(healthData)
      setGraph(graphData)
      setSupervisor(supervisorData)
      setError('')
    } catch (failure) {
      setError(failure instanceof Error ? failure.message : String(failure))
    } finally {
      inFlight.current = false
    }
  }, [project, runId])

  useEffect(() => {
    void reload()
  }, [reload])

  // Живой хвост: события журнала идут без искусственного throttling
  // (§5.3 «Event Stream»), кадры стрима будят обновление панели с
  // политикой §5.3 «UI Updates»: обычный текст — не чаще интервала, события
  // критической важности (ошибки, человек, терминал) — немедленно.
  // journalStream сам переподключается с backoff — после восстановления связи
  // кадры снова доходят и панель догоняет журнал (§18.3 «восстановление после
  // потери соединения»).
  useEffect(() => {
    if (!live) return
    const controller = new AbortController()
    let timer: number | undefined
    const schedule = (delay: number) => {
      if (timer !== undefined) window.clearTimeout(timer)
      timer = window.setTimeout(() => {
        timer = undefined
        void reload()
      }, delay)
    }
    subscribeRunJournal(
      runId,
      (frame) => {
        let type = frame.event
        try {
          type = (JSON.parse(frame.data) as { type?: string }).type ?? frame.event
        } catch { /* сырой кадр — обновляем как обычный */ }
        const critical = frame.event === 'done' || isCriticalActivityEvent({ type })
        schedule(critical ? 0 : UI_UPDATE_MIN_INTERVAL_MS)
      },
      controller.signal,
      {
        tail: true,
        onStatus: (status: JournalStreamStatus) => setConnection(status),
        onEventsLost: (lost: EventsLostInfo) => setEventsLost(lost),
      },
    )
    const poll = window.setInterval(() => void reload(), LIVE_POLL_MS)
    return () => {
      controller.abort()
      if (timer !== undefined) window.clearTimeout(timer)
      window.clearInterval(poll)
    }
  }, [runId, live, reload])

  const labels: ActivityViewLabels = useMemo(
    () => ({
      current: t('runs.activity.current'),
      progress: (completed, total) => t('runs.activity.progress', { completed: String(completed), total: String(total) }),
      steps: t('runs.activity.steps'),
      feed: t('runs.activity.feed'),
      filters: {
        all: t('runs.activity.filter_all'),
        activity: t('runs.activity.filter_activity'),
        tools: t('runs.activity.filter_tools'),
        results: t('runs.activity.filter_results'),
        errors: t('runs.activity.filter_errors'),
        delegation: t('runs.activity.filter_delegation'),
        human: t('runs.activity.filter_human'),
      },
      raw: t('runs.activity.raw'),
      targets: t('runs.activity.targets'),
      agents: t('runs.activity.agents'),
      openFull: t('runs.activity.open_full'),
      stop: t('runs.activity.stop'),
      annotation: {
        badge: t('runs.activity.annotation_badge'),
        types: {
          progress: t('runs.activity.annotation_type_progress'),
          summary: t('runs.activity.annotation_type_summary'),
          explanation: t('runs.activity.annotation_type_explanation'),
          warning: t('runs.activity.annotation_type_warning'),
          decision_context: t('runs.activity.annotation_type_decision_context'),
          result: t('runs.activity.annotation_type_result'),
        },
        related: t('runs.activity.annotation_related'),
        operations: t('runs.activity.annotation_operations'),
        openEvent: t('runs.activity.annotation_open_event'),
      },
      connection: {
        connected: t('runs.activity.connection_connected'),
        reconnecting: t('runs.activity.connection_reconnecting'),
        disconnected: t('runs.activity.connection_disconnected'),
      },
      feedMore: t('runs.activity.feed_more'),
      focus: {
        title: t('runs.activity.focus_title'),
        empty: t('runs.activity.focus_empty'),
        modified: t('runs.activity.focus_modified'),
        history: t('runs.activity.focus_history'),
        showAll: t('runs.activity.focus_show_all'),
        openEvent: t('runs.activity.focus_open_event'),
        filterAll: t('runs.activity.focus_filter_all'),
        kinds: {
          file: t('runs.activity.focus_kind_file'),
          directory: t('runs.activity.focus_kind_directory'),
          repository: t('runs.activity.focus_kind_repository'),
          process: t('runs.activity.focus_kind_process'),
          service: t('runs.activity.focus_kind_service'),
          url: t('runs.activity.focus_kind_url'),
        },
      },
      health: {
        title: t('runs.activity.health_title'),
        warnings: t('runs.activity.health_warnings'),
        humanRequests: t('runs.activity.health_human_requests'),
        errors: t('runs.activity.health_errors'),
        retries: t('runs.activity.health_retries'),
        budget: t('runs.activity.health_budget'),
        validations: t('runs.activity.health_validations'),
        unresolved: t('runs.activity.health_unresolved'),
        anomalies: t('runs.activity.health_anomalies'),
        anomalyKinds: {
          repeated_tool_calls: t('runs.activity.health_anomaly_repeated'),
          no_progress: t('runs.activity.health_anomaly_noprogress'),
        },
        sinceProgress: t('runs.activity.health_since_progress'),
        activeAgents: t('runs.activity.health_active_agents'),
        pendingSubtasks: t('runs.activity.health_pending_subtasks'),
        tokens: t('runs.activity.health_tokens'),
        cost: t('runs.activity.health_cost'),
        expand: t('runs.activity.health_expand'),
      },
      graph: {
        title: t('runs.activity.graph_title'),
        empty: t('runs.activity.graph_empty'),
        nodes: t('runs.activity.graph_nodes'),
        artifacts: t('runs.activity.graph_artifacts'),
        result: t('runs.activity.graph_result'),
        executor: t('runs.activity.graph_executor'),
        dependencies: t('runs.activity.graph_dependencies'),
        openEvent: t('runs.activity.graph_open_event'),
        nodeTypes: {
          root: t('runs.activity.graph_type_root'),
          step: t('runs.activity.graph_type_step'),
          branch: t('runs.activity.graph_type_branch'),
          agent: t('runs.activity.graph_type_agent'),
          artifact: t('runs.activity.graph_type_artifact'),
          validation: t('runs.activity.graph_type_validation'),
        },
      },
      supervisor: {
        title: t('runs.activity.supervisor_title'),
        empty: t('runs.activity.supervisor_empty'),
        manage: t('runs.activity.supervisor_manage'),
        kinds: {
          cycle: t('runs.activity.supervisor_kind_cycle'),
          plan_deviation: t('runs.activity.supervisor_kind_plan_deviation'),
          budget_risk: t('runs.activity.supervisor_kind_budget_risk'),
          no_progress: t('runs.activity.supervisor_kind_no_progress'),
          repeated_tool_calls: t('runs.activity.supervisor_kind_repeated'),
        },
        actions: {
          pause_run: t('runs.activity.supervisor_action_pause'),
          stop_run: t('runs.activity.supervisor_action_stop'),
          stop_operation: t('runs.activity.supervisor_action_stop_operation'),
          clarification: t('runs.activity.supervisor_action_clarify'),
          request_explanation: t('runs.activity.supervisor_action_verify'),
          restrict_mandate: t('runs.activity.supervisor_action_restrict'),
        },
        reason: t('runs.activity.supervisor_reason'),
        openEvent: t('runs.activity.supervisor_open_event'),
      },
    }),
    [t],
  );

  if (!snapshot) {
    return (
      <section className="activity-view activity-view--pending">
        {error ? (
          <div className="activity-view__error">{t('runs.activity.load_failed')}: {error}</div>
        ) : (
          <div className="activity-view__error">{t('runs.activity.loading')}</div>
        )}
      </section>
    )
  }
  return (
    <>
      {/* Ошибка догрузки не рушит панель: показываем последний снимок и
          подсказку (§18.1 «ошибки источников не блокируют остальное»). */}
      {error && <div className="activity-view__error">{t('runs.activity.load_failed')}: {error}</div>}
      {eventsLost && (
        <div className="activity-view__error">
          {t('runs.activity.events_lost', { at: eventsLost.before.occurredAt })}
        </div>
      )}
      <ActivityView
        snapshot={snapshot}
        events={events}
        locale={locale}
        title={title}
        executor={executor}
        duration={duration}
        labels={labels}
        collapsed={collapsed}
        connection={connection}
        onToggleCollapse={() => setCollapsed((value) => !value)}
        onOpenFull={onOpenFull}
        onStop={onStop}
        canViewRaw={canViewRaw}
        hideFeed={hideFeed}
        focus={focus ?? undefined}
        health={health ?? undefined}
        graph={graph ?? undefined}
        supervisor={supervisor ?? undefined}
        onOpenEvent={onOpenFull}
        onManage={onManage}
        onAction={(action) => {
          // §13.1: действие исполняет Execution Control Plane — здесь только
          // разрешённые платформой обработчики. Полный контур Intervention
          // (пауза/мандаты) подключается к той же панели этим слотом.
          if (action === 'stop_run') onStop?.()
        }}
      />
    </>
  )
}
