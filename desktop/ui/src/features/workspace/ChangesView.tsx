/**
 * Изменения рабочей сессии (docs/worksessions.md §4.3, §5, §6).
 *
 * «Главное место разработки — просмотр изменений и управление результатами.
 * Пользователь должен иметь возможность: выбрать логический поток изменений;
 * увидеть изменённые файлы; посмотреть diff; понять происхождение изменения;
 * перейти к соответствующему агенту или диалогу.»
 *
 * Поэтому это не список файлов рядом с diff, как было раньше, а общая картина:
 * слева логические потоки изменений — свои и каждого агента, — справа файлы
 * выбранного потока и его diff. Так человек видит, кто что изменил, и не
 * ищет результаты по отдельным чатам.
 */

import { useCallback, useEffect, useMemo, useState } from "react";

import type {
  AgentRun,
  CheckoutDiff,
  CheckoutGitState,
  RepositoryCheckout,
  SessionGitActivity,
} from "../../api/types";
import { Badge, Button, Icon, cx } from "../../design";
import { useLocale } from "../../i18n";
import { checkoutDiff, inspectCheckout } from "../environment/repos/api";
import { sessionGitActivity } from "../session/api";
import { GitDiff } from "./GitDiff";
import { FolderPicker } from "./FolderPicker";
import {
  buildChangePicture,
  totalFiles,
  type ChangeStreamState,
} from "./changesModel";
import type { FragmentRef } from "./fragments";

export interface ChangesViewProps {
  sessionId: string;
  /** Git-копии сессии — по ним читаются изменения. */
  checkouts: RepositoryCheckout[];
  /** Каталоги сессии, выбранные человеком: их может не быть вовсе. */
  folders: string[];
  /** Запуски агентов сессии: по ним называются потоки и находится их агент. */
  runs?: AgentRun[];
  onAttach: (path: string) => void;
  /** Фрагмент, открытый из чата: показать этот файл и дойти до строки. */
  focusFragment?: FragmentRef;
}

export function ChangesView({ sessionId, checkouts, folders, runs = [], onAttach, focusFragment }: ChangesViewProps) {
  const { t } = useLocale();
  const [states, setStates] = useState<Record<string, CheckoutGitState>>({});
  const [activity, setActivity] = useState<SessionGitActivity | undefined>();
  const [selectedPath, setSelectedPath] = useState<string | undefined>(() => loadState(sessionId).checkoutPath);
  const [selectedStream, setSelectedStream] = useState<string>("user");
  const [selectedFile, setSelectedFile] = useState<string | undefined>(() => loadState(sessionId).file);
  const [diff, setDiff] = useState<CheckoutDiff | undefined>();
  const [diffLoading, setDiffLoading] = useState(false);
  const [error, setError] = useState<string | undefined>();
  const [picking, setPicking] = useState(false);

  // Что можно смотреть: git-копии сессии и её каталоги. Каталог без git — не
  // ошибка, просто изменений в нём не будет.
  const paths = useMemo(
    () => [
      ...checkouts.map((checkout) => ({ path: checkout.path, git: true })),
      ...folders.filter((folder) => !checkouts.some((checkout) => checkout.path === folder)).map((path) => ({ path, git: false })),
    ],
    [checkouts, folders],
  );

  useEffect(() => {
    if (selectedPath === undefined && paths[0] !== undefined) setSelectedPath(paths[0].path);
  }, [paths, selectedPath]);

  // Состояние git и операции агентов читаются один раз на открытие вкладки.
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
    void sessionGitActivity(sessionId)
      .then((value) => {
        if (!cancelled) setActivity(value);
      })
      .catch(() => undefined);
    return () => {
      cancelled = true;
    };
  }, [paths, sessionId]);

  const current = selectedPath === undefined ? undefined : states[selectedPath];

  // Имена агентов по запуску: название потока должно описывать смысл работы.
  const agentNames = useMemo(() => {
    const out: Record<string, string> = {};
    for (const run of runs) {
      const name = run.agent_id ?? run.title;
      if (name !== undefined && name !== "") out[run.run_id] = run.title === "" ? name : run.title;
    }
    return out;
  }, [runs]);

  const picture = useMemo(
    () => buildChangePicture({ git: current, activity, agentNames }),
    [current, activity, agentNames],
  );
  const stream = picture.streams.find((item) => item.id === selectedStream) ?? picture.streams[0];
  const files = stream?.files ?? [];
  const activeFile = selectedFile ?? files[0]?.path;

  const showDiff = useCallback(
    async (path: string, file?: string) => {
      setDiffLoading(true);
      setSelectedFile(file);
      saveState(sessionId, { checkoutPath: path, file });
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

  // Выбранный файл определяется потоком: сменили поток — показываем его файл.
  useEffect(() => {
    if (selectedPath === undefined) return;
    if (activeFile === undefined) {
      setDiff(undefined);
      return;
    }
    void showDiff(selectedPath, activeFile);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [selectedPath, activeFile, selectedStream]);

  // Фрагмент, открытый из чата, ведёт прямо к своему файлу и своей строке.
  useEffect(() => {
    if (focusFragment === undefined) return;
    const wanted = focusFragment.path;
    if (wanted === "") return;
    setSelectedFile(wanted);
    saveState(sessionId, { file: wanted });
    const owner = picture.streams.find((item) => item.files.some((file) => file.path === wanted));
    if (owner !== undefined) setSelectedStream(owner.id);
    if (focusFragment.line !== undefined) {
      const line = focusFragment.line;
      window.setTimeout(() => {
        document.querySelector(`[data-line="${line}"]`)?.scrollIntoView({ block: "center" });
      }, 80);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [focusFragment?.path, focusFragment?.line]);

  if (paths.length === 0) {
    return (
      <section className={cx("changes", "changes--empty")}>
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
    <section className="changes">
      {/* Репозитории сессии: у каждого своё git-состояние, и смешивать их
          нельзя (§7 ТЗ). */}
      {paths.length > 1 && (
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

      <div className="changes__split">
        {/* Общая картина: слева потоки, справа файлы и diff (§6.1). */}
        <div className="changes__streams">
          <div className="changes__streams-head">
            <h3>{t("changes.streams")}</h3>
            <span className="muted">{t("changes.totalFiles", { count: totalFiles(picture) })}</span>
          </div>
          {current !== undefined && current.error !== undefined && current.error !== "" && (
            <p className="muted changes__nogit">{t("changes.notGitHint")}</p>
          )}
          <ul className="changes__stream-list">
            {picture.streams.map((item) => (
              <li key={item.id}>
                <button
                  type="button"
                  className={cx("changes__stream", item.id === stream?.id && "changes__stream--active")}
                  onClick={() => setSelectedStream(item.id)}
                >
                  <span className="changes__stream-top">
                    <Icon name={item.origin === "agent" ? "sparkle" : "file"} size={14} />
                    <span className="changes__stream-title">{item.title}</span>
                  </span>
                  <span className="changes__stream-meta">
                    <StreamStateBadge state={item.state} />
                    <span className="muted">{fileLabel(item.files.length, t)}</span>
                  </span>
                  {item.conflicts.length > 0 && (
                    <span className="changes__stream-conflict">{t("changes.realConflicts", { count: item.conflicts.length })}</span>
                  )}
                  {item.sharedFiles.length > 0 && item.conflicts.length === 0 && (
                    <span className="changes__stream-overlap">{t("changes.overlaps", { count: item.sharedFiles.length })}</span>
                  )}
                </button>
              </li>
            ))}
          </ul>
          {picture.overlaps.length > 0 && (
            <p className="muted changes__overlap-note">{t("changes.overlapNote")}</p>
          )}
        </div>

        <div className="changes__detail">
          {stream !== undefined && (
            <header className="changes__head">
              <div className="changes__file">
                <Icon name={stream.origin === "agent" ? "sparkle" : "file"} size={15} />
                <strong>{stream.title}</strong>
                <span className="muted">{fileLabel(stream.files.length, t)}</span>
              </div>
              <div className="changes__head-actions">
                {current?.branch !== undefined && <Badge tone="neutral">{current.branch}</Badge>}
                <Button variant="secondary" size="sm" onClick={() => openInIde(activeFile ?? selectedPath ?? "")}>
                  {t("changes.openInIde")}
                </Button>
              </div>
            </header>
          )}

          {files.length === 0 ? (
            <p className="muted changes__none">{t("changes.noChangesInStream")}</p>
          ) : (
            <>
              <ul className="changes__files">
                {files.map((file) => (
                  <li key={file.path}>
                    <button
                      type="button"
                      className={cx("changes__file-item", file.path === activeFile && "changes__file-item--active")}
                      onClick={() => selectedPath !== undefined && void showDiff(selectedPath, file.path)}
                    >
                      <span className={cx("changes__file-status", `changes__file-status--${file.status}`)} aria-hidden="true" />
                      <span className="changes__file-name">{file.path}</span>
                      {file.status === "conflicted" && <Badge tone="danger">{t("changes.conflict")}</Badge>}
                      {stream !== undefined && stream.sharedFiles.includes(file.path) && file.status !== "conflicted" && (
                        <span className="changes__file-shared">{t("changes.sharedFile")}</span>
                      )}
                      {/* §5.4: принадлежность не подтверждена — так и говорим, а
                          не приписываем изменение агенту молча. */}
                      {file.attribution === "uncertain" && (
                        <span className="changes__file-uncertain">{t("changes.uncertain")}</span>
                      )}
                    </button>
                  </li>
                ))}
              </ul>

              {diffLoading && <p className="muted">{t("changes.loading")}</p>}
              {error !== undefined && <div className="error-banner">{error}</div>}
              {diff !== undefined && <GitDiff diff={diff.diff} />}
            </>
          )}
        </div>
      </div>
    </section>
  );
}

/** Состояние потока человеческими словами (§5.3). */
function StreamStateBadge({ state }: { state: ChangeStreamState }) {
  const { t } = useLocale();
  const tone = state === "conflicted" ? "danger" : state === "integrated" ? "success" : "neutral";
  return <Badge tone={tone}>{t(`changes.state.${state}` as never)}</Badge>;
}

function fileLabel(count: number, t: (key: never, vars?: Record<string, string | number>) => string): string {
  if (count === 0) return t("changes.filesNone" as never);
  if (count === 1) return t("changes.filesOne" as never);
  return t("changes.filesMany" as never, { count });
}

function loadState(sessionId: string): { checkoutPath?: string; file?: string } {
  try {
    const raw = globalThis.localStorage?.getItem(`temporality.desktop.workspace.state`);
    if (raw === null || raw === undefined) return {};
    const all = JSON.parse(raw) as Record<string, { checkoutPath?: string; file?: string }>;
    return all[sessionId] ?? {};
  } catch {
    return {};
  }
}

function saveState(sessionId: string, patch: { checkoutPath?: string; file?: string }): void {
  try {
    const key = "temporality.desktop.workspace.state";
    const raw = globalThis.localStorage?.getItem(key);
    const all = raw === null || raw === undefined ? {} : (JSON.parse(raw) as Record<string, unknown>);
    all[sessionId] = { ...(all[sessionId] as object), ...patch };
    globalThis.localStorage?.setItem(key, JSON.stringify(all));
  } catch {
    // Недоступное хранилище не мешает работе.
  }
}

function openInIde(path: string): void {
  void import("../environment/env").then((module) => module.openInIde(path));
}
