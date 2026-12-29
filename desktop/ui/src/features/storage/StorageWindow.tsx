/**
 * Браузер хранилища песочниц в отдельном окне (§7 sandbox-storage).
 *
 * Сюда ведут ссылки агента (`storage://…`) из чата: человек видит файл или
 * папку, о которых идёт речь, — без поиска по дереву и без дебаггера. Окно
 * живёт вне главного рабочего места: навигации нет, есть место (проект,
 * область, папка) и действия над ним — превью, скачать, папку архивом,
 * удалить. Повторное открытие ссылки переносит это же окно на новое место
 * (событие `desktop://window-route` из Rust).
 */

import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import { Button, EmptyState, Icon, Input, Markdown, Select, cx } from "../../design";
import type { StorageRef } from "../../design/storageRef";
import { useLocale } from "../../i18n";
import {
  closeCurrentWindow,
  storageDeleteFile,
  storageDownloadArchive,
  storageListDir,
  storageOverview,
  storageReadFile,
  storageSaveFile,
  storageSearch,
  storageUploadFile,
  type StorageFileContent,
  type StorageFileEntry,
  type StorageOverview,
  type StorageSearchResponse,
} from "./api";
import "./storage.css";

export interface StorageWindowProps {
  initial?: Partial<StorageRef>;
}

type Area = "workspace" | "cache";

interface Preview {
  path: string;
  mime: string;
  /** data:image/…;base64,… для картинок. */
  dataUrl?: string;
  /** Текстовое содержимое (усечённое) для текстовых файлов. */
  text?: string;
  truncated?: boolean;
}

/** Человекочитаемый размер (локаль — словарная, единицы краткие). */
export function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  const units = ["KB", "MB", "GB", "TB"];
  let value = bytes;
  // Счётчик делений: после первого деления значение — в КБ, то есть units[0].
  // Старт с нуля давал «единицу больше»: КБ показывался как МБ, МБ как ГБ.
  let unit = -1;
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024;
    unit += 1;
  }
  return `${value >= 100 ? Math.round(value) : value.toFixed(1)} ${units[unit]}`;
}

const TEXT_LIMIT = 120_000;

/// Зеркало MAX_FILE_BYTES ядра/десктопа: гигантский выбор отсекаем до чтения
/// файла в память — base64 строка в JS втрое больше самого файла.
const MAX_UPLOAD_BYTES = 64 << 20;

export function StorageWindow({ initial }: StorageWindowProps) {
  const { t } = useLocale();
  const [overview, setOverview] = useState<StorageOverview | null>(null);
  const [project, setProject] = useState<string>(initial?.project ?? "");
  const [area, setArea] = useState<Area>(initial?.area ?? "workspace");
  const [path, setPath] = useState<string>(initial?.path ?? "");
  const [entries, setEntries] = useState<StorageFileEntry[] | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | undefined>();
  const [notice, setNotice] = useState<string | undefined>();
  const [query, setQuery] = useState("");
  const [search, setSearch] = useState<StorageSearchResponse | null>(null);
  const [preview, setPreview] = useState<Preview | null>(null);
  const uploadInputRef = useRef<HTMLInputElement | null>(null);

  // Открытие ссылки, когда окно уже висит: Rust переоткрывает его событием,
  // а не вторым окном — два браузера хранилища только путают.
  useEffect(() => {
    const internals = (globalThis as { __TAURI_INTERNALS__?: unknown }).__TAURI_INTERNALS__;
    if (internals === undefined) return;
    let unlisten: (() => void) | null = null;
    let cancelled = false;
    void import("@tauri-apps/api/event")
      .then(({ listen }) =>
        listen<{ project?: string | null; area?: string | null; path?: string | null }>(
          "desktop://window-route",
          (event) => {
            const place = event.payload;
            if (place.project) setProject(place.project);
            setArea(place.area === "cache" ? "cache" : "workspace");
            setPath(place.path ?? "");
            setSearch(null);
            setQuery("");
            setPreview(null);
          },
        ),
      )
      .then((stop) => {
        if (cancelled) stop();
        else unlisten = stop;
      })
      .catch(() => undefined);
    return () => {
      cancelled = true;
      unlisten?.();
    };
  }, []);

  // Проекты — из сводки хранилища (те же строки, что у веб-дебаггера).
  useEffect(() => {
    let cancelled = false;
    storageOverview()
      .then((snapshot) => {
        if (cancelled) return;
        setOverview(snapshot);
        setProject((current) => current || snapshot.projects[0]?.project || "");
      })
      .catch((err: unknown) => {
        if (!cancelled) setError(err instanceof Error ? err.message : String(err));
      });
    return () => {
      cancelled = true;
    };
  }, []);

  const loadDir = useCallback(
    async (dir: string) => {
      if (project === "") return;
      setLoading(true);
      setError(undefined);
      try {
        const list = await storageListDir(project, area, dir);
        setEntries(sortEntries(list));
      } catch (err) {
        setError(err instanceof Error ? err.message : String(err));
        setEntries([]);
      } finally {
        setLoading(false);
      }
    },
    [project, area],
  );

  useEffect(() => {
    void loadDir(path);
  }, [loadDir, path]);

  const openEntry = (entry: StorageFileEntry): void => {
    if (entry.dir) {
      setSearch(null);
      setQuery("");
      setPreview(null);
      setPath(entry.path);
      return;
    }
    void openPreview(entry);
  };

  const openPreview = async (entry: StorageFileEntry): Promise<void> => {
    setPreview(null);
    try {
      const file: StorageFileContent = await storageReadFile(project, area, entry.path);
      if (file.mime_type.startsWith("image/")) {
        setPreview({ path: entry.path, mime: file.mime_type, dataUrl: `data:${file.mime_type};base64,${file.base64}` });
        return;
      }
      const text = base64ToUtf8(file.base64);
      setPreview({
        path: entry.path,
        mime: file.mime_type,
        text: text.length > TEXT_LIMIT ? text.slice(0, TEXT_LIMIT) : text,
        truncated: text.length > TEXT_LIMIT,
      });
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  };

  const save = async (entry: StorageFileEntry): Promise<void> => {
    try {
      const saved = await storageSaveFile(project, area, entry.path);
      setNotice(t("storage.savedTo", { path: saved }));
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  };

  const archive = async (dir: string): Promise<void> => {
    try {
      const saved = await storageDownloadArchive(project, area, dir);
      setNotice(t("storage.savedTo", { path: saved }));
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  };

  const remove = async (entry: StorageFileEntry): Promise<void> => {
    if (!globalThis.confirm?.(t("storage.deleteConfirm", { name: entry.name }))) return;
    try {
      await storageDeleteFile(project, area, entry.path);
      setPreview((current) => (current?.path === entry.path ? null : current));
      setNotice(t("storage.deleted", { path: entry.path }));
      void loadDir(path);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  };

  const upload = async (file: File): Promise<void> => {
    if (project === "") return;
    if (file.size > MAX_UPLOAD_BYTES) {
      setError(t("storage.uploadTooLarge", { limit: formatBytes(MAX_UPLOAD_BYTES) }));
      return;
    }
    const target = path === "" ? file.name : `${path}/${file.name}`;
    let body: string;
    try {
      body = await readAsBase64(file);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
      return;
    }
    try {
      await storageUploadFile(project, area, target, body, false);
      setNotice(t("storage.uploaded", { path: target }));
      void loadDir(path);
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err);
      // 409 — файл уже есть: переспрашиваем и повторяем с перезаписью;
      // прочие ошибки просто показываем.
      if (!message.includes("409")) {
        setError(message);
        return;
      }
      if (!globalThis.confirm?.(t("storage.uploadConflict", { name: file.name }))) return;
      try {
        await storageUploadFile(project, area, target, body, true);
        setNotice(t("storage.uploaded", { path: target }));
        void loadDir(path);
      } catch (retryErr) {
        setError(retryErr instanceof Error ? retryErr.message : String(retryErr));
      }
    }
  };

  const runSearch = async (): Promise<void> => {
    if (query.trim() === "" || project === "") return;
    setLoading(true);
    setError(undefined);
    try {
      const found = await storageSearch(project, query.trim(), undefined);
      setSearch(found);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
    }
  };

  const crumbs = useMemo(() => breadcrumb(path), [path]);
  const projects = overview?.projects ?? [];

  return (
    <div className="storage">
      <header className="storage__head">
        <div>
          <h1>{t("storage.title")}</h1>
          <p className="muted">{t("storage.subtitle")}</p>
        </div>
        <div className="storage__controls">
          {projects.length > 0 ? (
            <Select
              label={t("storage.project")}
              value={project}
              onValueChange={(value) => {
                setProject(value);
                setPath("");
                setSearch(null);
                setPreview(null);
              }}
              options={projects.map((row) => ({ value: row.project, label: row.project }))}
            />
          ) : (
            <span className="muted">{project}</span>
          )}
          <div className="storage__areas" role="tablist" aria-label={t("storage.title")}>
            {(["workspace", "cache"] as Area[]).map((one) => (
              <button
                key={one}
                type="button"
                role="tab"
                aria-selected={area === one}
                className={cx("storage__area", area === one && "storage__area--active")}
                onClick={() => {
                  setArea(one);
                  setPath("");
                  setSearch(null);
                  setPreview(null);
                }}
              >
                {t(`storage.area.${one}` as never)}
              </button>
            ))}
          </div>
          <form
            className="storage__search"
            onSubmit={(event) => {
              event.preventDefault();
              void runSearch();
            }}
          >
            <Input
              aria-label={t("storage.search")}
              placeholder={t("storage.search")}
              value={query}
              onValueChange={setQuery}
            />
            <Button type="submit" size="sm" variant="secondary">
              {t("storage.searchAction")}
            </Button>
          </form>
          <Button
            size="sm"
            variant="ghost"
            aria-label={t("storage.refresh")}
            onClick={() => {
              setSearch(null);
              void loadDir(path);
            }}
          >
            <Icon name="sparkle" size={13} />
          </Button>
          <Button size="sm" variant="ghost" onClick={() => void closeCurrentWindow("storage")}>
            {t("storage.close")}
          </Button>
        </div>
      </header>

      <nav className="storage__crumbs" aria-label={area}>
        <button
          type="button"
          className="storage__crumb"
          onClick={() => {
            setSearch(null);
            setPath("");
          }}
        >
          {t(`storage.area.${area}` as never)}
        </button>
        {crumbs.map((crumb) => (
          <span key={crumb.path} className="storage__crumb-step">
            /
            <button
              type="button"
              className="storage__crumb"
              onClick={() => {
                setSearch(null);
                setPath(crumb.path);
              }}
            >
              {crumb.name}
            </button>
          </span>
        ))}
        {path !== "" && (
          <Button size="sm" variant="secondary" onClick={() => void archive(path)}>
            {t("storage.downloadArchive")}
          </Button>
        )}
        <input
          ref={uploadInputRef}
          type="file"
          hidden
          aria-hidden="true"
          tabIndex={-1}
          onChange={(event) => {
            const file = event.target.files?.[0];
            // Сброс значения: повторный выбор того же файла тоже даёт change.
            event.target.value = "";
            if (file !== undefined) void upload(file);
          }}
        />
        <Button size="sm" variant="secondary" onClick={() => uploadInputRef.current?.click()}>
          {t("storage.upload")}
        </Button>
      </nav>

      {notice !== undefined && <p className="storage__notice" role="status">{notice}</p>}
      {error !== undefined && <div className="error-banner" role="alert">{error}</div>}
      {search !== null && (
        <p className="muted storage__search-line">
          {search.results.length === 0
            ? "—"
            : search.truncated
              ? t("storage.searchTruncated", { count: search.results.length })
              : t("storage.searchResults", { count: search.results.length })}
        </p>
      )}

      <div className="storage__body">
        <div className="storage__list" role="list">
          {loading && entries === null ? (
            <p className="muted">…</p>
          ) : search !== null ? (
            search.results.map((hit) => (
              <button
                key={`${hit.area}/${hit.path}`}
                type="button"
                role="listitem"
                className="storage__row"
                onClick={() => {
                  // Хит ищется по всему проекту: сначала переходим в его
                  // область и папку, затем открываем файл.
                  setSearch(null);
                  setArea(hit.area);
                  const parent = hit.path.includes("/") ? hit.path.slice(0, hit.path.lastIndexOf("/")) : "";
                  setPath(hit.dir ? hit.path : parent);
                  if (!hit.dir) void openPreview({ ...hit, name: hit.path.split("/").pop() ?? hit.path });
                }}
              >
                <Icon name="file" size={14} />
                <span className="storage__row-name">{hit.path}</span>
                <span className="muted">{formatBytes(hit.bytes)}</span>
              </button>
            ))
          ) : (entries ?? []).length === 0 ? (
            <EmptyState title={t("storage.empty")} />
          ) : (
            (entries ?? []).map((entry) => (
              <div key={entry.path} role="listitem" className="storage__row-wrap">
                <button type="button" className="storage__row" onClick={() => openEntry(entry)}>
                  <Icon name={entry.dir ? "monitor" : "file"} size={14} />
                  <span className="storage__row-name">{entry.name}</span>
                  <span className="muted">
                    {entry.dir ? (entry.entries !== undefined ? `${entry.entries}` : "") : formatBytes(entry.bytes)}
                  </span>
                </button>
                <div className="storage__row-actions">
                  {entry.dir ? (
                    <Button size="sm" variant="ghost" aria-label={t("storage.downloadArchive")} onClick={() => void archive(entry.path)}>
                      <Icon name="send" size={13} />
                    </Button>
                  ) : (
                    <Button size="sm" variant="ghost" aria-label={t("storage.download")} onClick={() => void save(entry)}>
                      <Icon name="check" size={13} />
                    </Button>
                  )}
                  <Button size="sm" variant="ghost" aria-label={t("storage.delete")} onClick={() => void remove(entry)}>
                    <Icon name="trash" size={13} />
                  </Button>
                </div>
              </div>
            ))
          )}
        </div>

        <aside className="storage__preview">
          {preview === null ? null : preview.dataUrl !== undefined ? (
            <img className="storage__preview-image" src={preview.dataUrl} alt={preview.path} />
          ) : preview.text !== undefined ? (
            <div className="storage__preview-text">
              {preview.path.endsWith(".md") ? (
                <Markdown content={preview.text} />
              ) : (
                <pre>{preview.text}</pre>
              )}
              {preview.truncated === true && <p className="muted">{t("storage.previewTruncated")}</p>}
            </div>
          ) : (
            <EmptyState title={t("storage.noPreview")} />
          )}
        </aside>
      </div>
    </div>
  );
}

function sortEntries(entries: StorageFileEntry[]): StorageFileEntry[] {
  return [...entries].sort((a, b) => Number(b.dir) - Number(a.dir) || a.name.localeCompare(b.name));
}

function breadcrumb(path: string): Array<{ name: string; path: string }> {
  const parts = path.split("/").filter((part) => part !== "");
  return parts.map((name, index) => ({ name, path: parts.slice(0, index + 1).join("/") }));
}

function base64ToUtf8(base64: string): string {
  try {
    const binary = atob(base64);
    const bytes = Uint8Array.from(binary, (char) => char.charCodeAt(0));
    return new TextDecoder().decode(bytes);
  } catch {
    return "";
  }
}

/** Читает файл как чистый base64 (без data:-префикса readAsDataURL). */
function readAsBase64(file: File): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => {
      const result = String(reader.result ?? "");
      const comma = result.indexOf(",");
      resolve(comma === -1 ? result : result.slice(comma + 1));
    };
    reader.onerror = () => reject(reader.error ?? new Error("file read failed"));
    reader.readAsDataURL(file);
  });
}

