/**
 * Supervisor Integration (docs/agent-observability.md §13, §17 «Этап 6»):
 * зона рекомендаций Activity UI — наблюдения Supervisor с доказательствами и
 * управляющими действиями. Действия исполняет Execution Control Plane:
 * панель только передаёт выбранное действие платформе (§13.1 «Activity UI не
 * должен самостоятельно реализовывать механизмы управления»). После
 * вмешательства событие журнала приходит в Activity Feed (§13.2).
 */

import {
  type SupervisorFinding,
  type SupervisorReport,
} from "./model";

export interface SupervisorLabels {
  title: string;
  empty: string;
  /** «Управление» (§18.5 «перейти к управлению run»). */
  manage: string;
  /** Локализация видов наблюдений; неизвестный вид показывается как есть. */
  kinds: Record<string, string>;
  /** Локализация управляющих действий §13.1; неизвестное — код как есть. */
  actions: Record<string, string>;
  reason: string;
  openEvent: string;
}

const SEVERITY_CLASS: Record<string, string> = {
  critical: "activity-supervisor__finding--critical",
  warning: "activity-supervisor__finding--warning",
  info: "activity-supervisor__finding--info",
};

function formatAt(value: string, locale: string): string {
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return "";
  return date.toLocaleTimeString(locale === "ru" ? "ru-RU" : "en-US", {
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
  });
}

/** Зона рекомендаций Supervisor: наблюдения, доказательства и действия. */
export function SupervisorPanel({
  report,
  locale,
  labels,
  onOpenEvent,
  onManage,
  onAction,
}: {
  report: SupervisorReport;
  locale: string;
  labels: SupervisorLabels;
  onOpenEvent?: (eventID: string) => void;
  /** «Перейти к управлению run» (§18.5) — переход к панели управления. */
  onManage?: () => void;
  /** Управляющее действие (§13.1): вызывается только при наличии полномочий
   *  — платформа не передаёт обработчик без права. */
  onAction?: (action: string, finding: SupervisorFinding) => void;
}) {
  return (
    <div className="activity-supervisor">
      <div className="activity-supervisor__head">
        <span className="activity-supervisor__title">{labels.title}</span>
        {onManage && (
          <button type="button" className="activity-supervisor__manage" onClick={onManage}>
            {labels.manage}
          </button>
        )}
      </div>
      {report.findings.length === 0 ? (
        <div className="activity-supervisor__empty">{labels.empty}</div>
      ) : (
        <ul className="activity-supervisor__list">
          {report.findings.map((finding, index) => (
            <li
              key={`${finding.kind}-${index}`}
              className={`activity-supervisor__finding ${SEVERITY_CLASS[finding.severity] ?? "activity-supervisor__finding--info"}`}
            >
              <div className="activity-supervisor__row">
                <span className="activity-supervisor__kind">
                  {labels.kinds[finding.kind] ?? finding.kind}
                </span>
                {finding.label && <span className="activity-supervisor__label">{finding.label}</span>}
                {finding.detail && <span className="activity-supervisor__detail">{finding.detail}</span>}
                <span className="activity-supervisor__time">{formatAt(finding.at, locale)}</span>
              </div>
              {finding.reason && (
                <div className="activity-supervisor__reason">
                  {labels.reason}: {finding.reason}
                </div>
              )}
              <div className="activity-supervisor__row">
                {finding.evidence.map((eventID) =>
                  onOpenEvent ? (
                    <button
                      key={eventID}
                      type="button"
                      className="activity-supervisor__event"
                      title={labels.openEvent}
                      onClick={() => onOpenEvent(eventID)}
                    >
                      {eventID}
                    </button>
                  ) : (
                    <span key={eventID} className="activity-supervisor__event">{eventID}</span>
                  ),
                )}
                {finding.recommendation && onAction && (
                  <button
                    type="button"
                    className="activity-supervisor__action"
                    onClick={() => onAction(finding.recommendation!, finding)}
                  >
                    {labels.actions[finding.recommendation] ?? finding.recommendation}
                  </button>
                )}
              </div>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}
