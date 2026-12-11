/**
 * Редактор задачи: сборка правила повтора. Конвертация дат переехала в
 * dateInput.ts (текстовый ввод с натуральными словами) — там же её тесты.
 */

import { describe, expect, it } from "vitest";

import { buildRecurrenceRule } from "./TaskEditModal";

describe("buildRecurrenceRule", () => {
  it("returns null for the empty frequency (no repeat)", () => {
    expect(buildRecurrenceRule("", "1")).toBeNull();
  });

  it("builds the rule with a normalized interval", () => {
    expect(buildRecurrenceRule("weekly", "2")).toEqual({
      frequency: "weekly",
      interval: 2,
      by_weekday: [],
    });
    expect(buildRecurrenceRule("daily", "0")).toEqual({
      frequency: "daily",
      interval: 1,
      by_weekday: [],
    });
    expect(buildRecurrenceRule("monthly", "не число")).toEqual({
      frequency: "monthly",
      interval: 1,
      by_weekday: [],
    });
  });
});
