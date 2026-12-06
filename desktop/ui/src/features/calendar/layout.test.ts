import { describe, expect, it } from "vitest";

import { columnLeft, columnWidth, layoutItems, type LayoutSpan } from "./layout";

function span(startHour: number, startMin: number, endHour: number, endMin: number): LayoutSpan {
  return {
    start: new Date(2026, 0, 5, startHour, startMin),
    end: new Date(2026, 0, 5, endHour, endMin),
  };
}

describe("layout: размещение пересекающихся событий по колонкам", () => {
  it("непересекающиеся события занимают колонку 0", () => {
    const placed = layoutItems([span(9, 0, 10, 0), span(10, 0, 11, 0)]);
    expect(placed.map((entry) => entry.column)).toEqual([0, 0]);
    expect(placed.map((entry) => entry.columns)).toEqual([1, 1]);
  });

  it("пересекающиеся события получают разные колонки", () => {
    const a = span(10, 0, 11, 0);
    const b = span(10, 30, 11, 30);
    const placed = layoutItems([a, b]);
    expect(placed[0]!.column).toBe(0);
    expect(placed[1]!.column).toBe(1);
    expect(placed.map((entry) => entry.columns)).toEqual([2, 2]);
  });

  it("кластер пересечений имеет общую ширину, вложенные события идут раньше", () => {
    const outer = span(9, 0, 12, 0);
    const inner = span(10, 0, 11, 0);
    const placed = layoutItems([inner, outer]);
    expect(placed[0]!.item).toBe(outer); // сортировка: сначала более ранний/длинный
    expect(placed[0]!.column).toBe(0);
    expect(placed[1]!.column).toBe(1);
    expect(placed.map((entry) => entry.columns)).toEqual([2, 2]);
  });

  it("цепочка A→B→C переиспользует освободившуюся колонку", () => {
    const a = span(10, 0, 11, 0);
    const b = span(10, 30, 11, 30);
    const c = span(11, 0, 12, 0);
    const placed = layoutItems([a, b, c]);
    expect(placed.map((entry) => entry.column)).toEqual([0, 1, 0]);
    expect(placed.map((entry) => entry.columns)).toEqual([2, 2, 2]);
  });

  it("независимые кластеры размещаются независимо", () => {
    const placed = layoutItems([span(9, 0, 10, 0), span(14, 0, 15, 0), span(14, 0, 14, 30)]);
    expect(placed[0]!.columns).toBe(1);
    expect(placed[1]!.columns).toBe(2);
    expect(placed[2]!.columns).toBe(2);
  });

  it("пустой список — пустое размещение", () => {
    expect(layoutItems([])).toEqual([]);
  });
});

describe("layout: геометрия колонок", () => {
  it("columnLeft и columnWidth дают доли ширины", () => {
    expect(columnLeft(0, 2)).toBe(0);
    expect(columnLeft(1, 2)).toBe(50);
    expect(columnWidth(2)).toBeCloseTo(48.5);
    expect(columnWidth(1, 0)).toBe(100);
    expect(columnLeft(0, 0)).toBe(0);
  });
});
