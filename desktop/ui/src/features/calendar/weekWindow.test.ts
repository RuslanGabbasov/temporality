/**
 * Окно дня шкалы недели: ночь сворачивается, дню достаётся место (morgen.so).
 */

import { describe, expect, it } from "vitest";

import { MIN_WINDOW_MINUTES, fitWindow, isWorkday } from "./weekWindow";

describe("fitWindow", () => {
  it("opens the work window plus an hour when nothing happens", () => {
    expect(fitWindow()).toEqual({ startMinutes: 8 * 60, endMinutes: 19 * 60 });
  });

  it("stretches to the earliest and latest items", () => {
    expect(fitWindow(7 * 60 + 30, 22 * 60 + 10)).toEqual({
      startMinutes: 7 * 60,
      endMinutes: 23 * 60,
    });
    expect(fitWindow(2 * 60, 3 * 60).startMinutes).toBe(2 * 60);
  });

  it("never leaves the day and keeps a minimal span", () => {
    expect(fitWindow(-30, 30).startMinutes).toBe(0);
    expect(fitWindow(23 * 60 + 30, 25 * 60).endMinutes).toBe(24 * 60);
    const narrow = fitWindow(12 * 60, 12 * 60 + 30);
    expect(narrow.endMinutes - narrow.startMinutes).toBeGreaterThanOrEqual(MIN_WINDOW_MINUTES);
  });
});

describe("isWorkday", () => {
  it("keeps monday through friday", () => {
    expect(isWorkday(new Date(2026, 11, 7))).toBe(true); // понедельник
    expect(isWorkday(new Date(2026, 11, 11))).toBe(true); // пятница
    expect(isWorkday(new Date(2026, 11, 12))).toBe(false); // суббота
    expect(isWorkday(new Date(2026, 11, 13))).toBe(false); // воскресенье
  });
});
