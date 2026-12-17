/**
 * Focus Map (§7) и Execution Health (§8) — зоны Activity UI (§9.6–§9.7):
 * компактный режим и раскрытие с историей операций, метриками и аномалиями.
 * Данные приходят сервером (observation/activity), здесь — только
 * представление и локализация; числовая «уверенность» не показывается (§8.4).
 */

import { useState } from "react";
import {
  activityStatusLabel,
  filterFocusTargets,
  focusTargetKinds,
  operationLabel,
  targetKindLabel,
  type ExecutionHealth,
  type FocusMapData,
  type FocusOperation,
  type FocusTarget,
} from "./model";

export interface FocusMapLabels {
  title: string;
  empty: string;
  /** «изменён» — выделение изменённых объектов (§7.2). */
  modified: string;
  history: string;
  /** «Показать все» — компактный режим держит несколько объектов (§9.6). */
  showAll: string;
  /** «Перейти к событию» (§7.2). */
  openEvent: string;
  /** Фильтры по типам ресурсов (§7.2): «все» + подписи типов. */
  filterAll: string;
  /** Подписи известных типов ресурсов (file/process/service/...); неизвестный показывается как есть. */
  kinds: Record<string, string>;
}

export interface ExecutionHealthLabels {
  title: string;
  /** «предупреждений» (§9.7 компактный режим). */
  warnings: string;
  /** «запросов человеку» (§9.7 компактный режим). */
  humanRequests: string;
  errors: string;
  retries: string;
  budget: string;
  validations: string;
  unresolved: string;
  anomalies: string;
  /** Локализация известных аномалий; неизвестный вид показывается как есть. */
  anomalyKinds: Record<string, string>;
  sinceProgress: string;
  activeAgents: string;
  pendingSubtasks: string;
  tokens: string;
  cost: string;
  expand: string;
}

function formatAt(value: string, locale: string): string {
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return "";
  return date.toLocaleTimeString(locale === "ru" ? "ru-RU" : "en-US", {
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
  });
}

function formatMs(ms: number, locale: string): string {
  if (ms <= 0) return "0s";
  const seconds = Math.round(ms / 1000);
  if (seconds < 60) return `${seconds}s`;
  const minutes = Math.floor(seconds / 60);
  const rest = seconds % 60;
  return locale === "ru" ? `${minutes} мин ${rest} с` : `${minutes}m ${rest}s`;
}

/** Focus Map (§9.6): компактно — последние объекты внимания, в раскрытии —
 *  полный список ресурсов с историей операций и переходами к событиям.
 *  Фильтры по типам ресурсов (§7.2): файлы/процессы/хосты и другие. */
export function FocusMapPanel({
  map,
  locale,
  labels,
  onOpenEvent,
  compactLimit = 3,
}: {
  map: FocusMapData;
  locale: string;
  labels: FocusMapLabels;
  onOpenEvent?: (eventID: string) => void;
  compactLimit?: number;
}) {
  const [expanded, setExpanded] = useState(false);
  const [kind, setKind] = useState("all");
  const kinds = focusTargetKinds(map);
  const all = filterFocusTargets(map, kind);
  const visible = expanded ? all : all.slice(0, compactLimit);
  return (
    <div className="activity-focus">
      <div className="activity-focus__title">{labels.title}</div>
      {map.targets.length === 0 ? (
        <div className="activity-focus__empty">{labels.empty}</div>
      ) : (
        <>
          {kinds.length > 1 && (
            <div className="activity-focus__filters">
              {["all", ...kinds].map((value) => (
                <button
                  key={value}
                  type="button"
                  className={`activity-focus__filter${kind === value ? " activity-focus__filter--active" : ""}`}
                  aria-pressed={kind === value}
                  onClick={() => setKind(value)}
                >
                  {value === "all" ? labels.filterAll : (labels.kinds[value] ?? targetKindLabel(value, locale))}
                </button>
              ))}
            </div>
          )}
          <ul className="activity-focus__list">
            {visible.map((entry) => (
              <FocusRow key={`${entry.target.type}:${entry.target.id}`} entry={entry} locale={locale} labels={labels} onOpenEvent={onOpenEvent} />
            ))}
          </ul>
          {all.length > compactLimit && (
            <button type="button" className="activity-focus__more" onClick={() => setExpanded((value) => !value)}>
              {expanded ? labels.history : labels.showAll}
            </button>
          )}
        </>
      )}
    </div>
  );
}

function FocusRow({
  entry,
  locale,
  labels,
  onOpenEvent,
}: {
  entry: FocusTarget;
  locale: string;
  labels: FocusMapLabels;
  onOpenEvent?: (eventID: string) => void;
}) {
  const [open, setOpen] = useState(false);
  return (
    <li className={`activity-focus__item${entry.modified ? " activity-focus__item--modified" : ""}`}>
      <button type="button" className="activity-focus__head" aria-expanded={open} onClick={() => setOpen((value) => !value)}>
        <span className="activity-focus__type">{labels.kinds[entry.target.type] ?? targetKindLabel(entry.target.type, locale)}</span>
        <span className="activity-focus__id">{entry.target.id}</span>
        {entry.target.operation && <span className="activity-focus__op">{operationLabel(entry.target.operation, locale)}</span>}
        {entry.target.status && <span className="activity-focus__status">{activityStatusLabel(entry.target.status, locale)}</span>}
        {entry.modified && <span className="activity-focus__badge">{labels.modified}</span>}
        <span className="activity-focus__time">{formatAt(entry.last_at, locale)}</span>
      </button>
      {open && (
        <div className="activity-focus__history">
          <div className="activity-focus__history-title">{labels.history}</div>
          <ul>
            {entry.operations.map((operation) => (
              <FocusOperationRow key={operation.event_id} operation={operation} locale={locale} labels={labels} onOpenEvent={onOpenEvent} />
            ))}
          </ul>
        </div>
      )}
    </li>
  );
}

function FocusOperationRow({
  operation,
  locale,
  labels,
  onOpenEvent,
}: {
  operation: FocusOperation;
  locale: string;
  labels: FocusMapLabels;
  onOpenEvent?: (eventID: string) => void;
}) {
  return (
    <li className="activity-focus__op-row">
      <span className="activity-focus__time">{formatAt(operation.at, locale)}</span>
      <span className="activity-focus__op-type">{operation.type}</span>
      {operation.operation && <span className="activity-focus__op">{operationLabel(operation.operation, locale)}</span>}
      {operation.status && <span className="activity-focus__status">{activityStatusLabel(operation.status, locale)}</span>}
      {onOpenEvent ? (
        <button type="button" className="activity-focus__event" title={labels.openEvent} onClick={() => onOpenEvent(operation.event_id)}>
          {operation.event_id}
        </button>
      ) : (
        <span className="activity-focus__event">{operation.event_id}</span>
      )}
    </li>
  );
}

/** Execution Health (§9.7): компактно — статус, предупреждения и запросы
 *  человеку; в раскрытии — метрики §8.2, проблемы с доказательствами §8.4 и
 *  аномалии §8.3. */
export function ExecutionHealthPanel({
  health,
  locale,
  labels,
  onOpenEvent,
}: {
  health: ExecutionHealth;
  locale: string;
  labels: ExecutionHealthLabels;
  onOpenEvent?: (eventID: string) => void;
}) {
  const [expanded, setExpanded] = useState(false);
  const { metrics } = health;
  return (
    <div className={`activity-health activity-health--${health.status}`}>
      <button type="button" className="activity-health__head" aria-expanded={expanded} onClick={() => setExpanded((value) => !value)}>
        <span className="activity-health__title">{labels.title}</span>
        <span className="activity-health__status">{activityStatusLabel(health.status, locale)}</span>
        <span className="activity-health__warnings">
          {labels.warnings}: {metrics.unresolved_issues + health.anomalies.length}
        </span>
        <span className="activity-health__human">
          {labels.humanRequests}: {metrics.human_requests}
        </span>
        <span className="activity-health__expand">{labels.expand}</span>
      </button>
      {expanded && (
        <div className="activity-health__body">
          <div className="activity-health__metrics">
            <span>{labels.errors}: {metrics.errors}</span>
            <span>{labels.retries}: {metrics.retries}</span>
            <span>{labels.validations}: {metrics.validations_passed}</span>
            <span>{labels.unresolved}: {metrics.unresolved_issues}</span>
            <span>{labels.activeAgents}: {metrics.active_agents}</span>
            <span>{labels.pendingSubtasks}: {metrics.pending_subtasks}</span>
            <span>{labels.tokens}: {metrics.tokens}</span>
            {metrics.cost_usd > 0 && <span>{labels.cost}: ${metrics.cost_usd.toFixed(4)}</span>}
            {metrics.budget_used_pct > 0 && <span>{labels.budget}: {Math.round(metrics.budget_used_pct)}%</span>}
            <span>{labels.sinceProgress}: {formatMs(metrics.since_progress_ms, locale)}</span>
          </div>
          {health.issues.length > 0 && (
            <ul className="activity-health__issues">
              {health.issues.map((issue) => (
                <li key={issue.event_id} className={issue.resolved ? "activity-health__issue activity-health__issue--resolved" : "activity-health__issue"}>
                  <span className="activity-health__issue-type">{issue.type}</span>
                  {issue.detail && <span className="activity-health__issue-detail">{issue.detail}</span>}
                  {onOpenEvent ? (
                    <button type="button" className="activity-health__event" onClick={() => onOpenEvent(issue.event_id)}>
                      {issue.event_id}
                    </button>
                  ) : (
                    <span className="activity-health__event">{issue.event_id}</span>
                  )}
                </li>
              ))}
            </ul>
          )}
          {health.anomalies.length > 0 && (
            <ul className="activity-health__anomalies">
              <div className="activity-health__anomalies-title">{labels.anomalies}</div>
              {health.anomalies.map((anomaly, index) => (
                <li key={`${anomaly.kind}-${index}`} className="activity-health__anomaly">
                  <span className="activity-health__anomaly-kind">
                    {labels.anomalyKinds[anomaly.kind] ?? anomaly.kind}
                  </span>
                  {anomaly.label && <span className="activity-health__anomaly-label">{anomaly.label}</span>}
                  {anomaly.evidence.map((eventID) =>
                    onOpenEvent ? (
                      <button key={eventID} type="button" className="activity-health__event" onClick={() => onOpenEvent(eventID)}>
                        {eventID}
                      </button>
                    ) : (
                      <span key={eventID} className="activity-health__event">{eventID}</span>
                    ),
                  )}
                </li>
              ))}
            </ul>
          )}
        </div>
      )}
    </div>
  );
}
