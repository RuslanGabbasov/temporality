import { describe, expect, it } from "vitest";

import type { TimelineNode, TimelineQuestionItem, TimelineToolItem } from "@temporality/ui-core";

import { deriveTurnPhase } from "./turnState";
import { failStream, waitingStream } from "./streaming";

function tool(overrides: Partial<TimelineToolItem>): TimelineNode {
  return {
    type: "tool",
    item: {
      kind: "tool",
      id: "op-1",
      tool: "run_command",
      at: "2026-12-10T10:00:00.000Z",
      state: "running",
      ...overrides,
    },
  };
}

function question(overrides: Partial<TimelineQuestionItem>): TimelineNode {
  return {
    type: "question",
    item: {
      kind: "question",
      id: "h-1",
      question: "Продолжить?",
      at: "2026-12-10T10:00:00.000Z",
      state: "pending",
      ...overrides,
    },
  };
}

describe("deriveTurnPhase", () => {
  it("без потока и сигналов — покой", () => {
    expect(deriveTurnPhase([], undefined)).toBe("idle");
  });

  it("активный поток без событий инструментов — генерация", () => {
    expect(deriveTurnPhase([], waitingStream())).toBe("working");
  });

  it("последний значимый сигнал — выполняющийся инструмент", () => {
    const nodes = [tool({ state: "done" }), tool({ id: "op-2" })];
    expect(deriveTurnPhase(nodes, waitingStream())).toBe("waiting_tool");
  });

  it("открытый вопрос важнее генерации", () => {
    const nodes = [question({}), tool({ state: "done" })];
    expect(deriveTurnPhase(nodes, waitingStream())).toBe("waiting_user");
  });

  it("закрытый вопрос и завершённые инструменты не мешают генерации", () => {
    const nodes = [question({ state: "answered", answer: "да" }), tool({ state: "done" })];
    expect(deriveTurnPhase(nodes, waitingStream())).toBe("working");
  });

  it("ошибка потока — состояние ошибки", () => {
    expect(deriveTurnPhase([tool({ state: "done" })], failStream("нет связи"))).toBe("error");
  });
});
