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
  id: string;
  question: string;
  at: string;
  state: QuestionState;
  answer?: string;
  policy?: string;
}

export type TimelineItem =
  | TimelineMessageItem
  | TimelineActivityItem
  | TimelineToolItem
  | TimelineQuestionItem;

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
      };
      toolIndex.set(key, item);
      items.push(item);
    }
    switch (message.event) {
      case "tool.started": {
        const rawArgs = str(data, "arguments") || str(data, "args");
        item.arguments = rawArgs || undefined;
        item.detail = rawArgs ? toolArgDetail(rawArgs) || undefined : item.detail;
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
    }
  };

  const upsertQuestion = (message: TimelineMessageLike) => {
    const data = message.data ?? {};
    const key = str(data, "request_id") || str(data, "id") || message.id;
    let item = questionIndex.get(key);
    if (!item) {
      item = {
        kind: "question",
        id: key,
        question: str(data, "question") || str(data, "reason") || message.content,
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
  };

  for (const message of messages) {
    if (message.kind === "tool") {
      upsertTool(message);
      continue;
    }
    if (message.kind === "hitl") {
      upsertQuestion(message);
      continue;
    }
    if (message.kind === "turn") {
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
  | { type: "question"; item: TimelineQuestionItem };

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
    nodes.push({ type: "question", item });
  }
  return nodes;
}
