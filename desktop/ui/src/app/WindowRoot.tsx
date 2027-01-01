/**
 * Корень окна по его роли (многооконность рабочего места): главное приложение,
 * отдельное окно согласования артефакта или браузер хранилища. Роль приходит
 * из Tauri (label окна + payload), вне Tauri окно всегда главное.
 */

import { useEffect, useState } from "react";

import { getDesktopClient } from "../api/client";
import { App } from "../App";
import { MonitorWindow } from "../features/agent/MonitorWindow";
import { RunWindow } from "../features/agent/RunWindow";
import { ReviewWindow } from "../features/attention/ReviewWindow";
import { SessionWindow } from "../features/workspace/SessionWindow";
import { StorageWindow } from "../features/storage/StorageWindow";
import { applyUiPreferences } from "./uiPreferences";
import { resolveWindowRoute, type WindowRoute } from "./windowRoute";

export function WindowRoot() {
  const [route, setRoute] = useState<WindowRoute | null>(null);

  useEffect(() => {
    let cancelled = false;
    void resolveWindowRoute().then((resolved) => {
      if (!cancelled) setRoute(resolved);
    });
    return () => {
      cancelled = true;
    };
  }, []);

  // Тема и локаль дочерних окон: applyUiPreferences() зовётся только в AppShell
  // главного окна, а окнам согласования и хранилища без него не достаются
  // переменные темы — все var(--color-*) остаются неопределёнными и интерфейс
  // рисуется дефолтами браузера. Двойной вызов в главном окне безвреден.
  useEffect(() => {
    if (route === null || route.kind === "main") return;
    applyUiPreferences();
    void getDesktopClient()
      .invoke<{ theme?: string; language?: string }>("get_settings")
      .then((settings) => applyUiPreferences(settings))
      .catch(() => undefined);
  }, [route]);

  // Роль ещё определяется (invoke в Tauri асинхронный) — миг пустого окна
  // дешевле мига главного приложения, мелькающего перед нужным экраном.
  if (route === null) return null;
  if (route.kind === "review") return <ReviewWindow artifactId={route.artifactId} />;
  if (route.kind === "storage") {
    return <StorageWindow initial={{ project: route.project, area: route.area, path: route.path }} />;
  }
  if (route.kind === "run") return <RunWindow runId={route.runId} />;
  if (route.kind === "session") {
    return (
      <SessionWindow sessionId={route.sessionId} initialTab={route.tab} initialDialogId={route.dialogId} />
    );
  }
  if (route.kind === "monitor") return <MonitorWindow />;
  return <App />;
}
