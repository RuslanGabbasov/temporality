/**
 * Отложенные переходы к диалогу и Run: без буфера переход из Waiting for Me
 * терял выбор диалога и скролл к вопросу — событие срабатывало до монтирования
 * экрана агентов (раздел переключала оболочка), и слушатель экрана не получал
 * ничего. Здесь проверяем связку «живая доставка + отложенная копия».
 */

import { describe, expect, it, vi } from "vitest";

import {
  consumeDialogJump,
  consumeRunJump,
  onDialogJump,
  onRunJump,
  requestDialogJump,
  requestRunJump,
} from "./navigation";

describe("dialog navigation", () => {
  it("уведомляет слушателей и откладывает переход", () => {
    const listener = vi.fn();
    const unsubscribe = onDialogJump(listener);
    const jump = { taskId: "task-1", questionId: "hreq-1" };
    requestDialogJump(jump);

    expect(listener).toHaveBeenCalledWith(jump);
    expect(consumeDialogJump()).toEqual(jump);
    unsubscribe();
  });

  it("consume забирает отложенный переход однократно", () => {
    requestDialogJump({ taskId: "task-2" });
    expect(consumeDialogJump()).toEqual({ taskId: "task-2" });
    expect(consumeDialogJump()).toBeUndefined();
  });

  it("переход без слушателей доступен при монтировании экрана", () => {
    requestDialogJump({ taskId: "task-3", questionId: "hreq-3" });
    expect(consumeDialogJump()).toEqual({ taskId: "task-3", questionId: "hreq-3" });
  });
});

describe("run navigation", () => {
  it("уведомляет слушателей и откладывает переход", () => {
    const listener = vi.fn();
    const unsubscribe = onRunJump(listener);
    requestRunJump({ runId: "run-1" });

    expect(listener).toHaveBeenCalledWith({ runId: "run-1" });
    expect(consumeRunJump()).toEqual({ runId: "run-1" });
    unsubscribe();
  });

  it("consume забирает отложенный переход однократно", () => {
    requestRunJump({ runId: "run-2" });
    expect(consumeRunJump()).toEqual({ runId: "run-2" });
    expect(consumeRunJump()).toBeUndefined();
  });
});
