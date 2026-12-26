/**
 * Экран «Алерты» раздела «Контроль исполнения» (docs/execution-control-plane.md
 * §12): список карточек с уровнями важности §12.2 и основаниями §12.4,
 * фильтры по важности/состоянию, группировка, действия §12.6 иконками
 * (acknowledge, resolve, реакции). Живые обновления: опрос 12 с + события Core
 * (как в Control Room). Данные — только серверные (§2.5).
 */

import { useCallback, useEffect, useMemo, useState } from "react";

import type { EcpAlert } from "../../api/ecpTypes";
import { listAlerts } from "../../api/ecpApi";
import type { ExecutionTarget } from "../../api/types";
import { useAsync, useReloadOnEvents } from "../../app/useAsync";
import { Button, EmptyState, Select, Spinner } from "../../design";
import { useLocale, type MessageKey } from "../../i18n";
import { RefreshIcon } from "../controlRoom/icons";
import { requestLiveView } from "../controlRoom/navigation";
import { requestTargetMonitor } from "../execution/navigation";
import { listTargets } from "../execution/targetsApi";

import { AlertCard } from "./AlertCard";
import {
  ALERT_GROUP_MODES,
  ALERT_SEVERITIES,
  ALERT_STATUSES,
  EMPTY_ALERT_FILTERS,
  type AlertFilterState,
  type AlertGroupMode,
  STATUS_KEYS,
  SEVERITY_KEYS,
  filterAlerts,
  groupAlerts,
} from "./model";
import { useAlertActions } from "./useAlertActions";
import "./alerts.css";

/** Опрос списка: 12 с — тот же ритм, что у Control Room (§8). */
const REFRESH_MS = 12_000;

const GROUP_KEYS: Record<AlertGroupMode, MessageKey> = {
  none: "ecp.alerts.group.none",
  severity: "ecp.alerts.group.severity",
  status: "ecp.alerts.group.status",
  run: "ecp.alerts.group.run",
  target: "ecp.alerts.group.target",
  mandate: "ecp.alerts.group.mandate",
};

/** События, обновляющие список алертов (§4.4 «alert.*»). */
function isAlertEvent(type: string): boolean {
  return type.startsWith("alert.");
}

export { AlertCard } from "./AlertCard";
export * from "./model";
export { useAlertActions } from "./useAlertActions";

export function AlertsScreen() {
  const { t } = useLocale();
  const [filters, setFilters] = useState<AlertFilterState>(EMPTY_ALERT_FILTERS);
  const [groupMode, setGroupMode] = useState<AlertGroupMode>("none");
  const [version, setVersion] = useState(0);
  const reload = useCallback(() => setVersion((value) => value + 1), []);
  useReloadOnEvents(reload, isAlertEvent);

  // Живые обновления списка (§8): опрос 12 с + перезагрузка по событиям Core.
  useEffect(() => {
    const timer = globalThis.setInterval(() => reload(), REFRESH_MS);
    return () => globalThis.clearInterval(timer);
  }, [reload]);

  const dataState = useAsync(
    () =>
      Promise.all([listAlerts(), listTargets().catch(() => [] as ExecutionTarget[])]).then(
        ([alerts, targets]) => ({ alerts, targets }),
      ),
    [version],
  );
  const alerts = dataState.data?.alerts ?? [];
  const targets = dataState.data?.targets ?? [];
  const targetName = useCallback(
    (targetId: string | undefined): string | undefined =>
      targetId === undefined || targetId === ""
        ? undefined
        : targets.find((target) => target.id === targetId)?.name ?? targetId,
    [targets],
  );

  const visible = useMemo(() => filterAlerts(alerts, filters), [alerts, filters]);
  const groups = useMemo(() => groupAlerts(visible, groupMode), [visible, groupMode]);
  const actions = useAlertActions(reload);

  const groupLabel = (key: string): string => {
    if (groupMode === "severity") return t(SEVERITY_KEYS[key] ?? "ecp.alerts.severity.unknown");
    if (groupMode === "status") return t(STATUS_KEYS[key] ?? "ecp.alerts.status.open");
    return key === "" ? t("ecp.unboundGroup") : key;
  };

  return (
    <div className="screen ecp-alerts-screen">
      <div className="screen-subtitle">{t("ecp.alerts.subtitle")}</div>

      <div className="ecp-toolbar">
        <Select
          label={t("ecp.alerts.filter.severity")}
          value={filters.severity}
          options={[
            { value: "all", label: t("ecp.alerts.filter.all") },
            ...ALERT_SEVERITIES.map((severity) => ({
              value: severity,
              label: t(SEVERITY_KEYS[severity]),
            })),
          ]}
          onValueChange={(severity) => setFilters((current) => ({ ...current, severity }))}
        />
        <Select
          label={t("ecp.alerts.filter.status")}
          value={filters.status}
          options={[
            { value: "all", label: t("ecp.alerts.filter.all") },
            ...ALERT_STATUSES.map((status) => ({ value: status, label: t(STATUS_KEYS[status]) })),
          ]}
          onValueChange={(status) => setFilters((current) => ({ ...current, status }))}
        />
        <Select
          label={t("ecp.alerts.filter.group")}
          value={groupMode}
          options={ALERT_GROUP_MODES.map((mode) => ({ value: mode, label: t(GROUP_KEYS[mode]) }))}
          onValueChange={(value) => setGroupMode(value as AlertGroupMode)}
        />
        <Button
          size="sm"
          variant="ghost"
          icon={<RefreshIcon />}
          aria-label={t("ecp.refresh")}
          title={t("ecp.refresh")}
          onClick={reload}
        />
      </div>

      {actions.status !== null && <p className="ecp-status">{actions.status}</p>}
      {actions.error !== null && <p className="ecp-status ecp-status--error">{actions.error}</p>}
      {dataState.error !== undefined && (
        <div className="ecp-status ecp-status--error">{t("ecp.loadError", { error: dataState.error })}</div>
      )}

      {dataState.loading && dataState.data === undefined ? (
        <Spinner label={t("ecp.loading")} />
      ) : visible.length === 0 ? (
        <EmptyState title={t("ecp.alerts.empty")} description={t("ecp.alerts.emptyDesc")} />
      ) : (
        <div className="ecp-groups">
          {groups.map((group) => (
            <section key={group.key || "unbound"} className="ecp-group">
              {groupMode !== "none" && (
                <header className="ecp-group__header">
                  <h3>
                    {groupLabel(group.key)}
                    <span className="ecp-muted"> ({group.alerts.length})</span>
                  </h3>
                </header>
              )}
              {group.alerts.map((alert: EcpAlert) => (
                <AlertCard
                  key={alert.id}
                  alert={alert}
                  targetName={targetName(alert.target_id)}
                  onOpenLive={(row) =>
                    requestLiveView({ runId: row.run_id ?? "", targetId: row.target_id })
                  }
                  onOpenTarget={(row) =>
                    row.target_id !== undefined &&
                    row.target_id !== "" &&
                    requestTargetMonitor({ targetId: row.target_id })
                  }
                  onOpenMandates={(row) =>
                    row.target_id !== undefined &&
                    row.target_id !== "" &&
                    requestTargetMonitor({ targetId: row.target_id, section: "mandates" })
                  }
                  onAcknowledge={actions.acknowledge}
                  onResolve={actions.resolve}
                  onReact={actions.react}
                />
              ))}
            </section>
          ))}
        </div>
      )}
      {actions.dialog}
    </div>
  );
}
