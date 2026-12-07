import { describe, expect, it } from "vitest";
import { clampDragDelta } from "./timeline";

describe("clampDragDelta", () => {
  it("keeps a free drag unchanged", () => {
    expect(clampDragDelta(9 * 60, 10 * 60, 30, 7 * 60, 22 * 60)).toBe(30);
  });

  it("stops the block at the window edges", () => {
    expect(clampDragDelta(7 * 60 + 30, 8 * 60 + 30, -60, 7 * 60, 22 * 60)).toBe(-30);
    expect(clampDragDelta(21 * 60, 22 * 60, 60, 7 * 60, 22 * 60)).toBe(0);
  });
});

import { buildTimelineLayout } from "./timeline";
import type { TimelineEntry } from "./timeline";

const DAY = new Date(2026, 11, 6); // 6 Dec 2026

function at(h: number, m = 0): Date {
  const d = new Date(DAY);
  d.setHours(h, m, 0, 0);
  return d;
}

function entry(id: string, startH: number, endH: number, startM = 0, endM = 0): TimelineEntry {
  return { id, kind: "event", title: id, start: at(startH, startM), end: at(endH, endM) };
}

describe("buildTimelineLayout", () => {
  it("positions entries within the day window (07:00–22:00)", () => {
    const layout = buildTimelineLayout([entry("e1", 8, 10)], DAY);
    expect(layout.hours[0]).toBe(7);
    expect(layout.hours[layout.hours.length - 1]).toBe(22);
    const e = layout.entries[0];
    // окно 15 часов: 08:00 → 1/15, высота 2/15
    expect(e.top).toBeCloseTo(1 / 15, 5);
    expect(e.height).toBeCloseTo(2 / 15, 5);
    expect(e.column).toBe(0);
    expect(e.columns).toBe(1);
  });

  it("splits overlapping entries into columns", () => {
    const layout = buildTimelineLayout(
      [entry("a", 9, 10), entry("b", 9, 10), entry("c", 9, 10)],
      DAY,
    );
    const columns = layout.entries.map((e) => e.column);
    expect(new Set(columns).size).toBe(3);
    expect(layout.entries.every((e) => e.columns === 3)).toBe(true);
  });

  it("keeps sequential entries in a single column", () => {
    const layout = buildTimelineLayout([entry("a", 9, 10), entry("b", 10, 11)], DAY);
    expect(layout.entries.every((e) => e.column === 0 && e.columns === 1)).toBe(true);
  });

  it("shares the widest column count only within the overlap cluster", () => {
    const layout = buildTimelineLayout(
      [entry("a", 9, 10), entry("b", 9, 10), entry("c", 14, 15)],
      DAY,
    );
    const byId = new Map(layout.entries.map((e) => [e.id, e]));
    expect(byId.get("a")?.columns).toBe(2);
    expect(byId.get("b")?.columns).toBe(2);
    expect(byId.get("c")?.columns).toBe(1);
    expect(byId.get("c")?.column).toBe(0);
  });

  it("enforces a minimum height for short entries", () => {
    const layout = buildTimelineLayout([entry("s", 12, 12, 0, 5)], DAY, { minHeight: 0.02 });
    expect(layout.entries[0].height).toBeCloseTo(0.02, 5);
  });

  it("computes the now line and clamps out-of-window entries", () => {
    const layout = buildTimelineLayout([entry("e", 12, 13)], DAY, { now: at(16, 30) });
    // 16:30 → (9.5ч)/(15ч)
    expect(layout.now).toBeCloseTo(9.5 / 15, 5);

    const outside = buildTimelineLayout([entry("e", 12, 13)], DAY, { now: at(2, 0) });
    expect(outside.now).toBeNull();

    const clamped = buildTimelineLayout([entry("early", 5, 6)], DAY);
    expect(clamped.entries[0].top).toBe(0);
    expect(clamped.entries[0].height).toBeGreaterThan(0);
  });
});
