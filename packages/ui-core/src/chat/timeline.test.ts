/**
 * Единая лента общения и исполнения: события журнала собираются в блоки
 * инструментов, вопросы HITL и строки активности; технический шум молчит
 * (перенесено из desktop/ui/src/shared/timeline.test.ts — модель живёт здесь).
 */

import { describe, expect, it } from "vitest";

import { buildTimeline, groupTimeline, type TimelineMessageLike } from "./timeline";

const t = (key: string): string => key;

function msg(overrides: Partial<TimelineMessageLike> & { id: string }): TimelineMessageLike {
  return {
    role: "user",
    content: "текст",
    created_at: "2026-12-07T12:00:00.000Z",
    ...overrides,
  };
}

describe("buildTimeline", () => {
  it("собирает переписку, активность, инструменты и вопросы в одну хронологию", () => {
    const items = buildTimeline(
      [
        msg({ id: "u", role: "user", content: "запусти проверку" }),
        // «Ход 1 завершён» тихнет: есть информативная model-строка (веб).
        msg({ id: "t1", role: "system", kind: "turn", content: "Ход 1 завершён" }),
        msg({
          id: "tool-1",
          role: "system",
          kind: "tool",
          event: "tool.started",
          data: { operation_id: "op-1", tool: "run_command", arguments: '{"command":["ls"]}' },
        }),
        msg({
          id: "tool-2",
          role: "system",
          kind: "tool",
          event: "tool.completed",
          data: { operation_id: "op-1", output: "ok", exit_code: 0 },
        }),
        msg({
          id: "ev-1",
          role: "system",
          kind: "event",
          event: "model.completed",
          data: { turn: 3, total_tokens: 1200 },
        }),
        msg({
          id: "q-1",
          role: "system",
          kind: "hitl",
          event: "human.requested",
          data: { question: "Продолжить?" },
        }),
        msg({ id: "a", role: "agent", content: "готово" }),
      ],
      t,
      "ru",
    );
    expect(items.map((item) => item.kind)).toEqual([
      "message",
      "tool",
      "activity",
      "question",
      "message",
    ]);
  });

  it("«Ход N завершён» молчит при model-строках (тихая семантика веба)", () => {
    const items = buildTimeline(
      [
        msg({ id: "t1", role: "system", kind: "turn", content: "Ход 1 завершён" }),
        msg({ id: "e1", role: "system", kind: "event", event: "model.completed", data: { turn: 1 } }),
      ],
      t,
      "ru",
    );
    expect(items.map((item) => item.kind)).toEqual(["activity"]);
  });

  it("без model-строк маркер хода остаётся — шаг как разделитель (старый сервер)", () => {
    const items = buildTimeline(
      [msg({ id: "t1", role: "system", kind: "turn", content: "Ход 1 завершён" })],
      t,
      "ru",
    );
    expect(items).toHaveLength(1);
    const marker = items[0]!;
    if (marker.kind !== "activity") throw new Error("kind");
    expect(marker.text).toBe("Ход 1 завершён");
  });

  it("склеивает события инструмента в один блок с результатом", () => {
    const items = buildTimeline(
      [
        msg({
          id: "tool-1",
          role: "system",
          kind: "tool",
          event: "tool.started",
          data: { operation_id: "op-1", tool: "run_command", arguments: '{"command":["ls"]}' },
        }),
        msg({
          id: "tool-2",
          role: "system",
          kind: "tool",
          event: "tool.completed",
          data: { operation_id: "op-1", output: "file.txt", exit_code: 0 },
        }),
      ],
      t,
      "ru",
    );
    expect(items).toHaveLength(1);
    const block = items[0]!;
    expect(block.kind).toBe("tool");
    if (block.kind !== "tool") throw new Error("kind");
    expect(block.tool).toBe("run_command");
    expect(block.state).toBe("done");
    expect(block.output).toBe("file.txt");
    expect(block.exitCode).toBe(0);
    expect(block.detail).toContain("ls");
    expect(block.finishedAt).toBeDefined();
  });

  it("ошибка и блокировка инструмента видны в состоянии блока", () => {
    const items = buildTimeline(
      [
        msg({
          id: "tool-1",
          role: "system",
          kind: "tool",
          event: "tool.started",
          data: { operation_id: "op-1", tool: "local_shell" },
        }),
        msg({
          id: "tool-2",
          role: "system",
          kind: "tool",
          event: "tool.blocked",
          data: { operation_id: "op-1", reason: "approval_timeout" },
        }),
      ],
      t,
      "ru",
    );
    const block = items[0]!;
    if (block.kind !== "tool") throw new Error("kind");
    expect(block.state).toBe("blocked");
    expect(block.error).toBe("approval_timeout");
  });

  it("нулевые аргументы не превращаются в описание действия", () => {
    const items = buildTimeline(
      [
        msg({
          id: "t-1",
          role: "system",
          kind: "tool",
          event: "tool.started",
          data: { operation_id: "op1", tool: "run_command", arguments: "null" },
        }),
        msg({
          id: "t-2",
          role: "system",
          kind: "tool",
          event: "tool.started",
          data: { operation_id: "op2", tool: "run_command", args: "{}" },
        }),
      ],
      t,
      "ru",
    );
    for (const item of items) {
      if (item.kind !== "tool") throw new Error("kind");
      expect(item.detail).toBeUndefined();
      expect(item.arguments).toBeUndefined();
    }
  });

  it("неизвестные технические события не попадают в ленту", () => {
    const items = buildTimeline(
      [
        msg({ id: "u", role: "user", content: "вопрос" }),
        msg({ id: "e", role: "system", kind: "event", event: "heartbeat.timeout", data: {} }),
      ],
      t,
      "ru",
    );
    expect(items.map((item) => item.kind)).toEqual(["message"]);
  });

  it("вопросы HITL сохраняют состояние и ответ", () => {
    const items = buildTimeline(
      [
        msg({
          id: "q-1",
          role: "system",
          kind: "hitl",
          event: "human.requested",
          data: { request_id: "r1", question: "Утвердить деплой?" },
        }),
        msg({
          id: "q-2",
          role: "system",
          kind: "hitl",
          event: "human.answered",
          data: { request_id: "r1", response: "да" },
        }),
      ],
      t,
      "ru",
    );
    expect(items).toHaveLength(1);
    const question = items[0]!;
    if (question.kind !== "question") throw new Error("kind");
    expect(question.state).toBe("answered");
    expect(question.answer).toBe("да");
  });

  it("вопрос несёт текст и контекст для карточки («ни какой вопрос был»)", () => {
    const items = buildTimeline(
      [
        msg({
          id: "q-1",
          role: "system",
          kind: "hitl",
          event: "human.requested",
          data: { operation_id: "h1", question: "Утвердить деплой?", context: "релиз v2 в пятницу" },
        }),
      ],
      t,
      "ru",
    );
    const question = items[0]!;
    if (question.kind !== "question") throw new Error("kind");
    expect(question.question).toBe("Утвердить деплой?");
    expect(question.context).toBe("релиз v2 в пятницу");
  });

  it("вопрос несёт варианты ответа и форму для карточки (§10)", () => {
    const items = buildTimeline(
      [
        msg({
          id: "q-1",
          role: "system",
          kind: "hitl",
          event: "human.requested",
          data: {
            operation_id: "h1",
            question: "Какую стратегию выбрать?",
            options: ["Поэтапно", "Сразу"],
            schema: { type: "object", properties: { комментарий: { type: "string" } } },
          },
        }),
        msg({
          id: "q-2",
          role: "system",
          kind: "hitl",
          event: "human.requested",
          data: { operation_id: "h2", question: "Без вариантов" },
        }),
      ],
      t,
      "ru",
    );
    const withOptions = items[0]!;
    if (withOptions.kind !== "question") throw new Error("kind");
    expect(withOptions.options).toEqual(["Поэтапно", "Сразу"]);
    expect(withOptions.schema).toMatchObject({ type: "object" });
    const plain = items[1]!;
    if (plain.kind !== "question") throw new Error("kind");
    expect(plain.options).toBeUndefined();
    expect(plain.schema).toBeUndefined();
  });

  it("локальные вызовы несут request_id для остановки; отмена и отказ видны в блоке", () => {
    const items = buildTimeline(
      [
        msg({
          id: "x-1",
          role: "system",
          kind: "tool",
          event: "tool.requested",
          data: { operation_id: "req-1", request_id: "req-1", tool: "shell" },
        }),
        msg({
          id: "x-2",
          role: "system",
          kind: "tool",
          event: "tool.cancelled",
          data: { operation_id: "req-1", request_id: "req-1", tool: "shell" },
        }),
        msg({
          id: "x-3",
          role: "system",
          kind: "tool",
          event: "tool.requested",
          data: { operation_id: "req-2", request_id: "req-2", tool: "http" },
        }),
        msg({
          id: "x-4",
          role: "system",
          kind: "tool",
          event: "tool.denied",
          data: { operation_id: "req-2", request_id: "req-2", tool: "http", reason: "policy" },
        }),
      ],
      t,
      "ru",
    );
    expect(items).toHaveLength(2);
    const cancelled = items[0]!;
    if (cancelled.kind !== "tool") throw new Error("kind");
    expect(cancelled.tool).toBe("shell");
    expect(cancelled.requestId).toBe("req-1");
    expect(cancelled.state).toBe("failed");
    const denied = items[1]!;
    if (denied.kind !== "tool") throw new Error("kind");
    expect(denied.state).toBe("blocked");
    expect(denied.error).toBe("policy");
  });

  it("ключ вопроса — operation_id запроса (id для решений карточки)", () => {
    const items = buildTimeline(
      [
        msg({
          id: "q-1",
          role: "system",
          kind: "hitl",
          event: "human.requested",
          data: { operation_id: "hitl-1", question: "Утвердить деплой?" },
        }),
        msg({
          id: "q-2",
          role: "system",
          kind: "hitl",
          event: "human.answered",
          data: { operation_id: "hitl-1", response: "да" },
        }),
      ],
      t,
      "ru",
    );
    expect(items).toHaveLength(1);
    const question = items[0]!;
    if (question.kind !== "question") throw new Error("kind");
    expect(question.id).toBe("hitl-1");
    expect(question.state).toBe("answered");
  });

  it("делегирование агентов склеивается по собеседнику в один блок", () => {
    const items = buildTimeline(
      [
        msg({
          id: "d-1",
          role: "system",
          kind: "event",
          event: "agent.asked",
          data: { request_id: "req-1", to_agent: "researcher", to_run: "run-2", payload: "сводка" },
        }),
        msg({
          id: "d-2",
          role: "system",
          kind: "event",
          event: "agent.answer.received",
          data: { request_id: "req-1", from_agent: "researcher", from_run: "run-2", payload: "готово" },
        }),
      ],
      t,
      "ru",
    );
    expect(items).toHaveLength(1);
    const block = items[0]!;
    if (block.kind !== "delegation") throw new Error("kind");
    expect(block.peer).toBe("researcher");
    expect(block.state).toBe("answered");
    expect(block.lines.map((line) => line.id)).toEqual(["d-1", "d-2"]);
  });

  it("истёкший запрос делегирования виден как сбой, а не молчит", () => {
    const items = buildTimeline(
      [
        msg({
          id: "d-1",
          role: "system",
          kind: "event",
          event: "agent.asked",
          data: { request_id: "req-1", to_run: "run-2" },
        }),
        msg({
          id: "d-2",
          role: "system",
          kind: "event",
          event: "agent.ask_expired",
          data: { request_id: "req-1", to_run: "run-2", timeout_seconds: 30 },
        }),
      ],
      t,
      "ru",
    );
    expect(items).toHaveLength(1);
    const block = items[0]!;
    if (block.kind !== "delegation") throw new Error("kind");
    expect(block.state).toBe("failed");
  });
});

describe("groupTimeline", () => {
  it("соседние строки активности сворачиваются в одну группу", () => {
    const items = buildTimeline(
      [
        msg({ id: "e1", role: "system", kind: "event", event: "model.completed", data: { turn: 1 } }),
        msg({ id: "e2", role: "system", kind: "event", event: "knowledge.proposed", data: { proposition: "факт" } }),
        msg({ id: "a", role: "agent", content: "ответ" }),
        msg({ id: "e3", role: "system", kind: "event", event: "model.completed", data: { turn: 2 } }),
      ],
      t,
      "ru",
    );
    const nodes = groupTimeline(items);
    expect(nodes.map((node) => node.type)).toEqual(["activity", "message", "activity"]);
    if (nodes[0]!.type !== "activity") throw new Error("type");
    expect(nodes[0]!.items).toHaveLength(2);
    if (nodes[2]!.type !== "activity") throw new Error("type");
    expect(nodes[2]!.items).toHaveLength(1);
  });

  it("блоки делегирования идут отдельными узлами ленты", () => {
    const items = buildTimeline(
      [
        msg({ id: "u", role: "user", content: "запроси сводку" }),
        msg({
          id: "d-1",
          role: "system",
          kind: "event",
          event: "agent.asked",
          data: { request_id: "req-1", to_agent: "researcher" },
        }),
        msg({
          id: "d-2",
          role: "system",
          kind: "event",
          event: "agent.answer.received",
          data: { request_id: "req-1", from_agent: "researcher" },
        }),
        msg({ id: "a", role: "agent", content: "готово" }),
      ],
      t,
      "ru",
    );
    const nodes = groupTimeline(items);
    expect(nodes.map((node) => node.type)).toEqual(["message", "delegation", "message"]);
    if (nodes[1]!.type !== "delegation") throw new Error("type");
    expect(nodes[1]!.item.state).toBe("answered");
  });
});
