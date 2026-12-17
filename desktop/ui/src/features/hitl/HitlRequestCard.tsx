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
import { requestDialogJump } from "../agents/navigation";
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
  const allowedPaths = decision.constraints?.allowed_paths ?? [];
  const allowedHosts = decision.constraints?.allowed_hosts ?? [];
  const reports = decision.reviewer_reports ?? [];
  return (
    <div className="policy-summary">
      <div className="chip-row">
        <Badge tone="info">{t("workspaces.stageLabel", { value: decision.stage })}</Badge>
        <Badge tone="neutral">{t("hitl.supervisionDecision", { value: decision.decision })}</Badge>
        <Badge tone={RISK_TONES[decision.risk] ?? "neutral"}>{t("hitl.riskLabel", { value: decision.risk })}</Badge>
      </div>
      {(allowedPaths.length > 0 || allowedHosts.length > 0) && (
        <div className="chip-row">
          {allowedPaths.map((path) => (
            <span key={path} className="chip">пути: {path}</span>
          ))}
          {allowedHosts.map((host) => (
            <span key={host} className="chip">хосты: {host}</span>
          ))}
        </div>
      )}
      {reports.map((report, index) => {
        const concerns = report.concerns ?? [];
        return (
          <p key={index} className="muted">
            {report.reviewer}: <strong>{report.verdict}</strong> — {report.summary}
            {concerns.length > 0 && <> (замечания: {concerns.join("; ")})</>}
          </p>
        );
      })}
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
  // Сервер может прислать запрос без списков — читаем их безопасно.
  const affectedResources = request.affected_resources ?? [];
  const risks = request.risks ?? [];
  const reviewerSummaries = request.reviewer_summaries ?? [];
  const state = item.hitl_state ?? "pending";
  const kind = requestKind(request);
  // §5.4: пока решение отправляется, кнопки заблокированы — но успех ещё
  // НЕ подтверждён; устаревший запрос (H-07) показывает причину, а не «Done».
  const decidable = canDecide(state) && !item.submitting;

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
          <Badge tone={RISK_TONES[request.risk] ?? "neutral"}>{t("hitl.riskBadge", { value: request.risk })}</Badge>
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
            {affectedResources.length === 0
              ? "—"
              : affectedResources.map((resource) => (
                  <span key={resource} className="chip">{resource}</span>
                ))}
          </span>
        </dd>
        <dt>{t("hitl.risks")}</dt>
        <dd>
          {risks.length === 0 ? (
            t("hitl.noRisks")
          ) : (
            <ul className="plain-list">
              {risks.map((risk) => (
                <li key={risk}>{risk}</li>
              ))}
            </ul>
          )}
        </dd>
        <dt>{t("hitl.reviewers")}</dt>
        <dd>
          {reviewerSummaries.length === 0 ? (
            "—"
          ) : (
            <ul className="plain-list">
              {reviewerSummaries.map((summary) => (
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

      {item.submitting && (
        <p className="muted" role="status">
          {t("hitl.notice.submitting")}
        </p>
      )}
      {item.awaiting_sync && (
        <p className="muted" role="status">
          {t("hitl.notice.queued")}
        </p>
      )}
      {item.status_notice === "stale" && (
        <p className="info-banner" role="status">
          {t("hitl.notice.stale")}
        </p>
      )}
      {item.status_notice === "missing" && (
        <p className="info-banner" role="status">
          {t("hitl.notice.missing")}
        </p>
      )}
      {(item.status_notice === "unavailable" || item.status_notice === "failed") && (
        <p className="info-banner info-banner--danger" role="status">
          {t("hitl.notice.failed")}
        </p>
      )}

      {(request.run_id || request.task_id) && (
        <div className="hitl-open-dialog">
          <Button
            variant="ghost"
            onClick={() =>
              requestDialogJump({
                taskId: request.run_id || request.task_id || "",
                questionId: request.id,
              })
            }
          >
            {t("hitl.openDialog")}
          </Button>
        </div>
      )}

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
