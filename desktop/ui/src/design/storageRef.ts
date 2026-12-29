/**
 * Схема ссылок на файлы серверного хранилища песочниц (§7 sandbox-storage):
 * `[отчёт](storage://omni/workspace/reports/report.md)`. Агент так показывает
 * человеку файл или папку из песочницы; клик открывает браузер хранилища на
 * этом месте — посмотреть, скачать, скачать папку архивом.
 *
 * Разбор живёт рядом с разбором `fragment:` и `artifact:` (design), потому что
 * Markdown-рендерер применяет его так же: react-markdown вырезает неизвестные
 * ему схемы ссылок, и `storage:` надо вернуть до отрисовки.
 */

export interface StorageRef {
  /** Проект песочницы; undefined — ссылка без проекта (проект выберут в окне). */
  project?: string;
  /** Область хранилища. */
  area: "workspace" | "cache";
  /** Путь внутри области; пустой — корень области (папка). */
  path: string;
}

// storage://<проект>/<область>/<путь…>; проект может отсутствовать —
// storage://workspace/reports или storage:///workspace/reports (пустой
// сегмент) — тогда он выбирается в окне хранилища.
const STORAGE_HREF_RE = /^storage:\/\/(?:([^/?#]*)\/)?(workspace|cache)(?:\/(.*))?$/;

/** Разбирает ссылку на файл/папку хранилища; null — не storage-ссылка. */
export function parseStorageRef(href: string | undefined): StorageRef | null {
  if (!href) return null;
  const match = href.match(STORAGE_HREF_RE);
  if (match === null) return null;
  const project = match[1] !== undefined && match[1] !== "" ? decodeURIComponent(match[1]) : undefined;
  const path = match[3] !== undefined ? decodeURIComponent(match[3]) : "";
  return { project, area: match[2] as StorageRef["area"], path };
}

/** Собирает storage-ссылку из частей (агентский формат, для тестов и подсказок). */
export function formatStorageRef(ref: StorageRef): string {
  const head = ref.project !== undefined ? `${encodeURIComponent(ref.project)}/` : "";
  const tail = ref.path !== "" ? `/${encodeURIComponent(ref.path)}` : "";
  return `storage://${head}${ref.area}${tail}`;
}
