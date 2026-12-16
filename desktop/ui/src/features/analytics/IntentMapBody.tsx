/**
 * Intent Map (docs/execution-control-plane.md §5.2): цель Run, текущий этап,
 * план (declared_actions со связями §5.2), фактические действия, отклонения и
 * риски (§12.4: основание и достоверность раздельно), незавершённые операции и
 * сводка операций по состояниям §14.2 с таймлайном стадий (§4.5).
 *
 * §2.5: `plan.recorded=false` — честная плашка «план не зафиксирован», пустые
 * секции — «нет данных», без имитации прогресса.
 */

import type {
  EcpDeclaredAction,
  EcpDeviationReport,
  EcpFinding,
  EcpIntentMap,
  EcpOperationReport,
  EcpOperationSummary,
} from "../../api/ecpTypes";
import { Badge } from "../../design";
import { useLocale } from "../../i18n";
import { formatDuration } from "../controlRoom/model";
import { basisKey, basisTone } from "../alerts/model";

import {
  TIMELINE_STAGE_KEYS,
  confidenceKey,
  declaredStatusKey,
  findingKindKey,
  findingTone,
  opStatusKey,
  opStatusTone,
  operationsByStatus,
  stageKindKey,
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

/** Находка план-факт или риск (§5.2/§12.4) с основанием и достоверностью. */
function FindingItem({ finding }: { finding: EcpFinding }) {
  const { t } = useLocale();
  const kindKey = findingKindKey(finding.kind);
  const confidence = confidenceKey(finding.confidence);
  const evidence = finding.evidence_refs ?? [];
  return (
    <li className="ecp-finding">
      <div className="ecp-row__badges">
        <Badge tone={findingTone(finding)}>{kindKey !== null ? t(kindKey) : finding.kind}</Badge>
        {/* §12.4: основание отдельно от достоверности; оценки — не факт. */}
        <Badge tone={basisTone(finding.basis)}>{t(basisKey(finding.basis))}</Badge>
        {confidence !== null && <Badge tone="neutral">{t(confidence)}</Badge>}
      </div>
      {finding.description !== "" && <p className="ecp-finding__text">{finding.description}</p>}
      {finding.suggested_action !== "" && (
        <p className="ecp-finding__text ecp-muted">
          <span className="ecp-meta-label">{t("ecp.analytics.suggestedAction")}</span>{" "}
          {finding.suggested_action}
        </p>
      )}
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
    </li>
  );
}

function FindingList({ findings, emptyLabel }: { findings: EcpFinding[]; emptyLabel: string }) {
  if (findings.length === 0) return <p className="ecp-section__empty">{emptyLabel}</p>;
  return (
    <ul className="ecp-findings">
      {findings.map((finding, index) => (
        <FindingItem key={`${finding.kind}-${index}`} finding={finding} />
      ))}
    </ul>
  );
}

/** Заявленное действие плана (§5.2) со связями depends_on/review_of. */
function DeclaredActionItem({ action }: { action: EcpDeclaredAction }) {
  const { t } = useLocale();
  const statusKey = declaredStatusKey(action.status);
  return (
    <li className="ecp-declared">
      <div className="ecp-row__badges">
        <code>{action.plan_operation_id || action.task_id || "—"}</code>
        <Badge
          tone={
            action.status === "failed"
              ? "danger"
              : action.status === "completed"
                ? "success"
                : "info"
          }
        >
          {statusKey !== null ? t(statusKey) : action.status}
        </Badge>
        {action.child_run_id !== undefined && action.child_run_id !== "" && (
          <Badge tone="neutral">
            {t("ecp.analytics.childRun")}: <code>{action.child_run_id}</code>
          </Badge>
        )}
      </div>
      {action.detail !== undefined && action.detail !== "" && (
        <p className="ecp-finding__text">{action.detail}</p>
      )}
      {(action.depends_on ?? []).length > 0 && (
        <p className="ecp-finding__text ecp-muted">
          <span className="ecp-meta-label">{t("ecp.analytics.dependsOn")}</span>{" "}
          {action.depends_on.join(", ")}
        </p>
      )}
      {(action.review_of ?? []).length > 0 && (
        <p className="ecp-finding__text ecp-muted">
          <span className="ecp-meta-label">{t("ecp.analytics.reviewOf")}</span>{" "}
          {action.review_of.join(", ")}
        </p>
      )}
    </li>
  );
}

/** Строка фактического действия (§5.2/§5.3) с таймлайном стадий §4.5. */
function OperationItem({ operation }: { operation: EcpOperationSummary }) {
  const { t, locale } = useLocale();
  const statusKey = opStatusKey(operation.status);
  const timeline = operation.timeline ?? [];
  return (
    <li className="ecp-declared">
      <div className="ecp-row__badges">
        <code>{operation.name || operation.title || operation.operation_id}</code>
        <Badge tone={opStatusTone(operation.status)}>
          {statusKey !== null ? t(statusKey) : operation.status}
        </Badge>
        {operation.decision === "denied" && (
          <Badge tone="danger">{t("ecp.live.decision.denied")}</Badge>
        )}
        {operation.unfinished === true && (
          <Badge tone="warning">{t("ecp.analytics.operationsUnfinished")}</Badge>
        )}
        {operation.unconfirmed === true && (
          <Badge tone="neutral" title={t("ecp.live.unconfirmedHint")}>
            {t("ecp.live.unconfirmed")}
          </Badge>
        )}
      </div>
      {operation.command !== undefined && operation.command !== "" && (
        <p className="ecp-finding__text">
          <code>{operation.command}</code>
        </p>
      )}
      <p className="ecp-finding__text ecp-muted">
        {formatWhen(operation.requested_at ?? operation.started_at, locale)}
        {operation.duration_ms !== undefined && ` · ${formatDuration(operation.duration_ms)}`}
      </p>
      {timeline.length > 0 && (
        <details className="ecp-evidence">
          <summary>{t("ecp.analytics.timeline")}</summary>
          <ol className="ecp-timeline-small">
            {timeline.map((entry) => (
              <li key={entry.event_id}>
                <span className="ecp-muted">{formatWhen(entry.at, locale)}</span>
                <Badge tone="neutral">
                  {t(TIMELINE_STAGE_KEYS[entry.stage] ?? "ecp.live.stage.execution")}
                </Badge>
                <code>{entry.event_type}</code>
                {entry.detail !== undefined && entry.detail !== "" && <span>{entry.detail}</span>}
              </li>
            ))}
          </ol>
        </details>
      )}
    </li>
  );
}

function OperationList({
  operations,
  emptyLabel,
}: {
  operations: EcpOperationSummary[];
  emptyLabel: string;
}) {
  if (operations.length === 0) return <p className="ecp-section__empty">{emptyLabel}</p>;
  return (
    <ul className="ecp-findings">
      {operations.map((operation) => (
        <OperationItem key={operation.operation_id} operation={operation} />
      ))}
    </ul>
  );
}

export interface IntentMapBodyProps {
  map?: EcpIntentMap | null;
  deviations?: EcpDeviationReport | null;
  report?: EcpOperationReport | null;
}

export function IntentMapBody({ map, deviations, report }: IntentMapBodyProps) {
  const { t, locale } = useLocale();
  const goal = map?.goal;
  const stage = map?.current_stage;
  const plan = map?.plan;
  const observability = map?.observability;
  const declared = map?.declared_actions ?? [];
  const findings = deviations?.findings ?? map?.deviations ?? [];
  const statusRows = operationsByStatus(report?.operations ?? [], report?.summary?.by_status);

  return (
    <div className="ecp-analytics">
      {/* Цель Run (§5.2): только зафиксированные данные. */}
      <section className="ecp-section">
        <h3>{t("ecp.analytics.goal")}</h3>
        {goal === undefined || goal === null ? (
          <p className="ecp-section__empty">{t("ecp.live.noSectionData")}</p>
        ) : goal.known ? (
          <>
            <p className="ecp-finding__text">{goal.text || goal.title || "—"}</p>
            <p className="ecp-muted">
              {t("ecp.analytics.goalSource")}: <code>{goal.source || "unknown"}</code>
            </p>
          </>
        ) : (
          <p className="ecp-section__empty">{t("ecp.analytics.goalUnknown")}</p>
        )}
      </section>

      {/* Текущий этап (§5.2). */}
      <section className="ecp-section">
        <h3>{t("ecp.analytics.stage")}</h3>
        {stage === undefined || stage === null ? (
          <p className="ecp-section__empty">{t("ecp.live.noSectionData")}</p>
        ) : (
          <>
            <div className="ecp-row__badges">
              <Badge tone="info">
                {(() => {
                  const key = stageKindKey(stage.kind);
                  return key !== null ? t(key) : stage.kind;
                })()}
              </Badge>
              <Badge tone={opStatusTone(stage.run_status)}>
                {`${t("ecp.analytics.stageRunStatus")}: ${stage.run_status}`}
              </Badge>
            </div>
            {stage.label !== "" && <p className="ecp-finding__text">{stage.label}</p>}
            <p className="ecp-muted">
              {stage.since !== undefined && stage.since !== ""
                ? t("ecp.analytics.stageSince", { time: formatWhen(stage.since, locale) })
                : ""}
              {stage.last_activity?.at !== undefined && stage.last_activity.at !== "" && (
                <>
                  {" · "}
                  {t("ecp.analytics.stageLastActivity")}: {formatWhen(stage.last_activity.at, locale)}
                  {stage.last_activity.event_type !== undefined && stage.last_activity.event_type !== "" && (
                    <code> {stage.last_activity.event_type}</code>
                  )}
                </>
              )}
            </p>
            <p className="ecp-finding__text">
              <span className="ecp-meta-label">{t("ecp.analytics.stageOpenOperations")}</span>{" "}
              {(stage.open_operations ?? []).length > 0
                ? (stage.open_operations ?? []).join(", ")
                : t("ecp.noData")}
            </p>
            <p className="ecp-finding__text">
              <span className="ecp-meta-label">{t("ecp.analytics.stageActiveTasks")}</span>{" "}
              {(stage.active_tasks ?? []).length > 0
                ? (stage.active_tasks ?? []).join(", ")
                : t("ecp.noData")}
            </p>
          </>
        )}
      </section>

      {/* План (§5.2): plan.recorded=false — честно, без имитации (§2.5). */}
      <section className="ecp-section">
        <h3>{t("ecp.analytics.plan")}</h3>
        {plan === undefined || plan === null ? (
          <p className="ecp-section__empty">{t("ecp.live.noSectionData")}</p>
        ) : plan.recorded === false ? (
          <div className="ecp-analytics__notice">
            <strong>{t("ecp.analytics.planNotRecorded")}</strong>
            <p className="ecp-muted">{t("ecp.analytics.planNotRecordedDesc")}</p>
          </div>
        ) : (
          <>
            <dl className="ecp-row__meta">
              <div className="ecp-meta-field">
                <dt>{t("ecp.analytics.planGoal")}</dt>
                <dd>{plan.goal || "—"}</dd>
              </div>
              <div className="ecp-meta-field">
                <dt>{t("ecp.analytics.planMode")}</dt>
                <dd>{plan.mode || "—"}</dd>
              </div>
              <div className="ecp-meta-field">
                <dt>{t("ecp.analytics.planStatus")}</dt>
                <dd>{plan.status || "—"}</dd>
              </div>
            </dl>
            <h4 className="ecp-analytics__subhead">{t("ecp.analytics.declared")}</h4>
            {declared.length === 0 ? (
              <p className="ecp-section__empty">{t("ecp.analytics.declaredEmpty")}</p>
            ) : (
              <ul className="ecp-findings">
                {declared.map((action) => (
                  <DeclaredActionItem
                    key={action.plan_operation_id || action.task_id}
                    action={action}
                  />
                ))}
              </ul>
            )}
          </>
        )}
      </section>

      {/* Фактические действия (§5.2). */}
      <section className="ecp-section">
        <h3>{t("ecp.analytics.actual")}</h3>
        <OperationList
          operations={map?.actual_actions ?? []}
          emptyLabel={t("ecp.analytics.actualEmpty")}
        />
      </section>

      {/* Отклонения (§5.2/§12.4): основание и достоверность раздельно. */}
      <section className="ecp-section">
        <h3>{t("ecp.analytics.deviations")}</h3>
        <FindingList findings={findings} emptyLabel={t("ecp.analytics.deviationsEmpty")} />
      </section>

      {/* Незавершённые операции (§5.2). */}
      <section className="ecp-section">
        <h3>{t("ecp.analytics.unfinished")}</h3>
        <OperationList
          operations={map?.unfinished_operations ?? []}
          emptyLabel={t("ecp.analytics.unfinishedEmpty")}
        />
      </section>

      {/* Риски (§5.2, §5.1 «Уровень 6»). */}
      <section className="ecp-section">
        <h3>{t("ecp.analytics.risks")}</h3>
        <FindingList findings={map?.risks ?? []} emptyLabel={t("ecp.analytics.risksEmpty")} />
      </section>

      {/* Наблюдаемость дериватива (§2.5): ограничения показываются явно. */}
      <section className="ecp-section">
        <h3>{t("ecp.analytics.observability")}</h3>
        {observability === undefined || observability === null ? (
          <p className="ecp-section__empty">{t("ecp.live.noSectionData")}</p>
        ) : (
          <>
            <p className="ecp-finding__text">
              {t("ecp.analytics.observabilityEvents", { count: observability.events_total ?? 0 })}
            </p>
            {(observability.truncated === true || map?.events_truncated === true) && (
              <p className="ecp-status ecp-status--error">{t("ecp.analytics.observabilityTruncated")}</p>
            )}
            {(observability.notes ?? []).map((note) => (
              <p key={note} className="ecp-muted">
                {note}
              </p>
            ))}
          </>
        )}
      </section>

      {/* Сводка операций (§14.2) с таймлайном стадий (§4.5). */}
      <section className="ecp-section">
        <h3>{t("ecp.analytics.operations")}</h3>
        {report === undefined || report === null ? (
          <p className="ecp-section__empty">{t("ecp.live.noSectionData")}</p>
        ) : (
          <>
            <dl className="ecp-row__meta">
              <div className="ecp-meta-field">
                <dt>{t("ecp.analytics.operationsTotal")}</dt>
                <dd>{report.summary?.total ?? report.operations.length}</dd>
              </div>
              <div className="ecp-meta-field">
                <dt>{t("ecp.analytics.operationsUnfinished")}</dt>
                <dd>{report.summary?.unfinished ?? 0}</dd>
              </div>
              <div className="ecp-meta-field">
                <dt>{t("ecp.analytics.operationsDenied")}</dt>
                <dd>{report.summary?.denied ?? 0}</dd>
              </div>
            </dl>
            <p className="ecp-analytics__subhead">
              <span className="ecp-meta-label">{t("ecp.analytics.byStatus")}</span>
            </p>
            <div className="ecp-row__badges">
              {statusRows.length === 0 ? (
                <span className="ecp-section__empty">{t("ecp.noData")}</span>
              ) : (
                statusRows.map((row) => {
                  const key = opStatusKey(row.status);
                  return (
                    <Badge key={row.status} tone={opStatusTone(row.status)}>
                      {`${key !== null ? t(key) : row.status}: ${row.count}`}
                    </Badge>
                  );
                })
              )}
            </div>
            <OperationList operations={report.operations} emptyLabel={t("ecp.analytics.actualEmpty")} />
          </>
        )}
      </section>

      {map?.generated_at !== undefined && map.generated_at !== "" && (
        <p className="ecp-muted ecp-analytics__generated">
          {t("ecp.analytics.generatedAt")}: {formatWhen(map.generated_at, locale)}
        </p>
      )}
    </div>
  );
}

export { FindingItem };
