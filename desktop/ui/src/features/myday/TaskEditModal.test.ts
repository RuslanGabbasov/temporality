/**
 * Редактор задачи: конвертация дат между ISO и datetime-local (локальное
 * время), пустое значение — сигнал очистки срока.
 */

import { describe, expect, it } from "vitest";

import { fromLocalInput, toLocalInput } from "./TaskEditModal";

describe("toLocalInput", () => {
  it("formats iso as the local datetime-local value", () => {
    const iso = new Date(2026, 11, 7, 18, 30).toISOString();
    expect(toLocalInput(iso)).toBe("2026-12-07T18:30");
  });

  it("returns empty string for missing or broken dates", () => {
    expect(toLocalInput(undefined)).toBe("");
    expect(toLocalInput("")).toBe("");
    expect(toLocalInput("не дата")).toBe("");
  });
});

describe("fromLocalInput", () => {
  it("parses the local value back to iso", () => {
    const value = fromLocalInput("2026-12-07T18:30");
    expect(value).toBe(new Date(2026, 11, 7, 18, 30).toISOString());
  });

  it("treats empty or broken values as no date", () => {
    expect(fromLocalInput("")).toBeUndefined();
    expect(fromLocalInput("   ")).toBeUndefined();
    expect(fromLocalInput("не дата")).toBeUndefined();
  });

  it("round-trips through toLocalInput", () => {
    const iso = new Date(2026, 0, 1, 9, 5).toISOString();
    expect(fromLocalInput(toLocalInput(iso))).toBe(iso);
  });
});
