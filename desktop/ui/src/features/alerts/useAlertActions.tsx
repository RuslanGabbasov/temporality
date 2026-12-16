/**
 * Действия над Alert (§12.6): acknowledge/resolve идут напрямую (идемпотентные
 * переходы статуса), реакции — через общий контур действий ECP: деструктивные
 * без `confirm` получают 409 `confirmation_required` (§16.3) и показывают
 * `EcpConfirmDialog` с анонсом затрагиваемых объектов (§9.5). После любого
 * действия список перезагружается (обновление без перезагрузки, §22.6).
 */

import { useCallback, useState } from "react";
import type { ReactNode } from "react";

import type { EcpAlert, EcpAlertReaction } from "../../api/ecpTypes";
import { acknowledgeAlert, ecpErrorMessage, reactAlert, resolveAlert } from "../../api/ecpApi";
import { useLocale } from "../../i18n";
import { useEcpAction } from "../controlRoom/useEcpAction";

import { REACTION_KEYS } from "./model";

export interface AlertActionsController {
  /** Готовый диалог подтверждения реакции (§16.3) — встроить в экран. */
  dialog: ReactNode;
  status: string | null;
  error: string | null;
  busy: boolean;
  acknowledge: (alert: EcpAlert) => void;
  resolve: (alert: EcpAlert) => void;
  react: (alert: EcpAlert, reaction: EcpAlertReaction) => void;
}

export function useAlertActions(onDone: () => void): AlertActionsController {
  const { t } = useLocale();
  const action = useEcpAction();
  const [status, setStatus] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const transition = useCallback(
    (alert: EcpAlert, kind: "acknowledge" | "resolve") => {
      setBusy(true);
      setStatus(null);
      setError(null);
      const call = kind === "acknowledge" ? acknowledgeAlert : resolveAlert;
      call(alert.id)
        .then(() => {
          setBusy(false);
          setStatus(
            t(kind === "acknowledge" ? "ecp.alerts.ackDone" : "ecp.alerts.resolveDone"),
          );
          onDone();
        })
        .catch((failure: unknown) => {
          setBusy(false);
          setError(ecpErrorMessage(failure));
        });
    },
    [onDone, t],
  );

  const react = useCallback(
    (alert: EcpAlert, reaction: EcpAlertReaction) => {
      action.run({
        title: t("ecp.alerts.confirm.reactTitle"),
        description: t("ecp.alerts.confirm.reactDesc", { action: t(REACTION_KEYS[reaction]) }),
        confirmLabel: t("ecp.alerts.confirm.reactProceed"),
        execute: (confirm) => reactAlert(alert.id, reaction, { confirm }),
        onDone: () => {
          setStatus(null);
          onDone();
        },
      });
    },
    [action, onDone, t],
  );

  return {
    dialog: action.dialog,
    status: action.status ?? status,
    error: action.error ?? error,
    busy: action.busy || busy,
    acknowledge: useCallback((alert: EcpAlert) => transition(alert, "acknowledge"), [transition]),
    resolve: useCallback((alert: EcpAlert) => transition(alert, "resolve"), [transition]),
    react,
  };
}
