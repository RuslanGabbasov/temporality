/**
 * Activity UI (docs/agent-observability.md §9) — универсальный компонент
 * наблюдаемости запуска для web и desktop: Header, Current Activity,
 * Progress, Semantic Stepper и Activity Feed. Общая разметка
 * (`activity-view*`/`activity-*` классы) и поведение; платформа подаёт
 * подписи, оформление действий и «кожу» через слоты — тот же контракт, что
 * у OutlineTree/AnnotationNotePopover.
 */

import { memo, useCallback, useMemo, useRef, useState, type ReactNode } from "react";
import {
  ACTIVITY_FEED_FILTERS,
  activityAnnotationOf,
  activityCategoryLabel,
  activityEventVisible,
  activityFeedBucket,
  activityStatusLabel,
  type ActivityAnnotation,
  type ActivityEvent,
  type ActivityFeedFilter,
  type ActivityInfo,
  type ActivitySnapshot,
  type ExecutionGraphData,
  type ExecutionHealth,
  type FocusMapData,
  type SupervisorFinding,
  type SupervisorReport,
  type SemanticStep,
  semanticSteps,
} from "./model";
import {
  ExecutionHealthPanel,
  FocusMapPanel,
  type ExecutionHealthLabels,
  type FocusMapLabels,
} from "./panels";
import { ExecutionGraphPanel, type ExecutionGraphLabels } from "./graph";
import { SupervisorPanel, type SupervisorLabels } from "./supervisor";
import { describeActivityEvent, provenanceText, useActivitySummary } from "./semantic";

/** Подписи платформы (§3.3: локализация фиксированных состояний — общая,
 *  служебные подписи приходят из i18n клиента). */
export interface ActivityViewLabels {
  current: string;
  progress: (completed: number, total: number) => string;
  steps: string;
  feed: string;
  filters: Record<ActivityFeedFilter, string>;
  /** «Сырые данные» — подпись раскрытия технических деталей события. */
  raw: string;
  targets: string;
  agents: string;
  /** «Открыть полное наблюдение» (§9.2). */
  openFull: string;
  /** «Остановить» (§9.2) — только при полномочии. */
  stop: string;
  /** Аннотации модели (§7.5): бейдж отличия от фактов и переход к событиям. */
  annotation: {
    /** «Аннотация модели» — бейдж, что это вывод модели, а не факт. */
    badge: string;
    /** Подписи типов аннотаций §7.3 (progress…result). */
    types: Record<string, string>;
    /** «Основания» — заголовок списка related_event_ids. */
    related: string;
    /** «Операции» — заголовок related_operation_ids. */
    operations: string;
    /** «Перейти к событию» — переход к событию-основанию. */
    openEvent: string;
  };
  /** State-бейдж соединения (§9.8 disconnected/reconnecting, §16):
   *  единый вид для Web и Desktop, различается текстом, не только цветом. */
  connection: Record<ActivityConnectionState, string>;
  /** «Показать ранние события» — окно отрисовки длинной ленты (§15.3). */
  feedMore: string;
  /** Зона Focus Map (§9.6). */
  focus: FocusMapLabels;
  /** Зона Execution Health (§9.7). */
  health: ExecutionHealthLabels;
  /** Зона Execution Graph (§6). */
  graph: ExecutionGraphLabels;
  /** Зона рекомендаций Supervisor (§13, §17). */
  supervisor: SupervisorLabels;
}

/**
 * Состояние соединения панели (§9.8: «агент не передаёт события из-за
 * проблем соединения» — отдельное состояние, а не просто пауза).
 */
export type ActivityConnectionState = "connected" | "reconnecting" | "disconnected";

export interface ActivityViewProps {
  snapshot: ActivitySnapshot;
  events: ActivityEvent[];
  locale: string;
  /** Название задачи (§9.2). */
  title: string;
  /** Текущий исполнитель (§9.2). */
  executor?: string;
  /** Длительность запуска — платформа форматирует по своим правилам. */
  duration?: string;
  /** Текущая активность саммаризера (§5.1 Механизм C): показывается, когда
   *  снапшот не несёт явной активности — без выдуманного прогресса. */
  summary?: ActivityInfo;
  /** Focus Map (§7) и Execution Health (§8) — серверные агрегаты запуска. */
  focus?: FocusMapData;
  health?: ExecutionHealth;
  /** Execution Graph (§6) — дерево этапов и зависимости. */
  graph?: ExecutionGraphData;
  /** Supervisor (§17): наблюдения и рекомендации по вмешательству. */
  supervisor?: SupervisorReport;
  /** Переход к связанному событию (§7.2). */
  onOpenEvent?: (eventID: string) => void;
  /** «Перейти к управлению run» (§18.5) — к панели управления платформы. */
  onManage?: () => void;
  /** Управляющее действие (§13.1): платформа передаёт обработчик только
   *  при наличии полномочий — действие исполняет Execution Control Plane. */
  onAction?: (action: string, finding: SupervisorFinding) => void;
  labels: ActivityViewLabels;
  collapsed?: boolean;
  onToggleCollapse?: () => void;
  /** «Открыть полное наблюдение» (§9.2) — переход к запуску. */
  onOpenFull?: () => void;
  /** Остановить выполнение — показывается только при полномочии (§9.2). */
  onStop?: () => void;
  /** Сырые данные события — только при праве (§9.5). */
  canViewRaw?: boolean;
  /** Скрыть ленту событий: история принадлежит Trace (web-desktop-parity-v2
   *  §2.2 — режимы не дублируют друг друга), панель наблюдения несёт только
   *  активность/прогресс/здоровье/фокус/граф. */
  hideFeed?: boolean;
  /** Платформенная строка действий шапки. */
  actions?: ReactNode;
  /** Состояние соединения ленты (§9.8, §16): единый state-бейдж
   *  disconnected/reconnecting для Web и Desktop. */
  connection?: ActivityConnectionState;
}

export function ActivityView({
  snapshot,
  events,
  locale,
  title,
  executor,
  duration,
  summary,
  focus,
  health,
  graph,
  supervisor,
  onOpenEvent,
  onManage,
  onAction,
  labels,
  collapsed = false,
  onToggleCollapse,
  onOpenFull,
  onStop,
  canViewRaw = false,
  hideFeed = false,
  actions,
  connection,
}: ActivityViewProps) {
  const [filter, setFilter] = useState<ActivityFeedFilter>("all");
  // Доступ по visibility (§14): restricted — только со спецполномочиями (как
  // raw-данные), internal — с правом на технические данные; фильтруется до
  // ленты, шагов и саммари (сервер применяет тот же ACL — здесь защита
  // клиента).
  const permitted = useMemo(
    () => events.filter((event) => activityEventVisible(event, canViewRaw)),
    [events, canViewRaw],
  );
  const steps = useMemo(() => semanticSteps(permitted), [permitted]);
  // Текущая активность без явной аннотации снапшота — саммари §5
  // (Механизм C) с политикой §5.3: обновляется при существенном изменении
  // деятельности, а не на каждом событии.
  const autoSummary = useActivitySummary(permitted, locale);
  const visible = useMemo(
    () => (filter === "all" ? permitted : permitted.filter((event) => activityFeedBucket(event) === filter)),
    [permitted, filter],
  );
  return (
    <section className="activity-view">
      <header className="activity-view__header">
        {onToggleCollapse && (
          <button
            type="button"
            className="activity-view__toggle"
            aria-expanded={!collapsed}
            onClick={onToggleCollapse}
          >
            <span aria-hidden="true">{collapsed ? "▸" : "▾"}</span>
          </button>
        )}
        <span className="activity-view__title">{title}</span>
        <span className="activity-view__meta">
          <span className="activity-view__status">{activityStatusLabel(snapshot.status, locale)}</span>
          {/* §9.8/§16: disconnected/reconnecting — state-бейдж с текстом,
              одинаковый для Web и Desktop (цвет — не единственный сигнал). */}
          {connection && (
            <span
              className={`activity-view__connection activity-view__connection--${connection}`}
              role="status"
            >
              {labels.connection[connection]}
            </span>
          )}
          {duration && <span className="activity-view__duration">{duration}</span>}
          {executor && <span className="activity-view__executor">{executor}</span>}
          {snapshot.active_agents.length > 0 && (
            <span className="activity-view__agents">
              {labels.agents}: {snapshot.active_agents.length}
            </span>
          )}
        </span>
        <span className="activity-view__actions">
          {onOpenFull && (
            <button type="button" className="activity-view__action" onClick={onOpenFull}>
              {labels.openFull}
            </button>
          )}
          {onStop && (
            <button type="button" className="activity-view__action activity-view__action--stop" onClick={onStop}>
              {labels.stop}
            </button>
          )}
          {actions}
        </span>
      </header>
      {!collapsed && (
        <>
          <CurrentActivity snapshot={snapshot} summary={summary ?? autoSummary} locale={locale} labels={labels} />
          <ProgressIndicator snapshot={snapshot} labels={labels} />
          <SemanticStepper steps={steps} locale={locale} labels={labels} />
          {graph && <ExecutionGraphPanel graph={graph} locale={locale} labels={labels.graph} onOpenEvent={onOpenEvent} />}
          {supervisor && (
            <SupervisorPanel
              report={supervisor}
              locale={locale}
              labels={labels.supervisor}
              onOpenEvent={onOpenEvent}
              onManage={onManage}
              onAction={onAction}
            />
          )}
          {focus && <FocusMapPanel map={focus} locale={locale} labels={labels.focus} onOpenEvent={onOpenEvent} />}
          {health && <ExecutionHealthPanel health={health} locale={locale} labels={labels.health} onOpenEvent={onOpenEvent} />}
          {!hideFeed && (
            <ActivityFeed
              events={visible}
              filter={filter}
              onFilter={setFilter}
              locale={locale}
              labels={labels}
              canViewRaw={canViewRaw}
              onOpenEvent={onOpenEvent}
            />
          )}
        </>
      )}
    </section>
  );
}

/** Текущая активность (§9.3): описание, категория, объект внимания, статус.
 *  Без явной активности снапшота показывается саммари §5 (Механизм C) —
 *  нейтрально и без выдуманного прогресса (§18.2). */
export function CurrentActivity({
  snapshot,
  summary,
  locale,
  labels,
}: {
  snapshot: ActivitySnapshot;
  summary?: ActivityInfo;
  locale: string;
  labels: ActivityViewLabels;
}) {
  const activity = snapshot.current_activity ?? summary;
  const target = snapshot.active_targets[0];
  // Нейтральное состояние (§18.2): без данных показывается статус, а не
  // выдуманная активность.
  const idle = activity === undefined || activity.status === "unknown";
  return (
    <div className="activity-current">
      <div className="activity-current__label">{labels.current}</div>
      {!idle && activity ? (
        <div className="activity-current__body">
          <span className="activity-current__category">
            {activityCategoryLabel(activity.category, locale)}
          </span>
          <span className="activity-current__text">{activity.label}</span>
          {activity.description && (
            <span className="activity-current__description">{activity.description}</span>
          )}
          <span className="activity-current__status">
            {activityStatusLabel(activity.status, locale)}
          </span>
        </div>
      ) : (
        <div className="activity-current__body activity-current__body--idle">
          {activity?.label ?? activityStatusLabel(snapshot.status, locale)}
        </div>
      )}
      {target && (
        <div className="activity-current__target">
          {labels.targets}: {target.type} · {target.id}
          {target.operation ? ` · ${target.operation}` : ""}
        </div>
      )}
    </div>
  );
}

/** Индикатор прогресса (§9.3/§4.3): процент — только при известных этапах. */
export function ProgressIndicator({ snapshot, labels }: { snapshot: ActivitySnapshot; labels: ActivityViewLabels }) {
  const { completed_steps: completed, total_steps: total, percentage } = snapshot.progress;
  return (
    <div className="activity-progress">
      <div className="activity-progress__text">
        {labels.progress(completed, total)}
        {percentage !== null && <span className="activity-progress__percent">{Math.round(percentage)}%</span>}
      </div>
      {percentage !== null && (
        <div className="activity-progress__bar">
          <div className="activity-progress__fill" style={{ width: `${Math.round(percentage)}%` }} />
        </div>
      )}
    </div>
  );
}

/** Semantic Stepper (§9.4): завершённые свёрнуты, текущий раскрыт,
 *  будущие — только из реального плана (ничего не выдумываем). */
export function SemanticStepper({
  steps,
  locale,
  labels,
}: {
  steps: SemanticStep[];
  locale: string;
  labels: ActivityViewLabels;
}) {
  const [open, setOpen] = useState<ReadonlySet<string>>(new Set());
  if (steps.length === 0) return null;
  return (
    <div className="activity-steps">
      <div className="activity-steps__title">{labels.steps}</div>
      {steps.map((step) => {
        const current = step.status === "running";
        const expanded = current || open.has(step.id);
        return (
          <div key={step.id} className={`activity-step activity-step--${step.status}`}>
            <button
              type="button"
              className="activity-step__head"
              aria-expanded={expanded}
              onClick={() =>
                setOpen((prev) => {
                  const next = new Set(prev);
                  if (next.has(step.id)) next.delete(step.id);
                  else next.add(step.id);
                  return next;
                })
              }
            >
              <span className="activity-step__status">{activityStatusLabel(step.status, locale)}</span>
              <span className="activity-step__label">{step.label}</span>
              {step.duration && <span className="activity-step__duration">{step.duration}</span>}
            </button>
            {expanded && (
              <div className="activity-step__body">
                {step.result && <p className="activity-step__result">{step.result}</p>}
              </div>
            )}
          </div>
        );
      })}
    </div>
  );
}

/**
 * Окно отрисовки ленты (§15.3 «Анимации не должны зависеть от количества
 * событий»): рендерится только хвост длинной ленты, ранние события
 * догружаются кнопкой. Число живых узлов и работа рендера не растут
 * линейно с журналом; per-row анимаций нет вообще (только статические
 * состояния и переходы уровня панели).
 */
const FEED_RENDER_WINDOW = 200;

/** Строка ленты: мемоизирована — обновление соседних зон панели не
 *  перерисовывает всю ленту (§15.3 производительность). */
const FeedRow = memo(function FeedRow({
  event,
  locale,
  labels,
  expanded,
  canViewRaw,
  annotation,
  highlighted,
  registerRow,
  onToggle,
  onOpenEvent,
}: {
  event: ActivityEvent;
  locale: string;
  labels: ActivityViewLabels;
  expanded: boolean;
  canViewRaw: boolean;
  annotation: ActivityAnnotation | null;
  highlighted: boolean;
  registerRow: (eventID: string, element: HTMLLIElement | null) => void;
  onToggle: (eventID: string) => void;
  onOpenEvent?: (eventID: string) => void;
}) {
  // Аннотация (§7.5) раскрывается всегда — переход к событиям-основаниям
  // доступен и без права на raw-данные; raw-JSON — только с правом (§9.5).
  const expandable = annotation !== null || (canViewRaw && event.data !== undefined);
  const className =
    `activity-feed__event activity-feed__event--${activityFeedBucket(event)}` +
    (annotation ? " activity-feed__event--annotation" : "") +
    (highlighted ? " activity-feed__event--highlight" : "");
  return (
    <li
      ref={(element) => registerRow(event.event_id, element)}
      className={className}
    >
      <button
        type="button"
        className="activity-feed__head"
        disabled={!expandable}
        aria-expanded={expandable ? expanded : undefined}
        onClick={() => onToggle(event.event_id)}
      >
        <span className="activity-feed__time">{formatEventTime(event.timestamp, locale)}</span>
        {annotation && (
          <span className="activity-feed__annotation-badge">{labels.annotation.badge}</span>
        )}
        <span className="activity-feed__summary">{describeActivityEvent(event, locale)}</span>
        {annotation && (
          <span className="activity-feed__annotation-type">
            {labels.annotation.types[annotation.annotation_type] ?? annotation.annotation_type}
          </span>
        )}
        {/* Provenance (docs/uee-execution-control-fixes.md §6.6): аннотации
            честно показывают «выведено моделью», факты — своего наблюдателя. */}
        <span className="activity-feed__provenance">{provenanceText(event, locale)}</span>
        <span className="activity-feed__type">{event.type}</span>
      </button>
      {expanded && annotation && (
        <div className="activity-feed__annotation">
          {/* §7.5: переход от аннотации к исходным событиям-основаниям. */}
          <div className="activity-feed__annotation-row">
            <span className="activity-feed__annotation-label">{labels.annotation.related}</span>
            <ul className="activity-feed__annotation-events">
              {annotation.related_event_ids.map((eventID) => (
                <li key={eventID}>
                  <button
                    type="button"
                    className="activity-feed__annotation-event"
                    title={labels.annotation.openEvent}
                    onClick={() => onOpenEvent?.(eventID)}
                  >
                    {eventID}
                  </button>
                </li>
              ))}
            </ul>
          </div>
          {annotation.related_operation_ids.length > 0 && (
            <div className="activity-feed__annotation-row">
              <span className="activity-feed__annotation-label">{labels.annotation.operations}</span>
              <span className="activity-feed__annotation-ops">
                {annotation.related_operation_ids.join(" · ")}
              </span>
            </div>
          )}
          {canViewRaw && event.data !== undefined && (
            <pre className="activity-feed__raw">{JSON.stringify(event.data, null, 2)}</pre>
          )}
        </div>
      )}
      {expanded && !annotation && canViewRaw && event.data !== undefined && (
        <pre className="activity-feed__raw">{JSON.stringify(event.data, null, 2)}</pre>
      )}
    </li>
  );
});

/** Activity Feed (§9.5): полная хронология с фильтрами и раскрытием деталей.
 *  Аннотации модели (§7.5) визуально отличаются от событий и ведут к своим
 *  событиям-основаниям; длинная лента рендерится окном (§15.3). */
export function ActivityFeed({
  events,
  filter,
  onFilter,
  locale,
  labels,
  canViewRaw = false,
  onOpenEvent,
}: {
  events: ActivityEvent[];
  filter: ActivityFeedFilter;
  onFilter: (filter: ActivityFeedFilter) => void;
  locale: string;
  labels: ActivityViewLabels;
  canViewRaw?: boolean;
  /** Переход к событию-основанию аннотации (§7.5). */
  onOpenEvent?: (eventID: string) => void;
}) {
  const [open, setOpen] = useState<ReadonlySet<string>>(new Set());
  const [windowSize, setWindowSize] = useState(FEED_RENDER_WINDOW);
  const [highlighted, setHighlighted] = useState("");
  const rowRefs = useRef(new Map<string, HTMLLIElement>());

  const shown = useMemo(
    () => (events.length > windowSize ? events.slice(events.length - windowSize) : events),
    [events, windowSize],
  );
  const rows = useMemo(
    () => shown.map((event) => ({ event, annotation: activityAnnotationOf(event) })),
    [shown],
  );
  const registerRow = useCallback((eventID: string, element: HTMLLIElement | null) => {
    if (element) rowRefs.current.set(eventID, element);
    else rowRefs.current.delete(eventID);
  }, []);
  const toggle = useCallback((eventID: string) => {
    setOpen((prev) => {
      const next = new Set(prev);
      if (next.has(eventID)) next.delete(eventID);
      else next.add(eventID);
      return next;
    });
  }, []);
  const jumpToEvent = useCallback(
    (eventID: string) => {
      onOpenEvent?.(eventID);
      const row = rowRefs.current.get(eventID);
      if (row) {
        // Подсветка без анимации (§15.3): статический акцент + скролл.
        if (typeof row.scrollIntoView === "function") {
          row.scrollIntoView({ block: "center", behavior: "auto" });
        }
        setHighlighted(eventID);
      }
    },
    [onOpenEvent],
  );
  return (
    <div className="activity-feed">
      <div className="activity-feed__title">{labels.feed}</div>
      <div className="activity-feed__filters">
        {ACTIVITY_FEED_FILTERS.map((key) => (
          <button
            key={key}
            type="button"
            className={`activity-feed__filter${filter === key ? " activity-feed__filter--active" : ""}`}
            aria-pressed={filter === key}
            onClick={() => onFilter(key)}
          >
            {labels.filters[key]}
          </button>
        ))}
      </div>
      {events.length > shown.length && (
        <button
          type="button"
          className="activity-feed__more"
          onClick={() => setWindowSize((size) => size + FEED_RENDER_WINDOW)}
        >
          {labels.feedMore}
        </button>
      )}
      <ul className="activity-feed__list">
        {rows.map(({ event, annotation }) => (
          <FeedRow
            key={event.event_id}
            event={event}
            locale={locale}
            labels={labels}
            expanded={open.has(event.event_id)}
            canViewRaw={canViewRaw}
            annotation={annotation}
            highlighted={highlighted === event.event_id}
            registerRow={registerRow}
            onToggle={toggle}
            onOpenEvent={jumpToEvent}
          />
        ))}
      </ul>
    </div>
  );
}

function formatEventTime(timestamp: string, locale: string): string {
  const date = new Date(timestamp);
  if (Number.isNaN(date.getTime())) return "";
  return date.toLocaleTimeString(locale === "ru" ? "ru-RU" : "en-US", {
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
  });
}
