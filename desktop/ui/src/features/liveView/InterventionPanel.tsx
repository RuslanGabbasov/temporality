/**
 * Intervention Panel (docs/execution-control-plane.md §11, §10.2 I):
 * быстрые действия (§11.1) и режим инструкции (§11.2) с явным адресатом
 * (§10.4) и преобразованием в техническое ограничение (§11.3).
 *
 * Результат вмешательства (§11.4) показывается по стадиям — отдельно
 * «доставлено», «подтверждено», «план изменён», «ошибка применения»;
 * одно «Успешно» состояния не склеивает.
 */

import { useEffect, useMemo, useRef, useState } from "react";

import type {
  EcpApplication,
  EcpIntervention,
  EcpInterventionDraft,
  EcpPolicyConstraint,
} from "../../api/ecpTypes";
import { Badge, Button, Input, Select, Toggle } from "../../design";
import { useLocale, type MessageKey } from "../../i18n";
import { PauseIcon, PlayIcon, SendIcon, StopIcon } from "../controlRoom/icons";
import { buildInstructionDraft, interventionStages, suggestConstraint } from "./model";

const INSTRUCTION_TYPES = ["instruction", "clarification", "replan", "request_explanation"] as const;
type InstructionType = (typeof INSTRUCTION_TYPES)[number];

const TYPE_KEYS: Record<string, MessageKey> = {
  instruction: "ecp.live.type.instruction",
  clarification: "ecp.live.type.clarification",
  replan: "ecp.live.type.replan",
  request_explanation: "ecp.live.type.request_explanation",
  pause_run: "ecp.live.type.pause_run",
  resume_run: "ecp.live.type.resume_run",
  stop_run: "ecp.live.type.stop_run",
  stop_operation: "ecp.live.type.stop_operation",
  suspend_mandate: "ecp.live.type.suspend_mandate",
  resume_mandate: "ecp.live.type.resume_mandate",
  restrict_mandate: "ecp.live.type.restrict_mandate",
  revoke_mandate: "ecp.live.type.revoke_mandate",
  emergency_stop_target: "ecp.live.type.emergency_stop_target",
  close_session: "ecp.live.type.close_session",
};

const STATUS_KEYS: Record<string, MessageKey> = {
  created: "ecp.live.interventionStatus.created",
  validating: "ecp.live.interventionStatus.validating",
  accepted: "ecp.live.interventionStatus.accepted",
  executing: "ecp.live.interventionStatus.executing",
  delivered: "ecp.live.interventionStatus.delivered",
  acknowledged: "ecp.live.interventionStatus.acknowledged",
  applied: "ecp.live.interventionStatus.applied",
  failed: "ecp.live.interventionStatus.failed",
  expired: "ecp.live.interventionStatus.expired",
  cancelled: "ecp.live.interventionStatus.cancelled",
};

const STAGE_STATE_TONE = {
  done: "success",
  pending: "neutral",
  failed: "danger",
  unknown: "warning",
} as const;

const STAGE_MARK = {
  done: "✓",
  pending: "…",
  failed: "✕",
  unknown: "?",
} as const;

function statusTone(status: string): "success" | "danger" | "warning" | "neutral" | "info" {
  switch (status) {
    case "applied":
      return "success";
    case "failed":
      return "danger";
    case "expired":
    case "cancelled":
      return "neutral";
    case "delivered":
    case "acknowledged":
      return "info";
    default:
      return "warning";
  }
}

export interface InterventionPanelProps {
  /** Адресат (§10.4): показывается всегда явно. */
  runId: string;
  runTitle?: string;
  currentOperationName?: string;
  interventions: EcpIntervention[];
  /** Сфокусировать поле инструкции (§8.5 «Send Instruction»). */
  focusInput?: boolean;
  busy: boolean;
  /** Результат последней отправки (§22.2) — статус применения, ошибки. */
  lastApplication?: EcpApplication | null;
  onSend: (draft: EcpInterventionDraft) => void;
  onPauseRun: () => void;
  onResumeRun: () => void;
  onStopRun: () => void;
  onCancelIntervention?: (interventionId: string) => void;
}

export function InterventionPanel({
  runId,
  runTitle,
  currentOperationName,
  interventions,
  focusInput = false,
  busy,
  lastApplication,
  onSend,
  onPauseRun,
  onResumeRun,
  onStopRun,
  onCancelIntervention,
}: InterventionPanelProps) {
  const { t, locale } = useLocale();
  const textRef = useRef<HTMLTextAreaElement | null>(null);
  const [kind, setKind] = useState<InstructionType>("instruction");
  const [content, setContent] = useState("");
  const [policyEnabled, setPolicyEnabled] = useState(false);
  const [policyOperation, setPolicyOperation] = useState("files.write");
  const [policyPaths, setPolicyPaths] = useState("");
  const [policyEffect, setPolicyEffect] = useState<"deny" | "allow">("deny");
  const [accepted, setAccepted] = useState<EcpPolicyConstraint | null>(null);

  // §8.5 «Send Instruction»: поле инструкции получает фокус сразу.
  useEffect(() => {
    if (focusInput) textRef.current?.focus();
  }, [focusInput]);

  const suggestion = useMemo(() => suggestConstraint(content), [content]);
  const manual: EcpPolicyConstraint | null = policyEnabled
    ? {
        operation: policyOperation.trim() === "" ? "*" : policyOperation.trim(),
        scope: {
          paths: policyPaths
            .split(",")
            .map((path) => path.trim())
            .filter((path) => path !== ""),
        },
        effect: policyEffect,
      }
    : accepted;

  const constraint: EcpPolicyConstraint | null = manual ?? null;

  const send = () => {
    const text = content.trim();
    if (text === "") return;
    onSend(buildInstructionDraft({ type: kind, runId, content: text, constraint }));
    setContent("");
    setAccepted(null);
    setPolicyEnabled(false);
    setPolicyPaths("");
  };

  return (
    <section className="ecp-section ecp-intervention">
      <h3>
        <SendIcon /> {t("ecp.live.interventions")}
      </h3>

      <div className="ecp-intervention__quick">
        <span className="ecp-meta-label">{t("ecp.live.quickActions")}</span>
        <Button size="sm" icon={<PauseIcon />} disabled={busy} onClick={onPauseRun}>
          {t("ecp.action.pause")}
        </Button>
        <Button size="sm" icon={<PlayIcon />} disabled={busy} onClick={onResumeRun}>
          {t("ecp.action.resume")}
        </Button>
        <Button size="sm" variant="danger" icon={<StopIcon />} disabled={busy} onClick={onStopRun}>
          {t("ecp.action.stop")}
        </Button>
      </div>

      <div className="ecp-intervention__form">
        <Select
          label={t("ecp.live.instructionType")}
          value={kind}
          options={INSTRUCTION_TYPES.map((type) => ({ value: type, label: t(TYPE_KEYS[type]) }))}
          onValueChange={(value) => setKind(value as InstructionType)}
        />
        <label className="ecp-intervention__recipient">
          {t("ecp.live.recipient", { id: runId })}
          {runTitle !== undefined && runTitle !== "" ? ` — ${runTitle}` : ""}
        </label>
        <textarea
          ref={textRef}
          className="ecp-intervention__text"
          value={content}
          placeholder={t("ecp.live.instructionPlaceholder")}
          aria-label={t("ecp.live.instructionPlaceholder")}
          onChange={(event) => setContent(event.target.value)}
        />
        {currentOperationName !== undefined && currentOperationName !== "" && (
          <p className="ecp-status">{t("ecp.live.currentOperationNote", { name: currentOperationName })}</p>
        )}

        <div className="ecp-intervention__policy">
          <Toggle
            label={t("ecp.live.policyEnable")}
            checked={policyEnabled}
            onChange={(next) => {
              setPolicyEnabled(next);
              if (next) setAccepted(null);
            }}
          />
          {suggestion !== null && !policyEnabled && accepted === null && (
            <div className="ecp-intervention__suggestion">
              <span className="ecp-meta-label">{t("ecp.live.policySuggestion")}</span>
              <code>
                {suggestion.operation} · {suggestion.effect} · {(suggestion.scope.paths ?? []).join(", ")}
              </code>
              <Button
                size="sm"
                onClick={() => {
                  setAccepted(suggestion);
                  setPolicyOperation(suggestion.operation);
                  setPolicyPaths((suggestion.scope.paths ?? []).join(", "));
                  setPolicyEffect(suggestion.effect);
                }}
              >
                {t("ecp.live.policyApply")}
              </Button>
            </div>
          )}
          {policyEnabled && (
            <div className="ecp-intervention__policy-fields">
              <Input
                label={t("ecp.live.policyOperation")}
                value={policyOperation}
                onValueChange={setPolicyOperation}
              />
              <Input
                label={t("ecp.live.policyPaths")}
                value={policyPaths}
                onValueChange={setPolicyPaths}
                placeholder="/deployment/**"
              />
              <Select
                label={t("ecp.live.policyEffect")}
                value={policyEffect}
                options={[
                  { value: "deny", label: t("ecp.live.policyEffect.deny") },
                  { value: "allow", label: t("ecp.live.policyEffect.allow") },
                ]}
                onValueChange={(value) => setPolicyEffect(value as "deny" | "allow")}
              />
            </div>
          )}
          {constraint === null && content.trim() !== "" && (
            <p className="ecp-status">{t("ecp.live.policyNone")}</p>
          )}
          {constraint !== null && (
            <p className="ecp-status">
              {t("ecp.live.constraintsPreview")}:{" "}
              <code>
                {constraint.operation} · {constraint.effect} · {(constraint.scope.paths ?? []).join(", ")}
              </code>
            </p>
          )}
        </div>

        <div className="ecp-intervention__send">
          <Button variant="primary" icon={<SendIcon />} disabled={busy || content.trim() === ""} onClick={send}>
            {t("ecp.live.send")}
          </Button>
          <span className="ecp-muted">{t("ecp.live.confirmNote")}</span>
        </div>
        {lastApplication !== undefined && lastApplication !== null && (
          <div className="ecp-intervention__application">
            <Badge tone={lastApplication.applied ? "success" : "danger"}>
              {t("ecp.application.applied")}: {lastApplication.status}
            </Badge>
            {(lastApplication.errors ?? []).map((error) => (
              <p key={error} className="ecp-status ecp-status--error">
                {error}
              </p>
            ))}
          </div>
        )}
      </div>

      {interventions.length === 0 ? (
        <p className="ecp-section__empty">{t("ecp.live.interventionEmpty")}</p>
      ) : (
        <ul className="ecp-intervention__list">
          {interventions.map((item) => (
            <li key={item.id} className="ecp-intervention__item">
              <header>
                <Badge tone={statusTone(item.status)}>{t(STATUS_KEYS[item.status] ?? "ecp.live.interventionStatus.created")}</Badge>
                <strong>{t(TYPE_KEYS[item.type] ?? "ecp.live.type.instruction")}</strong>
                <span className="ecp-muted">
                  {new Date(item.created_at).toLocaleString(locale, {
                    hour: "2-digit",
                    minute: "2-digit",
                    day: "numeric",
                    month: "short",
                  })}
                </span>
                {onCancelIntervention !== undefined &&
                  !["applied", "failed", "expired", "cancelled"].includes(item.status) && (
                    <Button size="sm" variant="ghost" onClick={() => onCancelIntervention(item.id)}>
                      {t("ecp.live.cancel")}
                    </Button>
                  )}
              </header>
              {item.content !== undefined && item.content !== "" && <p className="ecp-intervention__content">{item.content}</p>}
              {item.constraints !== undefined && Object.keys(item.constraints).length > 0 && (
                <p className="ecp-status">
                  {t("ecp.live.constraintsPreview")}: <code>{JSON.stringify(item.constraints)}</code>
                </p>
              )}
              <ul className="ecp-stages">
                {interventionStages(item).map((stage) => (
                  <li key={stage.key} className={`ecp-stage ecp-stage--${STAGE_STATE_TONE[stage.state]}`}>
                    <span aria-hidden="true">{STAGE_MARK[stage.state]}</span>
                    {t(stage.key)}
                  </li>
                ))}
              </ul>
              {item.understanding !== undefined && item.understanding !== "" && (
                <p className="ecp-status">
                  {t("ecp.live.understanding")}: {item.understanding}
                </p>
              )}
              {item.plan_changes !== undefined && item.plan_changes !== "" && (
                <p className="ecp-status">
                  {t("ecp.live.planChanges")}: {item.plan_changes}
                </p>
              )}
              {item.applied_evidence !== undefined && item.applied_evidence !== "" && (
                <p className="ecp-status">
                  {t("ecp.live.appliedEvidence")}:{" "}
                  {item.applied_evidence === "inferred"
                    ? t("ecp.live.evidence.inferred")
                    : item.applied_evidence === "confirmed"
                      ? t("ecp.live.evidence.confirmed")
                      : item.applied_evidence}
                </p>
              )}
              {item.failed_reason !== undefined && item.failed_reason !== "" && (
                <p className="ecp-status ecp-status--error">{item.failed_reason}</p>
              )}
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}
