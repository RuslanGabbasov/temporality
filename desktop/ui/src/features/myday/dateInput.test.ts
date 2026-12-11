import { describe, expect, it } from "vitest";

import { describeDate, formatDateTimeInput, parseDateInput } from "./dateInput";

// Четверг, 10 декабря 2026, 12:00 — фиксированный «сейчас» для детерминизма.
const NOW = new Date(2026, 11, 10, 12, 0);
const iso = (month: number, day: number, hours = 18, minutes = 0, year = 2026): string =>
  new Date(year, month - 1, day, hours, minutes).toISOString();

describe("parseDateInput", () => {
  it("понимает локальный формат и ISO", () => {
    expect(parseDateInput("10.12.2026", NOW)).toBe(iso(12, 10));
    expect(parseDateInput("10.12.2026 15:30", NOW)).toBe(iso(12, 10, 15, 30));
    expect(parseDateInput("2026-12-10", NOW)).toBe(iso(12, 10));
  });

  it("понимает натуральные слова", () => {
    expect(parseDateInput("сегодня", NOW)).toBe(iso(12, 10));
    expect(parseDateInput("завтра", NOW)).toBe(iso(12, 11));
    expect(parseDateInput("послезавтра 09:00", NOW)).toBe(iso(12, 12, 9, 0));
    expect(parseDateInput("через 3 дня", NOW)).toBe(iso(12, 13));
    expect(parseDateInput("через неделю", NOW)).toBe(iso(12, 17));
    expect(parseDateInput("в пятницу", NOW)).toBe(iso(12, 11));
  });

  it("понимает день и месяц, прошедшую дату относит на следующий год", () => {
    expect(parseDateInput("25 дек", NOW)).toBe(iso(12, 25));
    expect(parseDateInput("25.12", NOW)).toBe(iso(12, 25));
    expect(parseDateInput("5 дек", NOW)).toBe(iso(12, 5, 18, 0, 2027));
    expect(parseDateInput("25 декабря", NOW)).toBe(iso(12, 25));
  });

  it("отбрасывает мусор и невозможные даты", () => {
    expect(parseDateInput("", NOW)).toBeNull();
    expect(parseDateInput("32.13", NOW)).toBeNull();
    expect(parseDateInput("когда-нибудь", NOW)).toBeNull();
    expect(parseDateInput("31.02.2026", NOW)).toBeNull();
    expect(parseDateInput("в 25:00", NOW)).toBeNull();
  });
});

describe("describeDate / formatDateTimeInput", () => {
  it("показывает относительный день и время", () => {
    expect(describeDate(iso(12, 10, 18), NOW)).toBe("сегодня · 18:00");
    expect(describeDate(iso(12, 11, 9, 30), NOW)).toBe("завтра · 09:30");
    expect(describeDate(iso(12, 12), NOW)).toBe("послезавтра · 18:00");
  });

  it("форматирует значение для поля", () => {
    expect(formatDateTimeInput(iso(12, 10, 15, 30))).toBe("10.12.2026 15:30");
  });
});
