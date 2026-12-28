/**
 * Активная рабочая сессия: контекст того, чем человек занят прямо сейчас.
 *
 * Требование продукта: «вся когнитивная сложность вывалена на человека, а ему
 * должно быть без разницы что там с чем связано, он просто начинает работу и
 * это сразу создает сессию предлагая подбирая к ней какое-то подходящее
 * название». Поэтому сессия не выбирается и не называется заранее — она
 * появляется сама, как только начинается работа, и получает имя из того, чем
 * человек занят.
 *
 * Стор живёт на уровне приложения (как activeProject): всем экранам доступен
 * активный контекст без глубоких пропсов, а оболочка и сайдбар показывают и
 * переключают его.
 */

import { useEffect, useState } from "react";

import type { WorkSession } from "../../api/types";
import { getDesktopClient } from "../../api/client";
import { createWorkSession, getWorkSession, listWorkSessions } from "./api";
import { suggestSessionTitle } from "./sessionsModel";

const listeners = new Set<(session: WorkSession | undefined) => void>();
let activeSession: WorkSession | undefined;
let loadPromise: Promise<void> | undefined;

export function getActiveSession(): WorkSession | undefined {
  return activeSession;
}

export function subscribeActiveSession(listener: (session: WorkSession | undefined) => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

function notify(): void {
  for (const listener of [...listeners]) listener(activeSession);
}

/** Запомнить активную сессию: экраны узнают сразу. */
export function setActiveSession(session: WorkSession | undefined): void {
  activeSession = session;
  notify();
}

/**
 * Восстановить активную сессию при старте: последняя неархивная сессия — то,
 * к чему человек возвращается. Явный выбор переживает перезапуск (хранится в
 * настройках), но если его нет — берём самую свежую работу, а не пустоту.
 */
export async function loadActiveSession(): Promise<void> {
  if (loadPromise !== undefined) return loadPromise;
  loadPromise = (async () => {
    try {
      const settings = await getDesktopClient().invoke<{ active_session_id?: string }>("get_settings");
      const remembered = settings?.active_session_id;
      if (remembered !== undefined && remembered !== "") {
        const session = await getWorkSession(remembered).catch(() => undefined);
        if (session !== undefined && session.archived_at === undefined) {
          setActiveSession(session);
          return;
        }
      }
    } catch {
      // настроек нет — подберём по свежести ниже
    }
    try {
      const sessions = await listWorkSessions({ archived: false });
      const latest = [...sessions].sort(
        (a, b) => Date.parse(b.last_activity_at ?? b.updated_at ?? "") - Date.parse(a.last_activity_at ?? a.updated_at ?? ""),
      )[0];
      if (latest !== undefined) setActiveSession(latest);
    } catch {
      // сервер недоступен — активной сессии нет, но это не ошибка UX
    }
  })();
  return loadPromise;
}

/** Смена активной сессии человеком: сохраняется в настройках. */
export async function selectActiveSession(session: WorkSession | undefined): Promise<void> {
  setActiveSession(session);
  try {
    const settings = await getDesktopClient().invoke<Record<string, unknown>>("get_settings");
    await getDesktopClient().invoke("update_settings", {
      settings: { ...settings, active_session_id: session?.id ?? "" },
    });
  } catch {
    // диск недоступен — выбор живёт до перезапуска, это не ошибка UX
  }
}

/**
 * Началась работа — сессия появляется сама. Если активной сессии ещё нет,
 * создаётся новая с именем, подобранным из того, что человек делает; если
 * есть — возвращается она, и работа просто продолжается в ней. Именно так
 * «начинаешь работу» превращается в сессию, а не в форму с обязательным именем.
 */
export async function ensureActiveWorkSession(context: {
  /** Первое, с чего началась работа: сообщение, запрос. */
  firstText?: string;
  /** Рабочая папка, в которой идёт работа (в том числе с git). */
  folder?: string;
  /** Проект, к которому относится работа. */
  projectId?: string;
  projectName?: string;
  /** Агент, с которым идёт работа. */
  agentName?: string;
  /** Явное название — если человек всё-таки ввёл его. */
  explicitTitle?: string;
}): Promise<WorkSession | undefined> {
  const existing = activeSession;
  if (existing !== undefined) return existing;
  const title = suggestSessionTitle({
    explicit: context.explicitTitle,
    firstText: context.firstText,
    folder: context.folder,
    projectName: context.projectName,
    agentName: context.agentName,
    now: new Date(),
  });
  try {
    const created = await createWorkSession({
      title,
      projectId: context.projectId ?? "",
    });
    setActiveSession(created);
    return created;
  } catch {
    // сервер недоступен — работа продолжается без сессии, это не блокирует UX
    return undefined;
  }
}

/** Реактивная подписка компонентов на активную сессию. */
export function useActiveSession(): {
  session: WorkSession | undefined;
  selectSession: (session: WorkSession | undefined) => void;
} {
  const [session, setSession] = useState(activeSession);
  useEffect(() => subscribeActiveSession(setSession), []);
  return {
    session,
    selectSession: (next) => {
      void selectActiveSession(next);
    },
  };
}
