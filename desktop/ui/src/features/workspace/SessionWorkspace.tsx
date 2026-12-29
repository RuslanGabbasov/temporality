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
  Project,
  RepositoryCheckout,
  WorkSession,
} from "../../api/types";
import { Badge, Icon, cx } from "../../design";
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
  detachCheckout,
  loadEnvironment,
  loadWorkspaceState,
  markVisited,
  saveWorkspaceState,
  sessionDialogIds,
  sessionRepositoryIds,
  type WorkspaceTab,
} from "./model";
import { addWorkSessionLink } from "../session/api";
import { listCheckouts } from "../environment/repos/api";
import { sessionTitleParts } from "./title";

export interface SessionWorkspaceProps {
  session: WorkSession;
  sessions: WorkSession[];
  projects: Project[];
  home?: string;
  onSessionChanged: () => void;
  /** Удалить эту сессию — спрашивает подтверждение. */
  onDelete?: (session: WorkSession) => void;
}

const TABS: WorkspaceTab[] = ["dialog", "changes", "terminals"];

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
      setDialogs((prev) => {
        const created = draftRef.current.filter(
          (draft) => !fromServer.some((task) => task.id === draft.id),
        );
        return [...created, ...fromServer, ...prev.filter((task) => !dialogIds.has(task.id) && !created.some((d) => d.id === task.id) && draftRef.current.some((d) => d.id === task.id))];
      });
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

  const tab: WorkspaceTab = state.tab ?? "dialog";
  const activeDialog =
    dialogs.find((dialog) => dialog.id === state.dialogId) ?? dialogs[0];

  const workingAgents = useMemo(
    () => dialogs.filter((dialog) => dialog.status === "running" || dialog.status === "waiting").length,
    [dialogs],
  );
  const folder = folders[0] ?? environment.checkoutPath ?? checkouts[0]?.path;
  // Панель изменений показывается, только если ей есть что показать: каталог
  // указан, но git в нём не бывает — тогда в панели одно извинение, а чат
  // из-за неё сжат в узкую колонку. Пока ChangesView не подтвердил, что
  // показывать есть что, чат занимает всю ширину.
  const hasFolder = folders.length > 0 || checkouts.length > 0;
  const [changesHaveContent, setChangesHaveContent] = useState(false);
  const hasChanges = hasFolder && changesHaveContent;
  // Доля ширины чата. Раньше она была жёстко задана в css и чат получал чуть
  // больше трети экрана — в нём неудобно читать ответы и править код в диффе.
  const [chatRatio, setChatRatio] = useState(() => loadChatRatio());
  const splitRef = useRef<HTMLDivElement | null>(null);
  const shown = savedTitle === undefined ? session : { ...session, title: savedTitle };
  const title = sessionTitleParts(shown);
  const projectName = projects.find((project) => project.id === session.project_id)?.name;

  // Перетаскивание границы между изменениями и диалогом. Ширина запоминается:
  // человек настроил рабочее место под себя, и оно не должно сбрасываться при
  // каждом открытии сессии.
  const startResize = useCallback((event: React.PointerEvent<HTMLDivElement>) => {
    event.preventDefault();
    const split = splitRef.current;
    if (split === null) return;
    const bounds = split.getBoundingClientRect();
    const move = (moveEvent: PointerEvent): void => {
      // Доля чата считается от правого края: тащим влево — чат шире.
      const next = (bounds.right - moveEvent.clientX) / bounds.width;
      const clamped = Math.min(0.75, Math.max(0.25, next));
      setChatRatio(clamped);
    };
    const stop = (): void => {
      window.removeEventListener("pointermove", move);
      window.removeEventListener("pointerup", stop);
      setChatRatio((current) => {
        saveChatRatio(current);
        return current;
      });
    };
    window.addEventListener("pointermove", move);
    window.addEventListener("pointerup", stop);
  }, []);

  const resetResize = useCallback(() => {
    setChatRatio(DEFAULT_CHAT_RATIO);
    saveChatRatio(DEFAULT_CHAT_RATIO);
  }, []);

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
        {tab === "dialog" && (
          /* Показывать панель изменений есть смысл только тогда, когда в ней
             действительно что-то есть: без git там одно извинение, а чат
             из-за неё сжат в узкую колонку. Граница между панелями
             перетаскивается, и её положение запоминается. */
          <div
            ref={splitRef}
            className={cx("ws__split", !hasChanges && "ws__split--full")}
            style={hasChanges ? { gridTemplateColumns: `minmax(0, ${1 - chatRatio}fr) 10px minmax(360px, ${chatRatio}fr)` } : undefined}
          >
            {/* Панель отрисовывается, только если каталог есть: именно она
                выясняет, есть ли в нём git. Без каталога показывать нечего, и
                пустая панель «укажите каталог» отнимала бы у чата пол-экрана.
                Если каталог есть, но git в нём нет — панель скрыта, а чат
                занимает всю ширину. */}
            {hasFolder && (
              <div className="ws__split-main" hidden={!hasChanges}>
                <ChangesView
                  sessionId={session.id}
                  checkouts={checkouts}
                  folders={folders}
                  compact
                  onAvailabilityChange={setChangesHaveContent}
                  onAttach={(path) => {
                    attach(path);
                    void reload();
                  }}
                />
              </div>
            )}
            {hasChanges && (
              <div
                className="ws__resizer"
                role="separator"
                aria-orientation="vertical"
                aria-label={t("ws.resizeSplit")}
                title={t("ws.resizeSplitHint")}
                onPointerDown={startResize}
                onDoubleClick={resetResize}
              />
            )}
            <AgentChat
              session={session}
              dialogs={dialogs}
              agents={agents}
              runs={runs}
              folders={folders}
              activeDialogId={activeDialog?.id}
              loading={loading}
              onSelectDialog={(dialogId) => patch({ dialogId })}
              onCreateDialog={createDialog}
              onFolderMentioned={attach}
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

/** Имя диалога по первому сообщению: без упоминаний и без лишней длины. */
function dialogTitle(text: string, fallback: string): string {
  const cleaned = text
    .replace(/@folder:[^\s]+/gi, "")
    .replace(/\s+/g, " ")
    .trim();
  if (cleaned === "") return fallback;
  const line = cleaned.split("\n")[0] ?? cleaned;
  return line.length > 60 ? `${line.slice(0, 60).trimEnd()}…` : line;
}

// --- Ширина чата в рабочем месте ------------------------------------------
//
// Раньше доля чата была жёстко задана в css, и он получал чуть больше трети
// экрана: ответы агента переносились через слово, а дифф рядом занимал место,
// даже когда показывать было нечего. Теперь граница перетаскивается, а
// положение запоминается — это настройка рабочего места, а не сессии, поэтому
// она общая для всех сессий и переживает перезапуск.

const CHAT_RATIO_KEY = "temporality.desktop.workspace.chat-ratio";
/** По умолчанию чату достаётся почти половина ширины. */
const DEFAULT_CHAT_RATIO = 0.48;
const MIN_CHAT_RATIO = 0.25;
const MAX_CHAT_RATIO = 0.75;

function loadChatRatio(): number {
  try {
    const raw = globalThis.localStorage?.getItem(CHAT_RATIO_KEY);
    if (raw === null || raw === undefined) return DEFAULT_CHAT_RATIO;
    const parsed = Number.parseFloat(raw);
    if (!Number.isFinite(parsed)) return DEFAULT_CHAT_RATIO;
    return Math.min(MAX_CHAT_RATIO, Math.max(MIN_CHAT_RATIO, parsed));
  } catch {
    return DEFAULT_CHAT_RATIO;
  }
}

function saveChatRatio(ratio: number): void {
  try {
    globalThis.localStorage?.setItem(CHAT_RATIO_KEY, String(ratio));
  } catch {
    // Недоступное хранилище не мешает работе: ширина проживёт сеанс.
  }
}
