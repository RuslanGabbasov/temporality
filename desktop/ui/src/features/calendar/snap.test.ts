import { describe, expect, it } from "vitest";

import {
  DEFAULT_BLOCK_MINUTES,
  MAX_BLOCK_MINUTES,
  MIN_BLOCK_MINUTES,
  clampDuration,
  deltaToMinutes,
  endFromDuration,
  isSnapStep,
  snapDate,
  snapDuration,
  snapMinutes,
} from "./snap";
import { minutesOfDay } from "./time";

describe("snap: привязка к сетке", () => {
  it("snapMinutes округляет до шага 5/15", () => {
    expect(snapMinutes(52, 15)).toBe(45);
    expect(snapMinutes(53, 15)).toBe(60);
    expect(snapMinutes(52, 5)).toBe(50);
    expect(snapMinutes(0, 15)).toBe(0);
    expect(snapMinutes(-8, 15)).toBe(-15);
  });

  it("snapDate привязывает дату к сетке в пределах дня", () => {
    const date = new Date(2026, 0, 5, 10, 7, 34);
    const snapped = snapDate(date, 15);
    expect(minutesOfDay(snapped)).toBe(10 * 60);
    expect(snapped.getSeconds()).toBe(0);
    const snapped5 = snapDate(date, 5);
    expect(minutesOfDay(snapped5)).toBe(10 * 60 + 5);
  });

  it("isSnapStep принимает только 5 и 15", () => {
    expect(isSnapStep(5)).toBe(true);
    expect(isSnapStep(15)).toBe(true);
    expect(isSnapStep(30)).toBe(false);
    expect(isSnapStep(1)).toBe(false);
  });
});

describe("snap: длительности", () => {
  it("clampDuration удерживает блок в допустимых границах", () => {
    expect(clampDuration(5)).toBe(MIN_BLOCK_MINUTES);
    expect(clampDuration(90)).toBe(90);
    expect(clampDuration(24 * 60)).toBe(MAX_BLOCK_MINUTES);
    expect(MIN_BLOCK_MINUTES).toBe(15);
    expect(DEFAULT_BLOCK_MINUTES).toBe(60);
  });

  it("snapDuration привязывает конец к сетке и ограничивает длительность", () => {
    const start = new Date(2026, 0, 5, 10, 0);
    expect(snapDuration(start, new Date(2026, 0, 5, 10, 52), 15)).toBe(45);
    expect(snapDuration(start, new Date(2026, 0, 5, 10, 53), 15)).toBe(60);
    expect(snapDuration(start, new Date(2026, 0, 5, 9, 0), 15)).toBe(MIN_BLOCK_MINUTES);
  });

  it("deltaToMinutes переводит пиксели курсора в минуты с snap", () => {
    expect(deltaToMinutes(30, 60, 15)).toBe(30);
    expect(deltaToMinutes(23, 60, 15)).toBe(30);
    expect(deltaToMinutes(22, 60, 15)).toBe(15);
    expect(deltaToMinutes(-23, 60, 5)).toBe(-25);
  });

  it("endFromDuration строит конец блока", () => {
    const start = new Date(2026, 0, 5, 9, 30);
    const end = endFromDuration(start, 45);
    expect(minutesOfDay(end)).toBe(10 * 60 + 15);
  });
});
