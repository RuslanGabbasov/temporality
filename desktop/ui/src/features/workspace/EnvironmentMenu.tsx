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
import { Button, cx } from "../../design";
import { useLocale } from "../../i18n";
import { FolderSuggest } from "../../shared";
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
  const [path, setPath] = useState("");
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
          <div className="envmenu__add">
            <input
              className="envmenu__input"
              value={path}
              placeholder={t("env.pathPlaceholder")}
              aria-label={t("env.pathLabel")}
              onChange={(event) => setPath(event.target.value)}
            />
            <FolderSuggest text={path} onPick={(suggestion) => setPath(suggestion.insert.trim())} />
            <Button
              size="sm"
              variant="secondary"
              disabled={path.trim() === ""}
              onClick={() => {
                onAttach(path.trim());
                setPath("");
                setOpen(false);
              }}
            >
              {t("env.attach")}
            </Button>
          </div>
        </div>
      )}
    </div>
  );
}

function shorten(path: string, home?: string): string {
  if (home !== undefined && home !== "" && path.startsWith(home)) return `~${path.slice(home.length)}`;
  return path;
}
