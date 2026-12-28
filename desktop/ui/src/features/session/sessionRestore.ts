/**
 * Восстановление сессии (§4 переработки Desktop): что изменилось с момента
 * последнего посещения и где продолжать работу.
 *
 * Сбор состояния — формальными механизмами (§8.1): структурированные статусы
 * запусков, work items, запросы к человеку, результаты. Модель здесь не
 * участвует: она не источник истины о состоянии системы, а придумывать факты
 * о завершении цикла или наличии результата ей запрещено (§4.3, §10.4).
 *
 * Резюме строится между двумя состояниями сессии, а не пересказывает
 * последние сообщения диалога (§4.3).
 */

import type {
  AgentRun,
  Artifact,
  HITLRequestWithContext,
  MemberChange,
  Task,
  WorkSession,
} from "../../api/types";
import type { CheckoutChange } from "./checkoutChanges";
import { dialogIdsOf, linksOfKind, taskIdsOf } from "./sessionsModel";

/** Что случилось с момента последнего посещения (§4.1). */
export interface SessionChange {
  /** Ключ вида изменения — по нему UI выбирает формулировку. */
  kind:
    | "run_completed"
    | "run_failed"
    | "run_stopped"
    | "run_running"
    | "run_blocked"
    | "result_appeared"
    | "human_request"
    | "work_item_changed"
    | "decision_made"
    /** Действие другого участника команды (§11.2 «что изменили другие участники»). */
    | "member_action"
    /** Изменение рабочей копии: ветка, новые коммиты (§11 «изменения репозиториев»). */
    | "repository_changed";
  /** О чём изменение: название запуска, результат, вопрос, задача. */
  title: string;
  /** Дополнение человеческим языком (статус, причина, срок). */
  detail?: string;
  /** Когда произошло (ISO) — для порядка и «недавно». */
  at?: string;
  /** Связанная сущность: run id, артефакт, запрос, задача. */
  ref_id?: string;
}

export interface SessionRestoreInput {
  session: WorkSession;
  /** Момент последнего посещения этой сессии этим человеком (ISO). */
  lastSeenAt?: string;
  /** Запуски агентов, известные клиенту. */
  runs?: AgentRun[];
  /** Work items проекта. */
  tasks?: Task[];
  /** Запросы к человеку. */
  hitl?: HITLRequestWithContext[];
  /** Артефакты (результаты работы агентов). */
  artifacts?: Artifact[];
  /** Что изменили другие участники команды (§11.2). */
  memberChanges?: MemberChange[];
  /**
   * Изменения рабочих копий с прошлого осмотра (§11 «изменения репозиториев»):
   * путь копии и что в ней изменилось. Проверяется чтением — ничего не
   * обновляется автоматически (§11.1).
   */
  repositoryChanges?: { path: string; changes: CheckoutChange[] }[];
}

/** Статусы запуска, означающие завершение. */
const RUN_COMPLETED = new Set(["completed", "succeeded"]);
/** Статусы остановки. */
const RUN_STOPPED = new Set(["cancelled", "stopped", "canceled"]);
/** Статусы проблемы. */
const RUN_FAILED = new Set(["failed"]);
/** Статусы блокировки: клиент отдельного статуса не знает, но агент мог
 *  остановиться, дожидаясь человека. */
const RUN_BLOCKED = new Set(["blocked", "waiting", "needs_human"]);
/** Статусы продолжающейся работы. */
const RUN_RUNNING = new Set(["running"]);

function after(moment: string | undefined, since: number): boolean {
  if (since === 0) return true;
  const parsed = Date.parse(moment ?? "");
  return !Number.isNaN(parsed) && parsed > since;
}

/**
 * Собирает изменения сессии с момента последнего посещения (§4.1).
 *
 * Берутся только сущности, связанные с сессией: её диалоги, запуски и work
 * items. Чужие события в резюме сессии не попадают — иначе вместо «что
 * произошло в моей работе» человек читал бы ленту всего проекта.
 */
export function collectSessionChanges(input: SessionRestoreInput): SessionChange[] {
  const since = Date.parse(input.lastSeenAt ?? "") || 0;
  const dialogIds = new Set(dialogIdsOf(input.session));
  const runIds = new Set(linksOfKind(input.session, "run").map((link) => link.ref_id));
  const taskIds = new Set(taskIdsOf(input.session));
  const changes: SessionChange[] = [];

  // Агентские циклы, связанные с сессией: по прямой связи либо через диалог.
  for (const run of input.runs ?? []) {
    const belongs = runIds.has(run.run_id) || (run.task_id !== undefined && (dialogIds.has(run.task_id) || taskIds.has(run.task_id)));
    if (!belongs) continue;
    const status = (run.status ?? "").toLowerCase();
    const title = run.title ?? run.run_id;
    const at = run.completed_at ?? run.started_at;
    if (RUN_COMPLETED.has(status)) {
      if (!after(at, since)) continue;
      changes.push({ kind: "run_completed", title, at, ref_id: run.run_id });
    } else if (RUN_FAILED.has(status)) {
      if (!after(at, since)) continue;
      changes.push({ kind: "run_failed", title, detail: run.error, at, ref_id: run.run_id });
    } else if (RUN_STOPPED.has(status)) {
      if (!after(at, since)) continue;
      changes.push({ kind: "run_stopped", title, at, ref_id: run.run_id });
    } else if (RUN_BLOCKED.has(status)) {
      // Блокировка — текущее состояние, а не событие: показываем всегда,
      // даже если она возникла до последнего посещения.
      changes.push({ kind: "run_blocked", title, at, ref_id: run.run_id });
    } else if (RUN_RUNNING.has(status)) {
      changes.push({ kind: "run_running", title, at, ref_id: run.run_id });
    }
  }

  // Результаты работы агентов, появившиеся в диалогах сессии.
  for (const artifact of input.artifacts ?? []) {
    const dialogId = artifact.agent_task_id ?? artifact.task_id;
    if (dialogId === undefined || !dialogIds.has(dialogId)) continue;
    if (!after(artifact.created_at, since)) continue;
    changes.push({
      kind: "result_appeared",
      title: artifact.title,
      detail: artifact.review_state === "pending" ? "review" : undefined,
      at: artifact.created_at,
      ref_id: artifact.id,
    });
  }

  // Запросы к человеку, возникшие в сессии.
  for (const entry of input.hitl ?? []) {
    const request = entry.request;
    const belongs =
      (request.run_id !== undefined && runIds.has(request.run_id)) ||
      (request.task_id !== undefined && taskIds.has(request.task_id)) ||
      (request.session_id !== undefined && request.session_id === input.session.id);
    if (!belongs) continue;
    const created = request.created_at;
    const state = entry.state;
    if (state === "decided" || state === "cancelled") {
      // Принятое решение — тоже изменение, которое человек пропустил.
      if (!after(created, since)) continue;
      changes.push({ kind: "decision_made", title: request.reason, at: created, ref_id: request.id });
      continue;
    }
    changes.push({ kind: "human_request", title: request.reason, at: created, ref_id: request.id });
  }

  // Work items сессии, изменившиеся с последнего посещения.
  for (const task of input.tasks ?? []) {
    if (!taskIds.has(task.id)) continue;
    if (!after(task.updated_at ?? task.created_at, since)) continue;
    changes.push({
      kind: "work_item_changed",
      title: task.title,
      detail: task.status,
      at: task.updated_at ?? task.created_at,
      ref_id: task.id,
    });
  }

  // Действия других участников команды (§11.2): сессия общая, и человек
  // должен видеть, что в ней делали без него.
  for (const change of input.memberChanges ?? []) {
    const at = change.occurred_at;
    if (!after(at, since)) continue;
    changes.push({
      kind: "member_action",
      title: change.text,
      detail: change.actor,
      at,
      ref_id: change.event_id,
    });
  }

  // Изменения рабочих копий (§11 «изменения репозиториев»): только то, что
  // видно чтением состояния, — ветка и новые коммиты. Локальная работа
  // человека при этом не трогается (§11.1).
  for (const entry of input.repositoryChanges ?? []) {
    for (const change of entry.changes) {
      changes.push({
        kind: "repository_changed",
        title: entry.path,
        detail: change.detail ?? change.kind,
        ref_id: entry.path,
      });
    }
  }

  // Свежее сверху: человек сначала видит то, что произошло последним.
  return changes.sort((a, b) => Date.parse(b.at ?? "") - Date.parse(a.at ?? ""));
}

/** Требует ли изменение внимания человека прямо сейчас. */
export function changeNeedsAttention(change: SessionChange): boolean {
  return change.kind === "human_request" || change.kind === "run_failed" || change.kind === "run_blocked";
}

/** Группировка изменений для сводки (§4.3): что сделали агенты, что ждёт. */
export interface SessionChangeGroups {
  /** Что требует внимания человека. */
  attention: SessionChange[];
  /** Что сделали агенты и что появилось. */
  happened: SessionChange[];
}

export function groupSessionChanges(changes: SessionChange[]): SessionChangeGroups {
  return {
    attention: changes.filter(changeNeedsAttention),
    happened: changes.filter((change) => !changeNeedsAttention(change)),
  };
}

/** Есть ли что показывать в сводке: пустую сводку показывать незачем. */
export function hasSessionChanges(changes: SessionChange[]): boolean {
  return changes.length > 0;
}
