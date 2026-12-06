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

const RISK_TONES: Record<RiskLevel, "neutral" | "info" | "warning" | "danger"> = {
  R0: "neutral",
  R1: "neutral",
  R2: "info",
  R3: "warning",
  R4: "danger",
};

const STATE_TITLES: Record<string, string> = {
  pending: "Ожидает решения",
  deferred: "Отложено",
  decided: "Решено",
  expired: "Срок истёк — решение не принято",
  cancelled: "Отменено",
};

function PolicySummary({ decision }: { decision: PolicyDecision }) {
  return (
    <div className="policy-summary">
      <div className="chip-row">
        <Badge tone="info">этап: {decision.stage}</Badge>
        <Badge tone="neutral">решение Supervision: {decision.decision}</Badge>
        <Badge tone={RISK_TONES[decision.risk]}>риск: {decision.risk}</Badge>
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
          <Badge tone="accent">{REQUEST_KIND_TITLES[kind]}</Badge>
          <Badge tone={RISK_TONES[request.risk]}>риск {request.risk}</Badge>
          {isCritical({ request }) && <Badge tone="danger">критично</Badge>}
          <Badge tone={state === "expired" ? "danger" : state === "pending" ? "warning" : "neutral"}>
            {STATE_TITLES[state] ?? state}
          </Badge>
        </span>
      }
    >
      <dl className="kv">
        <dt>Кто запрашивает</dt>
        <dd>{request.requester}</dd>
        <dt>Зачем</dt>
        <dd>{request.reason}</dd>
        <dt>Что произойдёт</dt>
        <dd>{request.effect_summary}</dd>
        <dt>Затрагиваемые ресурсы</dt>
        <dd>
          <span className="chip-row">
            {request.affected_resources.length === 0
              ? "—"
              : request.affected_resources.map((resource) => (
                  <span key={resource} className="chip">{resource}</span>
                ))}
          </span>
        </dd>
        <dt>Обнаруженные риски</dt>
        <dd>
          {request.risks.length === 0 ? (
            "не обнаружены"
          ) : (
            <ul className="plain-list">
              {request.risks.map((risk) => (
                <li key={risk}>{risk}</li>
              ))}
            </ul>
          )}
        </dd>
        <dt>Что проверили контролёры</dt>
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
        <dt>При отказе</dt>
        <dd>{request.on_reject ?? "—"}</dd>
        <dt>Предоставляемые полномочия</dt>
        <dd>{request.grants_permission ?? "—"}</dd>
        <dt>Срок решения</dt>
        <dd>
          {request.deadline ? formatDue(request.deadline) : "без срока"}
          {item.deferred_until && (
            <> · отложено до {formatDue(item.deferred_until)}</>
          )}
        </dd>
      </dl>

      {item.policy_decision && <PolicySummary decision={item.policy_decision} />}

      {decidable && (
        <div className="hitl-decisions">
          <textarea
            className="composer__input"
            placeholder="Комментарий к решению / уточнение для агента…"
            value={comment}
            onChange={(e) => setComment(e.target.value)}
          />
          <div className="chip-row">
            <Button variant="primary" onClick={() => decide("approve")}>
              Approve
            </Button>
            <Button variant="danger" onClick={() => decide("reject")}>
              Reject
            </Button>
            <Button variant="secondary" onClick={() => decide("request_changes", { requested_changes: comment.trim() || undefined })}>
              Request Changes
            </Button>
            <Button variant="ghost" onClick={() => decide("ask_agent")}>
              Ask Agent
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
                Grant Scoped Permission
              </Button>
            )}
            <Button variant="ghost" onClick={() => decide("revoke_permission")}>
              Revoke Permission
            </Button>
            <Button variant="ghost" onClick={() => setDeferOpen(true)}>
              Defer…
            </Button>
          </div>
          <p className="muted">
            Разрешение привязано к конкретному действию или ограниченному мандату (§8.4).
          </p>
        </div>
      )}

      <Modal
        open={deferOpen}
        title="Отложить решение"
        onClose={() => setDeferOpen(false)}
        size="sm"
        footer={
          <>
            <Button variant="ghost" onClick={() => setDeferOpen(false)}>
              Отмена
            </Button>
            <Button
              variant="primary"
              onClick={() => {
                onDefer(computeDeferUntil(new Date(), deferOption));
                setDeferOpen(false);
              }}
            >
              Отложить
            </Button>
          </>
        }
      >
        <p className="muted">
          Срок ожидания учитывается системой; его истечение НЕ разрешает запрос
          автоматически (§8.5).
        </p>
        <Select
          label="Вернуть в работу"
          value={deferOption}
          options={DEFER_OPTIONS.map((option) => ({ value: option.id, label: option.label }))}
          onValueChange={(value) => setDeferOption(value as DeferOption)}
          hint={`Возврат: ${computeDeferUntil(new Date(), deferOption).toLocaleString("ru-RU")}`}
        />
      </Modal>
    </Card>
  );
}
