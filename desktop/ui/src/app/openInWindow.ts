/**
 * Единое контекстное действие «Открыть в новом окне» (§4 ТЗ multi-window).
 * Панели не знают имён Tauri-команд — только этот шлюз: какой сущности какое
 * окно. Повторное открытие той же сущности переиспользует существующее окно
 * (решает Rust, §4.5), намеренный дубль — forceNew (§4.6).
 *
 * Окно наблюдения — одно на приложение (§3.3): повторный вызов лишь
 * фокусирует существующее.
 */

import { getDesktopClient } from "../api/client";
import type { AgentRun, WorkSession } from "../api/types";
import { pickRecentSession, sessionDialogIds } from "../features/workspace/model";

export interface EntityWindowRequest {
  kind: "review" | "run" | "session";
  /** Идентификатор сущности: артефакт, ран или сессия. */
  entityId: string;
  /** Заголовок окна; без него — «Temporality». */
  title?: string;
  /** Для окна сессии: какой таб открыть (§3.2 «полноценное представление»). */
  tab?: "overview" | "dialog" | "changes" | "terminals";
  /** Для окна сессии: какой диалог выбран. */
  dialogId?: string;
  /** Намеренный дубль: второе окно той же сущности (§4.6, сценарий 4). */
  forceNew?: boolean;
}

export async function openInWindow(request: EntityWindowRequest): Promise<void> {
  try {
    await getDesktopClient().invoke("open_entity_window", {
      kind: request.kind,
      entity_id: request.entityId,
      title: request.title ?? null,
      tab: request.tab ?? null,
      dialog_id: request.dialogId ?? null,
      force_new: request.forceNew ?? false,
    });
  } catch {
    // Команда недоступна (mock-режим без оболочки) — панель продолжает работать.
  }
}

/** Окно наблюдения (§3.3, §8): компактная сводка на краю экрана. */
export async function openMonitorWindow(): Promise<void> {
  try {
    await getDesktopClient().invoke("open_entity_window", {
      kind: "monitor",
      entity_id: "",
    });
  } catch {
    // mock-режим — сводка остаётся в главном окне.
  }
}

/**
 * «Перейти к агенту» из окна наблюдения или окна трассы (§8.4): ран знает
 * диалог-родитель (dialog_id), диалог — сессию (ссылка kind=dialog). Открываем
 * рабочее место сессии в отдельном окне, сразу с этим диалогом, — главное
 * окно при этом не переключается (§5).
 */
export function openDialogInWindow(run: AgentRun, sessions: WorkSession[]): void {
  const dialogId = run.dialog_id ?? "";
  if (dialogId === "") return;
  const owner = sessions.find((session) => sessionDialogIds(session).includes(dialogId));
  const session = owner ?? pickRecentSession(sessions);
  if (session === undefined) return;
  void openInWindow({ kind: "session", entityId: session.id, tab: "dialog", dialogId });
}
