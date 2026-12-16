/**
 * Блок «Алерты рана» Live Execution View (docs/execution-control-plane.md §12):
 * алерты с фильтром `run_id` рядом с Intervention Panel — чтобы видеть, к чему
 * относится реакция, и действовать сразу (acknowledge/resolve/реакции §12.6).
 */

import { useCallback, useEffect, useState } from "react";

import { listAlerts } from "../../api/ecpApi";
import { useAsync, useReloadOnEvents } from "../../app/useAsync";
import { Spinner } from "../../design";
import { useLocale } from "../../i18n";
import { requestTargetMonitor } from "../execution/navigation";

import { AlertCard } from "./AlertCard";
import { sortAlerts } from "./model";
import { useAlertActions } from "./useAlertActions";
import "./alerts.css";

/** Опрос блока: 15 с + перезагрузка по событиям alert.* (§4.4). */
const REFRESH_MS = 15_000;

export interface RunAlertsPanelProps {
  runId: string;
  /** Имя Target для корреляции карточек. */
  targetName?: string;
}

export function RunAlertsPanel({ runId, targetName }: RunAlertsPanelProps) {
  const { t } = useLocale();
  const [version, setVersion] = useState(0);
  const reload = useCallback(() => setVersion((value) => value + 1), []);
  useReloadOnEvents(reload, (type) => type.startsWith("alert."));

  useEffect(() => {
    const timer = globalThis.setInterval(() => reload(), REFRESH_MS);
    return () => globalThis.clearInterval(timer);
  }, [reload]);

  const dataState = useAsync(() => listAlerts({ run_id: runId }), [runId, version]);
  const alerts = sortAlerts(dataState.data ?? []);
  const actions = useAlertActions(reload);

  return (
    <section className="ecp-section">
      <h3>{t("ecp.alerts.runTitle")}</h3>
      {actions.status !== null && <p className="ecp-status">{actions.status}</p>}
      {actions.error !== null && <p className="ecp-status ecp-status--error">{actions.error}</p>}
      {dataState.error !== undefined && (
        <p className="ecp-status ecp-status--error">{t("ecp.loadError", { error: dataState.error })}</p>
      )}
      {dataState.loading && dataState.data === undefined ? (
        <Spinner label={t("ecp.loading")} />
      ) : alerts.length === 0 ? (
        <p className="ecp-section__empty">{t("ecp.alerts.runEmpty")}</p>
      ) : (
        <div className="ecp-alerts-compact">
          {alerts.map((alert) => (
            <AlertCard
              key={alert.id}
              alert={alert}
              targetName={targetName}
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
        </div>
      )}
      {actions.dialog}
    </section>
  );
}
