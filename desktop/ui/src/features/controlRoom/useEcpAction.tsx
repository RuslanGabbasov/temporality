/**
 * Контур управляющих действий ECP (§7, §16.3): быстрые действия запускаются
 * без предварительного диалога, сервер сам требует подтверждение (409
 * `confirmation_required`) с анонсом затрагиваемых объектов (§9.5) — действие
 * повторяется с `confirm: true` только после явного согласия пользователя.
 * Статус применения показывается отдельно от факта выполнения (§22.2).
 */

import { useCallback, useState } from "react";
import type { ReactNode } from "react";

import type { EcpActionResult, EcpConfirmation } from "../../api/ecpTypes";
import { ecpErrorMessage } from "../../api/ecpApi";
import { useLocale, type MessageKey } from "../../i18n";
import { EcpConfirmDialog } from "../../shared/EcpConfirmDialog";

/** Запрос управляющего действия. */
export interface EcpActionRequest {
  /** Заголовок подтверждения (§16.3). */
  title: string;
  /** Последствия действия словами (§9.5). */
  description?: ReactNode;
  /** Ограничения возможностей остановки (§9.5). */
  limitsNote?: string;
  confirmLabel?: string;
  /** Выполнение: `confirm: true` — повтор после подтверждения. */
  execute: (confirm: boolean) => Promise<EcpActionResult>;
  /** Итог применения (§22.2) — например, перезагрузка данных. */
  onDone?: (result: EcpActionResult) => void;
}

interface PendingConfirm {
  request: EcpActionRequest;
  confirmation: EcpConfirmation;
}

const APPLICATION_KEYS: Record<string, MessageKey> = {
  applied: "ecp.application.applied",
  partial: "ecp.application.partial",
  failed: "ecp.application.failed",
  already_applied: "ecp.application.alreadyApplied",
};

export interface EcpActionController {
  /** Готовый диалог подтверждения (§16.3) — встроить в экран. */
  dialog: ReactNode;
  status: string | null;
  error: string | null;
  busy: boolean;
  run: (request: EcpActionRequest) => void;
  clearStatus: () => void;
}

export function useEcpAction(): EcpActionController {
  const { t } = useLocale();
  const [pending, setPending] = useState<PendingConfirm | null>(null);
  const [status, setStatus] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const applyResult = useCallback(
    (request: EcpActionRequest, result: EcpActionResult) => {
      if (result.confirmation !== undefined && result.confirmation !== null) {
        // Действие НЕ выполнено (§16.3): только анонс — показываем подтверждение.
        setPending({ request, confirmation: result.confirmation });
        setBusy(false);
        return;
      }
      const application = result.application;
      const appliedLabel =
        application === undefined || application === null
          ? t("ecp.application.applied")
          : t(APPLICATION_KEYS[application.status] ?? "ecp.application.applied");
      const failed =
        application !== undefined &&
        application !== null &&
        (application.status === "failed" || (application.errors?.length ?? 0) > 0);
      if (failed) {
        setError(
          t("ecp.application.failed") +
            (application.errors && application.errors.length > 0 ? `: ${application.errors.join("; ")}` : ""),
        );
      } else {
        setError(null);
        setStatus(appliedLabel);
      }
      setPending(null);
      setBusy(false);
      request.onDone?.(result);
    },
    [t],
  );

  const run = useCallback(
    (request: EcpActionRequest) => {
      setBusy(true);
      setStatus(null);
      setError(null);
      void request
        .execute(false)
        .then((result) => applyResult(request, result))
        .catch((failure: unknown) => {
          setPending(null);
          setBusy(false);
          setError(ecpErrorMessage(failure));
        });
    },
    [applyResult],
  );

  const confirmPending = useCallback(() => {
    const current = pending;
    if (current === null) return;
    setBusy(true);
    void current.request
      .execute(true)
      .then((result) => applyResult(current.request, result))
      .catch((failure: unknown) => {
        setPending(null);
        setBusy(false);
        setError(ecpErrorMessage(failure));
      });
  }, [pending, applyResult]);

  const cancelPending = useCallback(() => {
    setPending(null);
    setBusy(false);
    setStatus(t("ecp.confirm.cancelled"));
  }, [t]);

  const dialog =
    pending === null ? null : (
      <EcpConfirmDialog
        open
        title={pending.request.title}
        description={pending.request.description}
        confirmation={pending.confirmation}
        limitsNote={pending.request.limitsNote}
        confirmLabel={pending.request.confirmLabel}
        onConfirm={confirmPending}
        onClose={cancelPending}
      />
    );

  return {
    dialog,
    status,
    error,
    busy,
    run,
    clearStatus: useCallback(() => {
      setStatus(null);
      setError(null);
    }, []),
  };
}
