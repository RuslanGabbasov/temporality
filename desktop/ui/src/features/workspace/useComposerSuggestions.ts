/**
 * Варианты подсказки в композере (§9.1, §20): каталоги сессии, дополнение
 * путей с машины и среды исполнения.
 *
 * Раньше список жил целиком внутри ComposerSuggest, а поле ввода — в
 * AgentChat, и клавиши до списка не доходили: стрелками нельзя было выбрать,
 * а Enter отправлял сообщение вместо вставки подсказки. Теперь варианты
 * собираются здесь, ими владеет композер — и список, и клавиатура видят одно
 * и то же.
 */

import { useEffect, useMemo, useState } from "react";

import { useLocale } from "../../i18n";
import type { FolderCompletion } from "../../api/types";
import { completeFolder } from "../agent/folderComplete";
import { folderOptionsFromCompletion, folderQueryOf } from "../agent/folderSuggest";
import type { MentionOption } from "../agent/mentions";
import { loadSurfaces, type SurfaceOption } from "./surfaces";

/** Больше восьми вариантов в узком списке не читается. */
const MAX_OPTIONS = 8;

/**
 * Варианты для набранного после `@` текста. Пустой массив — подсказывать
 * нечего, и клавиши остаются у поля ввода.
 */
export function useComposerSuggestions(query: string | null, folders: string[]): MentionOption[] {
  const { t } = useLocale();
  const [completion, setCompletion] = useState<FolderCompletion | null>(null);
  const [surfaces, setSurfaces] = useState<SurfaceOption[]>([]);

  const folderQuery = query === null ? null : folderQueryOf(query);
  // `@env` открывает выбор среды исполнения: своя машина, серверная песочница
  // или цель из реестра.
  const envQuery = query !== null && /^(env)/i.test(query.trim()) ? query.trim().replace(/^env:?/i, "") : null;

  useEffect(() => {
    if (envQuery === null) {
      setSurfaces([]);
      return;
    }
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

  return useMemo(() => {
    if (query === null) return [];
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

    return (envQuery === null ? [...sessionOptions, ...machineOptions] : surfaceOptions).slice(0, MAX_OPTIONS);
  }, [query, folders, completion, surfaces, envQuery, t]);
}
