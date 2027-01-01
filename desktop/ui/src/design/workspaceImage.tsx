/**
 * Картинки из рабочего пространства в markdown-контенте (§6.2/§7.4).
 *
 * Агенты вставляют снимки как ![alt](/workspace/out/report.png) или
 * ![alt](/kernel-api/v1/workspace/projects/<id>/files?path=out%2Freport.png)
 * (вторая форма — файл-ссылка веба, links.ts FILES_URL_PREFIX). Веб грузит их
 * прямо: у браузера тот же origin, что у /kernel-api. Десктоп-WebView — нет:
 * у него свой origin, и относительный путь ведёт в пустоту («картинки не
 * загружаются»). Резолвер читает файл через ядро (storage_read_file —
 * авторизация внутри ядра) и отдаёт data-URL; кэш на модуле — повторный
 * рендер документа не перекачивает те же картинки, упавший запрос кэш не
 * отравляет (следующий рендер повторит попытку), как в веб-эталоне
 * imageResolution.ts.
 */

import { useEffect, useMemo, useState } from "react";

import { storageReadFile } from "../features/storage/api";

/** Файл-URL веба: /kernel-api/v1/workspace/projects/<id>/files?path=<относительный путь области>. */
const FILES_URL_RE = /^\/kernel-api\/v1\/workspace\/projects\/([^/?]+)\/files\?path=(.+)$/;

/** Внутри-приложной путь агента: /workspace/<путь> или /cache/<путь> (эталон — веб, imageResolution.ts). */
const IN_APP_STORAGE_PATH = /^\/(workspace|cache)\/(.+)$/;

export interface StorageImage {
  project: string;
  area: "workspace" | "cache";
  path: string;
}

/**
 * Разбор src картинки во внутреннее хранилище. Для сырого пути /workspace/…
 * нужен project (артефакт знает свой проект через задачу); файл-URL веба несёт
 * проект в самом адресе. Внешний src (http(s), data:) — null: рендерится как есть.
 */
export function parseStorageImage(src: string, project?: string): StorageImage | null {
  const files = FILES_URL_RE.exec(src);
  if (files !== null) {
    return {
      project: decodeURIComponent(files[1]!),
      area: "workspace",
      path: decodeURIComponent(files[2]!),
    };
  }
  const inApp = IN_APP_STORAGE_PATH.exec(src);
  if (inApp !== null && project !== undefined) {
    return { project, area: inApp[1] as "workspace" | "cache", path: inApp[2]! };
  }
  return null;
}

// data-URL по ключу «проект|область|путь».
const dataUrlCache = new Map<string, Promise<string>>();

function loadDataUrl(key: string, image: StorageImage): Promise<string> {
  let entry = dataUrlCache.get(key);
  if (entry === undefined) {
    entry = storageReadFile(image.project, image.area, image.path).then(
      (file) => `data:${file.mime_type};base64,${file.base64}`,
    );
    entry.catch(() => {
      dataUrlCache.delete(key);
    });
    dataUrlCache.set(key, entry);
  }
  return entry;
}

export interface WorkspaceImageProps {
  src?: string;
  alt?: string;
  /** Проект, чьё рабочее пространство обслуживает пути /workspace/… */
  project?: string;
}

/**
 * <img> с резолвом внутри-приложных путей хранилища. Внешний src проходит
 * насквозь; путь без известного проекта или нечитаемый файл остаётся как есть
 * — видимая честная ошибка вместо молчаливого исчезновения (правило веба).
 */
export function WorkspaceImage({ src, alt, project }: WorkspaceImageProps) {
  const image = useMemo(
    () => (src !== undefined && src !== "" ? parseStorageImage(src, project) : null),
    [src, project],
  );
  const [dataUrl, setDataUrl] = useState<string | null>(null);
  const [failed, setFailed] = useState(false);

  useEffect(() => {
    if (image === null) return;
    let cancelled = false;
    setDataUrl(null);
    setFailed(false);
    loadDataUrl(`${image.project}|${image.area}|${image.path}`, image)
      .then((url) => {
        if (!cancelled) setDataUrl(url);
      })
      .catch(() => {
        if (!cancelled) setFailed(true);
      });
    return () => {
      cancelled = true;
    };
  }, [image]);

  if (src === undefined || src === "") return null;
  if (image === null || failed) return <img src={src} alt={alt ?? ""} loading="lazy" />;
  if (dataUrl === null) return null;
  return <img src={dataUrl} alt={alt ?? ""} loading="lazy" />;
}
