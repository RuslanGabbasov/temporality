/**
 * Оболочка рабочего места разработчика (§5 ТЗ next-ux-refactoring2).
 *
 * Приложение состоит из двух областей, а не из дерева разделов:
 *
 *   рейка рабочих сессий  |  рабочее пространство активной сессии
 *
 * Всё остальное — очередь внимания и настройки — открывается поверх рабочего
 * места и закрывается обратно в работу. Отдельных «разделов» (календарь, мой
 * день, канбан, центр управления исполнением) в Desktop больше нет: ТЗ §10
 * прямо выводит их из приоритета, а §2.3 запрещает интерфейс из равноправных
 * панелей.
 */

import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import type { Project, WorkSession } from "../api/types";
import { getDesktopClient } from "../api/client";
import { matchHotkey } from "../design";

import { SessionRail, type RailArea } from "./SessionRail";
import { useConnectionStatus } from "./connection";
import { applyUiPreferences } from "./uiPreferences";
import { TRAY_NAVIGATE_EVENT, TRAY_NEW_SESSION_EVENT, trayNavigateTarget } from "./trayNavigation";
import { AttentionPanel } from "../features/attention/AttentionPanel";
import { useAttentionCount } from "../features/attention/store";
import { SessionWorkspace } from "../features/workspace/SessionWorkspace";
import { SettingsPanel } from "../features/settings/SettingsPanel";
import { RunsPanel } from "../features/agent/RunsPanel";
import { loadAgentRuns } from "../features/agent/api";
import { parseNotificationLink, subscribeNotificationOpen } from "../features/notifications/navigation";
import type { AgentRun } from "../api/types";
import { useReloadOnReconnect, useReloadOnStateSnapshot } from "./useAsync";
import { EmptyWorkspace } from "../features/workspace/EmptyWorkspace";
import { createWorkSession, deleteWorkSession, listWorkSessions } from "../features/session/api";
import { suggestSessionTitle } from "../features/session/sessionsModel";
import { onSessionJump } from "../features/session/navigation";
import { attachCheckout, forgetSessionLocally, saveWorkspaceState, sessionDialogIds, sessionWorkingFolder } from "../features/workspace/model";
import { DeleteSessionDialog } from "../features/workspace/DeleteSessionDialog";
import { useHomeDir } from "../features/environment/repos/api";

export function AppShell() {
  const [sessions, setSessions] = useState<WorkSession[]>([]);
  const [projects, setProjects] = useState<Project[]>([]);
  const [sessionsLoading, setSessionsLoading] = useState(true);
  // Активная сессия — центр приложения: она восстанавливается при запуске и
  // меняется мгновенно, не влияя на агентские циклы (§4.3).
  const [activeSessionId, setActiveSessionId] = useState<string | undefined>();
  // Три области приложения — табы рейки: рабочее место сессии, центр
  // внимания, работа агентов. Ровно одна активна в любой момент (это и есть
  // табы, а не модальные панели: переключение, без «закрыть»); поэтому — одно
  // значение, а не пара флагов, которую приходится гасить вручную.
  const [area, setArea] = useState<RailArea>("workspace");
  const [runs, setRuns] = useState<AgentRun[]>([]);
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [creating, setCreating] = useState(false);
  const [error, setError] = useState<string | undefined>();
  // Удаление сессии спрашивает подтверждение: действие необратимо и общее для
  // всей команды (§5.1 ТЗ).
  const [deleting, setDeleting] = useState<WorkSession | undefined>();
  const [deleteBusy, setDeleteBusy] = useState(false);
  const [deleteError, setDeleteError] = useState<string | undefined>();

  const connection = useConnectionStatus();
  const attentionCount = useAttentionCount();
  const home = useHomeDir();
  const runningCount = useMemo(() => runs.filter((run) => run.status === "running").length, [runs]);

  // Идущие запуски видны цифрой в рейке: человек должен знать, что агенты
  // работают, не открывая для этого отдельный экран.
  useEffect(() => {
    let cancelled = false;
    const read = (): void => {
      void loadAgentRuns()
        .then((list) => {
          if (!cancelled) setRuns(list);
        })
        .catch(() => undefined);
    };
    read();
    const timer = globalThis.setInterval(read, 20000);
    return () => {
      cancelled = true;
      globalThis.clearInterval(timer);
    };
  }, []);

  const reloadSessions = useCallback(async (): Promise<WorkSession[]> => {
    try {
      const loaded = await listWorkSessions({ archived: false });
      setSessions(loaded);
      setError(undefined);
      return loaded;
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
      return [];
    } finally {
      setSessionsLoading(false);
    }
  }, []);

  // Проекты — только для подписи работы в рабочем месте, не для навигации.
  const reloadProjects = useCallback(async (): Promise<void> => {
    try {
      const list = await getDesktopClient().invoke<Project[]>("list_projects");
      setProjects(list ?? []);
    } catch {
      // Ошибка загрузки проектов не должна мешать работе: подпись появится
      // после следующей перезагрузки (при восстановлении связи).
    }
  }, []);

  useEffect(() => {
    // Тема и локаль — из сохранённого выбора, затем из настроек приложения.
    applyUiPreferences();
    void getDesktopClient()
      .invoke<{ theme?: string; language?: string }>("get_settings")
      .then((settings) => applyUiPreferences(settings))
      .catch(() => undefined);
    void reloadProjects();
  }, [reloadProjects]);

  // Последняя активная сессия восстанавливается (§13.E): приложение возвращает
  // человека туда, где он работал, а не в пустой список. Выбор уже сделанный
  // пользователем не перебивается — восстановление только заполняет пустоту.
  const restoreActiveSession = useCallback(
    (loaded: WorkSession[]) => {
      if (activeSessionId !== undefined) return;
      const remembered = loadRememberedSession();
      const restored =
        loaded.find((session) => session.id === remembered) ?? pickMostRecent(loaded);
      if (restored !== undefined) setActiveSessionId(restored.id);
    },
    [activeSessionId],
  );

  useEffect(() => {
    void reloadSessions().then(restoreActiveSession);
  }, [reloadSessions, restoreActiveSession]);

  // Офлайн-старт не должен оставлять пустой рейк навсегда: при первом
  // подключении, при каждом повторном рукопожатии и при доезде снимка State
  // Sync списки перечитываются с сервера (§16.3, R-10/R-11). Повторные
  // перезагрузки дешёвые (GET), дубли между сигналами не вредят.
  const reloadAfterSync = useCallback(() => {
    void reloadSessions().then(restoreActiveSession);
    void reloadProjects();
  }, [reloadSessions, restoreActiveSession, reloadProjects]);

  const connectionState = connection.status?.connection_state;
  const prevConnectionStateRef = useRef<string | undefined>(undefined);
  useEffect(() => {
    const was = prevConnectionStateRef.current;
    prevConnectionStateRef.current = connectionState;
    if (connectionState === "connected" && was !== "connected") reloadAfterSync();
  }, [connectionState, reloadAfterSync]);
  useReloadOnReconnect(reloadAfterSync);
  useReloadOnStateSnapshot(reloadAfterSync);

  useEffect(() => {
    if (activeSessionId === undefined) return;
    rememberSession(activeSessionId);
  }, [activeSessionId]);

  // Переход к месту события из очереди внимания (§5.3): очередь открывает
  // нужную сессию и диалог, а не заставляет искать источник вручную.
  useEffect(
    () =>
      onSessionJump((jump) => {
        setArea("workspace");
        setActiveSessionId(jump.sessionId);
      }),
    [],
  );

  // Таб сессии: открывает её рабочее место — из какой бы области ни был
  // совершен переход.
  const openSession = useCallback((sessionId: string) => {
    setArea("workspace");
    setSettingsOpen(false);
    setActiveSessionId(sessionId);
  }, []);

  const switchBy = useCallback(
    (direction: number) => {
      if (sessions.length === 0) return;
      const index = sessions.findIndex((session) => session.id === activeSessionId);
      const next = sessions[(Math.max(index, 0) + direction + sessions.length) % sessions.length];
      if (next !== undefined) openSession(next.id);
    },
    [sessions, activeSessionId, openSession],
  );

  // Новая сессия без мастера (§9.1): название подбирается из того, чем человек
  // занят, — работа начинается сразу.
  const createSession = useCallback(
    async (title?: string) => {
      setCreating(true);
      try {
        // Название подбирается из того, чем человек занят, а не из домашнего
        // каталога: сессия «dev» — не название работы. Если явного имени нет,
        // получается название по дате, и его можно уточнить позже (§5.1).
        const session = await createWorkSession({
          title: suggestSessionTitle({ explicit: title, firstText: title }),
          projectId: undefined,
        });
        await reloadSessions();
        openSession(session.id);
      } catch (err) {
        setError(err instanceof Error ? err.message : String(err));
      } finally {
        setCreating(false);
      }
    },
    [reloadSessions, openSession],
  );

  const askDelete = useCallback((session: WorkSession) => {
    setDeleteError(undefined);
    setDeleting(session);
  }, []);

  const confirmDelete = useCallback(async () => {
    if (deleting === undefined || deleteBusy) return;
    setDeleteBusy(true);
    try {
      await deleteWorkSession(deleting.id);
      // Локальное состояние удалённой сессии забывается: новая сессия не
      // должна унаследовать чужие каталоги и вкладки.
      forgetSessionLocally(deleting.id);
      const rest = await reloadSessions();
      if (activeSessionId === deleting.id) {
        const next = pickMostRecent(rest);
        setActiveSessionId(next?.id);
      }
      setDeleting(undefined);
      setDeleteError(undefined);
    } catch (err) {
      // Диалог остаётся открытым: причина должна быть там, где действие, а не
      // на баннере под затемнением модального окна. Если сессии на сервере уже
      // нет (удаление прошло, но ответ потерялся) — закрываем и освобождаем
      // рабочее место; нет и списка — оставляем диалог с ошибкой.
      setDeleteError(err instanceof Error ? err.message : String(err));
      let rest: WorkSession[] | undefined;
      try {
        rest = await listWorkSessions({ archived: false });
      } catch {
        rest = undefined;
      }
      if (rest !== undefined && !rest.some((session) => session.id === deleting.id)) {
        setSessions(rest);
        setActiveSessionId((current) => (current === deleting.id ? pickMostRecent(rest)?.id : current));
        setDeleting(undefined);
        setError(err instanceof Error ? err.message : String(err));
      }
    } finally {
      setDeleteBusy(false);
    }
  }, [deleting, deleteBusy, reloadSessions, activeSessionId]);

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      // ⌘1 / ⌘2 / ⌘3 — три таба рейки: рабочее место, центр внимания, работа
      // агентов. Прямое переключение (повторное нажатие уже активного таба
      // ничего не меняет), ⌘1 заодно убирает настройки.
      if (matchHotkey(event, "mod+1") || matchHotkey(event, "mod+2") || matchHotkey(event, "mod+3")) {
        event.preventDefault();
        setArea(event.key === "1" ? "workspace" : event.key === "2" ? "attention" : "runs");
        if (event.key === "1") setSettingsOpen(false);
        return;
      }
      if (matchHotkey(event, "mod+shift+arrowup") || matchHotkey(event, "mod+shift+arrowdown")) {
        event.preventDefault();
        switchBy(event.key === "ArrowUp" ? -1 : 1);
        return;
      }
      if (matchHotkey(event, "mod+n") || matchHotkey(event, "mod+shift+o")) {
        event.preventDefault();
        void createSession();
        return;
      }
      if (event.key === "Escape") {
        if (settingsOpen) setSettingsOpen(false);
        // Escape на табе внимания/ранов — как закрыть вкладку: возврат к работе.
        else if (area !== "workspace") setArea("workspace");
      }
    };
    globalThis.document?.addEventListener("keydown", onKeyDown);
    return () => globalThis.document?.removeEventListener("keydown", onKeyDown);
  }, [switchBy, createSession, area, settingsOpen]);

  const activeSession = useMemo(
    () => sessions.find((session) => session.id === activeSessionId),
    [sessions, activeSessionId],
  );

  // «Открыть диалог» из панели ранов (§8.2 «перейти к агенту»): ран знает
  // диалог-родитель (dialog_id), диалог — сессию (ссылка kind=dialog).
  // Рабочее место открывается сразу с этим диалогом выбранным: состояние
  // персистентно (§4.4), поэтому достаточно записать его до смены сессии.
  const openRunDialog = useCallback(
    (run: AgentRun) => {
      const dialogId = run.dialog_id ?? "";
      if (dialogId === "") return;
      const owner = sessions.find((session) => sessionDialogIds(session).includes(dialogId));
      const target = owner ?? activeSession ?? pickMostRecent(sessions);
      if (target === undefined) return;
      saveWorkspaceState(target.id, { tab: "dialog", dialogId });
      setArea("workspace");
      setActiveSessionId(target.id);
    },
    [sessions, activeSession],
  );

  // Нажали на уведомление о работе агента — открываем то, о чём оно было.
  // О локальной операции говорит «Работа агентов» с её трассой, о запросе
  // решения — «Центр внимания» (§5.3 «вернуться к месту возникновения события»).
  useEffect(
    () =>
      subscribeNotificationOpen((link) => {
        const target = parseNotificationLink(link);
        if (target === null) return;
        if (target.requestId !== undefined) {
          setArea("attention");
          return;
        }
        setArea("runs");
      }),
    [],
  );

  // Трей — продолжение рейки: его кнопки ведут в те же области, а числа в
  // нём — те же, что здесь (см. src-tauri/src/tray.rs). Слушатели живут вне
  // Tauri: в браузерной разработке трея нет, и подписываться не к кому.
  useEffect(() => {
    let cancelled = false;
    const stops: Array<() => void> = [];
    void (async () => {
      try {
        const { listen } = await import("@tauri-apps/api/event");
        if (cancelled) return;
        const stopNavigate = await listen<string>(TRAY_NAVIGATE_EVENT, (event) => {
          const target = trayNavigateTarget(event.payload);
          if (target === "settings") setSettingsOpen(true);
          else if (target !== null) setArea(target);
        });
        if (cancelled) {
          stopNavigate();
          return;
        }
        stops.push(stopNavigate);
        const stopNewSession = await listen(TRAY_NEW_SESSION_EVENT, () => {
          setArea("workspace");
          void createSession();
        });
        if (cancelled) {
          stopNewSession();
          return;
        }
        stops.push(stopNewSession);
      } catch {
        // Вне Tauri канала событий нет — трей существует только в приложении.
      }
    })();
    return () => {
      cancelled = true;
      for (const stop of stops) stop();
    };
  }, [createSession]);

  // Трей показывает те же счётчики, что рейка: гоним их в оболочку при каждом
  // изменении. В dev-режиме команды нет — ошибка глушится, трей там не нужен.
  useEffect(() => {
    void getDesktopClient()
      .invoke("tray_set_counts", { attention: attentionCount, running: runningCount })
      .catch(() => undefined);
  }, [attentionCount, runningCount]);

  return (
    <div className="workbench">
      <SessionRail
        sessions={sessions}
        loading={sessionsLoading}
        activeSessionId={activeSessionId}
        attentionCount={attentionCount}
        area={area}
        runningCount={runningCount}
        connection={connection.view}
        creating={creating}
        onOpenSession={openSession}
        onDeleteSession={askDelete}
        onCreateSession={(title) => void createSession(title)}
        onSelectArea={setArea}
        onOpenSettings={() => setSettingsOpen(true)}
      />
      <main className="workbench__main">
        {error !== undefined && (
          <div className="error-banner" role="alert">
            {error}
          </div>
        )}
        {area === "runs" ? (
          <RunsPanel onOpenDialog={openRunDialog} />
        ) : area === "attention" ? (
          <AttentionPanel onOpenSession={openSession} />
        ) : activeSession !== undefined ? (
          <SessionWorkspace
            key={activeSession.id}
            session={activeSession}
            sessions={sessions}
            projects={projects}
            home={home}
            onSessionChanged={() => void reloadSessions()}
            onDelete={askDelete}
          />
        ) : (
          <EmptyWorkspace creating={creating} onCreate={() => void createSession()} />
        )}
      </main>
      {settingsOpen && <SettingsPanel onClose={() => setSettingsOpen(false)} />}
      {deleting !== undefined && (
        <DeleteSessionDialog
          session={deleting}
          dialogCount={sessionDialogIds(deleting).length}
          busy={deleteBusy}
          error={deleteError}
          onConfirm={() => void confirmDelete()}
          onCancel={() => setDeleting(undefined)}
        />
      )}
    </div>
  );
}

// --- Какая сессия была открыта в прошлый раз (§13.E) ----------------------
//
// Хранится отдельно от AppSettings: это свойство машины и человека, а не общая
// настройка приложения. Раньше активная сессия писалась в настройку
// `active_session_id`, которой в модели Rust просто нет, — и выбор терялся при
// каждом запуске.

const ACTIVE_KEY = "temporality.desktop.workspace.active-session";

function loadRememberedSession(): string | undefined {
  try {
    return globalThis.localStorage?.getItem(ACTIVE_KEY) ?? undefined;
  } catch {
    return undefined;
  }
}

function rememberSession(sessionId: string): void {
  try {
    globalThis.localStorage?.setItem(ACTIVE_KEY, sessionId);
  } catch {
    // Недоступное хранилище не ломает работу.
  }
}

function pickMostRecent(sessions: WorkSession[]): WorkSession | undefined {
  const byActivity = [...sessions].sort(
    (a, b) =>
      Date.parse(b.last_activity_at ?? b.updated_at ?? b.created_at) -
      Date.parse(a.last_activity_at ?? a.updated_at ?? a.created_at),
  );
  return byActivity[0];
}

/** Рабочая копия сессии на этой машине — привязка для локального исполнения. */
export function rememberCheckout(sessionId: string, path: string): void {
  attachCheckout(sessionId, path);
}

export { sessionWorkingFolder };
