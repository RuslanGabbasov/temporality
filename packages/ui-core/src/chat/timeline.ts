/**
 * Единая лента общения и исполнения (§4.1 плана UX): строки протокола
 * (сообщения, ходы, события журнала) собираются в понятные элементы
 * таймлайна — переписка, активность, блоки инструментов, вопросы HITL.
 * Общая логика клиентов; визуализация — в приложениях.
 */

import { formatStreamEvent, toolArgDetail } from "./streamEvents";
import type { TranslateFn } from "../format";

export type ToolCallState = "running" | "done" | "failed" | "blocked";

export type QuestionState = "pending" | "answered" | "cancelled" | "timed_out" | "rejected";

export interface TimelineMessageItem {
  kind: "message";
  /** Исходная строка протокола — скин рендерит пузырь из неё. */
  message: TimelineMessageLike;
}

export interface TimelineActivityItem {
  kind: "activity";
  id: string;
  text: string;
  at: string;
}

export interface TimelineToolItem {
  kind: "tool";
  /** operation_id вызова — склейка started/completed/failed в один блок. */
  id: string;
  tool: string;
  at: string;
  state: ToolCallState;
  /** id запроса локального исполнения — по нему блок останавливается (§5.4). */
  requestId?: string;
  arguments?: string;
  /** Краткое описание действия из аргументов (toolArgDetail). */
  detail?: string;
  output?: string;
  error?: string;
  exitCode?: number;
  finishedAt?: string;
}

export interface TimelineQuestionItem {
  kind: "question";
  /** id запроса (operation_id ask_human = id HITL-запроса) — для решений. */
  id: string;
  question: string;
  /** Контекст/подсказка вопроса (human.requested: context) — карточка
   *  показывает его под текстом вопроса. */
  context?: string;
  at: string;
  state: QuestionState;
  answer?: string;
  policy?: string;
  /** Варианты ответа (ask_human: options) — кнопки быстрого ответа (§10). */
  options?: string[];
  /** Форма (ask_human: schema, подмножество JSON Schema) — поля ввода (§10). */
  schema?: Record<string, unknown>;
}

export interface TimelineDelegationItem {
  kind: "delegation";
  /** Агент-собеседник (to_agent/to_run для запроса, from_* для ответа). */
  id: string;
  peer: string;
  at: string;
  state: "waiting" | "answered" | "failed";
  /** Форматированные строки переписки агентов по хронологии. */
  lines: { id: string; text: string }[];
}

export type TimelineItem =
  | TimelineMessageItem
  | TimelineActivityItem
  | TimelineToolItem
  | TimelineQuestionItem
  | TimelineDelegationItem;

/** Строка протокола диалога (минимальная форма, достаточная для ленты). */
export interface TimelineMessageLike {
  id: string;
  role: string;
  content: string;
  created_at: string;
  kind?: string;
  attachment_ids?: string[];
  linked_task_ids?: string[];
  event?: string;
  data?: Record<string, unknown>;
}

function str(data: Record<string, unknown> | undefined, key: string): string {
  const value = data?.[key];
  return value === undefined || value === null ? "" : String(value);
}

const QUESTION_STATES: Record<string, QuestionState> = {
  "human.requested": "pending",
  "human.reasked": "pending",
  "human.answered": "answered",
  "human.cancelled": "cancelled",
  "human.timed_out": "timed_out",
  "human.rejected": "rejected",
};

type DelegationState = "waiting" | "answered" | "failed";

// Переписка агентов (§4.4 плана UX): события сотрудничества собираются
// в компактные блоки по собеседнику. "line" — события без смены состояния.
const DELEGATION_EVENTS: Record<string, DelegationState | "line"> = {
  "agent.asked": "waiting",
  "agent.answer.received": "answered",
  "agent.replied": "answered",
  "agent.ask_expired": "failed",
  "agent.ask_undeliverable": "failed",
  "agent.message.received": "line",
  "agent.followup_started": "line",
};

/**
 * Собирает таймлайн из строк протокола. События исполнения форматируются
 * общей семантикой formatStreamEvent; события, которые честно молчат
 * (неизвестные/технические), в ленту не попадают.
 */
export function buildTimeline(
  messages: readonly TimelineMessageLike[],
  t: TranslateFn,
  locale: string,
): TimelineItem[] {
  const items: TimelineItem[] = [];
  const toolIndex = new Map<string, TimelineToolItem>();
  const questionIndex = new Map<string, TimelineQuestionItem>();
  const delegationIndex = new Map<string, TimelineDelegationItem>();
  // Есть ли в потоке информативные model-строки — по ним тихнут маркеры
  // завершения ходов (см. ниже).
  const hasModelLines = messages.some((message) => message.event === "model.completed");

  const upsertDelegation = (message: TimelineMessageLike) => {
    const data = message.data ?? {};
    // Собеседник: цель запроса (to_*) или отправитель ответа (from_*).
    const peer =
      str(data, "to_agent") ||
      str(data, "to_run") ||
      str(data, "from_agent") ||
      str(data, "from_run") ||
      str(data, "agent") ||
      str(data, "to") ||
      "?";
    let item = delegationIndex.get(peer);
    if (!item) {
      item = {
        kind: "delegation",
        id: peer,
        peer,
        at: message.created_at,
        state: "waiting",
        lines: [],
      };
      delegationIndex.set(peer, item);
      items.push(item);
    }
    const transition = DELEGATION_EVENTS[message.event ?? ""] ?? "line";
    if (transition !== "line") {
      item.state = transition;
    }
    const text = message.event
      ? formatStreamEvent(message.event, { data }, t, locale)
      : null;
    if (text) {
      item.lines.push({ id: message.id, text });
    }
  };

  const upsertTool = (message: TimelineMessageLike) => {
    const data = message.data ?? {};
    const key = str(data, "operation_id") || message.id;
    let item = toolIndex.get(key);
    if (!item) {
      item = {
        kind: "tool",
        id: key,
        tool: str(data, "tool") || str(data, "name") || "tool",
        at: message.created_at,
        state: "running",
        requestId: str(data, "request_id") || undefined,
      };
      toolIndex.set(key, item);
      items.push(item);
    }
    switch (message.event) {
      case "tool.started": {
        const rawArgs = str(data, "arguments") || str(data, "args");
        // Пустые/нулевые аргументы — не описание действия («run_command: null»).
        const trimmed = rawArgs.trim();
        const meaningful = trimmed !== "" && trimmed !== "null" && trimmed !== "{}" ? rawArgs : "";
        item.arguments = meaningful || undefined;
        item.detail = meaningful ? toolArgDetail(meaningful) || undefined : item.detail;
        break;
      }
      case "tool.completed": {
        item.state = "done";
        item.output = str(data, "output") || item.output;
        const code = data["exit_code"];
        item.exitCode = typeof code === "number" ? code : item.exitCode;
        item.finishedAt = message.created_at;
        break;
      }
      case "tool.failed": {
        item.state = "failed";
        item.error = str(data, "error") || str(data, "detail") || item.error;
        item.finishedAt = message.created_at;
        break;
      }
      case "tool.blocked": {
        item.state = "blocked";
        item.error = str(data, "reason") || item.error;
        item.finishedAt = message.created_at;
        break;
      }
      case "tool.requested": {
        // Запрос локального исполнения: блок появляется в момент вызова и
        // дальше показывает ход выполнения (§5.4).
        item.requestId = str(data, "request_id") || item.requestId;
        break;
      }
      case "tool.cancelled": {
        item.state = "failed";
        item.error = str(data, "reason") || item.error;
        item.finishedAt = message.created_at;
        break;
      }
      case "tool.denied": {
        item.state = "blocked";
        item.error = str(data, "reason") || item.error;
        item.finishedAt = message.created_at;
        break;
      }
    }
  };

  const upsertQuestion = (message: TimelineMessageLike) => {
    const data = message.data ?? {};
    // operation_id события = id HITL-запроса (desktop_hitl.go): на нём
    // завязаны решения карточки (decide_hitl/defer_hitl).
    const key = str(data, "operation_id") || str(data, "request_id") || str(data, "id") || message.id;
    let item = questionIndex.get(key);
    if (!item) {
      item = {
        kind: "question",
        id: key,
        question: str(data, "question") || str(data, "reason") || message.content,
        context: str(data, "context") || undefined,
        at: message.created_at,
        state: "pending",
      };
      questionIndex.set(key, item);
      items.push(item);
    }
    const state = QUESTION_STATES[message.event ?? ""] ?? "pending";
    if (message.event !== "human.reasked") {
      item.state = state;
    }
    const answer = str(data, "response") || str(data, "answer");
    if (answer) item.answer = answer;
    const policy = str(data, "policy");
    if (policy) item.policy = policy;
    const options = data["options"];
    if (Array.isArray(options)) {
      const list = options.filter((value): value is string => typeof value === "string");
      if (list.length > 0) item.options = list;
    }
    const schema = data["schema"];
    if (schema !== null && typeof schema === "object" && !Array.isArray(schema)) {
      item.schema = schema as Record<string, unknown>;
    }
  };

  for (const message of messages) {
    if (message.event !== undefined && DELEGATION_EVENTS[message.event] !== undefined) {
      upsertDelegation(message);
      continue;
    }
    if (message.kind === "tool") {
      upsertTool(message);
      continue;
    }
    if (message.kind === "hitl") {
      upsertQuestion(message);
      continue;
    }
    if (message.kind === "turn") {
      // «Ход N завершён» дублирует информативную строку model.completed
      // («Ход N · 💭 …») — как в веб-клиенте, завершение ходов молчит
      // («counts are noise»). Маркер остаётся только когда model-строк нет
      // (старый сервер) — платформа может использовать его как разделитель
      // шагов (слот-контур страницы).
      if (hasModelLines) continue;
      items.push({ kind: "activity", id: message.id, text: message.content, at: message.created_at });
      continue;
    }
    if (message.role === "system") {
      // turn_failed и события исполнения: строки активности. События,
      // которые форматирование не знает (технический шум), молчат.
      const text = message.event
        ? formatStreamEvent(message.event, { data: message.data ?? {} }, t, locale)
        : message.content;
      if (text) {
        items.push({ kind: "activity", id: message.id, text, at: message.created_at });
      }
      continue;
    }
    items.push({
      kind: "message",
      message,
    });
  }
  return items;
}

export type TimelineNode =
  | { type: "message"; item: TimelineMessageItem }
  | { type: "activity"; items: TimelineActivityItem[] }
  | { type: "tool"; item: TimelineToolItem }
  | { type: "question"; item: TimelineQuestionItem }
  | { type: "delegation"; item: TimelineDelegationItem };

/**
 * Группирует соседние строки активности в сворачиваемую историю: лента
 * показывает переписку, блоки инструментов и вопросы, а технические
 * события не захламляют её (§4.2 плана UX).
 */
export function groupTimeline(items: readonly TimelineItem[]): TimelineNode[] {
  const nodes: TimelineNode[] = [];
  for (const item of items) {
    const last = nodes[nodes.length - 1];
    if (item.kind === "activity") {
      if (last?.type === "activity") {
        last.items.push(item);
        continue;
      }
      nodes.push({ type: "activity", items: [item] });
      continue;
    }
    if (item.kind === "message") {
      nodes.push({ type: "message", item });
      continue;
    }
    if (item.kind === "tool") {
      nodes.push({ type: "tool", item });
      continue;
    }
    if (item.kind === "delegation") {
      nodes.push({ type: "delegation", item });
      continue;
    }
    nodes.push({ type: "question", item });
  }
  return nodes;
}
