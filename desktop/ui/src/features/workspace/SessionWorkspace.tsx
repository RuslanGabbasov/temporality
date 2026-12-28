/**
 * Рабочее пространство сессии (§5.2, §8 ТЗ next-ux-refactoring2).
 *
 * «После открытия сессии пользователь должен сразу попадать в рабочую среду, а
 * не на длинную страницу со сводкой всех связанных сущностей… Оно должно
 * ощущаться как рабочее место разработчика, а не как страница карточки
 * объекта».
 *
 * Композиция: шапка с предметным указанием работы, три вкладки — диалог,
 * изменения, терминалы. Диалог и изменения видны одновременно, потому что
 * именно так разработчик и работает: справа разговор с агентом, слева то, что
 * этот разговор меняет в коде.
 */

import { useCallback, useEffect, useMemo, useState } from "react";

import type {
  AgentRun,
  AgentTask,
  Project,
  RepositoryCheckout,
  WorkSession,
} from "../../api/types";
import { Badge, cx } from "../../design";
import { updateWorkSession } from "../session/api";
import { useLocale } from "../../i18n";
import { loadAgentRuns, loadAgentTasks, loadAgents } from "../agent/api";
import type { Agent } from "../../api/types";
import { AgentChat } from "./AgentChat";
import { ChangesView } from "./ChangesView";
import { TerminalsView } from "./TerminalsView";
import { EnvironmentMenu } from "./EnvironmentMenu";
import {
  attachCheckout,
  loadEnvironment,
  loadWorkspaceState,
  markVisited,
  saveWorkspaceState,
  sessionDialogIds,
  sessionRepositoryIds,
  type WorkspaceTab,
} from "./model";
import { listCheckouts } from "../environment/repos/api";
import { sessionTitleParts } from "./title";

export interface SessionWorkspaceProps {
  session: WorkSession;
  sessions: WorkSession[];
  projects: Project[];
  home?: string;
  onSessionChanged: () => void;
}

const TABS: WorkspaceTab[] = ["dialog", "changes", "terminals"];

export function SessionWorkspace({
  session,
  projects,
  home,
  onSessionChanged,
}: SessionWorkspaceProps) {
  const { t } = useLocale();
  const [state, setState] = useState(() => loadWorkspaceState(session.id));
  const [dialogs, setDialogs] = useState<AgentTask[]>([]);
  const [agents, setAgents] = useState<Agent[]>([]);
  const [runs, setRuns] = useState<AgentRun[]>([]);
  const [checkouts, setCheckouts] = useState<RepositoryCheckout[]>([]);
  const [error, setError] = useState<string | undefined>();
  const [loading, setLoading] = useState(true);
  // Имя работы правится там же, где показано: опечатка в названии — не повод
  // заводить новую сессию (§5.1 ТЗ).
  const [renaming, setRenaming] = useState(false);
  const [draftTitle, setDraftTitle] = useState("");
  const [savedTitle, setSavedTitle] = useState<string | undefined>();

  const environment = useMemo(() => loadEnvironment(session.id), [session.id]);

  // Персональное состояние рабочего места (§4.4): вкладка и выбранный диалог
  // переживают переключение сессий и перезапуск приложения.
  useEffect(() => {
    setState(loadWorkspaceState(session.id));
  }, [session.id]);

  const patch = useCallback(
    (next: Parameters<typeof saveWorkspaceState>[1]) => {
      setState(saveWorkspaceState(session.id, next));
    },
    [session.id],
  );

  const reload = useCallback(async () => {
    try {
      const [loadedTasks, loadedAgents, loadedRuns, loadedCheckouts] = await Promise.all([
        loadAgentTasks().catch(() => [] as AgentTask[]),
        loadAgents().catch(() => [] as Agent[]),
        loadAgentRuns().catch(() => [] as AgentRun[]),
        listCheckouts().catch(() => [] as RepositoryCheckout[]),
      ]);
      const dialogIds = new Set(sessionDialogIds(session));
      setDialogs(loadedTasks.filter((task) => dialogIds.has(task.id)));
      setAgents(loadedAgents);
      setRuns(loadedRuns);
      // Копии этой сессии: привязанные к её репозиториям либо выбранные
      // человеком на этой машине. Чужие копии сессии не показываются (§6 ТЗ:
      // «интерфейс не показывает случайное смешение файлов, веток, диалогов и
      // результатов двух сессий»).
      const repositoryIds = new Set(sessionRepositoryIds(session));
      const attached = new Set(loadEnvironment(session.id).folders);
      setCheckouts(
        loadedCheckouts.filter(
          (checkout) => repositoryIds.has(checkout.repository_id) || attached.has(checkout.path),
        ),
      );
      setError(undefined);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
    }
  }, [session]);

  useEffect(() => {
    void reload();
  }, [reload]);

  // Отметка о посещении ставится после показа: в следующий раз рабочее место
  // сможет рассказать, что произошло без человека (§6 «Возвращение в сессию A»).
  useEffect(() => {
    markVisited(session.id);
  }, [session.id]);

  // Рабочее окружение восстанавливается само (§4.2 ТЗ): если человек ещё не
  // выбирал каталог, но сессии уже известна рабочая копия — она и есть её
  // окружение, а не «каталог не выбран» рядом с показанным diff.
  useEffect(() => {
    if (checkouts.length === 0) return;
    const environment = loadEnvironment(session.id);
    if (environment.checkoutPath !== undefined && checkouts.some((item) => item.path === environment.checkoutPath)) {
      return;
    }
    attachCheckout(session.id, checkouts[0]!.path);
  }, [checkouts, session.id]);

  const startRename = useCallback(() => {
    setDraftTitle(session.title ?? "");
    setRenaming(true);
  }, [session.title]);

  const submitRename = useCallback(async () => {
    const next = draftTitle.trim();
    setRenaming(false);
    if (next === "" || next === session.title) return;
    // Название применяется сразу: ждать ответа сервера, чтобы человек увидел
    // своё же имя, незачем.
    setSavedTitle(next);
    try {
      await updateWorkSession({ id: session.id, title: next });
      onSessionChanged();
      setError(undefined);
    } catch (err) {
      setSavedTitle(undefined);
      setError(err instanceof Error ? err.message : String(err));
    }
  }, [draftTitle, session.id, session.title, onSessionChanged]);

  const tab: WorkspaceTab = state.tab ?? "dialog";
  const activeDialog =
    dialogs.find((dialog) => dialog.id === state.dialogId) ?? dialogs[0];

  const workingAgents = useMemo(
    () => dialogs.filter((dialog) => dialog.status === "running" || dialog.status === "waiting").length,
    [dialogs],
  );
  const folder = environment.checkoutPath ?? environment.folders[0] ?? checkouts[0]?.path;
  const shown = savedTitle === undefined ? session : { ...session, title: savedTitle };
  const title = sessionTitleParts(shown);
  const projectName = projects.find((project) => project.id === session.project_id)?.name;

  return (
    <section className="ws">
      <header className="ws__head">
        <div className="ws__crumbs">
          <span>{t("ws.crumbs")}</span>
          {title.crumb !== undefined && (
            <>
              <span aria-hidden="true">›</span>
              <strong>{title.crumb}</strong>
            </>
          )}
        </div>
        <div className="ws__title-row">
          <span className="ws__mark" aria-hidden="true">
            &lt;/&gt;
          </span>
          <div className="ws__title">
            {renaming ? (
              <input
                className="ws__rename-input"
                value={draftTitle}
                autoFocus
                aria-label={t("ws.renameLabel")}
                onChange={(event) => setDraftTitle(event.target.value)}
                onBlur={() => void submitRename()}
                onKeyDown={(event) => {
                  if (event.key === "Enter") {
                    event.preventDefault();
                    void submitRename();
                  }
                  if (event.key === "Escape") {
                    event.preventDefault();
                    setRenaming(false);
                  }
                }}
              />
            ) : (
              <button
                type="button"
                className="ws__rename"
                title={t("ws.renameHint")}
                onClick={startRename}
              >
                <h1>{title.title}</h1>
              </button>
            )}
            <p className="ws__subject">
              {[
                projectName,
                checkouts.length > 0 ? repositoryLabel(checkouts.length) : undefined,
                folder,
              ]
                .filter((part): part is string => part !== undefined && part !== "")
                .map((part, index) => (
                  <span key={part} className={part === folder ? "ws__path" : undefined}>
                    {index > 0 && (
                      <span className="ws__subject-sep" aria-hidden="true">
                        ·
                      </span>
                    )}
                    {part}
                  </span>
                ))}
            </p>
          </div>
          <div className="ws__head-actions">
            {workingAgents > 0 && (
              <span className="ws__working">
                <span className="ws__live-dot" aria-hidden="true" />
                {workingAgents === 1 ? t("ws.agentWorkingOne") : t("ws.agentsWorking", { count: workingAgents })}
              </span>
            )}
            <EnvironmentMenu
              sessionId={session.id}
              home={home}
              checkouts={checkouts}
              onAttach={(path) => {
                attachCheckout(session.id, path);
                onSessionChanged();
                void reload();
              }}
            />
          </div>
        </div>
      </header>

      <div className="ws__tabs" role="tablist" aria-label={t("ws.tabsLabel")}>
        {TABS.map((item) => (
          <button
            key={item}
            type="button"
            role="tab"
            aria-selected={tab === item}
            className={cx("ws__tab", tab === item && "ws__tab--active")}
            onClick={() => patch({ tab: item })}
          >
            {t(`ws.tab.${item}`)}
            {item === "changes" && checkouts.length > 0 && (
              <Badge tone="neutral">{checkouts.length}</Badge>
            )}
          </button>
        ))}
        <div className="ws__tabs-space" />
      </div>

      {error !== undefined && <div className="error-banner">{error}</div>}

      <div className="ws__body">
        {tab === "dialog" && (
          <div className="ws__split">
            <div className="ws__split-main">
              <ChangesView
                sessionId={session.id}
                checkouts={checkouts}
                compact
                onAttach={(path) => {
                  attachCheckout(session.id, path);
                  void reload();
                }}
              />
            </div>
            <AgentChat
              session={session}
              dialogs={dialogs}
              agents={agents}
              runs={runs}
              activeDialogId={activeDialog?.id}
              loading={loading}
              onSelectDialog={(dialogId) => patch({ dialogId })}
              onChanged={() => {
                onSessionChanged();
                void reload();
              }}
            />
          </div>
        )}
        {tab === "changes" && (
          <ChangesView
            sessionId={session.id}
            checkouts={checkouts}
            onAttach={(path) => {
              attachCheckout(session.id, path);
              void reload();
            }}
          />
        )}
        {tab === "terminals" && <TerminalsView sessionId={session.id} folder={folder} />}
      </div>
    </section>
  );
}

/** «1 репозиторий», «2 репозитория», «5 репозиториев» — подпись без счётчика-числа. */
function repositoryLabel(count: number): string {
  const mod10 = count % 10;
  const mod100 = count % 100;
  if (mod10 === 1 && mod100 !== 11) return `${count} репозиторий`;
  if (mod10 >= 2 && mod10 <= 4 && (mod100 < 12 || mod100 > 14)) return `${count} репозитория`;
  return `${count} репозиториев`;
}
