/**
 * Текущий проект пользователя (§5.5): выбор на уровне приложения — контекст
 * для новых задач, сообщений агенту и запуска фоновых работ («проект,
 * привязанный к разговору»). Хранится в настройках (active_project_id),
 * доступен всем экранам без глубоких пропсов.
 */

import { useEffect, useState } from "react";

import type { AppSettings } from "../api/types";
import { getDesktopClient } from "../api/client";

const listeners = new Set<(projectId: string | undefined) => void>();
let activeProjectId: string | undefined;

export function getActiveProjectId(): string | undefined {
  return activeProjectId;
}

export function subscribeActiveProject(
  listener: (projectId: string | undefined) => void,
): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

function notify(): void {
  for (const listener of [...listeners]) listener(activeProjectId);
}

/** Загрузка выбора из настроек при старте приложения. */
export async function loadActiveProject(): Promise<void> {
  try {
    const settings = await getDesktopClient().invoke<AppSettings>("get_settings");
    activeProjectId = settings.active_project_id;
    notify();
  } catch {
    // без настроек остаёмся без проекта — выбор сделает пользователь
  }
}

/** Смена текущего проекта: экраны узнают сразу, настройка сохраняется. */
export async function setActiveProject(projectId: string | undefined): Promise<void> {
  activeProjectId = projectId;
  notify();
  try {
    const settings = await getDesktopClient().invoke<AppSettings>("get_settings");
    const next: AppSettings = { ...settings, active_project_id: projectId };
    await getDesktopClient().invoke("update_settings", { settings: next });
  } catch {
    // диск недоступен — выбор живёт до перезапуска, это не ошибка UX
  }
}

/** Реактивная подписка компонентов на текущий проект. */
export function useActiveProject(): {
  projectId: string | undefined;
  setProject: (projectId: string | undefined) => void;
} {
  const [projectId, setProjectId] = useState(activeProjectId);
  useEffect(() => subscribeActiveProject(setProjectId), []);
  return {
    projectId,
    setProject: (next) => {
      void setActiveProject(next);
    },
  };
}
