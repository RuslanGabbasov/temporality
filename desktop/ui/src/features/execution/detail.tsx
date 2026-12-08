/** Детали операции в Execution Panel (§19.7): полный контекст Tool Request. */

import type { ExecutionEntry, StreamLine } from "./model";
import { formatTime } from "./model";
import { Badge } from "../../design";
import type { BadgeTone } from "../../design";
import { t } from "../../i18n";
import type { MessageKey } from "../../i18n";

const STATUS_LABELS: Record<string, MessageKey> = {
  pending: "exec.status.pending",
  authorized: "exec.status.authorized",
  awaiting_human: "exec.status.awaiting_human",
  running: "exec.status.running",
  completed: "exec.status.completed",
  failed: "exec.status.failed",
  denied: "exec.status.denied",
  cancelled: "exec.status.cancelled",
};

export function statusLabel(status: string): string {
  return STATUS_LABELS[status] !== undefined ? t(STATUS_LABELS[status]) : status;
}

/** Тон статуса операции — общий Badge ui-kit вместо своих .exec-badge. */
const STATUS_TONES: Record<string, BadgeTone> = {
  pending: "neutral",
  authorized: "info",
  awaiting_human: "warning",
  running: "accent",
  completed: "success",
  failed: "danger",
  denied: "danger",
  cancelled: "neutral",
};

export function statusTone(status: string): BadgeTone {
  return STATUS_TONES[status] ?? "neutral";
}

interface SessionDetailViewProps {
  entry: ExecutionEntry;
  showDetails: boolean;
  showLog: boolean;
  busy?: boolean;
  actionError?: string;
  onToggleDetails: () => void;
  onToggleLog: () => void;
  /** Действия есть в рабочей поверхности; мониторинг в Settings — без них. */
  onStop?: () => void;
  onDecide?: (decision: "approve" | "reject") => void;
}

function StreamBlock({ lines }: { lines: StreamLine[] }) {
  if (lines.length === 0) {
    return <p className="exec-empty">{t("exec.streamEmpty")}</p>;
  }
  return (
    <div className="exec-stream">
      {lines.map((line, index) => (
        <div key={`${line.seq}-${index}`} className={`exec-line exec-line--${line.kind}`}>
          {line.text}
        </div>
      ))}
    </div>
  );
}

export function SessionDetailView({
  entry,
  showDetails,
  showLog,
  busy,
  actionError,
  onToggleDetails,
  onToggleLog,
  onStop,
  onDecide,
}: SessionDetailViewProps) {
  const { session, request, policy, result, inspection, observation } = entry;
  const status = result?.status ?? session.status;
  const running = status === "running" || status === "authorized" || status === "pending";

  return (
    <div className="exec-detail">
      <div className="exec-detail__head">
        <Badge tone={statusTone(status)}>{statusLabel(status)}</Badge>
        <span className="exec-detail__tool">{request ? `${request.tool_id}@${request.tool_version}` : session.request_id}</span>
      </div>

      <section className="exec-section">
        <h3>{t("exec.request")}</h3>
        <dl className="exec-meta">
          <dt>{t("exec.initiator")}</dt>
          <dd>{request?.agent_id ?? "—"}</dd>
          <dt>{t("exec.task")}</dt>
          <dd>{request?.task_id ?? "—"}</dd>
          <dt>{t("exec.tool")}</dt>
          <dd>{request ? `${request.tool_id} ${request.tool_version}` : "—"}</dd>
          <dt>{t("exec.started")}</dt>
          <dd>{formatTime(session.started_at)}</dd>
          <dt>{t("exec.finished")}</dt>
          <dd>{formatTime(session.finished_at)}</dd>
        </dl>
        {request && (
          <details className="exec-params">
            <summary>{t("exec.params")}</summary>
            <pre>{JSON.stringify(request.arguments, null, 2)}</pre>
            {request.working_directory && <p className="exec-muted">{t("exec.workdir", { path: request.working_directory })}</p>}
          </details>
        )}
      </section>

      <section className="exec-section">
        <h3>{t("exec.supervisorDecision")}</h3>
        {request ? (
          <p className="exec-muted">
            {t("exec.context", { value: request.supervisor_context_id ?? t("exec.notSet") })}
            {request.risk_context ? ` · ${t("hitl.riskLabel", { value: JSON.stringify(request.risk_context) })}` : ""}
          </p>
        ) : (
          <p className="exec-empty">{t("exec.noData")}</p>
        )}
        {policy && (
          <div className="exec-policy">
            <p>
              {t("exec.policyLabel")}{" "}
              <strong className={policy.allowed ? "exec-ok" : "exec-bad"}>
                {policy.allowed ? t("exec.allowed") : t("exec.denied")}
              </strong>
            </p>
            {policy.reasons.map((reason) => (
              <p key={reason.code} className="exec-muted">
                {reason.code}: {reason.detail}
              </p>
            ))}
          </div>
        )}
      </section>

      <section className="exec-section">
        <h3>{t("exec.userApproval")}</h3>
        {!entry.human_required && !policy?.require_human ? (
          <p className="exec-muted">{t("exec.notRequired")}</p>
        ) : entry.human_decision ? (
          <p className="exec-muted">{t("exec.decisionLabel", { value: entry.human_decision })}</p>
        ) : status === "awaiting_human" && onDecide ? (
          <div className="exec-actions">
            <button type="button" onClick={() => onDecide("approve")} disabled={busy}>
              {t("exec.allow")}
            </button>
            <button type="button" onClick={() => onDecide("reject")} disabled={busy}>
              {t("exec.deny")}
            </button>
          </div>
        ) : (
          <p className="exec-muted">{t("exec.humanRequired")}</p>
        )}
      </section>

      <section className="exec-section">
        <h3>{t("exec.stream")}</h3>
        <StreamBlock lines={entry.lines} />
      </section>

      {showDetails && (
        <section className="exec-section">
          <h3>{t("exec.actions")}</h3>
          {observation ? (
            <ul className="exec-list">
              {(observation.processes ?? []).map((p) => (
                <li key={`p-${p}`}>{t("exec.process", { value: p })}</li>
              ))}
              {(observation.child_processes ?? []).map((p) => (
                <li key={`c-${p}`}>{t("exec.childProcess", { value: p })}</li>
              ))}
              {(observation.file_operations ?? []).map((f) => (
                <li key={`f-${f}`}>{t("exec.file", { value: f })}</li>
              ))}
              {(observation.network_connections ?? []).map((n) => (
                <li key={`n-${n}`}>{t("exec.network", { value: n })}</li>
              ))}
              {(observation.violations ?? []).map((v) => (
                <li key={`v-${v}`} className="exec-bad">
                  {t("exec.violation", { value: v })}
                </li>
              ))}
              {observation.peak_memory_bytes !== undefined && (
                <li>{t("exec.peakMemory", { value: Math.round(observation.peak_memory_bytes / 1024) })}</li>
              )}
              {observation.cpu_seconds !== undefined && <li>CPU: {observation.cpu_seconds.toFixed(2)}s</li>}
            </ul>
          ) : (
            <p className="exec-empty">{t("exec.noObservations")}</p>
          )}
        </section>
      )}

      <section className="exec-section">
        <h3>{t("exec.result")}</h3>
        {result ? (
          <>
            <p className="exec-muted">
              exit code: {result.exit_code ?? "—"}
              {result.output_truncated ? ` · ${t("exec.outputTruncated")}` : ""}
            </p>
            <pre className="exec-output">{result.output ?? ""}</pre>
          </>
        ) : (
          <p className="exec-empty">{t("exec.noResult")}</p>
        )}
      </section>

      <section className="exec-section">
        <h3>{t("exec.inspection")}</h3>
        {inspection ? (
          <ul className="exec-list">
            {inspection.redactions.length === 0 && inspection.injection_flags.length === 0 && (
              <li className="exec-ok">{t("exec.clean")}</li>
            )}
            {inspection.redactions.map((r) => (
              <li key={r.kind} className="exec-bad">
                {t("exec.redacted", { kind: r.kind, count: r.count })}
              </li>
            ))}
            {inspection.injection_flags.map((f) => (
              <li key={f.rule} className="exec-bad">
                injection: {f.rule} — {f.summary}
              </li>
            ))}
            <li>{t("exec.schema", { value: inspection.schema_ok === null ? t("exec.schemaNotRequested") : inspection.schema_ok ? "OK" : t("exec.schemaBroken") })}</li>
            {inspection.output_truncated && <li className="exec-bad">{t("exec.outputExceeded")}</li>}
          </ul>
        ) : (
          <p className="exec-empty">{t("exec.noInspection")}</p>
        )}
      </section>

      <section className="exec-section">
        <h3>{t("exec.handoff")}</h3>
        <p className={`exec-handoff exec-handoff--${entry.handoff}`}>
          {entry.handoff === "delivered"
            ? t("exec.handoff.delivered")
            : entry.handoff === "inspected"
              ? t("exec.handoff.inspected")
              : t("exec.handoff.pending")}
        </p>
      </section>

      {entry.error && (
        <section className="exec-section">
          <h3>{t("exec.error")}</h3>
          <p className="exec-bad">{entry.error}</p>
        </section>
      )}

      <div className="exec-actions">
        {onStop && (
          <button type="button" onClick={onStop} disabled={busy || !running}>
            {t("exec.stop")}
          </button>
        )}
        <button type="button" onClick={onToggleDetails}>
          {showDetails ? t("exec.hideDetails") : t("exec.requestDetails")}
        </button>
        <button type="button" onClick={onToggleLog}>
          {showLog ? t("exec.hideLog") : t("exec.fullLog")}
        </button>
      </div>
      {actionError && <p className="exec-bad">{actionError}</p>}

      {showLog && (
        <section className="exec-section">
          <h3>{t("exec.fullLog")}</h3>
          <pre className="exec-output">
            {entry.journal.length > 0
              ? entry.journal.join("\n")
              : entry.lines.map((l) => `[${l.kind}] ${l.text}`).join("")}
          </pre>
        </section>
      )}
    </div>
  );
}
