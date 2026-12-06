import { describe, expect, it } from "vitest";

import { computeWindow, scrollTopFor } from "./virtual";

describe("computeWindow", () => {
  it("renders the first window at the top", () => {
    const w = computeWindow(0, 200, 1000, 40, 2);
    expect(w.start).toBe(0);
    expect(w.end).toBe(8); // 5 видимых + 1 запас + 2 overscan вперёд
    expect(w.offsetY).toBe(0);
    expect(w.totalHeight).toBe(40000);
  });

  it("offsets the window when scrolled", () => {
    const w = computeWindow(4000, 200, 1000, 40, 2);
    expect(w.start).toBe(98); // первый видимый 100, минус overscan 2
    expect(w.offsetY).toBe(98 * 40);
    expect(w.end).toBeLessThanOrEqual(1000);
  });

  it("clamps at the end of the list", () => {
    const w = computeWindow(99_999, 200, 1000, 40, 2);
    expect(w.end).toBe(1000);
    expect(w.start).toBeLessThan(1000);
  });

  it("handles empty lists and zero sizes", () => {
    expect(computeWindow(100, 200, 0, 40)).toEqual({ start: 0, end: 0, offsetY: 0, totalHeight: 0 });
    const w = computeWindow(-50, 0, 10, 40, 0);
    expect(w.start).toBe(0);
    expect(w.totalHeight).toBe(400);
  });
});

describe("scrollTopFor", () => {
  it("returns minimal scroll to reveal an item", () => {
    expect(scrollTopFor(0, 40, 200)).toBe(0);
    expect(scrollTopFor(4, 40, 200)).toBe(0); // 160..200 ещё помещается
    expect(scrollTopFor(5, 40, 200)).toBe(40); // 200..240 → скролл на 40
    expect(scrollTopFor(10, 40, 200)).toBe(240);
  });
});
