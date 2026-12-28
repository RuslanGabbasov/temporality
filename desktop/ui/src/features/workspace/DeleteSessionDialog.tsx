/**
 * Подтверждение удаления рабочей сессии (§5.1 ТЗ next-ux-refactoring2).
 *
 * Удаление необратимо и общее: сессия исчезает на сервере у всей команды.
 * Поэтому спрашиваем прямо и говорим, что именно произойдёт, — включая то, что
 * останется: диалоги и запуски агентов принадлежат не сессии и из истории не
 * пропадают.
 */

import { useState } from "react";

import type { WorkSession } from "../../api/types";
import { Button, Modal } from "../../design";
import { useLocale } from "../../i18n";

export interface DeleteSessionDialogProps {
  session: WorkSession;
  /** Сколько диалогов связано с сессией — чтобы человек понимал масштаб. */
  dialogCount?: number;
  busy?: boolean;
  /** Почему не удалось удалить: остаётся в диалоге, а не прячется за ним. */
  error?: string;
  onConfirm: () => void;
  onCancel: () => void;
}

export function DeleteSessionDialog({
  session,
  dialogCount = 0,
  busy = false,
  error,
  onConfirm,
  onCancel,
}: DeleteSessionDialogProps) {
  const { t } = useLocale();
  const [typed, setTyped] = useState("");
  const title = session.title.trim() === "" ? session.id : session.title;

  return (
    <Modal open title={t("session.deleteTitle")} onClose={onCancel} size="sm">
      <div className="del-session">
        <p className="del-session__lead">{t("session.deleteLead", { name: title })}</p>
        <ul className="del-session__list">
          <li>{t("session.deleteScope")}</li>
          {dialogCount > 0 && <li>{t("session.deleteDialogs", { count: dialogCount })}</li>}
          <li>{t("session.deleteKeeps")}</li>
        </ul>
        <label className="del-session__confirm">
          <span>{t("session.deleteTypeToConfirm")}</span>
          <input
            className="del-session__input"
            value={typed}
            autoFocus
            aria-label={t("session.deleteTypeLabel")}
            placeholder={title}
            onChange={(event) => setTyped(event.target.value)}
            onKeyDown={(event) => {
              if (event.key === "Enter" && typed.trim() === title && !busy) onConfirm();
            }}
          />
        </label>
        {error !== undefined && (
          <p className="del-session__error" role="alert">
            {t("session.deleteFailed", { reason: error })}
          </p>
        )}
        <div className="del-session__actions">
          <Button variant="ghost" onClick={onCancel}>
            {t("common.cancel")}
          </Button>
          <Button variant="danger" disabled={busy || typed.trim() !== title} onClick={onConfirm}>
            {t("session.deleteAction")}
          </Button>
        </div>
      </div>
    </Modal>
  );
}
