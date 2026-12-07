import { beforeAll, describe, expect, it } from "vitest";

import {
  addDays,
  addMonths,
  dateAtMinutes,
  dayKey,
  formatDuration,
  formatTime,
  intervalsOverlap,
  isSameDay,
  minutesOfDay,
  monthGridDays,
  monthGridRange,
  monthRange,
  overlapMinutes,
  parseDayKey,
  parseIso,
  startOfDay,
  startOfWeek,
  toIso,
  unionMinutes,
  viewRange,
  weekRange,
} from "./time";
import { setLocale } from "../../i18n";

beforeAll(() => setLocale("ru"));

describe("time: дни и минуты", () => {
  it("конвертирует ISO (UTC) и обратно", () => {
    const iso = "2026-01-05T14:30:00.000Z";
    expect(toIso(parseIso(iso))).toBe(iso);
  });

  it("dayKey/parseDayKey работают по локальному дню", () => {
    const date = new Date(2026, 0, 5, 14, 30);
    expect(dayKey(date)).toBe("2026-01-05");
    const parsed = parseDayKey("2026-01-05");
    expect(parsed.getFullYear()).toBe(2026);
    expect(parsed.getMonth()).toBe(0);
    expect(parsed.getDate()).toBe(5);
    expect(minutesOfDay(parsed)).toBe(0);
  });

  it("minutesOfDay и dateAtMinutes взаимно обратны", () => {
    const day = new Date(2026, 5, 10);
    expect(minutesOfDay(dateAtMinutes(day, 9 * 60 + 15))).toBe(9 * 60 + 15);
    expect(isSameDay(dateAtMinutes(day, 23 * 60 + 59), day)).toBe(true);
    expect(isSameDay(dateAtMinutes(day, 24 * 60), day)).toBe(false); // полночь следующего дня
  });

  it("addDays/addMonths сохраняют локальные поля", () => {
    const date = new Date(2026, 11, 31, 10, 0);
    const next = addDays(date, 1);
    expect(next.getMonth()).toBe(0);
    expect(next.getDate()).toBe(1);
    const month = addMonths(new Date(2026, 0, 15), 1);
    expect(month.getMonth()).toBe(1);
    expect(month.getDate()).toBe(1);
  });
});

describe("time: диапазоны недели/месяца", () => {
  const wednesday = new Date(2026, 0, 7, 15, 0); // 7 января 2026 — среда

  it("weekRange начинается с понедельника и полон (7 дней)", () => {
    const { from, to } = weekRange(wednesday);
    expect(from.getDay()).toBe(1);
    expect(from.getHours()).toBe(0);
    expect(isSameDay(to, addDays(from, 7))).toBe(true);
    expect(isSameDay(from, new Date(2026, 0, 5))).toBe(true);
  });

  it("monthRange покрывает месяц ровно", () => {
    const { from, to } = monthRange(wednesday);
    expect(from.getDate()).toBe(1);
    expect(from.getMonth()).toBe(0);
    expect(to.getMonth()).toBe(1);
    expect(to.getDate()).toBe(1);
  });

  it("monthGridRange — 42 дня, начиная с понедельника", () => {
    const { from, to } = monthGridRange(wednesday);
    expect(from.getDay()).toBe(1);
    expect(isSameDay(to, addDays(from, 42))).toBe(true);
    expect(monthGridDays(wednesday)).toHaveLength(42);
    expect(monthGridDays(wednesday)[0]!.getTime()).toBe(from.getTime());
  });

  it("viewRange выбирает диапазон по представлению", () => {
    expect(isSameDay(viewRange("day", wednesday).from, wednesday)).toBe(true);
    expect(viewRange("week", wednesday).from.getTime()).toBe(startOfWeek(wednesday).getTime());
    expect(viewRange("month", wednesday).from.getTime()).toBe(monthGridRange(wednesday).from.getTime());
  });

  it("startOfWeek по умолчанию — понедельник", () => {
    const sunday = new Date(2026, 0, 11, 12, 0);
    expect(startOfWeek(sunday).getDay()).toBe(1);
    expect(isSameDay(startOfWeek(sunday), new Date(2026, 0, 5))).toBe(true);
  });
});

describe("time: интервалы", () => {
  const a = { start: new Date(2026, 0, 5, 10, 0), end: new Date(2026, 0, 5, 11, 0) };
  const b = { start: new Date(2026, 0, 5, 10, 30), end: new Date(2026, 0, 5, 11, 30) };
  const c = { start: new Date(2026, 0, 5, 11, 0), end: new Date(2026, 0, 5, 12, 0) };

  it("полуоткрытые интервалы: касание — не пересечение", () => {
    expect(intervalsOverlap(a, b)).toBe(true);
    expect(intervalsOverlap(a, c)).toBe(false);
    expect(overlapMinutes(a, b)).toBe(30);
    expect(overlapMinutes(a, c)).toBe(0);
  });

  it("unionMinutes не считает пересечения дважды", () => {
    expect(unionMinutes([a, b, c])).toBe(120);
    expect(unionMinutes([a, c])).toBe(120);
    expect(unionMinutes([])).toBe(0);
  });
});

describe("time: форматирование (данные UTC, отображение локально)", () => {
  it("formatTime выводит локальное время часового пояса", () => {
    const instant = new Date(Date.UTC(2026, 0, 5, 14, 30));
    expect(formatTime(instant, "UTC")).toBe("14:30");
    expect(formatTime(instant, "Europe/Moscow")).toBe("17:30");
  });

  it("formatDuration склеивает часы и минуты", () => {
    expect(formatDuration(45)).toBe("45 мин");
    expect(formatDuration(60)).toBe("1 ч");
    expect(formatDuration(90)).toBe("1 ч 30 мин");
    expect(formatDuration(0)).toBe("0 мин");
  });

  it("startOfDay обнуляет время", () => {
    const day = startOfDay(new Date(2026, 3, 1, 23, 59));
    expect(day.getHours()).toBe(0);
    expect(day.getMinutes()).toBe(0);
  });
});
