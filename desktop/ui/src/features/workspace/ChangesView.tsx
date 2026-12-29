/**
 * Изменения кода в рабочем пространстве (§8.3 ТЗ next-ux-refactoring2).
 *
 * «Разработчик должен иметь возможность быстро увидеть: какие файлы изменены;
 * в какой рабочей копии; что изменилось… Diff должен быть доступен без
 * перехода в отдельный административный раздел».
 *
 * Каталоги сессии и git-копии — разные вещи, и путать их нельзя: каталог может
 * быть указан, но не быть git-репозиторием. Тогда честный ответ — «в этом
 * каталоге нечего показать», а не «укажите каталог», который человек уже указал.
 *
 * Git только читается: ни pull, ни fetch, ни checkout здесь нет (§11.7 ТЗ).
 */

import { useCallback, useEffect, useRef, useState } from "react";

import type { CheckoutDiff, CheckoutGitState, RepositoryCheckout } from "../../api/types";
import { Badge, Button, Icon, cx } from "../../design";
import { useLocale } from "../../i18n";
import { checkoutDiff, inspectCheckout } from "../environment/repos/api";
import { GitDiff } from "./GitDiff";
import { FolderPicker } from "./FolderPicker";
import { loadWorkspaceState, saveWorkspaceState } from "./model";
import type { FragmentRef } from "./fragments";

export interface ChangesViewProps {
  sessionId: string;
  /** Git-копии сессии — по ним читаются изменения. */
  checkouts: RepositoryCheckout[];
  /** Каталоги сессии, выбранные человеком: их может не быть вовсе. */
  folders: string[];
  /** Компактный вид: один файл и его diff. */
  compact?: boolean;
  onAttach: (path: string) => void;
  /**
   * Фрагмент кода, открытый из чата: вкладка сразу показывает этот файл и
   * прокручивает к названной строке, а не открывает всё подряд.
   */
  focusFragment?: FragmentRef;
  /**
   * Есть ли что показывать. Каталог может быть указан, но git в нём не быть —
   * тогда панель изменений показывает только извинение, и держать ради неё
   * узкий чат незачем. Родитель по этому сигналу отдаёт чату всю ширину.
   */
  onAvailabilityChange?: (available: boolean) => void;
}

export function ChangesView({ sessionId, checkouts, folders, compact = false, onAttach, onAvailabilityChange, focusFragment }: ChangesViewProps) {
  const { t } = useLocale();
  const [states, setStates] = useState<Record<string, CheckoutGitState>>({});
  const [selectedPath, setSelectedPath] = useState<string | undefined>(
    () => loadWorkspaceState(sessionId).checkoutPath,
  );
  const [selectedFile, setSelectedFile] = useState<string | undefined>(() => loadWorkspaceState(sessionId).file);
  const [diff, setDiff] = useState<CheckoutDiff | undefined>();
  const [diffLoading, setDiffLoading] = useState(false);
  const [error, setError] = useState<string | undefined>();
  const [picking, setPicking] = useState(false);

  // Что можно смотреть: git-копии сессии и её каталоги. Каталог без git — не
  // ошибка, просто изменений в нём не будет.
  const paths = [
    ...checkouts.map((checkout) => ({ path: checkout.path, git: true })),
    ...folders.filter((folder) => !checkouts.some((checkout) => checkout.path === folder)).map((path) => ({ path, git: false })),
  ];

  useEffect(() => {
    if (selectedPath === undefined && paths[0] !== undefined) setSelectedPath(paths[0].path);
  }, [paths, selectedPath]);

  // Состояние читается один раз на открытие вкладки, ничего не меняя на диске.
  useEffect(() => {
    let cancelled = false;
    void Promise.all(
      paths.map((entry) =>
        inspectCheckout(entry.path)
          .then((state) => [entry.path, state] as const)
          .catch(() => undefined),
      ),
    ).then((entries) => {
      if (cancelled) return;
      const next: Record<string, CheckoutGitState> = {};
      for (const entry of entries) if (entry !== undefined) next[entry[0]] = entry[1];
      setStates(next);
    });
    return () => {
      cancelled = true;
    };
  }, [paths.map((entry) => entry.path).join("|")]);

  const current = selectedPath === undefined ? undefined : states[selectedPath];
  const files = current === undefined ? [] : [...current.unstaged, ...current.staged, ...current.untracked];
  const activeFile = selectedFile ?? files[0];

  // Есть ли в панели настоящий смысл: git в каталоге есть и что-то можно
  // показать. Пока не выяснили — считаем, что нет: пустая панель, отнимающая
  // у чата половину экрана, хуже, чем чат на всю ширину.
  const available = current !== undefined && current.error === undefined && current.error !== "";
  const availabilityRef = useRef(false);
  useEffect(() => {
    if (availabilityRef.current === available) return;
    availabilityRef.current = available;
    onAvailabilityChange?.(available);
  }, [available, onAvailabilityChange]);

  const showDiff = useCallback(
    async (path: string, file?: string) => {
      setDiffLoading(true);
      setSelectedFile(file);
      saveWorkspaceState(sessionId, { checkoutPath: path, file });
      try {
        setDiff(await checkoutDiff(path, { file, staged: false }));
        setError(undefined);
      } catch (err) {
        setError(err instanceof Error ? err.message : String(err));
      } finally {
        setDiffLoading(false);
      }
    },
    [sessionId],
  );

  // Фрагмент, открытый из чата, ведёт прямо к своему файлу: человек кликнул
  // по «auth/session.ts:42» в ответе агента и должен увидеть именно этот файл,
  // а не список изменений с начала.
  useEffect(() => {
    if (focusFragment === undefined) return;
    const wanted = focusFragment.path;
    if (wanted === "") return;
    setSelectedFile(wanted);
    saveWorkspaceState(sessionId, { file: wanted });
    // Если такого файла в текущем каталоге нет, он мог быть изменён в другой
    // рабочей копии сессии — откроем её.
    const owner = paths.find((entry) => files.includes(wanted) && entry.path === selectedPath);
    if (owner === undefined) {
      const withFile = paths.find((entry) => entry.path === wanted || wanted.startsWith(`${entry.path}/`));
      if (withFile !== undefined && withFile.path !== selectedPath) setSelectedPath(withFile.path);
    }
    // Прокрутка к строке — после того как diff отрисуется.
    if (focusFragment.line !== undefined) {
      const line = focusFragment.line;
      window.setTimeout(() => {
        const node = document.querySelector(`[data-line="${line}"]`);
        node?.scrollIntoView({ block: "center" });
      }, 60);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [focusFragment?.path, focusFragment?.line]);

  useEffect(() => {
    if (selectedPath === undefined) return;
    void showDiff(selectedPath, selectedFile ?? files[0]);
    // Перечитываем при смене каталога; выбранный файл подхватывается выше.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [selectedPath]);

  // Каталогов нет вовсе — вот тогда предложить выбрать, а не требовать.
  if (paths.length === 0) {
    return (
      <section className={cx("changes", compact && "changes--compact", "changes--empty")}>
        {picking ? (
          <FolderPicker
            autoFocus
            onPick={(chosen) => {
              setPicking(false);
              onAttach(chosen);
            }}
            onCancel={() => setPicking(false)}
          />
        ) : (
          <div className="changes__empty">
            <p className="changes__empty-title">{t("changes.noFolder")}</p>
            <p className="muted">{t("changes.noFolderHint")}</p>
            <Button variant="secondary" size="sm" onClick={() => setPicking(true)}>
              {t("changes.attach")}
            </Button>
          </div>
        )}
      </section>
    );
  }

  return (
    <section className={cx("changes", compact && "changes--compact")}>
      {!compact && paths.length > 1 && (
        <div className="changes__repos">
          {paths.map((entry) => {
            const state = states[entry.path];
            return (
              <button
                key={entry.path}
                type="button"
                className={cx("changes__repo", entry.path === selectedPath && "changes__repo--active")}
                onClick={() => setSelectedPath(entry.path)}
              >
                <span className="changes__repo-name">{entry.path.split("/").pop()}</span>
                <span className="changes__repo-meta muted">
                  {state?.branch ?? "—"}
                  {state !== undefined && !state.clean && ` · ±${state.changed_count}`}
                </span>
              </button>
            );
          })}
        </div>
      )}

      {current !== undefined && (
        <header className="changes__head">
          <div className="changes__file">
            <Icon name="file" size={15} />
            <strong>{activeFile ?? t("changes.allFiles")}</strong>
            {activeFile !== undefined && files.length > 1 && (
              <span className="muted">{fileLabel(files.length)}</span>
            )}
            {/* Каталог указан, но git в нём нет — так и говорим, а не просим
                указать каталог, который человек уже указал. */}
            {current.error !== undefined && current.error !== "" && (
              <span className="muted">{t("changes.notGitFolder")}</span>
            )}
            {current.conflicted.length > 0 && (
              <Badge tone="danger">{t("changes.conflicts", { count: current.conflicted.length })}</Badge>
            )}
          </div>
          <div className="changes__head-actions">
            {current.branch !== undefined && <Badge tone="neutral">{current.branch}</Badge>}
            <Button variant="secondary" size="sm" onClick={() => openInIde(activeFile ?? current.path)}>
              {t("changes.openInIde")}
            </Button>
          </div>
        </header>
      )}

      {files.length > 0 && (
        <ul className="changes__files">
          {files.map((file) => (
            <li key={file}>
              <button
                type="button"
                className={cx("changes__file-item", file === selectedFile && "changes__file-item--active")}
                onClick={() => selectedPath !== undefined && void showDiff(selectedPath, file)}
              >
                <span className="changes__file-name">{file}</span>
                <span className="muted">
                  {current?.conflicted.includes(file) === true ? t("changes.fileConflict") : ""}
                </span>
              </button>
            </li>
          ))}
        </ul>
      )}

      {error !== undefined && <div className="error-banner">{error}</div>}

      <div className="changes__diff">
        {diffLoading && <p className="muted">{t("changes.diffLoading")}</p>}
        {!diffLoading && (diff === undefined || diff.files.length === 0) && (
          <p className="muted changes__clean">
            {current?.error !== undefined && current.error !== "" ? t("changes.notGitHint") : t("changes.clean")}
          </p>
        )}
        {!diffLoading && diff !== undefined && diff.files.length > 0 && <GitDiff diff={diff.diff} />}
      </div>
    </section>
  );
}

/** Открыть файл в IDE разработчика (§9.2 «интеграция с рабочими инструментами»). */
function openInIde(path: string): void {
  void import("../environment/env").then((module) => module.openInIde(path)).catch(() => undefined);
}

/** «3 файла изменено» вместо сухого числа в заголовке изменений. */
function fileLabel(count: number): string {
  const mod10 = count % 10;
  const mod100 = count % 100;
  if (mod10 === 1 && mod100 !== 11) return `${count} файл изменён`;
  if (mod10 >= 2 && mod10 <= 4 && (mod100 < 12 || mod100 > 14)) return `${count} файла изменено`;
  return `${count} файлов изменено`;
}
