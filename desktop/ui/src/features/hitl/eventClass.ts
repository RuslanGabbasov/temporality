/**
 * Классификация событий работы (§9.4 ТЗ next-ux-refactoring).
 *
 * ТЗ: «Не каждое сообщение агента должно становиться уведомлением. Разделять:
 * обычный прогресс; существенный промежуточный результат; завершение; ошибку;
 * блокировку; запрос к человеку; подтверждение потенциально опасного действия.
 * Обычный прогресс не должен отвлекать пользователя. Система должна
 * самостоятельно классифицировать события и определять, что действительно
 * требует внимания».
 *
 * Классификатор один на всё приложение: и очередь центра активности, и любые
 * другие поверхности спрашивают у него, что это за событие и требует ли оно
 * человека. Классификация формальная — по данным, которые уже приходят с
 * сервера (класс и вид уведомления, состояние запуска, состояние результата,
 * риск запроса), без догадок модели.
 */

import type { NotificationClass, RiskLevel } from "../../api/types";
import type { WaitingItem } from "./aggregate";

/** Семь классов событий §9.4. */
export type AgentEventClass =
  /** Обычный прогресс работы — человека не отвлекает. */
  | "progress"
  /** Существенный промежуточный результат. */
  | "result"
  /** Завершение работы. */
  | "completion"
  /** Ошибка. */
  | "error"
  /** Блокировка: работа не может продолжаться. */
  | "blocked"
  /** Запрос к человеку: вопрос, уточнение, разрешение. */
  | "human_request"
  /** Подтверждение потенциально опасного действия. */
  | "dangerous_action";

/**
 * Факты события. Заполняются тем, что известно источником: уведомлением,
 * запуском агента, результатом, запросом к человеку. Ничего не додумывается:
 * чего нет, того нет.
 */
export interface AgentEventFacts {
  /** Класс уведомления (§13.2 протокола). */
  notificationClass?: NotificationClass;
  /** Вид уведомления (group_key): overdue, review_ready, delegation_offer… */
  notificationKind?: string;
  /** Состояние запуска агента. */
  runStatus?: string;
  /** Работа заблокирована (запуск или диалог). */
  blocked?: boolean;
  /** Результат (артефакт) ждёт проверки человеком. */
  artifactReview?: string;
  /** Запрос к человеку, если он есть. */
  humanRequest?: {
    /** Помечен критичным. */
    critical?: boolean;
    /** Уровень риска запроса. */
    risk?: RiskLevel;
    /** Политика потребовала явного подтверждения человеком. */
    requiresExplicitConfirmation?: boolean;
  };
  /** Действие человека не удалось (отправка решения, канал недоступен). */
  actionFailed?: boolean;
}

/** Риски, при которых действие считается потенциально опасным. */
const DANGEROUS_RISKS = new Set<RiskLevel>(["R3", "R4"]);

/** Вид уведомления → класс события §9.4 (приходит в group_key протокола). */
const KIND_TO_EVENT: Record<string, AgentEventClass> = {
  // Обязательство просрочено: работа встала и сама не сдвинется.
  overdue: "blocked",
  // Результат готов и ждёт проверки — существенный промежуточный результат.
  review_ready: "result",
  // Предложение делегирования — это вопрос человеку.
  delegation_offer: "human_request",
  // Предложение супервизора — обычный ход работы.
  proposal: "progress",
  // Итог делегирования — завершение.
  delegation_result: "completion",
  // Блокировка снята — работа продолжается, человека это не касается.
  unblocked: "progress",
};

/** Класс уведомления → класс события, когда вид неизвестен. */
const CLASS_TO_EVENT: Record<NotificationClass, AgentEventClass> = {
  informational: "progress",
  progress: "progress",
  success: "completion",
  attention: "human_request",
  critical: "error",
  runtime: "error",
};

const RUN_TO_EVENT: Record<string, AgentEventClass> = {
  running: "progress",
  started: "progress",
  completed: "completion",
  succeeded: "completion",
  failed: "error",
  error: "error",
  blocked: "blocked",
};

/**
 * Классифицирует событие работы (§9.4).
 *
 * Порядок разбора — от самого требующего внимания к обычному ходу работы:
 * опасное подтверждение → ошибка → блокировка → запрос к человеку →
 * существенный результат → завершение → обычный прогресс.
 */
export function classifyAgentEvent(facts: AgentEventFacts): AgentEventClass {
  const human: AgentEventClass | undefined =
    facts.humanRequest === undefined
      ? undefined
      : facts.humanRequest.critical === true ||
          facts.humanRequest.requiresExplicitConfirmation === true ||
          (facts.humanRequest.risk !== undefined && DANGEROUS_RISKS.has(facts.humanRequest.risk))
        ? "dangerous_action"
        : "human_request";

  // Подтверждение опасного действия важнее всего: даже если отправка ответа
  // не удалась, человек должен видеть, что опасное действие ждёт его.
  if (human === "dangerous_action") return "dangerous_action";
  // Неудачное действие человека (решение не ушло, канал недоступен) — ошибка,
  // и она важнее самого запроса: пока отправка не прошла, ответ не засчитан.
  if (facts.actionFailed === true) return "error";
  if (human === "human_request") return "human_request";

  const run = (facts.runStatus ?? "").toLowerCase();
  if (run !== "" && RUN_TO_EVENT[run] === "error") return "error";
  if (run !== "" && RUN_TO_EVENT[run] === "blocked") return "blocked";
  if (facts.blocked === true) return "blocked";

  if (facts.notificationKind !== undefined && KIND_TO_EVENT[facts.notificationKind] !== undefined) {
    return KIND_TO_EVENT[facts.notificationKind];
  }
  if (facts.artifactReview === "pending") return "result";

  if (run !== "" && RUN_TO_EVENT[run] !== undefined) return RUN_TO_EVENT[run];
  if (facts.notificationClass !== undefined) return CLASS_TO_EVENT[facts.notificationClass];
  return "progress";
}

/** Порядок внимания: меньше — важнее (§9.4, §9.4 «что действительно требует внимания»). */
const EVENT_RANK: Record<AgentEventClass, number> = {
  dangerous_action: 0,
  error: 1,
  blocked: 2,
  human_request: 3,
  result: 4,
  completion: 5,
  progress: 6,
};

export function eventClassRank(value: AgentEventClass): number {
  return EVENT_RANK[value];
}

/**
 * Реакция интерфейса на класс события (§8.2, §9.4):
 * * `interrupt` — требует участия человека: опасное подтверждение, ошибка,
 *   блокировка, запрос;
 * * `inform` — показывается кратко, но вмешательства не требует: существенный
 *   результат, завершение;
 * * `silent` — обычный прогресс: не отвлекает и не занимает очередь внимания.
 */
export type EventReaction = "interrupt" | "inform" | "silent";

const EVENT_REACTION: Record<AgentEventClass, EventReaction> = {
  dangerous_action: "interrupt",
  error: "interrupt",
  blocked: "interrupt",
  human_request: "interrupt",
  result: "inform",
  completion: "inform",
  progress: "silent",
};

export function eventReaction(value: AgentEventClass): EventReaction {
  return EVENT_REACTION[value];
}

/** Требует ли событие участия человека. */
export function needsHuman(value: AgentEventClass): boolean {
  return eventReaction(value) === "interrupt";
}

/**
 * Факты элемента очереди центра активности (§9.1): очередь собирает события
 * разных источников, и классификатор приводит их к общей шкале §9.4.
 */
export function waitingItemFacts(item: WaitingItem): AgentEventFacts {
  if (item.kind === "hitl" && item.request !== undefined) {
    return {
      humanRequest: {
        critical: item.request.critical,
        risk: item.request.risk,
        requiresExplicitConfirmation: item.policy_decision?.decision === "require_human_approval",
      },
      actionFailed: item.status_notice === "failed" || item.status_notice === "unavailable",
    };
  }
  if (item.kind === "notice") {
    return {
      notificationClass: item.notification_class,
      notificationKind: item.notification_kind,
      blocked: item.critical,
    };
  }
  if (item.kind === "artifact_review") {
    return { artifactReview: "pending" };
  }
  // Обязательство без движения или с сорванным сроком — работа встала.
  return { blocked: item.critical, notificationClass: "attention" };
}

/** Классификация элемента очереди (§9.4). */
export function classifyWaitingItem(item: WaitingItem): AgentEventClass {
  // Уже разобранное — история, а не событие, требующее внимания.
  if (item.resolved) return "completion";
  return classifyAgentEvent(waitingItemFacts(item));
}

/** Порядок элементов по вниманию: опасное впереди обычного запроса (§9.4). */
export function sortByEventClass(items: WaitingItem[]): WaitingItem[] {
  return [...items].sort(
    (a, b) => eventClassRank(classifyWaitingItem(a)) - eventClassRank(classifyWaitingItem(b)),
  );
}
