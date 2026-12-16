/**
 * Подтверждение управляющего действия ECP (§16.3, §9.5): перед необратимым
 * действием показываются адресат, затрагиваемые объекты (Run, сессии, операции
 * из анонса сервера 409 `confirmation_required`) и честные ограничения
 * возможностей остановки. Ничего не выдумывается: нет данных — «нет данных».
 */

import type { ReactNode } from "react";

import type { EcpConfirmation } from "../api/ecpTypes";
import { Badge, Button, Modal } from "../design";
import { useLocale } from "../i18n";
import "./ecp.css";

export interface EcpConfirmDialogProps {
  open: boolean;
  title: string;
  /** Последствия действия словами (§9.5). */
  description?: ReactNode;
  /** Анонс сервера (§16.3): target/run, операции, сессии. */
  confirmation?: EcpConfirmation | null;
  /** Ограничения возможностей остановки (§9.5) — честная заметка. */
  limitsNote?: string;
  confirmLabel?: string;
  onConfirm: () => void;
  onClose: () => void;
}

export function EcpConfirmDialog({
  open,
  title,
  description,
  confirmation,
  limitsNote,
  confirmLabel,
  onConfirm,
  onClose,
}: EcpConfirmDialogProps) {
  const { t } = useLocale();
  const affected = confirmation?.affected;
  const operations = affected?.operations ?? [];
  return (
    <Modal
      open={open}
      title={title}
      onClose={onClose}
      size="sm"
      persistent
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            {t("common.cancel")}
          </Button>
          <Button variant="danger" onClick={onConfirm}>
            {confirmLabel ?? t("ecp.confirm.proceed")}
          </Button>
        </>
      }
    >
      {description !== undefined && description !== null && (
        <p className="confirm-dialog__text">{description}</p>
      )}
      {confirmation !== undefined && confirmation !== null && (
        <div className="ecp-confirm">
          <h4 className="ecp-confirm__title">{t("ecp.confirm.affected")}</h4>
          <dl className="ecp-confirm__list">
            {affected?.target_id !== undefined && affected.target_id !== "" && (
              <div className="ecp-confirm__item">
                <dt>{t("ecp.field.target")}</dt>
                <dd>
                  <code>{affected.target_id}</code>
                </dd>
              </div>
            )}
            {affected?.run_id !== undefined && affected.run_id !== "" && (
              <div className="ecp-confirm__item">
                <dt>{t("ecp.field.run")}</dt>
                <dd>
                  <code>{affected.run_id}</code>
                </dd>
              </div>
            )}
            <div className="ecp-confirm__item">
              <dt>{t("ecp.confirm.sessions")}</dt>
              <dd>{affected?.sessions ?? 0}</dd>
            </div>
            <div className="ecp-confirm__item">
              <dt>{t("ecp.confirm.operations")}</dt>
              <dd>{operations.length}</dd>
            </div>
          </dl>
          {operations.length > 0 && (
            <ul className="ecp-confirm__operations">
              {operations.map((operation, index) => (
                <li key={operation.operation_id ?? operation.request_id ?? String(index)}>
                  <Badge tone="neutral">{operation.tool_id || operation.operation_id || "—"}</Badge>
                  <code>{operation.status || "—"}</code>
                  {operation.run_id !== undefined && operation.run_id !== "" && (
                    <span className="ecp-muted">{operation.run_id}</span>
                  )}
                </li>
              ))}
            </ul>
          )}
          <p className="ecp-muted">{confirmation.message}</p>
        </div>
      )}
      {limitsNote !== undefined && limitsNote !== "" && (
        <p className="ecp-confirm__limits">{limitsNote}</p>
      )}
    </Modal>
  );
}
