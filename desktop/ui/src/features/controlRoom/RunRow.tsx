/**
 * Строка исполнения Control Room (docs/execution-control-plane.md §8.2) и
 * заголовок группы (§8.3). Переиспользуется Target Monitor (§9.3).
 */

import { useLocale } from "../../i18n";
import { Badge, Button, cx } from "../../design";
import type { EcpRunRow } from "../../api/ecpTypes";
import type { ExecutionTarget } from "../../api/types";

import {
  ChatIcon,
  EmergencyIcon,
  EyeIcon,
  KeyIcon,
  PauseIcon,
  PlayIcon,
  SendIcon,
  StopIcon,
  TargetIcon,
} from "./icons";
import {
  ATTENTION_KEYS,
  STATUS_KEYS,
  type ControlRoomGroupBy,
  type RunGroup,
  attentionLevel,
  attentionTone,
  formatDuration,
  runDurationMs,
  runQuickActions,
  shortId,
} from "./model";

function statusTone(status: string): "success" | "danger" | "neutral" | "info" {
  switch (status) {
    case "completed":
      return "success";
    case "failed":
      return "danger";
    case "cancelled":
      return "neutral";
    default:
      return "info";
  }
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
  });
}

export interface RunRowActions {
  onOpenLive?: (run: EcpRunRow) => void;
  onInstruction?: (run: EcpRunRow) => void;
  onConversation?: (run: EcpRunRow) => void;
  onPause?: (run: EcpRunRow) => void;
  onResume?: (run: EcpRunRow) => void;
  onStop?: (run: EcpRunRow) => void;
}

export interface RunRowProps {
  run: EcpRunRow;
  /** Имя Target по его id (реестр сред) — без реестра показывается id. */
  targetName?: string;
  nowMs?: number;
  actions?: RunRowActions;
}

/** Строка исполнения (§8.2): задача, Run, агент, этап, Target, Workspace… */
export function RunRow({ run, targetName, nowMs = Date.now(), actions }: RunRowProps) {
  const { t, locale } = useLocale();
  const level = attentionLevel(run);
  const quick = runQuickActions(run);
  const duration = runDurationMs(run, nowMs);
  const stage = run.last_event?.summary ?? run.current_operation?.name ?? "";
  const operation = run.current_operation;
  const reasons = run.attention_reasons ?? [];
  const warnings = run.open_alerts ?? 0;

  return (
    <article className={cx("ecp-row", level === "critical" && "ecp-row--critical")}>
      <header className="ecp-row__header">
        <button
          type="button"
          className="ecp-row__title"
          onClick={() => actions?.onOpenLive?.(run)}
          disabled={actions?.onOpenLive === undefined}
        >
          {run.title !== undefined && run.title !== "" ? run.title : t("ecp.untitledRun")}
        </button>
        <span className="ecp-row__badges">
          <Badge tone={statusTone(run.status)}>{t(STATUS_KEYS[run.status] ?? "ecp.status.unknown")}</Badge>
          {run.control_state === "paused" && <Badge tone="warning">{t("ecp.control.paused")}</Badge>}
          {run.control_state === "stopped" && <Badge tone="danger">{t("ecp.control.stopped")}</Badge>}
          <Badge tone={attentionTone(level)} title={reasons.join(", ")}>
            {t(ATTENTION_KEYS[level])}
          </Badge>
        </span>
        <span className="ecp-row__actions">
          {actions?.onOpenLive !== undefined && (
            <Button
              size="sm"
              variant="ghost"
              icon={<EyeIcon />}
              aria-label={t("ecp.action.openLive")}
              title={t("ecp.action.openLive")}
              onClick={() => actions.onOpenLive?.(run)}
            />
          )}
          {actions?.onPause !== undefined && quick.pause && (
            <Button
              size="sm"
              variant="ghost"
              icon={<PauseIcon />}
              aria-label={t("ecp.action.pause")}
              title={t("ecp.action.pause")}
              onClick={() => actions.onPause?.(run)}
            />
          )}
          {actions?.onResume !== undefined && quick.resume && (
            <Button
              size="sm"
              variant="ghost"
              icon={<PlayIcon />}
              aria-label={t("ecp.action.resume")}
              title={t("ecp.action.resume")}
              onClick={() => actions.onResume?.(run)}
            />
          )}
          {actions?.onStop !== undefined && quick.stop && (
            <Button
              size="sm"
              variant="ghost"
              icon={<StopIcon />}
              aria-label={t("ecp.action.stop")}
              title={t("ecp.action.stop")}
              onClick={() => actions.onStop?.(run)}
            />
          )}
          {actions?.onInstruction !== undefined && (
            <Button
              size="sm"
              variant="ghost"
              icon={<SendIcon />}
              aria-label={t("ecp.action.instruction")}
              title={t("ecp.action.instruction")}
              onClick={() => actions.onInstruction?.(run)}
            />
          )}
          {actions?.onConversation !== undefined && run.task_id !== undefined && run.task_id !== "" && (
            <Button
              size="sm"
              variant="ghost"
              icon={<ChatIcon />}
              aria-label={t("ecp.action.conversation")}
              title={t("ecp.action.conversation")}
              onClick={() => actions.onConversation?.(run)}
            />
          )}
        </span>
      </header>
      <dl className="ecp-row__meta">
        <div className="ecp-meta-field">
          <dt>{t("ecp.field.run")}</dt>
          <dd>
            <code>{shortId(run.run_id)}</code>
          </dd>
        </div>
        <div className="ecp-meta-field">
          <dt>{t("ecp.field.agent")}</dt>
          <dd>{run.agent_id !== undefined && run.agent_id !== "" ? run.agent_id : "—"}</dd>
        </div>
        <div className="ecp-meta-field">
          <dt>{t("ecp.field.stage")}</dt>
          <dd>{stage !== "" ? stage : t("ecp.noData")}</dd>
        </div>
        <div className="ecp-meta-field">
          <dt>{t("ecp.field.target")}</dt>
          <dd>{targetName ?? (run.correlation?.target_id || "—")}</dd>
        </div>
        <div className="ecp-meta-field">
          <dt>{t("ecp.field.workspace")}</dt>
          <dd>
            {run.correlation?.workspace_id ? <code>{shortId(run.correlation.workspace_id)}</code> : "—"}
          </dd>
        </div>
        <div className="ecp-meta-field">
          <dt>{t("ecp.field.lastActivity")}</dt>
          <dd title={run.last_event?.summary ?? undefined}>
            {formatWhen(run.last_activity_at ?? run.last_event?.at, locale)}
          </dd>
        </div>
        <div className="ecp-meta-field">
          <dt>{t("ecp.field.operation")}</dt>
          <dd>
            {operation
              ? `${operation.name || operation.tool_id || t("ecp.noData")} (${shortId(operation.operation_id)})`
              : t("ecp.noData")}
          </dd>
        </div>
        <div className="ecp-meta-field">
          <dt>{t("ecp.field.duration")}</dt>
          <dd>{duration === null ? t("ecp.noData") : formatDuration(duration)}</dd>
        </div>
        <div className="ecp-meta-field">
          <dt>{t("ecp.field.warnings")}</dt>
          <dd>{warnings > 0 ? t("ecp.warningsCount", { count: warnings }) : "—"}</dd>
        </div>
        <div className="ecp-meta-field">
          <dt>{t("ecp.field.human")}</dt>
          <dd>{run.needs_human === true ? t("ecp.needsHuman") : "—"}</dd>
        </div>
      </dl>
      {reasons.length > 0 && (
        <p className="ecp-row__reasons">
          <span className="ecp-meta-label">{t("ecp.attentionReasons")}</span>
          {reasons.map((reason) => (
            <Badge key={reason} tone={level === "critical" ? "danger" : "warning"}>
              {reason === "observability_lost" ? t("ecp.reason.observability_lost") : reason}
            </Badge>
          ))}
        </p>
      )}
      {run.error !== undefined && run.error !== "" && (
        <p className="ecp-status ecp-status--error">{run.error}</p>
      )}
    </article>
  );
}

export interface ControlRoomGroupHeaderProps {
  group: RunGroup;
  mode: ControlRoomGroupBy;
  targets: ExecutionTarget[];
  onOpenTarget?: (targetId: string) => void;
  onEmergencyStop?: (targetId: string) => void;
  onOpenMandates?: (targetId: string) => void;
}

/** Заголовок группы (§8.3): для Target — быстрые действия среды (§8.5). */
export function ControlRoomGroupHeader({
  group,
  mode,
  targets,
  onOpenTarget,
  onEmergencyStop,
  onOpenMandates,
}: ControlRoomGroupHeaderProps) {
  const { t } = useLocale();
  let label: string = group.label ?? group.key;
  if (mode === "target") {
    label =
      group.key === ""
        ? t("ecp.unboundGroup")
        : (targets.find((target) => target.id === group.key)?.name ?? group.key);
  } else if (group.key === "" && mode !== "run") {
    label = t("ecp.unboundGroup");
  } else if (mode === "status") {
    label = t(STATUS_KEYS[group.key] ?? "ecp.status.unknown");
  } else if (mode === "attention") {
    label = t(ATTENTION_KEYS[group.key as keyof typeof ATTENTION_KEYS] ?? "ecp.attention.unknown");
  } else if (mode === "run") {
    label = t("ecp.groupBy.run");
  }
  return (
    <header className="ecp-group__header">
      <h3>
        {label}
        <span className="ecp-muted"> ({group.runs.length})</span>
      </h3>
      {mode === "target" && group.key !== "" && (
        <span className="ecp-group__actions">
          {onOpenTarget !== undefined && (
            <Button
              size="sm"
              variant="ghost"
              icon={<TargetIcon />}
              aria-label={t("ecp.action.openTargetMonitor")}
              title={t("ecp.action.openTargetMonitor")}
              onClick={() => onOpenTarget(group.key)}
            />
          )}
          {onOpenMandates !== undefined && (
            <Button
              size="sm"
              variant="ghost"
              icon={<KeyIcon />}
              aria-label={t("ecp.action.openMandates")}
              title={t("ecp.action.openMandates")}
              onClick={() => onOpenMandates(group.key)}
            />
          )}
          {onEmergencyStop !== undefined && (
            <Button
              size="sm"
              variant="ghost"
              icon={<EmergencyIcon />}
              aria-label={t("ecp.action.emergencyStop")}
              title={t("ecp.action.emergencyStop")}
              onClick={() => onEmergencyStop(group.key)}
            />
          )}
        </span>
      )}
    </header>
  );
}
