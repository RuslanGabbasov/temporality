/**
 * Шлюз Waiting for Me к Rust Core (§11.3): агрегация источников и команды решений.
 * Недоступные команды (dev/mock-режим) не блокируют UI — применяется локальный фолбэк.
 */

import { getDesktopClient, isMockMode } from "../../api/client";
import type {
  Artifact,
  ArtifactReviewCommand,
  HITLDecision,
  HitlOutcome,
  Notification,
  Task,
} from "../../api/types";
import { demoArtifacts } from "../agent/fixtures";
import { applyReview } from "../agent/api";
import type { HitlItem } from "./logic";

export interface WaitingSourceData {
  hitl: HitlItem[];
  artifacts: Artifact[];
  tasks: Task[];
  notifications: Notification[];
}

export async function loadWaitingData(): Promise<WaitingSourceData> {
  const client = getDesktopClient();
  const [hitl, artifacts, tasks, notifications] = await Promise.all([
    client
      .invoke<{ request: HitlItem["request"]; state: HitlItem["state"] }[]>("list_hitl_requests")
      .then((items) => (items ?? []) as HitlItem[])
      .catch(() => [] as HitlItem[]),
    client
      .invoke<Artifact[]>("list_artifacts")
      .then((raw) => {
        const list = raw ?? [];
        return list.length === 0 && isMockMode() ? demoArtifacts() : list;
      })
      .catch(() => (isMockMode() ? demoArtifacts() : [])),
    client
      .invoke<Task[]>("list_tasks")
      .then((list) => list ?? [])
      .catch(() => [] as Task[]),
    client
      .invoke<Notification[]>("list_notifications")
      .then((list) => list ?? [])
      .catch(() => [] as Notification[]),
  ]);
  return { hitl, artifacts, tasks, notifications };
}

/** Решение по HITL-запросу (§8.4). Возвращает false, если команда недоступна. */
export async function decideRequest(decision: HITLDecision): Promise<boolean> {
  try {
    await getDesktopClient().invoke("decide_hitl", { cmd: { decision } });
    return true;
  } catch {
    return false; // вызывающий применяет решение локально (стейт обновится сразу)
  }
}

/**
 * Решение по HITL с честным исходом (H-07..H-09): `applied` — сервер принял
 * решение; `stale`/`missing` — запрос уже закрыт или неизвестен (нужно
 * показать причину и перечитать состояние); `queued` — решение ждёт связи и
 * НЕ считается принятым; `unavailable` — состояние неизвестно, ответ не
 * потерян: вызывающий может повторить отправку (идемпотентность — серверная).
 */
export async function respondRequest(decision: HITLDecision): Promise<HitlOutcome> {
  return await getDesktopClient().invoke<HitlOutcome>("respond_to_hitl", { cmd: { decision } });
}

/**
 * Отложить решение (§8.5): срок возврата в работу передаётся в дескрипторе
 * запроса и отслеживается клиентом; истечение срока не разрешает запрос.
 */
export async function deferRequest(requestId: string): Promise<boolean> {
  try {
    await getDesktopClient().invoke("defer_hitl", { requestId, request_id: requestId });
    return true;
  } catch {
    return false;
  }
}

/** Быстрое действие по артефакту из Waiting for Me (§6.5). */
export async function reviewArtifactQuick(
  artifact: Artifact,
  action: ArtifactReviewCommand["action"],
): Promise<Artifact> {
  const cmd: ArtifactReviewCommand = {
    artifact_id: artifact.id,
    version_id: artifact.current_version,
    action,
  };
  try {
    return (await getDesktopClient().invoke<Artifact>("review_artifact", { cmd })) ?? applyReview(artifact, action);
  } catch {
    return applyReview(artifact, action);
  }
}

/**
 * Отдельное окно согласования (многооконность): артефакт открывается не в
 * «куцем» блоке очереди, а в собственном окне без навигационных панелей —
 * с тулбаром «прочитать — расставить примечания — согласовать — закрыть».
 * Окно одно на артефакт: повторный клик лишь фокусирует существующее.
 */
export async function openReviewWindow(artifactId: string, title?: string): Promise<void> {
  try {
    await getDesktopClient().invoke("open_artifact_review", { artifact_id: artifactId, title: title ?? null });
  } catch {
    // команда недоступна (mock-режим) — очередь продолжает работать как была
  }
}

/** Завершить обязательство прямо из Waiting for Me. */
export async function completeTask(taskId: string): Promise<void> {
  try {
    await getDesktopClient().invoke("update_task", {
      cmd: { task_id: taskId, status: "completed" },
    });
  } catch {
    // команда недоступна — локальное состояние обновит стейт
  }
}

/** Отметить уведомление прочитанным. */
export async function markNoticeRead(notificationId: string): Promise<void> {
  try {
    await getDesktopClient().invoke("mark_notification_read", { notification_id: notificationId });
  } catch {
    // команда недоступна — локальное состояние обновит стейт
  }
}
