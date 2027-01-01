/**
 * Отдельное окно рабочей сессии (§6 ТЗ multi-window).
 *
 * Сценарий 1: WorkSession A в главном окне, WorkSession B — на втором
 * мониторе. Рабочее место ровно то же (`SessionWorkspace`): диалоги, изменения,
 * терминалы — параллельной модели сессии не появляется (§6.6). Окно привязано
 * к своей сессии и не переключается выбором в главном окне (§5), данные при
 * этом общие: перечитка по снимкам State Sync и по событию переоткрытия
 * маршрута (`desktop://window-route`), когда то же окно попросили открыть на
 * другом диалоге.
 */

import { useCallback, useEffect, useState } from "react";

import { getDesktopClient } from "../../api/client";
import type { Project, WorkSession } from "../../api/types";
import { useLocale } from "../../i18n";
import { useReloadOnStateSnapshot } from "../../app/useAsync";
import { listWorkSessions } from "../session/api";
import { useHomeDir } from "../environment/repos/api";
import { saveWorkspaceState, type WorkspaceTab } from "./model";
import { SessionWorkspace } from "./SessionWorkspace";

export interface SessionWindowProps {
  sessionId: string;
  /** Маршрут из payload окна: какой таб и диалог открыть. */
  initialTab?: WorkspaceTab;
  initialDialogId?: string;
}

export function SessionWindow({ sessionId, initialTab, initialDialogId }: SessionWindowProps) {
  const { t } = useLocale();
  const [sessions, setSessions] = useState<WorkSession[] | undefined>();
  const [projects, setProjects] = useState<Project[]>([]);
  const [error, setError] = useState<string | undefined>();
  const home = useHomeDir();
  // Переоткрытие маршрута пересобирает рабочее место: SessionWorkspace читает
  // персистентный таб при монтировании, ключ заставляет его смонтироваться.
  const [viewKey, setViewKey] = useState(0);

  // Маршрут окна применяем до первого рендера: состояние таба персистентно
  // (§4.4), и рабочее место откроется сразу на нужном диалоге/табе.
  useState(() => {
    if (initialTab !== undefined || initialDialogId !== undefined) {
      saveWorkspaceState(sessionId, { tab: initialTab, dialogId: initialDialogId });
    }
    return 0;
  });

  const reload = useCallback(async () => {
    try {
      const loaded = await listWorkSessions();
      setSessions(loaded);
      setError(undefined);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
      // Офлайн-старт не оставляет вечный миг загрузки: показываем честную
      // ошибку, перечитка придёт по снимку State Sync (§16.3).
      setSessions((current) => current ?? []);
    }
  }, [sessionId]);

  useEffect(() => {
    void reload();
  }, [reload]);

  const reloadProjects = useCallback(async () => {
    try {
      setProjects((await getDesktopClient().invoke<Project[]>("list_projects")) ?? []);
    } catch {
      // Подпись проекта появится после следующей перечитки (как в главном окне).
    }
  }, []);

  useEffect(() => {
    void reloadProjects();
  }, [reloadProjects]);

  // Данные общие (§5): снимок State Sync — сигнал перечитать сессию и проекты.
  useReloadOnStateSnapshot(() => {
    void reload();
    void reloadProjects();
  });

  // Повторное «открыть в новом окне» того же окна сессии с другим маршрутом
  // (диалог/таб): Rust шлёт событие — окно переоткрывается на новом месте,
  // как браузер хранилища.
  useEffect(() => {
    const internals = (globalThis as { __TAURI_INTERNALS__?: unknown }).__TAURI_INTERNALS__;
    if (internals === undefined) return;
    let unlisten: (() => void) | null = null;
    let cancelled = false;
    void import("@tauri-apps/api/event")
      .then(({ listen }) =>
        listen<{ kind?: string; entityId?: string; tab?: string | null; dialogId?: string | null }>(
          "desktop://window-route",
          (event) => {
            const payload = event.payload;
            if (payload.kind !== "session" || payload.entityId !== sessionId) return;
            saveWorkspaceState(sessionId, {
              tab: payload.tab === "overview" || payload.tab === "dialog" || payload.tab === "changes" || payload.tab === "terminals" ? payload.tab : undefined,
              dialogId: payload.dialogId ?? undefined,
            });
            setViewKey((key) => key + 1);
          },
        ),
      )
      .then((stop) => {
        if (cancelled) stop?.();
        else unlisten = stop ?? null;
      })
      .catch(() => undefined);
    return () => {
      cancelled = true;
      unlisten?.();
    };
  }, [sessionId]);

  if (sessions === undefined) {
    // Офлайн-старт не оставляет вечный миг загрузки: показываем честную
    // ошибку, перечитка придёт по снимку State Sync (§16.3).
    if (error !== undefined) {
      return (
        <div className="runwindow">
          <div className="error-banner" role="alert">{t("windows.sessionLoadFailed", { error })}</div>
        </div>
      );
    }
    return (
      <div className="runwindow">
        <p className="muted">…</p>
      </div>
    );
  }
  const session = sessions.find((item) => item.id === sessionId);
  if (session === undefined) {
    // Сессия удалена или недоступна — честная ошибка (§10.8), а не пустое
    // окно; причина недоступности точнее «not found».
    const message = error ?? "not found";
    return (
      <div className="runwindow">
        <div className="error-banner" role="alert">{t("windows.sessionLoadFailed", { error: message })}</div>
      </div>
    );
  }
  return (
    <SessionWorkspace
      key={viewKey}
      session={session}
      sessions={sessions}
      projects={projects}
      home={home}
      onSessionChanged={() => void reload()}
    />
  );
}
