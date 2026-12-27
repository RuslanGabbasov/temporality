/**
 * Режимы детализации отображения агентской работы (§8.3 ТЗ next-ux-refactoring):
 * краткий, обычный, подробный.
 *
 * Ключевое требование ТЗ: «Режим определяет отображение, а не полноту хранения
 * данных» — поэтому проверяем именно отбор узлов ленты, а не их удаление.
 */

import { describe, expect, it } from "vitest";

import type { TimelineNode } from "@temporality/ui-core";
import {
  filterTimelineByLevel,
  nodeVisibleAtLevel,
} from "./activityDetailLevel";

function toolNode(state: "done" | "failed" | "running" | "blocked"): TimelineNode {
  return {
    type: "tool",
    item: {
      kind: "tool",
      id: "op-1",
      tool: "local_shell",
      at: "2026-12-27T10:00:00.000Z",
      state,
    },
  } as TimelineNode;
}

const questionNode = {
  type: "question",
  item: { kind: "question", id: "q-1", question: "Какую ветку использовать?", state: "pending", at: "2026-12-27T10:00:00.000Z" },
} as unknown as TimelineNode;

const activityNode = {
  type: "activity",
  items: [{ kind: "activity", id: "a-1", text: "чтение контекста", at: "2026-12-27T10:00:00.000Z" }],
} as unknown as TimelineNode;

const delegationNode = {
  type: "delegation",
  item: { kind: "delegation", id: "d-1", lines: ["делегировано"], at: "2026-12-27T10:00:00.000Z" },
} as unknown as TimelineNode;

describe("режимы детализации агентской работы (§8.3)", () => {
  it("подробный показывает всё — полная трасса без фильтрации", () => {
    for (const node of [toolNode("done"), questionNode, activityNode, delegationNode]) {
      expect(nodeVisibleAtLevel(node, "detailed")).toBe(true);
    }
  });

  it("краткий показывает запросы и существенные ошибки, но не техническую активность", () => {
    // Запрос к человеку — всегда: он требует действия, а не любопытства.
    expect(nodeVisibleAtLevel(questionNode, "brief")).toBe(true);
    // Существенные ошибки доходят до человека в любом режиме.
    expect(nodeVisibleAtLevel(toolNode("failed"), "brief")).toBe(true);
    expect(nodeVisibleAtLevel(toolNode("blocked"), "brief")).toBe(true);
    // Обычный вызов инструмента и лента активности в кратком скрыты.
    expect(nodeVisibleAtLevel(toolNode("done"), "brief")).toBe(false);
    expect(nodeVisibleAtLevel(activityNode, "brief")).toBe(false);
    expect(nodeVisibleAtLevel(delegationNode, "brief")).toBe(false);
  });

  it("обычный показывает инструменты и этапы, но не полную трассу", () => {
    expect(nodeVisibleAtLevel(toolNode("done"), "normal")).toBe(true);
    expect(nodeVisibleAtLevel(delegationNode, "normal")).toBe(true);
    expect(nodeVisibleAtLevel(activityNode, "normal")).toBe(true);
  });

  it("фильтрация сохраняет порядок и не трогает сами данные", () => {
    const nodes = [activityNode, questionNode, toolNode("done"), toolNode("failed")];
    const brief = filterTimelineByLevel(nodes, "brief");
    // Порядок сохранён: сначала запрос, затем упавший инструмент.
    expect(brief.map((node) => node.type)).toEqual(["question", "tool"]);
    expect((brief[1] as { item: { state: string } }).item.state).toBe("failed");
    // Исходный массив не изменён — режим не удаляет данные, а отбирает показ.
    expect(nodes).toHaveLength(4);
  });

  it("пустая лента не ломает ни один режим", () => {
    for (const level of ["brief", "normal", "detailed"] as const) {
      expect(filterTimelineByLevel([], level)).toEqual([]);
    }
  });
});
