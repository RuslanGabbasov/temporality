import { describe, expect, it } from "vitest";

import { formatDurationInput, formatHM, parseEstimateMinutes } from "./estimate";

describe("parseEstimateMinutes", () => {
  it("понимает часы, минуты и их сочетания", () => {
    expect(parseEstimateMinutes("90")).toBe(90);
    expect(parseEstimateMinutes("45м")).toBe(45);
    expect(parseEstimateMinutes("45 мин")).toBe(45);
    expect(parseEstimateMinutes("1ч")).toBe(60);
    expect(parseEstimateMinutes("1ч 30м")).toBe(90);
    expect(parseEstimateMinutes("1ч30м")).toBe(90);
    expect(parseEstimateMinutes("1.5ч")).toBe(90);
    expect(parseEstimateMinutes("2h")).toBe(120);
    expect(parseEstimateMinutes("1 h 30 min")).toBe(90);
  });

  it("понимает формат часов:минут", () => {
    expect(parseEstimateMinutes("1:30")).toBe(90);
    expect(parseEstimateMinutes("0:45")).toBe(45);
    expect(parseEstimateMinutes("2:00")).toBe(120);
    expect(parseEstimateMinutes("1:75")).toBeNull();
  });

  it("отбрасывает мусор и нули", () => {
    expect(parseEstimateMinutes("")).toBeNull();
    expect(parseEstimateMinutes("30м кота")).toBeNull();
    expect(parseEstimateMinutes("скоро")).toBeNull();
    expect(parseEstimateMinutes("0")).toBeNull();
    expect(parseEstimateMinutes("0ч")).toBeNull();
  });
});

describe("форматирование", () => {
  it("показывает, как поле поняло ввод", () => {
    expect(formatHM(90)).toBe("1:30");
    expect(formatHM(45)).toBe("0:45");
  });

  it("нормализует ввод в компактную форму", () => {
    expect(formatDurationInput(90)).toBe("1ч 30м");
    expect(formatDurationInput(120)).toBe("2ч");
    expect(formatDurationInput(45)).toBe("45м");
    expect(formatDurationInput(0)).toBe("0м");
  });
});
