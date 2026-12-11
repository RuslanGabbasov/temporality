/**
 * Подтверждение необратимого действия (удаление): маленькая настойчивая
 * модалка с предупреждением и явным действием.
 */

import type { ReactNode } from "react";

import { Button, Modal } from "../design";
import { useLocale } from "../i18n";

export interface ConfirmDialogProps {
  open: boolean;
  title: string;
  description: ReactNode;
  confirmLabel?: string;
  onConfirm: () => void;
  onClose: () => void;
}

export function ConfirmDialog({
  open,
  title,
  description,
  confirmLabel,
  onConfirm,
  onClose,
}: ConfirmDialogProps) {
  const { t } = useLocale();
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
          <Button
            variant="danger"
            onClick={() => {
              onConfirm();
              onClose();
            }}
          >
            {confirmLabel ?? t("common.delete")}
          </Button>
        </>
      }
    >
      <p className="confirm-dialog__text">{description}</p>
    </Modal>
  );
}
