/**
 * Карточка Alert (docs/execution-control-plane.md §12.2–§12.6): уровень
 * важности, основание §12.4 (оценки не показываются как подтверждённые
 * нарушения), корреляция §12.5 (Run/Target/Mandate → Live View/Target Monitor),
 * возраст и повторы (дедуп), раскрываемые подтверждающие события и действия
 * иконками: acknowledge, resolve, реакции §12.6 (деструктивные — только с
 * подтверждением, §16.3).
 */

import { useState } from "react";

import type { EcpAlert, EcpAlertReaction } from "../../api/ecpTypes";
import { Badge, Button, cx } from "../../design";
import { useLocale } from "../../i18n";
import { formatDuration } from "../controlRoom/model";
import { KeyIcon, TargetIcon } from "../controlRoom/icons";

import { CheckCircleIcon, CheckIcon, ReactIcon } from "./icons";
import {
  ALERT_REACTIONS,
  REACTION_KEYS,
  STATUS_KEYS,
  alertAgeMs,
  alertBasis,
  alertSeverity,
  alertStatus,
  basisKey,
  basisTone,
  isClosedAlert,
  isConfirmedBasis,
  isDestructiveReaction,
  occurrenceCount,
  severityKey,
  severityTone,
} from "./model";

function formatWhen(value: string | undefined, locale: string): string {
  if (value === undefined || value === "") return "—";
  const at = new Date(value);
  if (Number.isNaN(at.getTime())) return value;
  return at.toLocaleString(locale, {
    hour: "2-digit",
    minute: "2-digit",
    day: "numeric",
    month: "short",
  });
}

export interface AlertCardProps {
  alert: EcpAlert;
  /** Имя Target по его id — без реестра показывается id. */
  targetName?: string;
  nowMs?: number;
  onOpenLive?: (alert: EcpAlert) => void;
  onOpenTarget?: (alert: EcpAlert) => void;
  /** Открыть активные мандаты среды (§8.5) — связка Mandate → Target Monitor. */
  onOpenMandates?: (alert: EcpAlert) => void;
  onAcknowledge?: (alert: EcpAlert) => void;
  onResolve?: (alert: EcpAlert) => void;
  onReact?: (alert: EcpAlert, reaction: EcpAlertReaction) => void;
}

export function AlertCard({
  alert,
  targetName,
  nowMs = Date.now(),
  onOpenLive,
  onOpenTarget,
  onOpenMandates,
  onAcknowledge,
  onResolve,
  onReact,
}: AlertCardProps) {
  const { t, locale } = useLocale();
  const [menuOpen, setMenuOpen] = useState(false);
  const severity = alertSeverity(alert);
  const basis = alertBasis(alert);
  const status = alertStatus(alert);
  const closed = isClosedAlert(alert);
  const confirmed = isConfirmedBasis(alert);
  const age = alertAgeMs(alert, nowMs);
  const occurrences = occurrenceCount(alert);
  const evidence = alert.evidence_refs ?? [];
  const confidence = alert.confidence;

  return (
    <article className={cx("ecp-row", "ecp-alert", severity === "critical" && "ecp-row--critical")}>
      <header className="ecp-row__header">
        <span className="ecp-row__title ecp-alert__title">{alert.title || alert.id}</span>
        <span className="ecp-row__badges">
          <Badge tone={severityTone(severity)}>{t(severityKey(severity))}</Badge>
          {/* §12.4: основание — отдельный бейдж, оценка не выдаётся за факт. */}
          <Badge tone={basisTone(basis)} title={t("ecp.alerts.basisLabel")}>
            {t(basisKey(basis))}
          </Badge>
          <Badge tone={status === "open" ? "warning" : status === "resolved" ? "success" : "neutral"}>
            {t(STATUS_KEYS[status] ?? "ecp.alerts.status.open")}
          </Badge>
          {occurrences > 1 && (
            <Badge tone="neutral">{t("ecp.alerts.occurrences", { count: occurrences })}</Badge>
          )}
        </span>
        <span className="ecp-row__actions">
          {!closed && onAcknowledge !== undefined && status === "open" && (
            <Button
              size="sm"
              variant="ghost"
              icon={<CheckIcon />}
              aria-label={t("ecp.alerts.action.acknowledge")}
              title={t("ecp.alerts.action.acknowledge")}
              onClick={() => onAcknowledge(alert)}
            />
          )}
          {!closed && onResolve !== undefined && (
            <Button
              size="sm"
              variant="ghost"
              icon={<CheckCircleIcon />}
              aria-label={t("ecp.alerts.action.resolve")}
              title={t("ecp.alerts.action.resolve")}
              onClick={() => onResolve(alert)}
            />
          )}
          {!closed && onReact !== undefined && (
            <Button
              size="sm"
              variant="ghost"
              icon={<ReactIcon />}
              aria-label={t("ecp.alerts.action.react")}
              title={t("ecp.alerts.action.react")}
              aria-expanded={menuOpen}
              onClick={() => setMenuOpen((open) => !open)}
            />
          )}
        </span>
      </header>

      {/* §12.4: оценки не подменяют подтверждённые нарушения. */}
      {!confirmed && <p className="ecp-alert__unconfirmed">{t("ecp.alerts.unconfirmedNote")}</p>}
      {alert.detail !== undefined && alert.detail !== "" && (
        <p className="ecp-alert__detail">{alert.detail}</p>
      )}

      <dl className="ecp-row__meta">
        <div className="ecp-meta-field">
          <dt>{t("ecp.alerts.source")}</dt>
          <dd>{alert.source || "—"}</dd>
        </div>
        <div className="ecp-meta-field">
          <dt>{t("ecp.alerts.rule")}</dt>
          <dd>{alert.rule_id ? <code>{alert.rule_id}</code> : t("ecp.noData")}</dd>
        </div>
        <div className="ecp-meta-field">
          <dt>{t("ecp.alerts.firstSeen")}</dt>
          <dd>
            {formatWhen(alert.first_seen_at, locale)}
            {age !== null && <span className="ecp-muted"> · {formatDuration(age)}</span>}
          </dd>
        </div>
        <div className="ecp-meta-field">
          <dt>{t("ecp.alerts.lastSeen")}</dt>
          <dd>{formatWhen(alert.last_seen_at, locale)}</dd>
        </div>
        <div className="ecp-meta-field">
          <dt>{t("ecp.alerts.confidence")}</dt>
          <dd>{confidence === undefined || confidence === null ? t("ecp.noData") : `${Math.round(confidence * 100)}%`}</dd>
        </div>
      </dl>

      {alert.assessment !== undefined && alert.assessment !== "" && (
        <p className="ecp-alert__field">
          <span className="ecp-meta-label">{t("ecp.alerts.assessment")}</span> {alert.assessment}
        </p>
      )}
      {alert.impact !== undefined && alert.impact !== "" && (
        <p className="ecp-alert__field">
          <span className="ecp-meta-label">{t("ecp.alerts.impact")}</span> {alert.impact}
        </p>
      )}
      {alert.recommended_action !== undefined && alert.recommended_action !== "" && (
        <p className="ecp-alert__field">
          <span className="ecp-meta-label">{t("ecp.alerts.recommendedAction")}</span>{" "}
          {alert.recommended_action}
        </p>
      )}

      {/* Корреляция §12.5: клик открывает Live View / Target Monitor. */}
      <p className="ecp-alert__correlation">
        <span className="ecp-meta-label">{t("ecp.alerts.correlation")}</span>
        {alert.run_id !== undefined && alert.run_id !== "" ? (
          <Button
            size="sm"
            variant="ghost"
            disabled={onOpenLive === undefined}
            onClick={() => onOpenLive?.(alert)}
          >
            {`${t("ecp.field.run")}: ${alert.run_id}`}
          </Button>
        ) : (
          <Badge tone="neutral">{t("ecp.field.run")}: {t("ecp.noData")}</Badge>
        )}
        {alert.target_id !== undefined && alert.target_id !== "" ? (
          <Button
            size="sm"
            variant="ghost"
            icon={<TargetIcon />}
            disabled={onOpenTarget === undefined}
            onClick={() => onOpenTarget?.(alert)}
          >
            {targetName ?? alert.target_id}
          </Button>
        ) : (
          <Badge tone="neutral">{t("ecp.field.target")}: {t("ecp.noData")}</Badge>
        )}
        {alert.mandate_id !== undefined && alert.mandate_id !== "" &&
        onOpenMandates !== undefined &&
        alert.target_id !== undefined &&
        alert.target_id !== "" ? (
          <Button
            size="sm"
            variant="ghost"
            icon={<KeyIcon />}
            onClick={() => onOpenMandates(alert)}
          >
            {`${t("ecp.field.mandate")}: ${alert.mandate_id}`}
          </Button>
        ) : (
          alert.mandate_id !== undefined &&
          alert.mandate_id !== "" && (
            <Badge tone="neutral">
              {t("ecp.field.mandate")}: <code>{alert.mandate_id}</code>
            </Badge>
          )
        )}
        {alert.operation_id !== undefined && alert.operation_id !== "" && (
          <Badge tone="neutral">
            {t("ecp.field.operation")}: <code>{alert.operation_id}</code>
          </Badge>
        )}
      </p>

      {/* §12.4: подтверждающие события — раскрываемый список, без додумывания. */}
      {evidence.length > 0 ? (
        <details className="ecp-evidence">
          <summary>{t("ecp.evidence.show", { count: evidence.length })}</summary>
          <ul className="ecp-evidence__list">
            {evidence.map((ref) => (
              <li key={ref}>
                <code>{ref}</code>
              </li>
            ))}
          </ul>
        </details>
      ) : (
        <p className="ecp-muted">{t("ecp.evidence.empty")}</p>
      )}

      {menuOpen && !closed && (
        <div className="ecp-alert__reactions" role="group" aria-label={t("ecp.alerts.action.react")}>
          {ALERT_REACTIONS.map((reaction) => (
            <button
              key={reaction}
              type="button"
              className={cx(
                "ecp-chip",
                isDestructiveReaction(reaction) && "ecp-chip--danger",
              )}
              onClick={() => {
                setMenuOpen(false);
                onReact?.(alert, reaction);
              }}
            >
              {t(REACTION_KEYS[reaction])}
            </button>
          ))}
        </div>
      )}
    </article>
  );
}
