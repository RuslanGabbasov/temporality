/** Оболочка приложения: навигация, экраны, Quick Panel, Execution Panel (§19). */

import { useCallback, useEffect, useMemo, useState } from "react";

import type { AgentTask, InboxItem, Notification, Project, Task, WorkSession } from "../api/types";
import { listWorkSessions } from "../features/sessions/api";
import { getDesktopClient } from "../api/client";
import { matchHotkey } from "../design";

import { Sidebar } from "./Sidebar";
import { loadActiveProject } from "./activeProject";
import { applyUiPreferences } from "./uiPreferences";
import type { RouteId } from "./routes";
import { DEFAULT_ROUTE, ROUTES } from "./routes";
import { QuickPanel } from "./QuickPanel";
import { ActivityCenter } from "../features/activity";
import { consumeSessionJump, onSessionJump } from "../features/sessions/navigation";
import { loadActiveSession } from "../features/sessions/activeSession";
import { dialogIdsOf } from "../features/sessions/sessionsModel";
import type { ConnectionView } from "./connection";
import { useConnectionStatus } from "./connection";
import { useAsync, useReloadOnEvents, useReloadOnStateSnapshot } from "./useAsync";

import { MyDayScreen } from "../features/myday";
import { CalendarScreen } from "../features/calendar";
import { InboxScreen } from "../features/inbox";
import { WorkspacesScreen } from "../features/workspaces";
import { AgentsScreen } from "../features/agents";
import { ReposScreen, useHomeDir } from "../features/repos";
import { SessionsScreen, SessionWorkspace } from "../features/sessions/barrel";
import { onDialogJump, onRunJump, requestDialogJump, requestNewDialogJump } from "../features/agents/navigation";
import { ArtifactsScreen } from "../features/artifacts";
import { onArtifactJump, requestArtifactJump } from "../features/artifacts/navigation";
import { requestRepositoryJump } from "../features/repos/navigation";
import { requestTaskJump } from "../features/workspaces/navigation";
import { usePendingDecisionsCount } from "../features/hitl/store";

import { ControlRoomScreen } from "../features/controlRoom";
import { onLiveView } from "../features/controlRoom/navigation";
import { ExecutionEnvsScreen } from "../features/execution";
import { onTargetMonitor } from "../features/execution/navigation";
import { SettingsScreen } from "../features/settings";
import { onTaskJump } from "../features/workspaces/navigation";

interface ShellCounts {
  pendingDecisions: number;
  activeAgents: number;
  newInboxItems: number;
  unreadNotifications: number;
}

const emptyCounts: ShellCounts = {
  pendingDecisions: 0,
  activeAgents: 0,
  newInboxItems: 0,
  unreadNotifications: 0,
};

function deriveCounts(
  agentTasks: AgentTask[] | undefined,
  inbox: InboxItem[] | undefined,
  notifications: Notification[] | undefined,
): ShellCounts {
  return {
    // pendingDecisions приходит из стора центра активности — единственного
    // источника очереди (§13 ТЗ). Здесь он не считается, чтобы сайдбар и
    // экран не показывали два разных числа одного и того же.
    pendingDecisions: 0,
    activeAgents: (agentTasks ?? []).filter((t) => t.status === "running" || t.status === "waiting").length,
    newInboxItems: (inbox ?? []).filter((i) => i.state === "new" || i.state === "triaging").length,
    unreadNotifications: (notifications ?? []).filter((n) => !n.read).length,
  };
}

export function AppShell() {
  // Человек возвращается к своим рабочим сессиям (§3.1), а не к каталогу
  // репозиториев и не к «Моему дню».
  const [route, setRoute] = useState<RouteId>(DEFAULT_ROUTE);
  // Открытая сессия (§3.3): рабочее пространство вместо списка. Держим id, а не
  // объект: сессия могла измениться, пока человек был в другом разделе.
  const [activeSessionId, setActiveSessionId] = useState<string | undefined>();
  // Диалог, к которому перейти при открытии сессии (переход из центра
  // активности, §5.4).
  const [jumpDialogId, setJumpDialogId] = useState<string | undefined>();
  const home = useHomeDir();
  const [quickOpen, setQuickOpen] = useState(false);
  const [dataVersion, setDataVersion] = useState(0);
  // Единый счётчик очереди «требует решения»: та же агрегация, что показывает
  // центр активности. Раньше сайдбар считал по list_hitl_requests, а центр
  // активности — по waitingStore, и числа расходились.
  const pendingDecisions = usePendingDecisionsCount();

  const connection = useConnectionStatus();
  const connectionView: ConnectionView = connection.view;
  const [syncing, setSyncing] = useState(false);

  // «Синхронизировать сейчас» (§16.3): очередь разбирается по требованию, а
  // не только при переподключении.
  const syncNow = useCallback(() => {
    setSyncing(true);
    void getDesktopClient()
      .invoke("sync_now")
      .catch(() => undefined)
      .finally(() => {
        setSyncing(false);
        void connection.refresh();
      });
  }, [connection]);

  useEffect(() => {
    // Тема и локаль — сразу из сохранённого выбора, затем из AppSettings
    // (источник истины, §15.2): без чтения настроек при старте клиент
    // показывал дефолты, пока пользователь не перекликал селекторы в
    // настройках (localStorage веб-вью не переживает переустановки).
    applyUiPreferences();
    void getDesktopClient()
      .invoke<{ theme?: string; language?: string }>("get_settings")
      .then((settings) => applyUiPreferences(settings))
      .catch(() => undefined);
    // Текущий проект пользователя (§5.5) — контекст задач и запусков работ.
    void loadActiveProject();
    // Активная рабочая сессия (§2.1) — контекст того, чем человек занят;
    // восстанавливается, чтобы работа продолжалась в той же сессии.
    void loadActiveSession();
  }, []);

  // Действия контекстного меню трея (§19.6): переходы в разделы и быстрый ввод
  // задачи — события shell:// приходят из tray.rs.
  useEffect(() => {
    let unlistenNavigate: (() => void) | undefined;
    let unlistenQuickTask: (() => void) | undefined;
    let cancelled = false;
    void (async () => {
      try {
        const { listen } = await import("@tauri-apps/api/event");
        if (cancelled) return;
        unlistenNavigate = await listen<string>("shell://navigate", (event) => {
          const target =
            event.payload === "waiting-for-me" || event.payload === "waiting"
              ? "activity"
              : event.payload === "supervisor"
                ? "myday"
                : event.payload;
          if (ROUTES.some((route) => route.id === target)) {
            setRoute(target as RouteId);
          }
        });
        unlistenQuickTask = await listen("shell://quick-task", () => setQuickOpen(true));
      } catch {
        // вне Tauri (браузерная разработка) — событий трея нет
      }
    })();
    return () => {
      cancelled = true;
      unlistenNavigate?.();
      unlistenQuickTask?.();
    };
  }, []);

  const countsState = useAsync(
    () =>
      Promise.all([
        getDesktopClient().invoke<AgentTask[]>("list_agent_tasks"),
        getDesktopClient().invoke<InboxItem[]>("list_inbox"),
        getDesktopClient().invoke<Notification[]>("list_notifications"),
      ]).then(([agentTasks, inbox, notifications]) =>
        deriveCounts(agentTasks, inbox, notifications),
      ),
    [dataVersion],
  );
  const counts = countsState.data ?? emptyCounts;
  useReloadOnEvents(countsState.reload);

  const projectsState = useAsync(
    () => getDesktopClient().invoke<Project[]>("list_projects").catch(() => [] as Project[]),
    // Список живёт в снимке Core и появляется после первого подключения;
    // без перечитывания при смене фазы переключатель навсегда пуст —
    // invoke при монтировании выигрывает гонку у bootstrap-снапшота (§16.3).
    [connection.view.phase],
  );
  // Фаза подключения приходит раньше HTTP-снимка (рукопожатие WS быстрее),
  // поэтому главный триггер — сигнал «снимок применён» (§16.3).
  useReloadOnStateSnapshot(projectsState.reload);
  const projects = useMemo(() => projectsState.data ?? [], [projectsState.data]);

  // Тикеты нужны карточкам репозиториев (§20): открытые задачи связанного
  // проекта — то, что разработчик считает своей работой в этой папке.
  const tasksState = useAsync(
    () => getDesktopClient().invoke<Task[]>("list_tasks").catch(() => [] as Task[]),
    [dataVersion, connection.view.phase],
  );
  useReloadOnStateSnapshot(tasksState.reload);
  const tasks = useMemo(() => tasksState.data ?? [], [tasksState.data]);

  // Переключение между сессиями горячей клавишей (§6.3, §13): список сессий
  // берётся с сервера, выбор мгновенный и не влияет на агентские циклы.
  const switchSessionBy = useCallback((direction: number): void => {
    void (async () => {
      const sessions = await listWorkSessions({ archived: false }).catch(() => [] as WorkSession[]);
      if (sessions.length === 0) return;
      const currentIndex = sessions.findIndex((session) => session.id === activeSessionId);
      const nextIndex =
        currentIndex < 0 ? 0 : (currentIndex + direction + sessions.length) % sessions.length;
      const next = sessions[nextIndex];
      if (next === undefined) return;
      setRoute("sessions");
      setActiveSessionId(next.id);
      setJumpDialogId(undefined);
    })();
  }, [activeSessionId]);

  // Новый диалог из горячей клавиши (§13): открываем раздел агентов и просим
  // экран создать диалог — тем же путём, что и кнопка в интерфейсе.
  const requestNewDialog = useCallback((): void => {
    setRoute("agents");
    requestNewDialogJump();
  }, []);

  // Переход к диалогу из палитры (§13): диалог живёт внутри сессии (§7), поэтому
  // сначала ищем его сессию и открываем рабочее пространство; диалог без сессии
  // (созданный напрямую в разделе агентов) открывается там же, где и раньше.
  const openDialog = useCallback((dialogId: string): void => {
    void (async () => {
      const sessions = await listWorkSessions({ archived: false }).catch(() => [] as WorkSession[]);
      const owner = sessions.find((session) => dialogIdsOf(session).includes(dialogId));
      if (owner !== undefined) {
        setRoute("sessions");
        setActiveSessionId(owner.id);
        setJumpDialogId(dialogId);
        return;
      }
      setRoute("agents");
      requestDialogJump({ taskId: dialogId });
    })();
  }, []);

  // Глобальные хоткеи (§13): поиск/палитра, центр активности, переключение
  // между сессиями, новый диалог и возврат к предыдущему контексту.
  useEffect(() => {
    const mainRoutes = ROUTES.filter((r) => r.kind === "main");
    const onKeyDown = (e: KeyboardEvent) => {
      if (matchHotkey(e, "mod+k")) {
        e.preventDefault();
        setQuickOpen((open) => !open);
        return;
      }
      // Возврат к предыдущему контексту (§13): из открытой сессии — к списку,
      // из другого раздела — к сессиям.
      if (matchHotkey(e, "mod+shift+[") || matchHotkey(e, "mod+arrowleft")) {
        e.preventDefault();
        if (activeSessionId !== undefined) {
          setActiveSessionId(undefined);
          setJumpDialogId(undefined);
        } else {
          setRoute(DEFAULT_ROUTE);
        }
        return;
      }
      // Переключение между сессиями (§6.3): ⌘⇧↑/↓ — предыдущая/следующая.
      if (matchHotkey(e, "mod+shift+arrowup") || matchHotkey(e, "mod+shift+arrowdown")) {
        e.preventDefault();
        const direction = e.key === "ArrowUp" ? -1 : 1;
        switchSessionBy(direction);
        return;
      }
      // Новый диалог (§13) — открывает экран агентов и создаёт диалог.
      if (matchHotkey(e, "mod+shift+o")) {
        e.preventDefault();
        requestNewDialog();
        return;
      }
      if (e.metaKey || e.ctrlKey) {
        const index = ["1", "2", "3", "4", "5", "6", "7", "8"].indexOf(e.key);
        if (index >= 0 && index < mainRoutes.length && !e.shiftKey && !e.altKey) {
          e.preventDefault();
          setRoute(mainRoutes[index].id);
        }
      }
    };
    globalThis.document?.addEventListener("keydown", onKeyDown);
    return () => globalThis.document?.removeEventListener("keydown", onKeyDown);
  }, [activeSessionId, switchSessionBy, requestNewDialog]);

  const onTaskCreated = useCallback(() => {
    setDataVersion((v) => v + 1);
  }, []);

  // Переход из Waiting for Me к карточке вопроса в диалоге (§10):
  // оболочка открывает раздел, экран агентов выбирает диалог и прокручивает.
  useEffect(() => onDialogJump(() => setRoute("agents")), []);
  // Переход «к фоновому рану» (§5): сообщение диалога ведёт прямо в карточку
  // рана — раздел переключается здесь, вкладку и карточку открывает экран
  // агентов (onRunJump там же). Без этого переход срабатывал только когда
  // пользователь уже был на экране агентов.
  useEffect(() => onRunJump(() => setRoute("agents")), []);
  // Переход «к артефакту» (§6.5): раздел «Артефакты», экран выбирает артефакт.
  useEffect(() => onArtifactJump(() => setRoute("artifacts")), []);
  // Переход «к задаче» (§6.5): раздел «Рабочие пространства» (канбан).
  useEffect(() => onTaskJump(() => setRoute("workspaces")), []);

  // Навигация ECP (§8–§10): Live View живёт в Control Room, Target Monitor —
  // в «Средах исполнения»; оболочка переключает раздел по запросу экранов.
  useEffect(() => onLiveView(() => setRoute("controlRoom")), []);
  useEffect(() => onTargetMonitor(() => setRoute("execution")), []);

  // Переход из центра активности в сессию к месту возникновения запроса
  // (§5.4): оболочка переключает раздел, экран сессий открывает сессию.
  useEffect(() => {
    const apply = (jump: { sessionId: string; dialogId?: string }): void => {
      setRoute("sessions");
      setActiveSessionId(jump.sessionId);
      setJumpDialogId(jump.dialogId);
    };
    const pending = consumeSessionJump();
    if (pending !== undefined) apply(pending);
    return onSessionJump(apply);
  }, []);

  const screen = () => {
    switch (route) {
      case "sessions":
        return activeSessionId === undefined ? (
          <SessionsScreen
            projects={projects}
            onOpenSession={(session) => setActiveSessionId(session.id)}
            onOpenActivity={() => setRoute("activity")}
          />
        ) : (
          <SessionWorkspace
            sessionId={activeSessionId}
            projects={projects}
            initialDialogId={jumpDialogId}
            onBack={() => {
              setActiveSessionId(undefined);
              setJumpDialogId(undefined);
            }}
            onOpenArtifact={() => setRoute("artifacts")}
            onOpenActivity={() => setRoute("activity")}
          />
        );
      case "activity":
        return (
          <ActivityCenter
            onOpenSession={(sessionId, dialogId) => {
              setRoute("sessions");
              setActiveSessionId(sessionId);
              setJumpDialogId(dialogId);
            }}
            onOpenArtifact={() => setRoute("artifacts")}
          />
        );
      case "repos":
        return (
          <ReposScreen
            projects={projects}
            tasks={tasks}
            home={home}
            onOpenAgents={() => setRoute("agents")}
            onOpenBoards={() => setRoute("workspaces")}
          />
        );
      case "myday":
        return <MyDayScreen onOpenActivity={() => setRoute("activity")} refreshKey={dataVersion} />;
      case "calendar":
        return <CalendarScreen />;
      case "inbox":
        return <InboxScreen />;
      case "workspaces":
        return <WorkspacesScreen />;
      case "agents":
        return <AgentsScreen />;
      case "artifacts":
        return <ArtifactsScreen />;
      case "controlRoom":
        return <ControlRoomScreen />;
      case "execution":
        return <ExecutionEnvsScreen />;
      case "settings":
        return <SettingsScreen />;
    }
  };

  return (
    <div className="app-shell">
      <Sidebar
        active={route}
        onNavigate={setRoute}
        projects={projects}
        sessionsListVisible={route === "sessions" && activeSessionId === undefined}
        onOpenSession={(session) => {
          setRoute("sessions");
          setActiveSessionId(session.id);
          setJumpDialogId(undefined);
        }}
        pendingDecisions={pendingDecisions}
        activeAgents={counts.activeAgents}
        newInboxItems={counts.newInboxItems}
        connection={connectionView}
        onOpenQuickPanel={() => setQuickOpen(true)}
        onSyncNow={syncNow}
        syncing={syncing}
      />
      <main className="app-content">{screen()}</main>
      <QuickPanel
        open={quickOpen}
        onClose={() => setQuickOpen(false)}
        onNavigate={setRoute}
        counters={{
          activeAgents: counts.activeAgents,
          pendingDecisions,
          unreadNotifications: counts.unreadNotifications,
        }}
        projects={projects}
        onTaskCreated={onTaskCreated}
        onOpenSession={(sessionId) => {
          setRoute("sessions");
          setActiveSessionId(sessionId);
          setJumpDialogId(undefined);
        }}
        onNewDialog={requestNewDialog}
        onOpenActivity={() => setRoute("activity")}
        onOpenArtifact={(artifactId) => requestArtifactJump({ artifactId })}
        onOpenRepos={() => setRoute("repos")}
        onOpenDialog={openDialog}
        onOpenTask={(taskId) => requestTaskJump({ taskId })}
        onOpenRepository={(repositoryId) => {
          setRoute("repos");
          requestRepositoryJump({ repositoryId });
        }}
        activeSessionId={activeSessionId}
        onSessionChanged={onTaskCreated}
      />
    </div>
  );
}
