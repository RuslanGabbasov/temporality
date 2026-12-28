/**
 * Выбор рабочего окружения сессии (§4.2, §7.3 ТЗ next-ux-refactoring2).
 *
 * «Выбор среды исполнения должен быть понятным и доступным при запуске задачи.
 * Пользователь должен понимать: где будет работать агент; к каким ресурсам он
 * получит доступ… как явно выбрать другую среду».
 *
 * Здесь выбирается рабочий каталог этой сессии на этой машине. Агент, запущенный
 * отсюда, получит его как рабочую директорию запроса исполнения (§7.1), а не
 * возьмёт из того, какая сессия сейчас открыта на экране.
 */

import { useState } from "react";

import type { RepositoryCheckout } from "../../api/types";
import { cx } from "../../design";
import { useLocale } from "../../i18n";
import { FolderPicker } from "./FolderPicker";
import { loadEnvironment } from "./model";

export interface EnvironmentMenuProps {
  sessionId: string;
  home?: string;
  checkouts: RepositoryCheckout[];
  onAttach: (path: string) => void;
}

export function EnvironmentMenu({ sessionId, home, checkouts, onAttach }: EnvironmentMenuProps) {
  const { t } = useLocale();
  const [open, setOpen] = useState(false);
  const [picking, setPicking] = useState(false);
  const environment = loadEnvironment(sessionId);
  const current = environment.checkoutPath ?? environment.folders[0] ?? checkouts[0]?.path;
  const label = current === undefined ? t("env.notChosen") : shorten(current, home);

  return (
    <div className="envmenu">
      <button
        type="button"
        className="envmenu__button"
        aria-expanded={open}
        onClick={() => setOpen((value) => !value)}
      >
        <span aria-hidden="true">🖥</span>
        <span>{t("env.label")}</span>
        <span className="envmenu__sep" aria-hidden="true">·</span>
        <span className="envmenu__current">{label}</span>
        <span aria-hidden="true">⌄</span>
      </button>

      {open && (
        <div className="envmenu__panel">
          <p className="muted">{t("env.hint")}</p>
          {checkouts.length > 0 && (
            <ul className="envmenu__list">
              {checkouts.map((checkout) => (
                <li key={checkout.path}>
                  <button
                    type="button"
                    className={cx("envmenu__item", checkout.path === current && "envmenu__item--active")}
                    onClick={() => {
                      onAttach(checkout.path);
                      setOpen(false);
                    }}
                  >
                    <span className="envmenu__path">{shorten(checkout.path, home)}</span>
                    {checkout.branch !== undefined && <span className="muted">{checkout.branch}</span>}
                  </button>
                </li>
              ))}
            </ul>
          )}
          {picking ? (
            /* Выбор каталога с дополнением: набирать путь руками никто не
               станет, подсказки даёт сама машина. */
            <FolderPicker
              value={current}
              autoFocus
              onPick={(chosen) => {
                onAttach(chosen);
                setPicking(false);
                setOpen(false);
              }}
              onCancel={() => setPicking(false)}
            />
          ) : (
            <button type="button" className="envmenu__add" onClick={() => setPicking(true)}>
              {t("env.chooseFolder")}
            </button>
          )}
        </div>
      )}
    </div>
  );
}

function shorten(path: string, home?: string): string {
  if (home !== undefined && home !== "" && path.startsWith(home)) return `~${path.slice(home.length)}`;
  return path;
}
