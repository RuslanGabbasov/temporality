/**
 * Агрегация Waiting for Me (§6.5): все действия, требующие участия пользователя,
 * из разных источников — HITL-решения, согласования артефактов, обязательства без
 * движения и критические уведомления. Чистые функции — покрыты vitest.
 */

import type {
  Artifact,
  HITLRequest,
  HITLRequestState,
  Notification,
  PolicyDecision,
  RiskLevel,
  Task,
} from "../../api/types";
import type { HitlItem } from "./logic";
import { isCritical, resolveState } from "./logic";
import { t } from "../../i18n";
import type { MessageKey } from "../../i18n";

export type WaitingKind = "hitl" | "artifact_review" | "obligation" | "notice";

export interface WaitingItem {
  id: string;
  kind: WaitingKind;
  title: string;
  detail?: string;
  created_at: string;
  deadline?: string;
  critical: boolean;
  risk?: RiskLevel;
  /** Локальный срок отложенного решения (§8.5); undefined — не отложено. */
  deferred_until?: string;
  /** Уже решено / отменено (показывается только при showResolved). */
  resolved: boolean;
  /** Решение отправляется (§5.4: успех ещё не подтверждён сервером). */
  submitting?: boolean;
  /** Решение сохранено в offline-очереди и ждёт восстановления связи (H-09). */
  awaiting_sync?: boolean;
  /** Последняя причина не-успеха действия (устаревший запрос и т.п., H-07). */
  status_notice?: string;
  /** Полный запрос HITL для карточки (§8.3); только для kind === "hitl". */
  request?: HITLRequest;
  /** Решение Policy Engine для карточки; только для kind === "hitl". */
  policy_decision?: PolicyDecision;
  /** Эффективное состояние запроса (§8.5). */
  hitl_state?: HITLRequestState;
  /** Навигация к источнику. */
  link?: { request_id?: string; artifact_id?: string; task_id?: string; notification_id?: string };
  /** Маршрут уведомления (§13); для kind === "notice" с навигабельной целью. */
  action_route?: string;
}

export interface WaitingInput {
  hitl: HitlItem[];
  artifacts: Artifact[];
  tasks: Task[];
  notifications: Notification[];
}

/** Открытая задача: не завершена и не отменена. */
export function isOpenTask(task: Task): boolean {
  return task.status !== "completed" && task.status !== "cancelled";
}

/**
 * Нормализация запроса: сервер может прислать объект без списков
 * (affected_resources/risks/reviewer_summaries) — карточка читает их как есть,
 * поэтому здесь гарантируем полный набор полей.
 */
export function normalizeRequest(request: HITLRequest): HITLRequest {
  return {
    ...request,
    affected_resources: request.affected_resources ?? [],
    risks: request.risks ?? [],
    reviewer_summaries: request.reviewer_summaries ?? [],
    risk: request.risk ?? "R0",
    critical: request.critical ?? false,
  };
}

/** Обязательство требует внимания: срок в ближайшие 24 часа, просрочка или застой. */
export function needsAttention(task: Task, now: Date, stallMs: number = 72 * 60 * 60 * 1000): boolean {
  if (!isOpenTask(task)) return false;
  const dueSoon =
    task.due_at !== undefined &&
    new Date(task.due_at).getTime() - now.getTime() <= 24 * 60 * 60 * 1000;
  const stalled = now.getTime() - new Date(task.updated_at).getTime() >= stallMs;
  return dueSoon || stalled;
}

function fromHitl(item: HitlItem, now: Date): WaitingItem | null {
  // Запрос без тела — мусорные данные; такие элементы не рендерим.
  if (!item.request) return null;
  const state = resolveState(item, now);
  const request = normalizeRequest(item.request);
  return {
    id: `hitl:${request.id}`,
    kind: "hitl",
    title: request.reason,
    detail: request.effect_summary,
    created_at: request.created_at,
    deadline: request.deadline,
    critical: isCritical({ request }),
    risk: request.risk,
    deferred_until: state === "deferred" ? item.deferred_until : undefined,
    resolved: state === "decided" || state === "cancelled",
    request,
    hitl_state: state,
    policy_decision: item.policy_decision,
    link: { request_id: request.id },
  };
}

function fromArtifact(artifact: Artifact): WaitingItem | null {
  // Согласование ждёт пользователя; `changes_requested` ждёт агента.
  if (artifact.review_state !== "pending") return null;
  return {
    id: `artifact:${artifact.id}`,
    kind: "artifact_review",
    title: t("hitl.reviewTitle", { title: artifact.title }),
    detail: t("hitl.artifactDetail", { kind: t(`agents.kind.${artifact.kind}`), count: (artifact.versions ?? []).length }),
    created_at: artifact.created_at,
    critical: false,
    resolved: false,
    link: { artifact_id: artifact.id },
  };
}

function fromTask(task: Task, now: Date): WaitingItem | null {
  if (!needsAttention(task, now)) return null;
  const overdue = task.due_at !== undefined && new Date(task.due_at).getTime() < now.getTime();
  return {
    id: `task:${task.id}`,
    kind: "obligation",
    title: task.title,
    detail: overdue ? t("hitl.taskOverdue") : t("hitl.taskNeedsAttention"),
    created_at: task.created_at,
    deadline: task.due_at,
    critical: overdue && task.priority === "critical",
    resolved: false,
    link: { task_id: task.id },
  };
}

function fromNotification(notification: Notification): WaitingItem | null {
  const critical = notification.class === "critical" || notification.priority === "urgent";
  // Attention (§13) — например «требуется решение: локальная операция» —
  // тоже ждёт пользователя и должно быть видно в Waiting for Me.
  const attention = notification.class === "attention";
  if ((!critical && !attention) || notification.read) return null;
  return {
    id: `notice:${notification.id}`,
    kind: "notice",
    title: notification.title,
    detail: notification.body,
    created_at: notification.created_at,
    critical: notification.class === "critical",
    resolved: false,
    link: { notification_id: notification.id },
    action_route: notification.action_route,
  };
}

/** Собрать единый список ожидающих участия пользователя. */
export function buildWaitingItems(
  input: WaitingInput,
  now: Date,
  opts: { includeResolved?: boolean } = {},
): WaitingItem[] {
  const items: WaitingItem[] = [];
  for (const item of input.hitl ?? []) {
    const entry = fromHitl(item, now);
    if (!entry) continue;
    if (entry.resolved && !opts.includeResolved) continue;
    items.push(entry);
  }
  for (const artifact of input.artifacts ?? []) {
    const item = fromArtifact(artifact);
    if (item) items.push(item);
  }
  for (const task of input.tasks ?? []) {
    const item = fromTask(task, now);
    if (item) items.push(item);
  }
  for (const notification of input.notifications ?? []) {
    const item = fromNotification(notification);
    if (item) items.push(item);
  }
  return items;
}

export type WaitingGroupKey = "critical" | "overdue" | "due_soon" | "deferred" | "rest";

export const WAITING_GROUP_TITLES: Record<WaitingGroupKey, MessageKey> = {
  critical: "hitl.waitingGroup.critical",
  overdue: "hitl.waitingGroup.overdue",
  due_soon: "hitl.waitingGroup.due_soon",
  deferred: "hitl.waitingGroup.deferred",
  rest: "hitl.waitingGroup.rest",
};

const WAITING_GROUP_ORDER: WaitingGroupKey[] = [
  "critical",
  "overdue",
  "due_soon",
  "deferred",
  "rest",
];

export interface WaitingGroup {
  key: WaitingGroupKey;
  title: string;
  items: WaitingItem[];
}

export function waitingUrgency(item: WaitingItem, now: Date): WaitingGroupKey {
  if (item.resolved) return "rest";
  if (item.deferred_until) return "deferred";
  if (item.critical) return "critical";
  if (item.deadline) {
    const diff = new Date(item.deadline).getTime() - now.getTime();
    if (diff <= 0) return "overdue";
    if (diff <= 24 * 60 * 60 * 1000) return "due_soon";
  }
  return "rest";
}

/** Группировка по критичности и срокам. */
export function groupWaiting(items: WaitingItem[], now: Date): WaitingGroup[] {
  const groups = new Map<WaitingGroupKey, WaitingItem[]>();
  for (const item of items) {
    const key = waitingUrgency(item, now);
    const bucket = groups.get(key);
    if (bucket) bucket.push(item);
    else groups.set(key, [item]);
  }
  return WAITING_GROUP_ORDER.filter((key) => (groups.get(key)?.length ?? 0) > 0).map((key) => ({
    key,
    title: t(WAITING_GROUP_TITLES[key]),
    items: groups.get(key)!,
  }));
}

/**
 * Счётчик для sidebar: элементы, требующие участия прямо сейчас.
 * Отложенные (§8.5) и решённые в счёт не входят.
 */
export function countNeedsAction(items: WaitingItem[]): number {
  return items.filter((item) => !item.resolved && !item.deferred_until).length;
}

// --- Центр активности (§3.2 переработки Desktop) ---------------------------

/**
 * Центр активности делит поток не по критичности и срокам, а по тому, чего
 * ситуация ждёт от человека (docs/worksession-improvments.md §3.2):
 *
 * * **Требует решения** — вопросы, подтверждения, запросы человека;
 * * **Требует внимания** — ошибки, блокировки, существенные отклонения;
 * * **Готово к проверке** — результаты и завершённые работы;
 * * **Последняя активность** — второстепенные события, по запросу.
 *
 * Прежняя группировка (`groupWaiting`) остаётся: она показывает сроки и
 * критичность внутри очереди. Центр активности — про обязательства человека,
 * а не про поток технических событий.
 */
export type ActivityGroupKey = "decision" | "attention" | "review" | "recent";

export const ACTIVITY_GROUP_TITLES: Record<ActivityGroupKey, MessageKey> = {
  decision: "activity.group.decision",
  attention: "activity.group.attention",
  review: "activity.group.review",
  recent: "activity.group.recent",
};

const ACTIVITY_GROUP_ORDER: ActivityGroupKey[] = ["decision", "attention", "review", "recent"];

export interface ActivityGroup {
  key: ActivityGroupKey;
  title: string;
  items: WaitingItem[];
}

/** В какую группу центра активности попадает элемент. */
export function activityGroupOf(item: WaitingItem): ActivityGroupKey {
  // Решённое и отменённое — история: показывается по запросу.
  if (item.resolved) return "recent";
  // Провалившееся действие — проблема, и она всплывает ПЕРВОЙ: если отправка
  // решения не удалась или канал недоступен, человек должен увидеть поломку, а
  // не искать свой вопрос среди обычных обязательств (§3.2 «требует внимания»).
  if (item.status_notice === "failed" || item.status_notice === "unavailable") return "attention";
  // Запрос к человеку (вопрос, подтверждение, разрешение) — прямое
  // обязательство; отложенный остаётся здесь же, но со своим сроком.
  if (item.kind === "hitl") return "decision";
  // Ошибки, блокировки и просроченные обязательства — «требует внимания».
  if (item.critical) return "attention";
  // Результаты, ожидающие проверки человеком.
  if (item.kind === "artifact_review") return "review";
  // Прочее (обычные обязательства и уведомления) — последняя активность.
  return "recent";
}

/** Группировка центра активности: пустые группы не показываются. */
export function groupByActivity(items: WaitingItem[]): ActivityGroup[] {
  const groups = new Map<ActivityGroupKey, WaitingItem[]>();
  for (const item of items) {
    const key = activityGroupOf(item);
    const bucket = groups.get(key);
    if (bucket) bucket.push(item);
    else groups.set(key, [item]);
  }
  return ACTIVITY_GROUP_ORDER.filter((key) => (groups.get(key)?.length ?? 0) > 0).map((key) => ({
    key,
    title: t(ACTIVITY_GROUP_TITLES[key]),
    items: groups.get(key)!,
  }));
}

/**
 * Главный экран центра активности по умолчанию сфокусирован на незавершённых
 * обязательствах человека (§3.2): «Требует решения» и «Требует внимания»
 * видны сразу, «Готово к проверке» — тоже работа человека, а «Последняя
 * активность» раскрывается по запросу.
 */
export function isPrimaryActivityGroup(key: ActivityGroupKey): boolean {
  return key !== "recent";
}

/** Сессия, в контексте которой возник элемент (§5.2): для перехода в неё. */
export interface ActivitySessionRef {
  id: string;
  title?: string;
}

export function sessionOfItem(item: WaitingItem): ActivitySessionRef | undefined {
  const request = item.request;
  if (request === undefined) return undefined;
  const id = request.session_id;
  if (id === undefined || id === "") return undefined;
  return { id, title: request.session_title };
}
