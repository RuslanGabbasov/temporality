import { describe, expect, it } from "vitest";

import type { TimeBlock } from "../../api/types";

import { expandBlock, makeRecurrence, matchesDay, weekdayCode } from "./recurrence";

function block(start: Date, end: Date, recurrence?: TimeBlock["recurrence"]): TimeBlock {
  const result: TimeBlock = {
    id: "b1",
    title: "Повтор",
    start: start.toISOString(),
    end: end.toISOString(),
    focus: false,
  };
  if (recurrence) result.recurrence = recurrence;
  return result;
}

const monday = new Date(2026, 0, 5, 10, 0); // 5 января 2026 — понедельник
const mondayEnd = new Date(2026, 0, 5, 11, 0);

describe("recurrence: правила серий", () => {
  it("weekdayCode соответствует ISO-дню недели", () => {
    expect(weekdayCode(monday)).toBe("MO");
    expect(weekdayCode(new Date(2026, 0, 11))).toBe("SU");
    expect(weekdayCode(new Date(2026, 0, 7))).toBe("WE");
  });

  it("makeRecurrence строит ежедневное и еженедельное правило", () => {
    expect(makeRecurrence("daily", monday)).toEqual({
      frequency: "daily",
      interval: 1,
      by_weekday: [],
    });
    expect(makeRecurrence("weekly", monday)).toEqual({
      frequency: "weekly",
      interval: 1,
      by_weekday: ["MO"],
    });
  });

  it("matchesDay учитывает интервал и дни недели", () => {
    const daily = makeRecurrence("daily", monday);
    expect(matchesDay(daily, monday, new Date(2026, 0, 7))).toBe(true);
    expect(matchesDay(daily, monday, new Date(2026, 0, 6, 10, 0))).toBe(true);
    expect(matchesDay(daily, monday, new Date(2026, 0, 4))).toBe(false); // раньше базы

    const everyOtherDay: TimeBlock["recurrence"] = { frequency: "daily", interval: 2, by_weekday: [] };
    expect(matchesDay(everyOtherDay, monday, new Date(2026, 0, 7))).toBe(true);
    expect(matchesDay(everyOtherDay, monday, new Date(2026, 0, 6))).toBe(false);

    const weekly: TimeBlock["recurrence"] = {
      frequency: "weekly",
      interval: 1,
      by_weekday: ["MO", "WE"],
    };
    expect(matchesDay(weekly, monday, new Date(2026, 0, 7))).toBe(true); // среда
    expect(matchesDay(weekly, monday, new Date(2026, 0, 12))).toBe(true); // понедельник
    expect(matchesDay(weekly, monday, new Date(2026, 0, 8))).toBe(false); // четверг

    const everyOtherWeek: TimeBlock["recurrence"] = {
      frequency: "weekly",
      interval: 2,
      by_weekday: ["MO"],
    };
    expect(matchesDay(everyOtherWeek, monday, new Date(2026, 0, 12))).toBe(false);
    expect(matchesDay(everyOtherWeek, monday, new Date(2026, 0, 19))).toBe(true);
  });
});

describe("recurrence: разворачивание серий", () => {
  it("неповторяющийся блок возвращается как есть при попадании в диапазон", () => {
    const single = block(monday, mondayEnd);
    const found = expandBlock(single, new Date(2026, 0, 5), new Date(2026, 0, 6));
    expect(found).toHaveLength(1);
    expect(found[0]!.id).toBe("b1");
    expect(expandBlock(single, new Date(2026, 0, 8), new Date(2026, 0, 9))).toEqual([]);
  });

  it("ежедневная серия даёт вхождения с уникальными id", () => {
    const daily = block(monday, mondayEnd, makeRecurrence("daily", monday));
    const occurrences = expandBlock(daily, new Date(2026, 0, 5), new Date(2026, 0, 8));
    expect(occurrences).toHaveLength(3);
    expect(occurrences.map((occurrence) => occurrence.id)).toEqual(["b1", "b1~2", "b1~3"]);
    for (const occurrence of occurrences) {
      expect(new Date(occurrence.end).getTime() - new Date(occurrence.start).getTime()).toBe(60 * 60_000);
    }
  });

  it("вхождение вне диапазона не попадает в выдачу, базовое — попадает", () => {
    const daily = block(monday, mondayEnd, makeRecurrence("daily", monday));
    const week = expandBlock(daily, new Date(2026, 0, 7), new Date(2026, 0, 9));
    expect(week.map((occurrence) => new Date(occurrence.start).getDate())).toEqual([7, 8]);
  });

  it("ограничение occurrences и until соблюдаются", () => {
    const limited: TimeBlock["recurrence"] = { frequency: "daily", interval: 1, by_weekday: [], occurrences: 2 };
    expect(expandBlock(block(monday, mondayEnd, limited), new Date(2026, 0, 5), new Date(2026, 0, 12))).toHaveLength(2);

    const untilIso = new Date(2026, 0, 7, 23, 59).toISOString();
    const untilRule: TimeBlock["recurrence"] = {
      frequency: "daily",
      interval: 1,
      by_weekday: [],
      until: untilIso,
    };
    const occurrences = expandBlock(block(monday, mondayEnd, untilRule), new Date(2026, 0, 5), new Date(2026, 0, 12));
    expect(occurrences.map((occurrence) => new Date(occurrence.start).getDate())).toEqual([5, 6, 7]);
  });

  it("неизвестная частота трактуется как одиночный блок, пустая длительность — как ошибка", () => {
    const broken: TimeBlock["recurrence"] = { frequency: "monthly", interval: 1, by_weekday: [] };
    expect(expandBlock(block(monday, mondayEnd, broken), new Date(2026, 0, 5), new Date(2026, 0, 12))).toHaveLength(1);
    expect(expandBlock(block(monday, monday), new Date(2026, 0, 5), new Date(2026, 0, 12))).toEqual([]);
  });
});
