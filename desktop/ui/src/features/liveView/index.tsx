/**
 * Live Execution View (docs/execution-control-plane.md §10–§11): рабочее
 * место наблюдения и вмешательства в конкретный Run.
 *
 * Области §10.2: A. Run Header, B. Activity Timeline (§4.4, фильтры по типам),
 * C. Current Operation (§5.3), D. Terminal Output (§5.5), E. Changes,
 * F. Processes, G. Network (пустые разделы — честное «нет данных», §2.5),
 * H. Mandate (§3.4, Revoke с подтверждением), I. Intervention Panel (§11).
 * Обновление без перезагрузки (§22.6): события Core + опрос 10 с.
 */

import { useCallback, useEffect, useMemo, useState } from "react";
import type { ReactNode } from "react";

import type {
  EcpActionResult,
  EcpEventFamily,
  EcpEventsPage,
  EcpExecutionEvent,
  EcpIntervention,
  EcpInterventionDraft,
  EcpOperationReport,
  EcpRunRow,
} from "../../api/ecpTypes";
import {
  cancelIntervention,
  createIntervention,
  emergencyStopTarget,
  fetchControlRoom,
  fetchExecutionEvents,
  fetchRunOperations,
  listInterventions,
  mandateAction,
  runControlAction,
  stopOperation,
} from "../../api/ecpApi";
import type { AgentRunDetail, DesktopMandate } from "../../api/types";
import { getDesktopClient } from "../../api/client";
import { useAsync, useReloadOnEvents } from "../../app/useAsync";
import { Badge, Button, Modal, Select, Spinner, Tabs } from "../../design";
import { useLocale, type MessageKey } from "../../i18n";
import { requestDialogJump } from "../agents/navigation";
import {
  ChatIcon,
  EmergencyIcon,
  FileIcon,
  InterventionIcon,
  KeyIcon,
  NetworkIcon,
  PauseIcon,
  PlayIcon,
  ProcessIcon,
  RefreshIcon,
  ShieldIcon,
  StopIcon,
  TargetIcon,
} from "../controlRoom/icons";
import { ATTENTION_KEYS, STATUS_KEYS, attentionLevel, attentionTone, formatDuration, runDurationMs, shortId } from "../controlRoom/model";
import { useEcpAction } from "../controlRoom/useEcpAction";
import { requestTargetMonitor } from "../execution/navigation";
import { listMandates } from "../execution/targetsApi";
import { limitsSummary } from "../execution/targetsModel";
import { RunAlertsPanel } from "../alerts/RunAlertsPanel";
import { RunAnalyticsView } from "../analytics/RunAnalyticsView";

import { InterventionPanel } from "./InterventionPanel";
import { TerminalOutput } from "./TerminalOutput";
import {
  eventSummary,
  eventsOfFamilies,
  filterEvents,
  relatedMandateIds,
  selectCurrentOperation,
  TIMELINE_FAMILIES,
} from "./model";
import "./liveView.css";

const REFRESH_MS = 10_000;

const FAMILY_KEYS: Record<string, MessageKey> = {
  run: "ecp.family.run",
  operation: "ecp.family.operation",
  file: "ecp.family.file",
  process: "ecp.family.process",
  network: "ecp.family.network",
  git: "ecp.family.git",
  mandate: "ecp.family.mandate",
  session: "ecp.family.session",
  target: "ecp.family.target",
  intervention: "ecp.family.intervention",
  alert: "ecp.family.alert",
  other: "ecp.family.other",
};

const STAGE_KEYS: Record<string, MessageKey> = {
  request: "ecp.live.stage.request",
  decision: "ecp.live.stage.decision",
  execution: "ecp.live.stage.execution",
  result: "ecp.live.stage.result",
  consequence: "ecp.live.stage.consequence",
};

function familyKey(eventType: string): MessageKey {
  return FAMILY_KEYS[eventType.split(".")[0]] ?? "ecp.family.other";
}

function formatWhen(value: string | undefined, locale: string): string {
  if (value === undefined || value === "") return "—";
  const at = new Date(value);
  if (Number.isNaN(at.getTime())) return value;
  return at.toLocaleString(locale, {
    hour: "2-digit",
    minute: "2-digit",
    day: "numeric",
    month: "short",
    second: value.length > 19 ? "2-digit" : undefined,
  });
}

function Field({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="ecp-meta-field">
      <dt>{label}</dt>
      <dd>{children}</dd>
    </div>
  );
}

export interface LiveExecutionViewProps {
  runId: string;
  /** Сфокусировать поле инструкции (§10.4). */
  focusInstruction?: boolean;
  onBack?: () => void;
}

/** Вкладки Live View: обзор §10–§11 и аналитика §5.2 (Intent Map). */
export type LiveViewTab = "overview" | "analytics";

export function LiveExecutionView({ runId, focusInstruction = false, onBack }: LiveExecutionViewProps) {
  const { t, locale } = useLocale();
  const action = useEcpAction();
  const [version, setVersion] = useState(0);
  const [family, setFamily] = useState<EcpEventFamily | "all">("all");
  const [view, setView] = useState<LiveViewTab>("overview");
  const [selectedOperation, setSelectedOperation] = useState<string | null>(null);
  const [lastApplication, setLastApplication] = useState<EcpActionResult["application"] | null>(null);
  const [restrictTarget, setRestrictTarget] = useState<DesktopMandate | null>(null);
  const [restrictText, setRestrictText] = useState("");
  const [restrictError, setRestrictError] = useState<string | null>(null);

  const reload = useCallback(() => setVersion((value) => value + 1), []);
  useReloadOnEvents(reload, (type) => type.length > 0);

  // Живые обновления без перезагрузки (§22.6): события Core + опрос 10 с.
  useEffect(() => {
    const timer = globalThis.setInterval(() => reload(), REFRESH_MS);
    return () => globalThis.clearInterval(timer);
  }, [reload]);

  const dataState = useAsync(
    () =>
      Promise.all([
        fetchControlRoom().catch(() => null),
        fetchRunOperations(runId).catch(() => null),
        fetchExecutionEvents({ run_id: runId, limit: 200 }).catch(
          (): EcpEventsPage => ({ events: [] as EcpExecutionEvent[] }),
        ),
        listInterventions({ run_id: runId }).catch(() => [] as EcpIntervention[]),
        listMandates().catch(() => [] as DesktopMandate[]),
        getDesktopClient()
          .invoke<AgentRunDetail | null>("get_agent_run", { runId, run_id: runId })
          .catch(() => null),
      ]).then(([room, operations, eventsPage, interventions, mandates, runDetail]) => ({
        room,
        operations,
        eventsPage,
        interventions,
        mandates,
        runDetail,
      })),
    [runId, version],
  );

  const data = dataState.data;
  const run: EcpRunRow | null = data?.room?.runs.find((row) => row.run_id === runId) ?? null;
  const events: EcpExecutionEvent[] = data?.eventsPage?.events ?? [];
  const report: EcpOperationReport | null = data?.operations ?? null;
  const interventions: EcpIntervention[] = data?.interventions ?? [];
  const mandates: DesktopMandate[] = data?.mandates ?? [];
  const runDetail: AgentRunDetail | null = data?.runDetail ?? null;

  const current = useMemo(() => selectCurrentOperation(report), [report]);
  const activeOperationId = selectedOperation ?? current?.operation_id ?? "";
  const activeOperation =
    report?.operations.find((operation) => operation.operation_id === activeOperationId) ?? current;
  const activeMandate =
    mandates.find((mandate) => mandate.id === (activeOperation?.mandate_id ?? run?.correlation?.mandate_id)) ??
    null;

  const taskId = run?.task_id ?? runDetail?.task_id ?? "";
  const title = run?.title ?? runDetail?.title ?? runId;
  const level = run === null ? ("unknown" as const) : attentionLevel(run);
  const duration = run === null ? null : runDurationMs(run, Date.now());
  const targetId = run?.correlation?.target_id ?? "";

  // Мандаты Run (§10.2 H): корреляция + операции + события.
  const mandateIds = useMemo(
    () => relatedMandateIds(run?.correlation, report?.operations ?? [], events),
    [run?.correlation, report, events],
  );
  const runMandates = mandates.filter((mandate) => mandateIds.includes(mandate.id));

  const runAction = useCallback(
    (kind: "pause" | "resume" | "stop") => {
      const titles: Record<"pause" | "resume" | "stop", MessageKey> = {
        pause: "ecp.action.pause",
        resume: "ecp.action.resume",
        stop: "ecp.confirm.stopTitle",
      };
      action.run({
        title: t(titles[kind]),
        description: kind === "stop" ? t("ecp.confirm.stopDesc", { run: title }) : undefined,
        limitsNote: kind === "stop" ? t("ecp.confirm.limitsNote") : undefined,
        confirmLabel: t("ecp.action.stop"),
        execute: (confirm) => runControlAction(runId, kind, { confirm }),
        onDone: reload,
      });
    },
    [action, reload, t, title],
  );

  const onStopOperation = useCallback(
    (operationId: string) => {
      action.run({
        title: t("ecp.live.stopOperation"),
        description: t("ecp.live.stopOperationDesc", { id: shortId(operationId) }),
        limitsNote: t("ecp.confirm.limitsNote"),
        confirmLabel: t("ecp.live.stopOperation"),
        execute: (confirm) => stopOperation(operationId, { confirm }),
        onDone: reload,
      });
    },
    [action, reload, t],
  );

  const onRevokeMandate = useCallback(
    (mandateId: string) => {
      action.run({
        title: t("ecp.live.revokeMandate"),
        description: t("ecp.live.revokeMandateDesc", { id: shortId(mandateId) }),
        limitsNote: t("ecp.confirm.limitsNote"),
        confirmLabel: t("ecp.live.revokeMandate"),
        execute: (confirm) => mandateAction(mandateId, "revoke", { confirm }),
        onDone: reload,
      });
    },
    [action, reload, t],
  );

  const onEmergencyStop = useCallback(() => {
    const target = run?.correlation?.target_id ?? activeOperation?.target_id ?? "";
    if (target === "") return;
    action.run({
      title: t("ecp.confirm.emergencyTitle"),
      description: t("ecp.confirm.emergencyDesc", { target }),
      limitsNote: t("ecp.confirm.limitsNote"),
      confirmLabel: t("ecp.action.emergencyStop"),
      execute: (confirm) => emergencyStopTarget(target, { confirm }),
      onDone: reload,
    });
  }, [action, activeOperation?.target_id, reload, run?.correlation?.target_id, t]);

  const onSendInstruction = useCallback(
    (draft: EcpInterventionDraft) => {
      action.run({
        title: t("ecp.live.send"),
        execute: async () => {
          const result = await createIntervention(draft);
          setLastApplication(result.application ?? null);
          return result;
        },
        onDone: reload,
      });
    },
    [action, reload, t],
  );

  const onRestrictMandate = useCallback(() => {
    const mandate = restrictTarget;
    if (mandate === null) return;
    let limits: Record<string, unknown>;
    try {
      const parsed: unknown = JSON.parse(restrictText === "" ? "{}" : restrictText);
      if (parsed === null || typeof parsed !== "object" || Array.isArray(parsed)) {
        setRestrictError(t("ecp.live.restrictInvalid"));
        return;
      }
      limits = parsed as Record<string, unknown>;
    } catch {
      setRestrictError(t("ecp.live.restrictInvalid"));
      return;
    }
    setRestrictError(null);
    setRestrictTarget(null);
    setRestrictText("");
    action.run({
      title: t("ecp.live.restrictMandate"),
      description: t("ecp.live.restrictMandateDesc", { id: shortId(mandate.id) }),
      execute: (confirm) => mandateAction(mandate.id, "restrict", { confirm, limits }),
      onDone: reload,
    });
  }, [action, reload, restrictTarget, restrictText, t]);

  const onCancelIntervention = useCallback(
    (interventionId: string) => {
      action.run({
        title: t("ecp.live.cancel"),
        execute: () => cancelIntervention(interventionId),
        onDone: reload,
      });
    },
    [action, reload, t],
  );

  const changes = eventsOfFamilies(events, ["file", "git"]);
  const processes = eventsOfFamilies(events, ["process"]);
  const network = eventsOfFamilies(events, ["network"]);
  const timeline = filterEvents(events, family);

  const renderEventList = (rows: EcpExecutionEvent[], withDetail: boolean) => (
    <ol className="ecp-timeline">
      {rows.map((event) => (
        <li key={event.event_id}>
          <span className="ecp-muted">{formatWhen(event.timestamp, locale)}</span>
          {withDetail && <Badge tone="neutral">{t(familyKey(event.event_type))}</Badge>}
          <code>{event.event_type}</code>
          <span>{eventSummary(event)}</span>
          {withDetail && event.payload !== undefined && Object.keys(event.payload).length > 0 && (
            <details className="ecp-event-detail">
              <summary>{t("ecp.live.eventPayload")}</summary>
              <pre>{JSON.stringify(event.payload, null, 2)}</pre>
            </details>
          )}
        </li>
      ))}
    </ol>
  );

  return (
    <div className="screen ecp-live">
      {/* A. Run Header (§10.2 A) */}
      <header className="screen-header ecp-live__header">
        <div>
          {onBack !== undefined && (
            <Button size="sm" variant="ghost" onClick={onBack}>
              {t("ecp.live.back")}
            </Button>
          )}
          <h1>{title}</h1>
          <div className="ecp-row__badges">
            <Badge tone="info">{t(STATUS_KEYS[run?.status ?? runDetail?.status ?? "unknown"] ?? "ecp.status.unknown")}</Badge>
            {run?.control_state === "paused" && <Badge tone="warning">{t("ecp.control.paused")}</Badge>}
            {run?.control_state === "stopped" && <Badge tone="danger">{t("ecp.control.stopped")}</Badge>}
            <Badge tone={attentionTone(level)}>{t(ATTENTION_KEYS[level])}</Badge>
            {run?.needs_human === true && <Badge tone="warning">{t("ecp.needsHuman")}</Badge>}
          </div>
        </div>
        <div className="ecp-live__header-actions">
          <Button
            size="sm"
            variant="ghost"
            icon={<RefreshIcon />}
            aria-label={t("ecp.refresh")}
            title={t("ecp.refresh")}
            onClick={reload}
          />
          {taskId !== "" && (
            <Button
              size="sm"
              variant="ghost"
              icon={<ChatIcon />}
              onClick={() => requestDialogJump({ taskId })}
            >
              {t("ecp.action.conversation")}
            </Button>
          )}
          {targetId !== "" && (
            <Button
              size="sm"
              variant="ghost"
              icon={<TargetIcon />}
              onClick={() => requestTargetMonitor({ targetId })}
            >
              {t("ecp.action.openTargetMonitor")}
            </Button>
          )}
          {targetId !== "" && (
            <Button size="sm" variant="danger" icon={<EmergencyIcon />} onClick={onEmergencyStop}>
              {t("ecp.action.emergencyStop")}
            </Button>
          )}
        </div>
      </header>

      {/* Вкладки §5.2: обзор (§10–§11) и аналитика (Intent Map). */}
      <Tabs
        tabs={[
          { id: "overview", label: t("ecp.live.tab.overview") },
          { id: "analytics", label: t("ecp.live.tab.analytics") },
        ]}
        active={view}
        onChange={(id) => setView(id as LiveViewTab)}
        ariaLabel={t("ecp.live.tabs")}
      />

      {action.status !== null && <p className="ecp-status">{action.status}</p>}
      {action.error !== null && <p className="ecp-status ecp-status--error">{action.error}</p>}
      {dataState.error !== undefined && (
        <p className="ecp-status ecp-status--error">{t("ecp.loadError", { error: dataState.error })}</p>
      )}
      {dataState.loading && data === undefined && <Spinner label={t("ecp.loading")} />}

      {view === "analytics" ? (
        <RunAnalyticsView runId={runId} />
      ) : (
        <>
      <dl className="ecp-live__meta">
        <Field label={t("ecp.field.run")}>
          <code>{runId}</code>
        </Field>
        <Field label={t("ecp.field.agent")}>{run?.agent_id || runDetail?.agent_id || "—"}</Field>
        <Field label={t("ecp.field.project")}>{run?.project || runDetail?.project || "—"}</Field>
        <Field label={t("ecp.field.target")}>
          {targetId !== "" ? (
            <Button size="sm" variant="ghost" onClick={() => requestTargetMonitor({ targetId })}>
              {targetId}
            </Button>
          ) : (
            t("ecp.noData")
          )}
        </Field>
        <Field label={t("ecp.field.workspace")}>
          {run?.correlation?.workspace_id ? <code>{shortId(run.correlation.workspace_id)}</code> : t("ecp.noData")}
        </Field>
        <Field label={t("ecp.field.mandate")}>
          {run?.correlation?.mandate_id ? <code>{shortId(run.correlation.mandate_id)}</code> : t("ecp.noData")}
        </Field>
        <Field label={t("ecp.field.session")}>
          {run?.correlation?.session_id ? <code>{shortId(run.correlation.session_id)}</code> : t("ecp.noData")}
        </Field>
        <Field label={t("ecp.field.duration")}>{duration === null ? t("ecp.noData") : formatDuration(duration)}</Field>
        <Field label={t("ecp.field.lastActivity")}>{formatWhen(run?.last_activity_at, locale)}</Field>
      </dl>
      {run !== null && (run.attention_reasons ?? []).length > 0 && (
        <p className="ecp-row__reasons">
          <span className="ecp-meta-label">{t("ecp.attentionReasons")}</span>
          {(run.attention_reasons ?? []).map((reason) => (
            <Badge key={reason} tone={level === "critical" ? "danger" : "warning"}>
              {reason === "observability_lost" ? t("ecp.reason.observability_lost") : reason}
            </Badge>
          ))}
        </p>
      )}
      {(run?.error ?? runDetail?.error) && (
        <p className="ecp-status ecp-status--error">{run?.error ?? runDetail?.error}</p>
      )}

      {/* C. Current Operation (§5.3) */}
      <section className="ecp-section">
        <h3>
          <InterventionIcon /> {t("ecp.live.operation")}
        </h3>
        {activeOperation === undefined || activeOperation === null ? (
          <p className="ecp-section__empty">{t("ecp.live.noSectionData")}</p>
        ) : (
          <>
            <dl className="ecp-live__meta">
              <Field label={t("ecp.field.name")}>{activeOperation.name || activeOperation.title || "—"}</Field>
              <Field label={t("ecp.field.command")}>
                {activeOperation.command !== undefined && activeOperation.command !== "" ? (
                  <code>{activeOperation.command}</code>
                ) : (
                  t("ecp.noData")
                )}
              </Field>
              <Field label={t("ecp.field.status")}>{activeOperation.status}</Field>
              <Field label={t("ecp.field.duration")}>
                {activeOperation.duration_ms !== undefined
                  ? formatDuration(activeOperation.duration_ms)
                  : t("ecp.noData")}
              </Field>
              <Field label={t("ecp.field.initiator")}>
                {activeOperation.actor?.id || activeOperation.actor?.type || "—"}
              </Field>
              <Field label={t("ecp.field.target")}>{activeOperation.target_id || targetId || "—"}</Field>
              <Field label={t("ecp.field.workspace")}>{activeOperation.workspace_id || "—"}</Field>
              <Field label={t("ecp.field.mandate")}>{activeOperation.mandate_id || "—"}</Field>
              <Field label={t("ecp.field.session")}>{activeOperation.session_id || "—"}</Field>
            </dl>

            <div className="ecp-live__decision">
              <span className="ecp-meta-label">{t("ecp.live.decision")}</span>
              <Badge tone={activeOperation.decision === "denied" ? "danger" : "success"}>
                {activeOperation.decision === "denied"
                  ? t("ecp.live.decision.denied")
                  : activeOperation.decision === "authorized"
                    ? t("ecp.live.decision.authorized")
                    : t("ecp.live.decision.unknown")}
              </Badge>
              {activeOperation.unconfirmed === true && (
                <Badge tone="warning" title={t("ecp.live.unconfirmedHint")}>
                  {t("ecp.live.unconfirmed")}
                </Badge>
              )}
            </div>

            <div className="ecp-live__decision">
              <span className="ecp-meta-label">{t("ecp.live.constraints")}</span>
              {activeMandate !== null ? (
                <code>{limitsSummary(activeMandate.limits) || t("ecp.noData")}</code>
              ) : (
                <span className="ecp-muted">{t("ecp.noData")}</span>
              )}
            </div>

            {activeOperation.timeline !== undefined && activeOperation.timeline.length > 0 && (
              <ol className="ecp-timeline-small">
                {activeOperation.timeline.map((entry) => (
                  <li key={entry.event_id}>
                    <span className="ecp-muted">{formatWhen(entry.at, locale)}</span>
                    <Badge tone="neutral">{t(STAGE_KEYS[entry.stage] ?? "ecp.live.stage.execution")}</Badge>
                    <code>{entry.event_type}</code>
                    {entry.detail !== undefined && entry.detail !== "" && <span>{entry.detail}</span>}
                  </li>
                ))}
              </ol>
            )}

            {activeOperation.output !== undefined && activeOperation.output !== "" && (
              <pre className="ecp-terminal">{activeOperation.output}</pre>
            )}
            {activeOperation.error !== undefined && activeOperation.error !== "" && (
              <p className="ecp-status ecp-status--error">{activeOperation.error}</p>
            )}
            {activeOperation.exit_code !== undefined && activeOperation.exit_code !== null && (
              <p className="ecp-status">{t("ecp.live.exitCode", { code: activeOperation.exit_code })}</p>
            )}

            <div className="ecp-live__op-actions">
              <Button
                size="sm"
                variant="danger"
                icon={<StopIcon />}
                disabled={activeOperation.status !== "running" && activeOperation.status !== "requested"}
                onClick={() => onStopOperation(activeOperation.operation_id)}
              >
                {t("ecp.live.stopOperation")}
              </Button>
              <Button size="sm" icon={<PauseIcon />} onClick={() => runAction("pause")}>
                {t("ecp.action.pause")}
              </Button>
              <Button size="sm" icon={<PlayIcon />} onClick={() => runAction("resume")}>
                {t("ecp.action.resume")}
              </Button>
              <Button size="sm" variant="danger" icon={<StopIcon />} onClick={() => runAction("stop")}>
                {t("ecp.action.stop")}
              </Button>
            </div>
          </>
        )}
        {report !== null && report.operations.length > 1 && (
          <Select
            label={t("ecp.live.selectOperation")}
            value={activeOperationId}
            options={report.operations.map((operation) => ({
              value: operation.operation_id,
              label: `${operation.name || operation.operation_id} · ${operation.status}`,
            }))}
            onValueChange={(value) => setSelectedOperation(value)}
          />
        )}
      </section>

      {/* D. Terminal Output (§5.5) */}
      {activeOperationId !== "" && (
        <TerminalOutput
          operationId={activeOperationId}
          project={run?.project ?? runDetail?.project ?? ""}
          active={activeOperation?.status === "running"}
        />
      )}

      {/* B. Activity Timeline (§10.2 B) */}
      <section className="ecp-section">
        <h3>{t("ecp.live.timeline")}</h3>
        <div className="ecp-live__filters">
          {(["all", ...TIMELINE_FAMILIES] as const).map((value) => (
            <button
              key={value}
              type="button"
              className={`ecp-chip${family === value ? " ecp-chip--active" : ""}`}
              onClick={() => setFamily(value)}
            >
              {value === "all" ? t("ecp.live.filter.all") : t(FAMILY_KEYS[value] ?? "ecp.family.other")}
            </button>
          ))}
        </div>
        {timeline.length === 0 ? (
          <p className="ecp-section__empty">{t("ecp.live.timelineEmpty")}</p>
        ) : (
          renderEventList(timeline, true)
        )}
        {data?.eventsPage?.next_cursor !== undefined && data.eventsPage.next_cursor !== "" && (
          <p className="ecp-status">{t("ecp.live.timelinePaged")}</p>
        )}
      </section>

      {/* E. Changes (§10.2 E) */}
      <section className="ecp-section">
        <h3>
          <FileIcon /> {t("ecp.live.changes")}
        </h3>
        {changes.length === 0 ? <p className="ecp-section__empty">{t("ecp.live.noSectionData")}</p> : renderEventList(changes, false)}
      </section>

      {/* F. Processes (§10.2 F) */}
      <section className="ecp-section">
        <h3>
          <ProcessIcon /> {t("ecp.live.processes")}
        </h3>
        {processes.length === 0 ? (
          <p className="ecp-section__empty">{t("ecp.live.noSectionData")}</p>
        ) : (
          renderEventList(processes, false)
        )}
      </section>

      {/* G. Network (§10.2 G) */}
      <section className="ecp-section">
        <h3>
          <NetworkIcon /> {t("ecp.live.network")}
        </h3>
        {network.length === 0 ? (
          <p className="ecp-section__empty">{t("ecp.live.noSectionData")}</p>
        ) : (
          renderEventList(network, false)
        )}
      </section>

      {/* H. Mandate (§10.2 H) */}
      <section className="ecp-section">
        <h3>
          <ShieldIcon /> {t("ecp.live.mandate")}
        </h3>
        {runMandates.length === 0 ? (
          <p className="ecp-section__empty">{t("ecp.live.mandateEmpty")}</p>
        ) : (
          <ul className="ecp-mandates">
            {runMandates.map((mandate) => (
              <li key={mandate.id}>
                <span>
                  <KeyIcon /> <code>{shortId(mandate.id)}</code>
                </span>
                <Badge tone={mandate.revoked ? "danger" : "success"}>
                  {mandate.revoked ? t("ecp.live.mandateRevoked") : t("ecp.live.mandateActive")}
                </Badge>
                <span className="ecp-muted">
                  {t("ecp.live.mandateLimits")}: {limitsSummary(mandate.limits) || "—"}
                </span>
                <span className="ecp-muted">
                  {t("ecp.live.mandateExpires")}:{" "}
                  {mandate.expires_at ? formatWhen(mandate.expires_at, locale) : t("ecp.live.mandateNever")}
                </span>
                <Button
                  size="sm"
                  disabled={mandate.revoked}
                  onClick={() => {
                    setRestrictTarget(mandate);
                    setRestrictText("");
                    setRestrictError(null);
                  }}
                >
                  {t("ecp.live.restrictMandate")}
                </Button>
                <Button
                  size="sm"
                  variant="danger"
                  disabled={mandate.revoked}
                  onClick={() => onRevokeMandate(mandate.id)}
                >
                  {t("ecp.live.revokeMandate")}
                </Button>
              </li>
            ))}
          </ul>
        )}
      </section>

      {/* Alerts Run (§12): алерты рана рядом с Intervention Panel. */}
      <RunAlertsPanel runId={runId} targetName={targetId !== "" ? targetId : undefined} />

      {/* I. Intervention Panel (§11) */}
      <InterventionPanel
        runId={runId}
        runTitle={title}
        currentOperationName={activeOperation?.name ?? ""}
        interventions={interventions}
        focusInput={focusInstruction}
        busy={action.busy}
        lastApplication={lastApplication}
        onSend={onSendInstruction}
        onPauseRun={() => runAction("pause")}
        onResumeRun={() => runAction("resume")}
        onStopRun={() => runAction("stop")}
        onCancelIntervention={onCancelIntervention}
      />

      {/* Restrict Mandate (§7.6/§10.3): сужение ограничений мандата. */}
      <Modal
        open={restrictTarget !== null}
        title={t("ecp.live.restrictMandate")}
        onClose={() => setRestrictTarget(null)}
        size="sm"
        footer={
          <>
            <Button variant="ghost" onClick={() => setRestrictTarget(null)}>
              {t("ecp.live.cancel")}
            </Button>
            <Button variant="danger" onClick={onRestrictMandate} disabled={restrictText.trim() === ""}>
              {t("ecp.live.restrictSend")}
            </Button>
          </>
        }
      >
        <p className="ecp-status">
          {t("ecp.live.restrictMandateDesc", { id: shortId(restrictTarget?.id ?? "") })}
        </p>
        <label className="ecp-intervention__recipient" htmlFor="ecp-restrict-limits">
          {t("ecp.live.restrictLimits")}
        </label>
        <textarea
          id="ecp-restrict-limits"
          className="ecp-intervention__text"
          value={restrictText}
          placeholder='{"paths": ["/srv/**"]}'
          onChange={(event) => setRestrictText(event.target.value)}
        />
        {restrictError !== null && <p className="ecp-status ecp-status--error">{restrictError}</p>}
      </Modal>

        </>
      )}

      {action.dialog}
    </div>
  );
}
