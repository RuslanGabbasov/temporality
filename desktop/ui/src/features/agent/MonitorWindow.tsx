/**
 * Окно наблюдения (§3.3, §8 ТЗ multi-window).
 *
 * Компактная колонка на краю экрана: что требуют решения, что делают агенты,
 * чем это кончилось. Собрана из готовых панелей — центра внимания и работы
 * агентов: отдельный механизм мониторинга не создаётся (§8.5 «использовать
 * существующие данные и события»). Клик по элементу открывает сущность в
 * отдельном окне, не переключая главное (§8.4).
 */

import { useCallback, useEffect, useState } from "react";

import type { WorkSession } from "../../api/types";
import { useReloadOnStateSnapshot } from "../../app/useAsync";
import { openDialogInWindow, openInWindow } from "../../app/openInWindow";
import { listWorkSessions } from "../session/api";
import { AttentionPanel } from "../attention/AttentionPanel";
import { RunsPanel } from "./RunsPanel";
import "./monitor.css";

export function MonitorWindow() {
  // Сессии нужны только для перехода «перейти к агенту»: ран → диалог → сессия.
  const [sessions, setSessions] = useState<WorkSession[]>([]);

  const reload = useCallback(async () => {
    try {
      setSessions(await listWorkSessions());
    } catch {
      // Офлайн: сводка живёт на ренах, переходы к сессии подхватят список позже.
    }
  }, []);

  useEffect(() => {
    void reload();
    const timer = globalThis.setInterval(() => void reload(), 60000);
    return () => globalThis.clearInterval(timer);
  }, [reload]);

  useReloadOnStateSnapshot(() => void reload());

  return (
    <div className="monitor">
      <AttentionPanel
        onOpenSession={(sessionId) => void openInWindow({ kind: "session", entityId: sessionId })}
      />
      <RunsPanel onOpenDialog={(run) => openDialogInWindow(run, sessions)} />
    </div>
  );
}
