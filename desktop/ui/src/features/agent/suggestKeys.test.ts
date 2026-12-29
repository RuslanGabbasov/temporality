/**
 * «Саггесты в диалоге работают плохо: выбор стрелками не работает, и Enter
 * сразу отправляет сообщение в чат вместо того, чтобы вставить текст
 * подсказки.»
 *
 * Проверяется решение «что делает клавиша», а не отрисовка: подсказка — это
 * список выбора, и вести себя она обязана как список выбора.
 */

import { describe, expect, it } from "vitest";

import { nextActiveIndex, suggestKeyAction } from "./suggestKeys";

describe("выбор варианта стрелками", () => {
  it("стрелка вниз идёт к следующему варианту", () => {
    expect(suggestKeyAction("ArrowDown", { count: 3, active: 0 })).toEqual({ type: "move", index: 1 });
    expect(suggestKeyAction("ArrowDown", { count: 3, active: 1 })).toEqual({ type: "move", index: 2 });
  });

  it("стрелка вверх идёт к предыдущему", () => {
    expect(suggestKeyAction("ArrowUp", { count: 3, active: 2 })).toEqual({ type: "move", index: 1 });
  });

  it("список ходит по кругу, а не упирается в край", () => {
    expect(suggestKeyAction("ArrowDown", { count: 3, active: 2 })).toEqual({ type: "move", index: 0 });
    expect(suggestKeyAction("ArrowUp", { count: 3, active: 0 })).toEqual({ type: "move", index: 2 });
    expect(nextActiveIndex(3, 0, -1)).toBe(2);
    expect(nextActiveIndex(3, 2, 1)).toBe(0);
  });

  it("один вариант остаётся выбранным", () => {
    expect(suggestKeyAction("ArrowDown", { count: 1, active: 0 })).toEqual({ type: "move", index: 0 });
  });

  it("номер за пределами списка не ломает выбор", () => {
    expect(suggestKeyAction("ArrowDown", { count: 3, active: 99 })).toEqual({ type: "move", index: 1 });
  });
});

describe("Enter вставляет подсказку, а не отправляет сообщение", () => {
  it("Enter выбирает подсвеченный вариант", () => {
    expect(suggestKeyAction("Enter", { count: 3, active: 1 })).toEqual({ type: "pick", index: 1 });
  });

  it("Tab тоже вставляет выбранное", () => {
    expect(suggestKeyAction("Tab", { count: 3, active: 2 })).toEqual({ type: "pick", index: 2 });
  });

  it("Enter+Shift остаётся переносом строки, а не выбором", () => {
    expect(suggestKeyAction("Enter", { count: 3, active: 1, shift: true })).toEqual({ type: "none" });
  });

  it("без подсказок Enter ничего не перехватывает — сообщение отправляется", () => {
    expect(suggestKeyAction("Enter", { count: 0, active: 0 })).toEqual({ type: "none" });
    expect(suggestKeyAction("ArrowDown", { count: 0, active: 0 })).toEqual({ type: "none" });
    expect(suggestKeyAction("Tab", { count: 0, active: 0 })).toEqual({ type: "none" });
  });
});

describe("закрытие подсказки", () => {
  it("Escape закрывает список, ничего не вставляя", () => {
    expect(suggestKeyAction("Escape", { count: 3, active: 1 })).toEqual({ type: "dismiss" });
  });

  it("обычные буквы остаются вводом текста", () => {
    expect(suggestKeyAction("a", { count: 3, active: 0 })).toEqual({ type: "none" });
    expect(suggestKeyAction("Backspace", { count: 3, active: 0 })).toEqual({ type: "none" });
  });
});
