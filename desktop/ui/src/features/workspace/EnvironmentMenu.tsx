/**
 * Рабочее окружение сессии (§4.2, §7.3 ТЗ next-ux-refactoring2).
 *
 * «К сессии может быть привязано несколько каталогов, а может вовсе не быть ни
 * одного, потому что я хочу, чтобы вся работа шла на сервере».
 *
 * Поэтому каталоги — это список от нуля до нескольких, а не обязательное поле.
 * Ни один из них не требуется, чтобы работать: разговор с агентом доступен и
 * без каталога. Каталог можно добавить здесь или назвать прямо в чате
 * (`@folder:…`) — и тогда он появляется в этом списке.
 *
 * Каталоги, пришедшие с сервера связями сессии, показываются вместе с
 * выбранными на этой машине: это разные вещи, но человеку важен общий список
 * того, где идёт работа.
 */

import { useState } from "react";

import type { RepositoryCheckout } from "../../api/types";
import { Icon, cx } from "../../design";
import { useLocale } from "../../i18n";
import { FolderPicker } from "./FolderPicker";

export interface EnvironmentMenuProps {
  sessionId: string;
  home?: string;
  /** Каталоги, привязанные к сессии на этой машине. */
  folders: string[];
  /** Рабочие копии, известные по связям сессии. */
  checkouts: RepositoryCheckout[];
  onAttach: (path: string) => void;
  onDetach: (path: string) => void;
}

export function EnvironmentMenu({ home, folders, checkouts, onAttach, onDetach }: EnvironmentMenuProps) {
  const { t } = useLocale();
  const [open, setOpen] = useState(false);
  const [picking, setPicking] = useState(false);

  // Общий список: выбранное человеком на этой машине плюс копии сессии.
  const known = [
    ...folders.map((path) => ({ path, local: true })),
    ...checkouts
      .filter((checkout) => !folders.includes(checkout.path))
      .map((checkout) => ({ path: checkout.path, local: false })),
  ];
  const label =
    known.length === 0
      ? t("env.noFolders")
      : known.length === 1
        ? shorten(known[0]!.path, home)
        : t("env.folderCount", { count: known.length });

  return (
    <div className="envmenu">
      <button
        type="button"
        className="envmenu__button"
        aria-expanded={open}
        onClick={() => setOpen((value) => !value)}
      >
        <Icon name="monitor" size={15} />
        <span>{t("env.label")}</span>
        <span className="envmenu__sep" aria-hidden="true">
          ·
        </span>
        <span className="envmenu__current">{label}</span>
        <Icon name={open ? "chevronUp" : "chevronDown"} size={14} />
      </button>

      {open && (
        <div className="envmenu__panel">
          <p className="muted">{t("env.hint")}</p>

          {known.length > 0 && (
            <ul className="envmenu__list">
              {known.map((entry) => (
                <li key={entry.path} className={cx("envmenu__item", entry.local && "envmenu__item--active")}>
                  <span className="envmenu__path" title={entry.path}>
                    {shorten(entry.path, home)}
                  </span>
                  {entry.local && (
                    <button
                      type="button"
                      className="envmenu__detach"
                      aria-label={t("env.detach", { path: entry.path })}
                      title={t("env.detach", { path: entry.path })}
                      onClick={() => onDetach(entry.path)}
                    >
                      <Icon name="close" size={13} />
                    </button>
                  )}
                </li>
              ))}
            </ul>
          )}

          {known.length === 0 && <p className="muted">{t("env.noneHint")}</p>}

          {picking ? (
            <FolderPicker
              autoFocus
              onPick={(chosen) => {
                onAttach(chosen);
                setPicking(false);
              }}
              onCancel={() => setPicking(false)}
            />
          ) : (
            <button type="button" className="envmenu__add" onClick={() => setPicking(true)}>
              {known.length === 0 ? t("env.chooseFolder") : t("env.addFolder")}
            </button>
          )}
          <p className="muted envmenu__note">{t("env.fromChat")}</p>
        </div>
      )}
    </div>
  );
}

function shorten(path: string, home?: string): string {
  if (home !== undefined && home !== "" && path.startsWith(home)) return `~${path.slice(home.length)}`;
  return path;
}
