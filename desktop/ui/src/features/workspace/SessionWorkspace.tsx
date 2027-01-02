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

import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import type {
  AgentRun,
  AgentTask,
  DialogMessage,
  Project,
  RepositoryCheckout,
  WorkSession,
} from "../../api/types";
import { Badge, Icon, cx } from "../../design";
import { updateWorkSession } from "../session/api";
import { useLocale } from "../../i18n";
import { openInWindow } from "../../app/openInWindow";
import { loadAgentRuns, loadAgentTasks, loadAgents, loadDialog } from "../agent/api";
import type { Agent } from "../../api/types";
import { AgentChat } from "./AgentChat";
import { ChangesView } from "./ChangesView";
import { TerminalsView } from "./TerminalsView";
import { EnvironmentMenu } from "./EnvironmentMenu";
import {
  attachCheckout,
  detachCheckout,
  dialogTaskFromHistory,
  dialogTitle,
  loadEnvironment,
  loadWorkspaceState,
  markVisited,
  saveWorkspaceState,
  sessionDialogIds,
  sessionRepositoryIds,
  sessionRunIds,
  type WorkspaceTab,
} from "./model";
import { addWorkSessionLink } from "../session/api";
import { listCheckouts } from "../environment/repos/api";
import { sessionTitleParts } from "./title";
import type { FragmentRef } from "./fragments";
import { SessionOverview } from "./SessionOverview";
import { buildChangePicture, totalFiles } from "./changesModel";
import { getDesktopClient } from "../../api/client";
import { inspectCheckout } from "../environment/repos/api";
import { sessionGitActivity } from "../session/api";
import { requestSessionJump } from "../session/navigation";
import { useWaitingState } from "../attention/store";
import type { CheckoutGitState, ExecutionNode, SessionGitActivity } from "../../api/types";

export interface SessionWorkspaceProps {
  session: WorkSession;
  sessions: WorkSession[];
  projects: Project[];
  home?: string;
  onSessionChanged: () => void;
  /** Удалить эту сессию — спрашивает подтверждение. */
  onDelete?: (session: WorkSession) => void;
}

// Обзор — первая вкладка: ТЗ §4.2 требует, чтобы при открытии задачи человек
// сразу видел, что происходит и что делать дальше, а не попадал в пустой чат.
const TABS: WorkspaceTab[] = ["overview", "dialog", "changes", "terminals"];

export function SessionWorkspace({
  session,
  projects,
  home,
  onSessionChanged,
  onDelete,
}: SessionWorkspaceProps) {
  const { t } = useLocale();
  const [state, setState] = useState(() => loadWorkspaceState(session.id));
  const [dialogs, setDialogs] = useState<AgentTask[]>([]);
  const [agents, setAgents] = useState<Agent[]>([]);
  const [runs, setRuns] = useState<AgentRun[]>([]);
  const [checkouts, setCheckouts] = useState<RepositoryCheckout[]>([]);
  const [error, setError] = useState<string | undefined>();
  const [loading, setLoading] = useState(true);
  // Каталоги сессии на этой машине: их может не быть вовсе, и это нормально.
  const [folders, setFolders] = useState<string[]>(() => loadEnvironment(session.id).folders);
  // Диалоги, созданные в этом сеансе. Сервер о них ещё не знает, и перечитка
  // списка не должна их стирать — иначе человек напишет агенту и его диалог
  // исчезнет у него на глазах.
  const [draftDialogs, setDraftDialogs] = useState<AgentTask[]>([]);
  // Запуски, принадлежащие этой сессии, и диалог каждого из них: так обзор
  // показывает свою работу, а не все запуски пользователя подряд.
  const [linkedRunIds, setLinkedRunIds] = useState<Set<string>>(new Set());
  const [runDialogs, setRunDialogs] = useState<Record<string, string>>({});
  // Имя работы правится там же, где показано: опечатка в названии — не повод
  // заводить новую сессию (§5.1 ТЗ).
  const [renaming, setRenaming] = useState(false);
  const [draftTitle, setDraftTitle] = useState("");
  const [savedTitle, setSavedTitle] = useState<string | undefined>();

  const environment = useMemo(() => loadEnvironment(session.id), [session.id, folders]);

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

  const draftRef = useRef<AgentTask[]>([]);
  draftRef.current = draftDialogs;

  const reload = useCallback(async () => {
    try {
      const [loadedTasks, loadedAgents, loadedRuns, loadedCheckouts] = await Promise.all([
        loadAgentTasks().catch(() => [] as AgentTask[]),
        loadAgents().catch(() => [] as Agent[]),
        loadAgentRuns().catch(() => [] as AgentRun[]),
        listCheckouts().catch(() => [] as RepositoryCheckout[]),
      ]);
      const dialogIds = new Set(sessionDialogIds(session));
      // Диалоги сессии с сервера плюс созданные только что: черновик живёт до
      // первого сообщения и подтверждается сервером позже.
      const fromServer = loadedTasks.filter((task) => dialogIds.has(task.id));
      // Переписка диалогов сессии нужна дважды: чтобы восстановить диалог,
      // которого нет в общем списке, и чтобы знать, какие запуски породили её
      // сообщения (связь «сообщение → запуск», §5).
      const histories = await Promise.all(
        [...dialogIds].map((id) =>
          loadDialog(id)
            .then((history) => [id, history] as const)
            .catch(() => [id, [] as DialogMessage[]] as const),
        ),
      );
      // Диалоги сессии, которых нет в общем списке агентских задач, живут в
      // своих связях и своей переписке: без этого сессия оставалась без
      // диалогов вовсе — «диалог всегда пуст».
      const listed = new Set(fromServer.map((task) => task.id));
      const recovered = histories
        .filter(([id]) => !listed.has(id))
        .map(([id, history]) => dialogTaskFromHistory(id, history, t("chat.newDialog")))
        .filter((task): task is AgentTask => task !== undefined);
      const described = [...fromServer, ...recovered];
      setDialogs((prev) => {
        const created = draftRef.current.filter(
          (draft) => !described.some((task) => task.id === draft.id),
        );
        return [...created, ...described, ...prev.filter((task) => !dialogIds.has(task.id) && !created.some((d) => d.id === task.id) && draftRef.current.some((d) => d.id === task.id))];
      });
      setAgents(loadedAgents);
      setRuns(loadedRuns);
      // Запуски этой сессии: связанные с ней явно либо порождённые
      // сообщениями её диалогов. Чужие результаты в обзор не попадают (§6 ТЗ:
      // «интерфейс не показывает случайное смешение… результатов двух сессий»).
      const linked = new Set<string>(sessionRunIds(session));
      const owner: Record<string, string> = {};
      for (const [id, history] of histories) {
        for (const message of history) {
          for (const taskId of message.linked_task_ids ?? []) {
            linked.add(taskId);
            owner[taskId] = id;
          }
        }
      }
      setLinkedRunIds(linked);
      setRunDialogs(owner);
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
  }, [session, t]);

  useEffect(() => {
    void reload();
  }, [reload]);

  // Отметка о посещении ставится после показа: в следующий раз рабочее место
  // сможет рассказать, что произошло без человека (§6 «Возвращение в сессию A»).
  useEffect(() => {
    markVisited(session.id);
  }, [session.id]);

  // Каталог сессии не привязывается сам: к сессии может быть привязано
  // несколько каталогов, а может не быть ни одного — работа идёт и на сервере.
  // Автопривязка первой попавшейся копии делала локальный путь обязательным,
  // хотя человек его не выбирал.

  const attach = useCallback(
    (path: string) => {
      attachCheckout(session.id, path);
      setFolders(loadEnvironment(session.id).folders);
    },
    [session.id],
  );

  const detach = useCallback(
    (path: string) => {
      detachCheckout(session.id, path);
      setFolders(loadEnvironment(session.id).folders);
    },
    [session.id],
  );

  // Диалог создаётся первым сообщением в чате: ждать, пока человек найдёт
  // кнопку «начать диалог», — это и есть блокирующий путь.
  const createDialog = useCallback(
    async (dialogId: string, firstText: string): Promise<void> => {
      const at = new Date().toISOString();
      const draft = {
        id: dialogId,
        agent_id: agents[0]?.id ?? "",
        // Имя диалога — первые слова человека без служебных упоминаний:
        // «Посмотри код в @folder:~/Projects» называет разговор «Посмотри код
        // в», а не строкой с путём.
        title: dialogTitle(firstText, t("chat.newDialog")),
        status: "idle",
        artifact_ids: [],
        created_at: at,
        updated_at: at,
      } as AgentTask;
      setDraftDialogs((prev) => [draft, ...prev]);
      setDialogs((prev) => [draft, ...prev.filter((task) => task.id !== dialogId)]);
      try {
        await addWorkSessionLink(session.id, "dialog", dialogId);
      } catch {
        // Связь создастся, когда диалог материализуется на сервере: сбой здесь
        // не должен мешать человеку написать агенту.
      }
    },
    [agents, session.id, t],
  );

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

  const tab: WorkspaceTab = state.tab ?? "overview";
  const activeDialog =
    dialogs.find((dialog) => dialog.id === state.dialogId) ?? dialogs[0];

  const workingAgents = useMemo(
    () => dialogs.filter((dialog) => dialog.status === "running" || dialog.status === "waiting").length,
    [dialogs],
  );
  const folder = folders[0] ?? environment.checkoutPath ?? checkouts[0]?.path;

  // Данные для обзора (§4.2): общая картина изменений, запросы к человеку и
  // состояние рабочих сред — в контексте именно этой работы.
  const [gitStates, setGitStates] = useState<Record<string, CheckoutGitState>>({});
  const [gitActivity, setGitActivity] = useState<SessionGitActivity | undefined>();
  const [nodes, setNodes] = useState<ExecutionNode[]>([]);

  const paths = useMemo(
    () => [
      ...checkouts.map((checkout) => checkout.path),
      ...folders.filter((folder) => !checkouts.some((checkout) => checkout.path === folder)),
    ],
    [checkouts, folders],
  );

  useEffect(() => {
    let cancelled = false;
    void Promise.all(
      paths.map((path) =>
        inspectCheckout(path)
          .then((value) => [path, value] as const)
          .catch(() => undefined),
      ),
    ).then((entries) => {
      if (cancelled) return;
      const next: Record<string, CheckoutGitState> = {};
      for (const entry of entries) if (entry !== undefined) next[entry[0]] = entry[1];
      setGitStates(next);
    });
    void sessionGitActivity(session.id)
      .then((value) => {
        if (!cancelled) setGitActivity(value);
      })
      .catch(() => undefined);
    void getDesktopClient()
      .invoke<ExecutionNode[]>("list_execution_nodes")
      .then((list) => {
        if (!cancelled) setNodes(list ?? []);
      })
      .catch(() => undefined);
    return () => {
      cancelled = true;
    };
  }, [paths, session.id, session.updated_at]);

  // Запуски именно этой сессии: показать все запуски пользователя подряд —
  // это и есть «в результаты агентов попали вообще все результаты».
  //
  // Признаков принадлежности два: явная связь с сессией либо диалог сессии,
  // которому запуск принадлежит — по связи «сообщение → запуск» из переписки
  // и по task_id самого запуска.
  const sessionRuns = useMemo(() => {
    const dialogIds = new Set(dialogs.map((dialog) => dialog.id));
    return runs.filter(
      (run) =>
        linkedRunIds.has(run.run_id) ||
        (run.task_id !== undefined && (linkedRunIds.has(run.task_id) || dialogIds.has(run.task_id))),
    );
  }, [runs, linkedRunIds, dialogs]);

  // Диалог каждого запуска: к нему и ведёт клик по результату (§8.2).
  const runOwner = useMemo(() => {
    const out: Record<string, string> = { ...runDialogs };
    const dialogIds = new Set(dialogs.map((dialog) => dialog.id));
    for (const run of runs) {
      if (run.task_id !== undefined && dialogIds.has(run.task_id) && out[run.run_id] === undefined) {
        out[run.run_id] = run.task_id;
      }
    }
    return out;
  }, [runDialogs, runs, dialogs]);

  const agentNames = useMemo(() => {
    const out: Record<string, string> = {};
    for (const run of sessionRuns) {
      const name = run.title === "" ? (run.agent_id ?? "") : run.title;
      if (name !== "") out[run.run_id] = name;
    }
    return out;
  }, [sessionRuns]);

  const overviewPicture = useMemo(() => {
    const git = folder === undefined ? undefined : gitStates[folder];
    return buildChangePicture({ git, activity: gitActivity, agentNames });
  }, [folder, gitStates, gitActivity, agentNames]);

  // Запросы, требующие решения человека, относятся к этой сессии, если связаны
  // с её запусками или её задачами.
  const sessionRunRefs = useMemo(
    () => [...new Set([...sessionRunIds(session), ...linkedRunIds, ...sessionRuns.map((run) => run.run_id)])].filter((id) => id !== ""),
    [session, linkedRunIds, sessionRuns],
  );
  const sessionTaskIds = useMemo(() => new Set(dialogs.map((dialog) => dialog.id)), [dialogs]);
  const { items: waitingItems } = useWaitingState();
  const waiting = useMemo(
    () =>
      waitingItems.filter((item) => {
        if (item.resolved) return false;
        if (item.request?.session_id === session.id) return true;
        const requestId = item.link?.request_id ?? item.request?.id ?? "";
        const reqRunId = item.request?.run_id ?? "";
        const taskId = item.link?.task_id ?? item.request?.task_id ?? "";
        const matchesRun = (id: string): boolean =>
          reqRunId === id ||
          reqRunId.startsWith(`req-${id}-`) ||
          (id.startsWith("convrun-") && reqRunId.startsWith(`req-${id.slice("convrun-".length)}-`)) ||
          (reqRunId.startsWith("convrun-") && id.startsWith(`req-${reqRunId.slice("convrun-".length)}-`));
        if (requestId !== "" && sessionRunRefs.some((id) => requestId.includes(id))) return true;
        if (reqRunId !== "" && (sessionRunRefs.some(matchesRun) || [...sessionTaskIds].some(matchesRun))) {
          return true;
        }
        if (taskId !== "" && (sessionTaskIds.has(taskId) || sessionRunRefs.some(matchesRun))) {
          return true;
        }
        // Запрос без привязки к сессии показывать в её обзоре нельзя: это
        // смешение контекстов (§6 ТЗ next-ux-refactoring2).
        return false;
      }),
    [waitingItems, session.id, sessionRunRefs, sessionTaskIds],
  );
  // Фрагмент кода, который человек открыл из чата: по нему вкладка «Изменения»
  // открывает нужный файл на нужной строке, а не показывает всё подряд.
  const [fragment, setFragment] = useState<FragmentRef | undefined>();
  const shown = savedTitle === undefined ? session : { ...session, title: savedTitle };
  const title = sessionTitleParts(shown);
  const projectName = projects.find((project) => project.id === session.project_id)?.name;

  // Ответ на запрос прямо из обзора (§10): открыть центр внимания на этом
  // запросе. Обработчик живёт в оболочке, поэтому просим перейти к нему.
  const jumpToRequest = useCallback(
    (requestId: string) => {
      requestSessionJump({ sessionId: session.id, dialogId: requestId });
      onSessionChanged();
    },
    [session.id, onSessionChanged],
  );

  // Переход из чата в изменения: агент написал, над чем работал, — по клику на
  // этот фрагмент открываем вкладку «Изменения» сразу на нужном месте.
  const openFragment = useCallback((ref: FragmentRef) => {
    setFragment(ref);
    patch({ tab: "changes" });
  }, [patch]);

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
                {/* Длинное название обрезается до одной строки — полное имя
                    остаётся в подсказке, чтобы его можно было прочитать. */}
                <h1 title={shown.title}>{title.title}</h1>
              </button>
            )}
            <p className="ws__subject">
              {[
                projectName,
                checkouts.length > 0 ? repositoryLabel(checkouts.length) : undefined,
                folders.length > 1 ? t("ws.folders", { count: folders.length }) : folder,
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
            {/* §4.1 ТЗ multi-window: сессия открывается в собственном окне —
                рядом с главным, например на втором мониторе (сценарий 1). */}
            <button
              type="button"
              className="ws__window"
              title={t("windows.openInNewWindow")}
              aria-label={t("windows.openInNewWindow")}
              onClick={() => void openInWindow({ kind: "session", entityId: session.id })}
            >
              <Icon name="openWindow" size={15} />
            </button>
            {onDelete !== undefined && (
              <button
                type="button"
                className="ws__delete"
                title={t("session.delete")}
                aria-label={t("session.deleteNamed", { name: session.title })}
                onClick={() => onDelete(session)}
              >
                <Icon name="trash" size={15} />
              </button>
            )}
            <EnvironmentMenu
              sessionId={session.id}
              home={home}
              folders={folders}
              checkouts={checkouts}
              onAttach={(path) => {
                attach(path);
                onSessionChanged();
                void reload();
              }}
              onDetach={(path) => {
                detach(path);
                onSessionChanged();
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
        {tab === "overview" && (
          /* Обзор отвечает на вопрос «что происходит и что делать дальше»
             (§4.2): запросы к человеку, изменения кода, результаты агентов и
             состояние рабочих сред — в этом порядке (§13.2). */
          <SessionOverview
            waiting={waiting}
            runs={sessionRuns}
            streams={overviewPicture.streams}
            fileCount={totalFiles(overviewPicture)}
            nodes={nodes}
            onOpenChanges={() => patch({ tab: "changes" })}
            onOpenDialog={(dialogId) => {
              if (dialogId !== undefined) patch({ dialogId });
              patch({ tab: "dialog" });
            }}
            dialogForRun={(runId) => runOwner[runId]}
            onAnswer={(item) => {
              // Ответ прямо из обзора (§10): если запрос открывается без полной
              // рабочей области — открываем его, иначе ведём в диалог агента.
              const requestId = item.link?.request_id;
              if (requestId !== undefined && requestId !== "") {
                void jumpToRequest(requestId);
                return;
              }
              patch({ tab: "dialog" });
            }}
            onOpenTerminals={() => patch({ tab: "terminals" })}
          />
        )}
        {tab === "dialog" && (
          /* Диалог занимает всю ширину: держать в одном окне и разговор, и
             дифф смысла нет — они разной природы и мешают друг другу.
             Изменения живут в своей вкладке, а из чата в них ведут ссылки на
             конкретные фрагменты кода, над которыми работал агент. */
          <div className="ws__dialog">
            <AgentChat
              session={session}
              dialogs={dialogs}
              agents={agents}
              runs={sessionRuns}
              runOwners={runOwner}
              folders={folders}
              activeDialogId={activeDialog?.id}
              loading={loading}
              onSelectDialog={(dialogId) => patch({ dialogId })}
              onCreateDialog={createDialog}
              onFolderMentioned={attach}
              onOpenFragment={openFragment}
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
            folders={folders}
            focusFragment={fragment}
            onAttach={(path) => {
              attach(path);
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

/** Имя диалога по первому сообщению живёт в модели (./model) — здесь оно тоже нужно. */
