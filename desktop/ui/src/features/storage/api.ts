/**
 * Шлюз браузера хранилища к Rust Core (§11.3): ленивые выгрузки каталогов,
 * превью, скачивание и удаление — те же ядерные маршруты, что у веб-дебаггера.
 * Каждая команда — один invoke; окна (`open_storage_window`) и закрытие — тоже
 * отсюда, чтобы экраны не знали имён Tauri-команд.
 */

import { getDesktopClient } from "../../api/client";
import type { StorageRef } from "../../design/storageRef";

/** Запись каталога (§7.1): `{name, path, dir, bytes, mod_at?, entries?}`. */
export interface StorageFileEntry {
  name: string;
  path: string;
  dir: boolean;
  bytes: number;
  mod_at?: string;
  entries?: number;
}

/** Результат поиска по именам файлов. */
export interface StorageSearchHit {
  path: string;
  area: "workspace" | "cache";
  bytes: number;
  mod_at: string;
  dir: boolean;
}

export interface StorageSearchResponse {
  results: StorageSearchHit[];
  truncated: boolean;
  elapsed_ms: number;
}

/** Строка сводки хранилища: проект и размеры областей. */
export interface StorageProjectRow {
  project: string;
  workspace_bytes: number;
  workspace_files: number;
  cache_bytes: number;
}

export interface StorageOverview {
  projects: StorageProjectRow[];
}

/** Прочитанный файл: base64 + mime для превью или скачивания. */
export interface StorageFileContent {
  path: string;
  mime_type: string;
  size: number;
  base64: string;
}

export async function storageOverview(): Promise<StorageOverview> {
  return getDesktopClient().invoke<StorageOverview>("storage_overview");
}

export async function storageListDir(project: string, area: "workspace" | "cache", path: string): Promise<StorageFileEntry[]> {
  const value = await getDesktopClient().invoke<{ entries: StorageFileEntry[] }>("storage_list_dir", {
    // Все команды десктопа объявлены с rename_all = "snake_case": имена
    // аргументов из UI приходят в змеином регистре (см. attention/api.ts).
    project_id: project,
    area,
    path,
  });
  return value?.entries ?? [];
}

export async function storageSearch(
  project: string,
  query: string,
  area?: "workspace" | "cache",
  limit = 50,
): Promise<StorageSearchResponse> {
  return getDesktopClient().invoke<StorageSearchResponse>("storage_search", {
    project_id: project,
    query,
    area: area ?? null,
    limit,
  });
}

export async function storageReadFile(project: string, area: "workspace" | "cache", path: string): Promise<StorageFileContent> {
  return getDesktopClient().invoke<StorageFileContent>("storage_read_file", {
    project_id: project,
    area,
    path,
  });
}

/** Скачивает файл в «Загрузки»; возвращает путь сохранённого файла. */
export async function storageSaveFile(project: string, area: "workspace" | "cache", path: string): Promise<string> {
  return getDesktopClient().invoke<string>("storage_save_file", { project_id: project, area, path });
}

/** Скачивает папку (или область) архивом .tar.gz; возвращает путь архива. */
export async function storageDownloadArchive(project: string, area: "workspace" | "cache", path: string): Promise<string> {
  return getDesktopClient().invoke<string>("storage_download_archive", { project_id: project, area, path });
}

export async function storageDeleteFile(project: string, area: "workspace" | "cache", path: string): Promise<void> {
  await getDesktopClient().invoke("storage_delete_file", { project_id: project, area, path });
}

/**
 * Заливает файл в хранилище (§7.4): base64-тело уходит в ядро, которое само
 * создаёт недостающие родительские папки. Существующий файл без overwrite
 * даёт 409 — UI переспрашивает и повторяет с флагом.
 */
export async function storageUploadFile(
  project: string,
  area: "workspace" | "cache",
  path: string,
  base64Body: string,
  overwrite = false,
): Promise<{ path: string }> {
  return getDesktopClient().invoke<{ path: string }>("storage_upload_file", {
    project_id: project,
    area,
    path,
    base64_body: base64Body,
    overwrite,
  });
}

/**
 * Открывает браузер хранилища в отдельном окне на указанном месте. Ссылки
 * агента (`storage://…`) приходят сюда: пользователь видит папку/файл, о
 * которых идёт речь, не ища их в дереве. `fallbackProject` подставляется,
 * когда в ссылке нет проекта (двухсегментная форма `storage://workspace/…`)
 * — без него окно падало бы на первый проект сводки, неверно в мультипроекте.
 */
export async function openStorageWindow(ref?: Partial<StorageRef>, fallbackProject?: string): Promise<void> {
  try {
    await getDesktopClient().invoke("open_storage_window", {
      projectId: ref?.project ?? fallbackProject ?? null,
      area: ref?.area ?? null,
      path: ref?.path ?? null,
    });
  } catch (err) {
    // mock-режим без команды: ссылка не открывается, но и не ломает чат.
    console.warn("open_storage_window failed", err);
  }
}

/** Закрывает окно, из которого вызвано (label текущего окна). */
export async function closeCurrentWindow(label: string): Promise<void> {
  await getDesktopClient().invoke("close_window", { label });
}
