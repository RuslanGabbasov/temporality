/**
 * Изменения кода в рабочем пространстве (§8.3 ТЗ next-ux-refactoring2).
 *
 * «Разработчик должен иметь возможность быстро увидеть: какие файлы изменены;
 * кем они изменены; в какой рабочей копии; что изменилось; какие изменения
 * принадлежат агентам; какие изменения сделаны человеком; есть ли конфликты.
 * Diff должен быть доступен без перехода в отдельный административный раздел».
 *
 * Git только читается: ни pull, ни fetch, ни checkout здесь нет (§11.7 ТЗ).
 */

import { useCallback, useEffect, useState } from "react";

import type { CheckoutDiff, CheckoutGitState, RepositoryCheckout } from "../../api/types";
import { Badge, Button, cx } from "../../design";
import { useLocale } from "../../i18n";
import { checkoutDiff, inspectCheckout } from "../environment/repos/api";
import { GitDiff } from "./GitDiff";
import { FolderPicker } from "./FolderPicker";
import { loadWorkspaceState, saveWorkspaceState } from "./model";

export interface ChangesViewProps {
  sessionId: string;
  checkouts: RepositoryCheckout[];
  /** Компактный вид для вкладки «Диалог»: один файл и его diff. */
  compact?: boolean;
  onAttach: (path: string) => void;
}

export function ChangesView({ sessionId, checkouts, compact = false, onAttach }: ChangesViewProps) {
  const { t } = useLocale();
  const [states, setStates] = useState<Record<string, CheckoutGitState>>({});
  const [selectedPath, setSelectedPath] = useState<string | undefined>(
    () => loadWorkspaceState(sessionId).checkoutPath ?? checkouts[0]?.path,
  );
  const [selectedFile, setSelectedFile] = useState<string | undefined>(
    () => loadWorkspaceState(sessionId).file,
  );
  const [diff, setDiff] = useState<CheckoutDiff | undefined>();
  const [diffLoading, setDiffLoading] = useState(false);
  const [error, setError] = useState<string | undefined>();
  const [picking, setPicking] = useState(false);

  useEffect(() => {
    if (selectedPath === undefined && checkouts[0] !== undefined) setSelectedPath(checkouts[0].path);
  }, [checkouts, selectedPath]);

  // Состояние копий читается при открытии вкладки, ничего не меняя на диске.
  useEffect(() => {
    let cancelled = false;
    void Promise.all(
      checkouts.map((checkout) =>
        inspectCheckout(checkout.path)
          .then((state) => [checkout.path, state] as const)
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
  }, [checkouts]);

  const current = selectedPath === undefined ? undefined : states[selectedPath];
  const files = current === undefined ? [] : [...current.unstaged, ...current.staged, ...current.untracked];
  // Показываем выбранный файл, а если человек ещё не выбирал — первый
  // изменённый: пустой заголовок «Все изменения» ничего не сообщает.
  const activeFile = selectedFile ?? files[0];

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

  useEffect(() => {
    if (selectedPath === undefined) return;
    void showDiff(selectedPath, selectedFile ?? files[0]);
    // Перечитываем при смене копии; выбранный файл подхватывается выше.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [selectedPath]);

  // Каталог не выбран: пустой блок на пол-экрана — это не рабочее место, а
  // заглушка. В компактном виде (вкладка «Диалог») показываем одну строку с
  // действием, а не пустую панель.
  if (checkouts.length === 0) {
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
      {!compact && (
        <div className="changes__repos">
          {checkouts.map((checkout) => {
            const state = states[checkout.path];
            return (
              <button
                key={checkout.path}
                type="button"
                className={cx("changes__repo", checkout.path === selectedPath && "changes__repo--active")}
                onClick={() => setSelectedPath(checkout.path)}
              >
                <span className="changes__repo-name">{checkout.path.split("/").pop()}</span>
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
            <span aria-hidden="true">📄</span>
            <strong>{activeFile ?? t("changes.allFiles")}</strong>
            {activeFile !== undefined && files.length > 1 && (
              <span className="muted">{fileLabel(files.length)}</span>
            )}
            {current.conflicted.length > 0 && (
              <Badge tone="danger">{t("changes.conflicts", { count: current.conflicted.length })}</Badge>
            )}
          </div>
          <div className="changes__head-actions">
            {current.branch !== undefined && <Badge tone="neutral">{current.branch}</Badge>}
            <Button variant="secondary" size="sm" onClick={() => openInIde(selectedFile ?? current.path)}>
              {t("changes.openInIde")}
            </Button>
          </div>
        </header>
      )}

      {!compact && files.length > 0 && (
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
          <p className="muted changes__clean">{t("changes.clean")}</p>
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
