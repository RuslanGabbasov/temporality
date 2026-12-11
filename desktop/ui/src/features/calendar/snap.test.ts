import { describe, expect, it } from "vitest";

import {
  DEFAULT_BLOCK_MINUTES,
  MAX_BLOCK_MINUTES,
  MIN_BLOCK_MINUTES,
  blockDropPlacement,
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

describe("snap: размещение по дропу в колонке недели", () => {
  it("привязывает начало к сетке 15 и держит длительность", () => {
    expect(blockDropPlacement(10 * 60 + 7, 30)).toEqual({ startMin: 10 * 60, endMin: 10 * 60 + 30 });
    expect(blockDropPlacement(10 * 60 + 8, 45)).toEqual({ startMin: 10 * 60 + 15, endMin: 10 * 60 + 60 });
  });

  it("не выпускает блок за сутки и не даёт короче минимума", () => {
    // Дроп у нижней кромки: 23:50 → snap 23:45 (это же — предельный старт), конец — полночь.
    expect(blockDropPlacement(23 * 60 + 50, 60)).toEqual({ startMin: 23 * 60 + 45, endMin: 24 * 60 });
    expect(blockDropPlacement(24 * 60, 30)).toEqual({ startMin: 24 * 60 - MIN_BLOCK_MINUTES, endMin: 24 * 60 });
    // Отрицательная точка дропа — верх суток, длительность поднимается до минимума.
    expect(blockDropPlacement(-20, 5)).toEqual({ startMin: 0, endMin: MIN_BLOCK_MINUTES });
  });
});
