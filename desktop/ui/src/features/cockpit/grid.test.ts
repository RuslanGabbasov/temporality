import { describe, expect, it } from "vitest";

import {
  GRID_COLUMNS,
  clampPosition,
  moveItem,
  packWidgets,
  overlaps,
  relayout,
  resizeItem,
  type GridItem,
} from "./grid";

function item(id: string, x: number, y: number, w = 4, h = 2): GridItem {
  return { id, position: { x, y, w, h } };
}

describe("clampPosition", () => {
  it("keeps valid positions untouched", () => {
    expect(clampPosition({ x: 3, y: 1, w: 4, h: 2 })).toEqual({ x: 3, y: 1, w: 4, h: 2 });
  });

  it("clamps size and offsets into the grid", () => {
    expect(clampPosition({ x: 11, y: -2, w: 99, h: 99 })).toEqual({
      x: 0,
      y: 0,
      w: GRID_COLUMNS,
      h: 8,
    });
    expect(clampPosition({ x: 0, y: 0, w: 0, h: 0 })).toEqual({ x: 0, y: 0, w: 2, h: 1 });
  });
});

describe("relayout", () => {
  it("resolves overlaps and packs widgets to the top", () => {
    const positions = relayout([item("a", 0, 0), item("b", 0, 0), item("c", 0, 3)]);
    const a = positions["a"];
    const b = positions["b"];
    const c = positions["c"];
    expect(overlaps(a, b)).toBe(false);
    expect(overlaps(a, c)).toBe(false);
    expect(overlaps(b, c)).toBe(false);
    // Компактность: столбик из трёх виджетов подтягивается вверх без зазоров.
    expect(a).toEqual({ x: 0, y: 0, w: 4, h: 2 });
    expect(b).toEqual({ x: 0, y: 2, w: 4, h: 2 });
    expect(c).toEqual({ x: 0, y: 4, w: 4, h: 2 });
  });

  it("keeps the dragged widget exactly where it was dropped", () => {
    const positions = relayout([item("a", 0, 0), item("b", 8, 4)], "b");
    expect(positions["b"]).toEqual({ x: 8, y: 4, w: 4, h: 2 });
    expect(positions["a"]).toEqual({ x: 0, y: 0, w: 4, h: 2 });
  });

  it("pushes overlapping widgets below the dropped one", () => {
    const positions = relayout([item("a", 0, 0), item("b", 0, 0)], "b");
    expect(positions["b"]).toEqual({ x: 0, y: 0, w: 4, h: 2 });
    expect(positions["a"].y).toBeGreaterThanOrEqual(2);
    expect(overlaps(positions["a"], positions["b"])).toBe(false);
  });

  it("is deterministic for equal positions", () => {
    const first = relayout([item("a", 0, 0), item("b", 0, 0)]);
    const second = relayout([item("b", 0, 0), item("a", 0, 0)]);
    expect(first).toEqual(second);
  });
});

describe("moveItem", () => {
  it("moves a widget and reflows the rest", () => {
    const items = [item("a", 0, 0), item("b", 4, 0)];
    const positions = moveItem(items, "a", 4, 2);
    expect(positions["a"]).toEqual({ x: 4, y: 2, w: 4, h: 2 });
    expect(overlaps(positions["a"], positions["b"])).toBe(false);
  });

  it("clamps the drop target into the grid", () => {
    const positions = moveItem([item("a", 0, 0)], "a", 50, -3);
    expect(positions["a"]).toEqual({ x: 8, y: 0, w: 4, h: 2 });
  });
});

describe("resizeItem", () => {
  it("resizes within bounds and reflows neighbours", () => {
    const items = [item("a", 0, 0), item("b", 4, 0)];
    const positions = resizeItem(items, "a", 6, 3);
    expect(positions["a"]).toEqual({ x: 0, y: 0, w: 6, h: 3 });
    expect(overlaps(positions["a"], positions["b"])).toBe(false);
  });

  it("clamps size to the grid limits", () => {
    const positions = resizeItem([item("a", 0, 0)], "a", 99, 99);
    expect(positions["a"]).toEqual({ x: 0, y: 0, w: GRID_COLUMNS, h: 8 });
  });
});

describe("packWidgets", () => {
  it("fills the grid left to right and wraps to the next row", () => {
    const positions = packWidgets([
      { id: "a", position: { x: 0, y: 0, w: 4, h: 2 } },
      { id: "b", position: { x: 0, y: 2, w: 4, h: 2 } },
      { id: "c", position: { x: 0, y: 4, w: 4, h: 2 } },
      { id: "d", position: { x: 0, y: 6, w: 4, h: 2 } },
    ]);
    expect(positions["a"]).toEqual({ x: 0, y: 0, w: 4, h: 2 });
    expect(positions["b"]).toEqual({ x: 4, y: 0, w: 4, h: 2 });
    expect(positions["c"]).toEqual({ x: 8, y: 0, w: 4, h: 2 });
    expect(positions["d"]).toEqual({ x: 0, y: 2, w: 4, h: 2 });
  });

  it("respects column overflow with narrow widgets", () => {
    const positions = packWidgets([
      { id: "a", position: { x: 0, y: 0, w: 3, h: 1 } },
      { id: "b", position: { x: 0, y: 1, w: 3, h: 1 } },
      { id: "c", position: { x: 0, y: 2, w: 3, h: 1 } },
      { id: "d", position: { x: 0, y: 3, w: 3, h: 1 } },
      { id: "e", position: { x: 0, y: 4, w: 3, h: 1 } },
    ]);
    expect(positions["d"]).toEqual({ x: 9, y: 0, w: 3, h: 1 });
    expect(positions["e"]).toEqual({ x: 0, y: 1, w: 3, h: 1 });
  });
});
