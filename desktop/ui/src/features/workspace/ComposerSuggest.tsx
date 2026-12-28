/**
 * Подсказка упоминаний в композере диалога (§9.1 ТЗ next-ux-refactoring2).
 *
 * Один компонент на всё, что можно назвать в разговоре. Пока это каталоги —
 * `@folder:` с дополнением от машины. Список уже известных каталогов сессии
 * идёт первым: чаще всего человек называет то, что уже привязано.
 *
 * Дополнение делает машина (`complete_folder`), поэтому подсказки показывают
 * настоящее содержимое диска, а не догадки интерфейса.
 */

import { useEffect, useState } from "react";

import type { FolderCompletion } from "../../api/types";
import { cx } from "../../design";
import { useLocale } from "../../i18n";
import { completeFolder } from "../agent/folderComplete";
import { folderOptionsFromCompletion, folderQueryOf } from "../agent/folderSuggest";
import type { MentionOption } from "../agent/mentions";
import { loadSurfaces, type SurfaceOption } from "./surfaces";

export interface ComposerSuggestProps {
  /** Текст после `@`: что именно набирают. */
  query: string;
  /** Каталоги, уже привязанные к сессии. */
  folders: string[];
  onPick: (option: MentionOption) => void;
}

export function ComposerSuggest({ query, folders, onPick }: ComposerSuggestProps) {
  const { t } = useLocale();
  const [completion, setCompletion] = useState<FolderCompletion | null>(null);
  const [surfaces, setSurfaces] = useState<SurfaceOption[]>([]);

  const folderQuery = folderQueryOf(query);
  // `@env` открывает выбор среды исполнения: своя машина, серверная песочница
  // или цель из реестра.
  const envQuery = /^(env)/i.test(query.trim()) ? query.trim().replace(/^env:?/i, "") : null;

  useEffect(() => {
    if (envQuery === null) return;
    let cancelled = false;
    void loadSurfaces({
      local: t("composer.envLocal"),
      localHint: t("composer.envLocalHint"),
      sandbox: t("composer.envSandbox"),
      sandboxHint: t("composer.envSandboxHint"),
    }).then((list) => {
      if (!cancelled) setSurfaces(list);
    });
    return () => {
      cancelled = true;
    };
  }, [envQuery, t]);

  useEffect(() => {
    if (folderQuery === null) {
      setCompletion(null);
      return;
    }
    let cancelled = false;
    const timer = globalThis.setTimeout(() => {
      void completeFolder(folderQuery)
        .then((next) => {
          if (!cancelled) setCompletion(next);
        })
        .catch(() => {
          if (!cancelled) setCompletion(null);
        });
    }, 120);
    return () => {
      cancelled = true;
      globalThis.clearTimeout(timer);
    };
  }, [folderQuery]);

  // Каталоги сессии — первыми: человек чаще называет то, что уже выбрал.
  const sessionOptions: MentionOption[] = folders.map((path, index) => ({
    value: path,
    label: path,
    sub: t("composer.sessionFolder"),
    kind: "folder",
    insert: `@folder:${path} `,
    rank: index,
  }));

  const machineOptions =
    completion === null
      ? []
      : folderOptionsFromCompletion(completion, {
          choose: (display) => t("composer.chooseFolder", { name: display }),
          hint: t("composer.folderHint"),
        });

  const surfaceOptions: MentionOption[] =
    envQuery === null
      ? []
      : surfaces
          .filter((surface) =>
            envQuery === ""
              ? true
              : [surface.label, surface.value].some((field) => field.toLowerCase().includes(envQuery.toLowerCase())),
          )
          .map((surface) => ({
            value: surface.value,
            label: surface.label,
            sub: surface.sub,
            kind: "env",
            insert: `@env:${surface.value} `,
            rank: surface.kind === "local" ? 0 : surface.kind === "sandbox" ? 1 : 2,
          }));

  const options = (envQuery === null ? [...sessionOptions, ...machineOptions] : surfaceOptions).slice(0, 8);
  if (options.length === 0) return null;

  return (
    <ul className="composer-suggest" role="listbox" aria-label={t("composer.suggestLabel")}>
      {options.map((option) => (
        <li key={`${option.kind}:${option.value}`}>
          <button
            type="button"
            role="option"
            aria-selected={false}
            className={cx("composer-suggest__item", option.rank === 0 && "composer-suggest__item--first")}
            // Мышь не должна уводить фокус из поля ввода: человек продолжает
            // набирать сообщение.
            onMouseDown={(event) => event.preventDefault()}
            onClick={() => onPick(option)}
          >
            <span className="composer-suggest__label">{option.label}</span>
            {option.sub !== undefined && <span className="composer-suggest__sub muted">{option.sub}</span>}
          </button>
        </li>
      ))}
    </ul>
  );
}
