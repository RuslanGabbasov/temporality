/**
 * Компактный переключатель диалогов сессии (§7.2).
 *
 * ТЗ прямо запрещает прежний вид: «Не отображать все диалоги в виде длинного
 * набора чипов или карточек над основным рабочим пространством». Критерий
 * приёмки §18: «Диалоги доступны без длинного списка чипов и карточек».
 *
 * Поэтому диалоги свёрнуты в один компактный контрол: активный диалог и их
 * число, по клику — список с быстрым переходом, переименованием и закрытием,
 * и отдельная кнопка «Новый диалог». С диалогом можно работать, не продираясь
 * через чужие заголовки.
 */

import { useEffect, useRef, useState } from "react";

import type { AgentTask } from "../../api/types";
import { Button, Input, cx } from "../../design";
import { useLocale } from "../../i18n";

export interface DialogSwitcherProps {
  dialogs: AgentTask[];
  activeDialogId: string | undefined;
  onSelect: (id: string) => void;
  onCreate: () => void;
  onRename: (id: string, title: string) => void;
  onClose: (id: string) => void;
}

export function DialogSwitcher({
  dialogs,
  activeDialogId,
  onSelect,
  onCreate,
  onRename,
  onClose,
}: DialogSwitcherProps) {
  const { t } = useLocale();
  const [open, setOpen] = useState(false);
  const [renamingId, setRenamingId] = useState<string | undefined>();
  const [renameValue, setRenameValue] = useState("");
  const rootRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    if (!open) return;
    const onDown = (event: MouseEvent) => {
      if (rootRef.current !== null && !rootRef.current.contains(event.target as Node)) {
        setOpen(false);
      }
    };
    document.addEventListener("mousedown", onDown);
    return () => document.removeEventListener("mousedown", onDown);
  }, [open]);

  const active = dialogs.find((dialog) => dialog.id === activeDialogId) ?? dialogs[0];

  const startRename = (dialog: AgentTask) => {
    setRenamingId(dialog.id);
    setRenameValue(dialog.title);
  };

  const commitRename = () => {
    if (renamingId === undefined) return;
    const title = renameValue.trim();
    if (title !== "") onRename(renamingId, title);
    setRenamingId(undefined);
    setRenameValue("");
  };

  return (
    <div className="dialog-switcher" ref={rootRef}>
      <button
        type="button"
        className="dialog-switcher__current"
        aria-expanded={open}
        onClick={() => setOpen((value) => !value)}
      >
        <span className="dialog-switcher__title">{active?.title ?? t("sessions.workspace.newDialogTitle")}</span>
        {dialogs.length > 1 && <span className="dialog-switcher__count muted">{dialogs.length}</span>}
        <span className="dialog-switcher__chevron" aria-hidden="true">
          ▾
        </span>
      </button>
      <Button variant="ghost" size="sm" onClick={onCreate}>
        {t("sessions.workspace.newDialog")}
      </Button>
      {open && (
        <div className="dialog-switcher__menu">
          <ul className="dialog-switcher__list">
            {dialogs.map((dialog) => (
              <li key={dialog.id} className="dialog-switcher__row">
                {renamingId === dialog.id ? (
                  <Input
                    autoFocus
                    value={renameValue}
                    aria-label={t("sessions.workspace.renameDialogLabel")}
                    onValueChange={setRenameValue}
                    onKeyDown={(event) => {
                      if (event.key === "Enter") {
                        event.preventDefault();
                        commitRename();
                      }
                      if (event.key === "Escape") {
                        event.preventDefault();
                        setRenamingId(undefined);
                        setRenameValue("");
                      }
                    }}
                  />
                ) : (
                  <button
                    type="button"
                    className={cx("dialog-switcher__item", dialog.id === activeDialogId && "dialog-switcher__item--active")}
                    onClick={() => {
                      onSelect(dialog.id);
                      setOpen(false);
                    }}
                  >
                    {dialog.title}
                  </button>
                )}
                {renamingId === dialog.id ? (
                  <button
                    type="button"
                    className="dialog-switcher__action"
                    onMouseDown={(event) => event.preventDefault()}
                    onClick={commitRename}
                  >
                    ✓
                  </button>
                ) : (
                  <>
                    <button
                      type="button"
                      className="dialog-switcher__action"
                      title={t("sessions.workspace.renameDialog")}
                      aria-label={t("sessions.workspace.renameDialog")}
                      onClick={() => startRename(dialog)}
                    >
                      ✎
                    </button>
                    <button
                      type="button"
                      className="dialog-switcher__action"
                      title={t("sessions.workspace.closeDialog")}
                      aria-label={t("sessions.workspace.closeDialog")}
                      onClick={() => {
                        onClose(dialog.id);
                        setOpen(false);
                      }}
                    >
                      ✕
                    </button>
                  </>
                )}
              </li>
            ))}
          </ul>
        </div>
      )}
    </div>
  );
}
