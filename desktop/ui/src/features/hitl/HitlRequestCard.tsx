/**
 * HITL-карточка запроса (§8.3): кто запрашивает, зачем, что произойдёт, ресурсы,
 * риски, выводы контролёров, последствия отказа, предоставляемые полномочия.
 * Решения (§8.4) и отложение (§8.5) встроены в карточку.
 */

import { useState } from "react";

import type { HITLDecisionKind, PolicyDecision, RiskLevel } from "../../api/types";
import { Badge, Button, Card, Modal, Select, cx, formatDue } from "../../design";
import type { WaitingItem } from "./aggregate";
import {
  DEFER_OPTIONS,
  REQUEST_KIND_TITLES,
  canDecide,
  computeDeferUntil,
  isCritical,
  requestKind,
  type DecisionDraft,
  type DeferOption,
} from "./logic";
import { getLocaleTag, useLocale } from "../../i18n";
import type { MessageKey } from "../../i18n";

const RISK_TONES: Record<RiskLevel, "neutral" | "info" | "warning" | "danger"> = {
  R0: "neutral",
  R1: "neutral",
  R2: "info",
  R3: "warning",
  R4: "danger",
};

const STATE_TITLES: Record<string, MessageKey> = {
  pending: "hitl.state.pending",
  deferred: "hitl.state.deferred",
  decided: "hitl.state.decided",
  expired: "hitl.state.expired",
  cancelled: "hitl.state.cancelled",
};

function PolicySummary({ decision }: { decision: PolicyDecision }) {
  const { t } = useLocale();
  return (
    <div className="policy-summary">
      <div className="chip-row">
        <Badge tone="info">{t("workspaces.stageLabel", { value: decision.stage })}</Badge>
        <Badge tone="neutral">{t("hitl.supervisionDecision", { value: decision.decision })}</Badge>
        <Badge tone={RISK_TONES[decision.risk]}>{t("hitl.riskLabel", { value: decision.risk })}</Badge>
      </div>
      {(decision.constraints.allowed_paths.length > 0 ||
        decision.constraints.allowed_hosts.length > 0) && (
        <div className="chip-row">
          {decision.constraints.allowed_paths.map((path) => (
            <span key={path} className="chip">пути: {path}</span>
          ))}
          {decision.constraints.allowed_hosts.map((host) => (
            <span key={host} className="chip">хосты: {host}</span>
          ))}
        </div>
      )}
      {decision.reviewer_reports.map((report, index) => (
        <p key={index} className="muted">
          {report.reviewer}: <strong>{report.verdict}</strong> — {report.summary}
          {report.concerns.length > 0 && <> (замечания: {report.concerns.join("; ")})</>}
        </p>
      ))}
    </div>
  );
}

export interface HitlRequestCardProps {
  item: WaitingItem;
  onDecide: (kind: HITLDecisionKind, draft: DecisionDraft) => void;
  onDefer: (until: Date) => void;
}

export function HitlRequestCard({ item, onDecide, onDefer }: HitlRequestCardProps) {
  const { t } = useLocale();
  const [comment, setComment] = useState("");
  const [deferOpen, setDeferOpen] = useState(false);
  const [deferOption, setDeferOption] = useState<DeferOption>("in_4h");

  const request = item.request;
  if (!request) return null;
  const state = item.hitl_state ?? "pending";
  const kind = requestKind(request);
  const decidable = canDecide(state);

  const decide = (decision: HITLDecisionKind, extra: DecisionDraft = {}): void => {
    const draft: DecisionDraft = { comment: comment.trim() || undefined, ...extra };
    onDecide(decision, draft);
    setComment("");
  };

  return (
    <Card
      className={cx("hitl-card", isCritical({ request }) && "hitl-card--critical")}
      title={request.reason}
      subtitle={
        <span className="chip-row">
          <Badge tone="accent">{t(REQUEST_KIND_TITLES[kind])}</Badge>
          <Badge tone={RISK_TONES[request.risk]}>{t("hitl.riskBadge", { value: request.risk })}</Badge>
          {isCritical({ request }) && <Badge tone="danger">{t("hitl.critical")}</Badge>}
          <Badge tone={state === "expired" ? "danger" : state === "pending" ? "warning" : "neutral"}>
            {STATE_TITLES[state] !== undefined ? t(STATE_TITLES[state]) : state}
          </Badge>
        </span>
      }
    >
      <dl className="kv">
        <dt>{t("hitl.who")}</dt>
        <dd>{request.requester}</dd>
        <dt>{t("hitl.why")}</dt>
        <dd>{request.reason}</dd>
        <dt>{t("hitl.effect")}</dt>
        <dd>{request.effect_summary}</dd>
        <dt>{t("hitl.resources")}</dt>
        <dd>
          <span className="chip-row">
            {request.affected_resources.length === 0
              ? "—"
              : request.affected_resources.map((resource) => (
                  <span key={resource} className="chip">{resource}</span>
                ))}
          </span>
        </dd>
        <dt>{t("hitl.risks")}</dt>
        <dd>
          {request.risks.length === 0 ? (
            t("hitl.noRisks")
          ) : (
            <ul className="plain-list">
              {request.risks.map((risk) => (
                <li key={risk}>{risk}</li>
              ))}
            </ul>
          )}
        </dd>
        <dt>{t("hitl.reviewers")}</dt>
        <dd>
          {request.reviewer_summaries.length === 0 ? (
            "—"
          ) : (
            <ul className="plain-list">
              {request.reviewer_summaries.map((summary) => (
                <li key={summary}>{summary}</li>
              ))}
            </ul>
          )}
        </dd>
        <dt>{t("hitl.onReject")}</dt>
        <dd>{request.on_reject ?? "—"}</dd>
        <dt>{t("hitl.grants")}</dt>
        <dd>{request.grants_permission ?? "—"}</dd>
        <dt>{t("hitl.deadline")}</dt>
        <dd>
          {request.deadline ? formatDue(request.deadline) : t("hitl.noDeadline")}
          {item.deferred_until && (
            <> · {t("hitl.deferredUntil", { date: formatDue(item.deferred_until) })}</>
          )}
        </dd>
      </dl>

      {item.policy_decision && <PolicySummary decision={item.policy_decision} />}

      {decidable && (
        <div className="hitl-decisions">
          <textarea
            className="composer__input"
            placeholder={t("hitl.commentPlaceholder")}
            value={comment}
            onChange={(e) => setComment(e.target.value)}
          />
          <div className="chip-row">
            <Button variant="primary" onClick={() => decide("approve")}>
              {t("hitl.approve")}
            </Button>
            <Button variant="danger" onClick={() => decide("reject")}>
              {t("hitl.reject")}
            </Button>
            <Button variant="secondary" onClick={() => decide("request_changes", { requested_changes: comment.trim() || undefined })}>
              {t("hitl.requestChanges")}
            </Button>
            <Button variant="ghost" onClick={() => decide("ask_agent")}>
              {t("hitl.askAgent")}
            </Button>
            {request.grants_permission && (
              <Button
                variant="secondary"
                title={request.grants_permission}
                onClick={() =>
                  decide("grant_scoped_permission", {
                    granted_mandate_id: `scoped:${request.id}`,
                  })
                }
              >
                {t("hitl.grantScoped")}
              </Button>
            )}
            <Button variant="ghost" onClick={() => decide("revoke_permission")}>
              {t("hitl.revokePermission")}
            </Button>
            <Button variant="ghost" onClick={() => setDeferOpen(true)}>
              {t("hitl.deferAction")}
            </Button>
          </div>
          <p className="muted">
            {t("hitl.permissionNote")}
          </p>
        </div>
      )}

      <Modal
        open={deferOpen}
        title={t("hitl.deferModalTitle")}
        onClose={() => setDeferOpen(false)}
        size="sm"
        footer={
          <>
            <Button variant="ghost" onClick={() => setDeferOpen(false)}>
              {t("common.cancel")}
            </Button>
            <Button
              variant="primary"
              onClick={() => {
                onDefer(computeDeferUntil(new Date(), deferOption));
                setDeferOpen(false);
              }}
            >
              {t("hitl.deferActionConfirm")}
            </Button>
          </>
        }
      >
        <p className="muted">
          {t("hitl.deferNote")}
        </p>
        <Select
          label={t("hitl.returnToWork")}
          value={deferOption}
          options={DEFER_OPTIONS.map((option) => ({ value: option.id, label: t(option.labelKey) }))}
          onValueChange={(value) => setDeferOption(value as DeferOption)}
          hint={t("hitl.returnAt", { date: computeDeferUntil(new Date(), deferOption).toLocaleString(getLocaleTag()) })}
        />
      </Modal>
    </Card>
  );
}
