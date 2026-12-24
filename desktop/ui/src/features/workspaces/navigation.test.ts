/**
 * Семантика перехода «к задаче»: живая доставка слушателям + отложенная
 * копия для экрана, смонтированного после события (см.
 * features/artifacts/navigation.test.ts).
 */

import { describe, expect, it, vi } from "vitest";

import { consumeTaskJump, onTaskJump, requestTaskJump } from "./navigation";

describe("task navigation", () => {
  it("уведомляет слушателей и откладывает переход", () => {
    const listener = vi.fn();
    const unsubscribe = onTaskJump(listener);
    requestTaskJump({ taskId: "task-1" });

    expect(listener).toHaveBeenCalledWith({ taskId: "task-1" });
    expect(consumeTaskJump()).toEqual({ taskId: "task-1" });
    unsubscribe();
  });

  it("consume забирает отложенный переход однократно", () => {
    requestTaskJump({ taskId: "task-2" });
    expect(consumeTaskJump()).toEqual({ taskId: "task-2" });
    expect(consumeTaskJump()).toBeUndefined();
  });

  it("отписка прекращает живую доставку, но не буфер", () => {
    const listener = vi.fn();
    const unsubscribe = onTaskJump(listener);
    unsubscribe();
    requestTaskJump({ taskId: "task-3" });
    expect(listener).not.toHaveBeenCalled();
    expect(consumeTaskJump()).toEqual({ taskId: "task-3" });
  });
});
