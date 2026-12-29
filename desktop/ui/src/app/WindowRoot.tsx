/**
 * Корень окна по его роли (многооконность рабочего места): главное приложение,
 * отдельное окно согласования артефакта или браузер хранилища. Роль приходит
 * из Tauri (label окна + payload), вне Tauri окно всегда главное.
 */

import { useEffect, useState } from "react";

import { App } from "../App";
import { ReviewWindow } from "../features/attention/ReviewWindow";
import { StorageWindow } from "../features/storage/StorageWindow";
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

  // Роль ещё определяется (invoke в Tauri асинхронный) — миг пустого окна
  // дешевле мига главного приложения, мелькающего перед нужным экраном.
  if (route === null) return null;
  if (route.kind === "review") return <ReviewWindow artifactId={route.artifactId} />;
  if (route.kind === "storage") {
    return <StorageWindow initial={{ project: route.project, area: route.area, path: route.path }} />;
  }
  return <App />;
}
