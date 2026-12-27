/**
 * Актуальная картина работы (§8 переработки Desktop): что человек увидит,
 * открыв сессию, вместо истории сообщений.
 *
 * §8.1 прямо требует: сбор состояния выполняется преимущественно формальными
 * механизмами — серверные события, структурированные состояния запусков, Git,
 * work items, история решений, результаты тестов, состояние сред. Здесь
 * собирается именно формальная часть. Модель не определяет состояние системы
 * и не придумывает факты (§10.4); каждый пункт несёт ссылку на свой источник,
 * а предположения отделены от подтверждённых фактов — их здесь нет вовсе.
 */

import type {
  AgentRun,
  Artifact,
  HITLRequestWithContext,
  Task,
  WorkSession,
} from "../../api/types";
import { dialogIdsOf, linksOfKind, taskIdsOf } from "./sessionsModel";

/** Откуда взят пункт картины: ссылка на исходные данные (§8.1). */
export interface StateRef {
  /** Вид источника: run | artifact | request | task | session. */
  kind: "run" | "artifact" | "request" | "task" | "session";
  id: string;
}

export interface SessionStateItem {
  title: string;
  detail?: string;
  ref: StateRef;
  /** Время, если источник его знает. */
  at?: string;
}

/** Актуальное состояние работы сессии (§8). */
export interface SessionWorkState {
  /** Цель и предмет работы — из самой сессии. */
  goal: { title: string; subject?: string; project?: string; saga?: string };
  /** Достигнутые результаты: принятые артефакты и завершённые запуски. */
  results: SessionStateItem[];
  /** Открытые вопросы, на которые ждут человека. */
  openQuestions: SessionStateItem[];
  /** Принятые решения человека. */
  decisions: SessionStateItem[];
  /** Незавершённые work items. */
  unfinishedWork: SessionStateItem[];
  /** Активные агентские циклы. */
  activeRuns: SessionStateItem[];
  /** Результаты, требующие проверки. */
  awaitingReview: SessionStateItem[];
}

const ACTIVE_RUN = new Set(["running", "started"]);
const COMPLETED_RUN = new Set(["completed", "succeeded"]);

function inSessionRuns(runs: AgentRun[] | undefined, session: WorkSession): AgentRun[] {
  const runIds = new Set(linksOfKind(session, "run").map((link) => link.ref_id));
  const dialogIds = new Set(dialogIdsOf(session));
  return (runs ?? []).filter(
    (run) =>
      runIds.has(run.run_id) ||
      (run.task_id !== undefined && (dialogIds.has(run.task_id) || taskIdsOf(session).includes(run.task_id))),
  );
}

/**
 * Собирает актуальное состояние сессии из формальных данных (§8).
 * Пустые разделы остаются пустыми — картина не дорисовывается.
 */
export function buildSessionWorkState(input: {
  session: WorkSession;
  runs?: AgentRun[];
  tasks?: Task[];
  hitl?: HITLRequestWithContext[];
  artifacts?: Artifact[];
  projectName?: string;
  sagaTitle?: string;
}): SessionWorkState {
  const { session } = input;
  const dialogIds = new Set(dialogIdsOf(session));
  const taskIds = new Set(taskIdsOf(session));
  const runs = inSessionRuns(input.runs, session);

  const results: SessionStateItem[] = [];
  for (const run of runs) {
    if (!COMPLETED_RUN.has((run.status ?? "").toLowerCase())) continue;
    results.push({
      title: run.title ?? run.run_id,
      detail: run.status,
      ref: { kind: "run", id: run.run_id },
      at: run.completed_at ?? run.started_at,
    });
  }
  for (const artifact of input.artifacts ?? []) {
    const dialogId = artifact.agent_task_id ?? artifact.task_id;
    if (dialogId === undefined || !dialogIds.has(dialogId)) continue;
    if (artifact.review_state === "approved") {
      results.push({
        title: artifact.title,
        detail: "approved",
        ref: { kind: "artifact", id: artifact.id },
        at: artifact.created_at,
      });
    }
  }

  const openQuestions: SessionStateItem[] = [];
  const decisions: SessionStateItem[] = [];
  for (const entry of input.hitl ?? []) {
    const request = entry.request;
    const belongs =
      (request.run_id !== undefined && runs.some((run) => run.run_id === request.run_id)) ||
      (request.task_id !== undefined && taskIds.has(request.task_id)) ||
      (request.session_id !== undefined && request.session_id === session.id);
    if (!belongs) continue;
    const item: SessionStateItem = {
      title: request.reason,
      ref: { kind: "request", id: request.id },
      at: request.created_at,
    };
    if (entry.state === "pending" || entry.state === "deferred") openQuestions.push(item);
    else if (entry.state === "decided") decisions.push(item);
  }

  const unfinishedWork: SessionStateItem[] = (input.tasks ?? [])
    .filter((task) => taskIds.has(task.id) && task.status !== "completed" && task.status !== "cancelled")
    .map((task) => ({
      title: task.title,
      detail: task.status,
      ref: { kind: "task" as const, id: task.id },
      at: task.updated_at ?? task.created_at,
    }));

  const activeRuns: SessionStateItem[] = runs
    .filter((run) => ACTIVE_RUN.has((run.status ?? "").toLowerCase()))
    .map((run) => ({
      title: run.title ?? run.run_id,
      detail: run.status,
      ref: { kind: "run" as const, id: run.run_id },
      at: run.started_at,
    }));

  const awaitingReview: SessionStateItem[] = (input.artifacts ?? [])
    .filter((artifact) => {
      const dialogId = artifact.agent_task_id ?? artifact.task_id;
      return dialogId !== undefined && dialogIds.has(dialogId) && artifact.review_state === "pending";
    })
    .map((artifact) => ({
      title: artifact.title,
      ref: { kind: "artifact" as const, id: artifact.id },
      at: artifact.created_at,
    }));

  return {
    goal: {
      title: session.title,
      subject: session.description,
      project: input.projectName,
      saga: input.sagaTitle,
    },
    results,
    openQuestions,
    decisions,
    unfinishedWork,
    activeRuns,
    awaitingReview,
  };
}

/** Есть ли что показать помимо цели: пустые разделы не рисуются. */
export function hasWorkStateDetails(state: SessionWorkState): boolean {
  return (
    state.results.length > 0 ||
    state.openQuestions.length > 0 ||
    state.decisions.length > 0 ||
    state.unfinishedWork.length > 0 ||
    state.activeRuns.length > 0 ||
    state.awaitingReview.length > 0
  );
}

// --- Компактная сводка сессии (§7.3) ---------------------------------------

/**
 * Часть сводки сессии (§7.3 ТЗ next-ux-refactoring).
 *
 * ТЗ требует, чтобы человек быстро понимал: над чем идёт работа, что уже
 * сделано, что выполняется сейчас, какие вопросы открыты, какие результаты
 * появились и где требуется участие — и чтобы это была компактная смысловая
 * сводка, а не набор технических панелей (§2.3). Отсюда две группы: что
 * происходит само и что требует человека. Счётчики не пересекаются: одно и
 * то же состояние не считается дважды и не показывается в двух местах
 * (§12.3).
 */
export type DigestPartKind = "running" | "done" | "blocked" | "questions" | "review";

export interface DigestPart {
  kind: DigestPartKind;
  count: number;
}

export interface SessionDigest {
  /** Что происходит без участия человека: выполняется, готово. */
  progress: DigestPart[];
  /** Что требует участия человека: проблема, вопрос, результат на проверке. */
  attention: DigestPart[];
}

const RUNNING_DIALOG = new Set(["running", "waiting"]);
const BLOCKED_DIALOG = new Set(["blocked", "failed"]);
const ACTIVE_RUN_STATUS = new Set(["running", "started"]);
const BLOCKED_RUN_STATUS = new Set(["blocked", "failed"]);

/**
 * Собирает компактную сводку сессии (§7.3) из уже загруженных данных.
 *
 * Диалог и его фоновый запуск — одна и та же работа, поэтому запуск,
 * привязанный к считанному диалогу, повторно не учитывается: иначе сводка
 * показывала бы «выполняется 2» там, где работа одна. Порядок в группе
 * внимания повторяет приоритет §9.4: сначала проблема, затем вопрос к
 * человеку, затем результат, ждущий проверки.
 */
export function buildSessionDigest(input: {
  state?: SessionWorkState;
  /** Диалоги сессии: их состояния — часть актуальной картины. */
  dialogs?: { id: string; status: string }[];
  /** Запуски сессии — чтобы не считать дважды работу, идущую в диалоге. */
  runs?: { run_id: string; task_id?: string; status?: string }[];
}): SessionDigest {
  const dialogs = input.dialogs ?? [];
  const runs = input.runs ?? [];

  const runningDialogs = dialogs.filter((dialog) => RUNNING_DIALOG.has((dialog.status ?? "").toLowerCase()));
  const blockedDialogs = dialogs.filter((dialog) => BLOCKED_DIALOG.has((dialog.status ?? "").toLowerCase()));
  const runningDialogIds = new Set(runningDialogs.map((dialog) => dialog.id));
  const blockedDialogIds = new Set(blockedDialogs.map((dialog) => dialog.id));

  const looseRuns = (statuses: Set<string>, dialogIds: Set<string>): number =>
    runs.filter((run) => {
      if (!statuses.has((run.status ?? "").toLowerCase())) return false;
      return run.task_id === undefined || !dialogIds.has(run.task_id);
    }).length;

  const running = runningDialogs.length + looseRuns(ACTIVE_RUN_STATUS, runningDialogIds);
  const blocked = blockedDialogs.length + looseRuns(BLOCKED_RUN_STATUS, blockedDialogIds);
  const done = input.state?.results.length ?? 0;
  const questions = input.state?.openQuestions.length ?? 0;
  const review = input.state?.awaitingReview.length ?? 0;

  const progress: DigestPart[] = [];
  if (running > 0) progress.push({ kind: "running", count: running });
  if (done > 0) progress.push({ kind: "done", count: done });

  const attention: DigestPart[] = [];
  if (blocked > 0) attention.push({ kind: "blocked", count: blocked });
  if (questions > 0) attention.push({ kind: "questions", count: questions });
  if (review > 0) attention.push({ kind: "review", count: review });

  return { progress, attention };
}

/** Есть ли что показать в сводке: пустая сводка не рисуется (§12.2). */
export function hasDigestContent(digest: SessionDigest | undefined): boolean {
  return digest !== undefined && (digest.progress.length > 0 || digest.attention.length > 0);
}
