import { describe, expect, it } from "vitest";

import type { CalendarEvent } from "../../api/types";

import {
  busyMinutesOf,
  computeAttendeeBusy,
  computeFreeGaps,
  dayAttendees,
  freeMinutesBetween,
} from "./freebusy";

function event(id: string, startHour: number, endHour: number, attendees: string[] = []): CalendarEvent {
  return {
    id,
    title: id,
    start: new Date(2026, 0, 5, startHour, 0).toISOString(),
    end: new Date(2026, 0, 5, endHour, 0).toISOString(),
    all_day: false,
    calendar_id: "work",
    attendees,
    recurring: false,
  };
}

describe("freebusy: занятость участников", () => {
  it("группирует интервалы занятости по персонам", () => {
    const events = [event("e1", 10, 11, ["p1", "p2"]), event("e2", 14, 15, ["p1"])];
    const busy = computeAttendeeBusy(events);
    expect(busy.filter((interval) => interval.person_id === "p1")).toHaveLength(2);
    expect(busy.filter((interval) => interval.person_id === "p2")).toHaveLength(1);
    expect(busy.every((interval) => interval.busy)).toBe(true);
    const starts = busy.map((interval) => interval.start);
    expect(starts).toEqual([...starts].sort());
    expect(new Date(busy[2]!.start).getHours()).toBe(14);
  });

  it("dayAttendees возвращает участников в порядке появления без дублей", () => {
    const events = [event("e1", 10, 11, ["p2", "p1"]), event("e2", 14, 15, ["p1", "p3"])];
    expect(dayAttendees(events)).toEqual(["p2", "p1", "p3"]);
    expect(dayAttendees([])).toEqual([]);
  });

  it("ограничивает выдачу списком персон", () => {
    const events = [event("e1", 10, 11, ["p1", "p2"])];
    const busy = computeAttendeeBusy(events, ["p2"]);
    expect(busy).toHaveLength(1);
    expect(busy[0]!.person_id).toBe("p2");
  });
});

describe("freebusy: свободные интервалы", () => {
  const day = new Date(2026, 0, 5);

  it("возвращает промежутки между обязательствами внутри рабочего окна", () => {
    const items = [
      { start: new Date(2026, 0, 5, 10, 0), end: new Date(2026, 0, 5, 11, 30) },
    ];
    const gaps = computeFreeGaps(day, items);
    expect(gaps).toHaveLength(2);
    expect(gaps[0]!.start.getHours()).toBe(9);
    expect(gaps[0]!.end.getHours()).toBe(10);
    expect(gaps[1]!.start.getHours()).toBe(11);
    expect(gaps[1]!.start.getMinutes()).toBe(30);
    expect(gaps[1]!.end.getHours()).toBe(18);
  });

  it("не предлагает окна короче 15 минут", () => {
    const items = [
      { start: new Date(2026, 0, 5, 8, 50), end: new Date(2026, 0, 5, 9, 0) },
      { start: new Date(2026, 0, 5, 9, 10), end: new Date(2026, 0, 5, 18, 0) },
    ];
    expect(computeFreeGaps(day, items)).toEqual([]);
  });

  it("занятый день не даёт свободных окон", () => {
    const items = [
      { start: new Date(2026, 0, 5, 8, 0), end: new Date(2026, 0, 5, 19, 0) },
    ];
    expect(computeFreeGaps(day, items)).toEqual([]);
  });

  it("freeMinutesBetween не считает пересечения дважды", () => {
    const from = new Date(2026, 0, 5, 9, 0);
    const to = new Date(2026, 0, 5, 12, 0);
    const items = [
      { start: new Date(2026, 0, 5, 9, 0), end: new Date(2026, 0, 5, 11, 0) },
      { start: new Date(2026, 0, 5, 10, 0), end: new Date(2026, 0, 5, 11, 0) },
    ];
    expect(freeMinutesBetween(from, to, items)).toBe(60);
    expect(freeMinutesBetween(from, to, [])).toBe(180);
    expect(freeMinutesBetween(to, from, [])).toBe(0);
  });

  it("busyMinutesOf суммирует длительности", () => {
    const items = [
      { start: new Date(2026, 0, 5, 9, 0), end: new Date(2026, 0, 5, 10, 30) },
      { start: new Date(2026, 0, 5, 10, 30), end: new Date(2026, 0, 5, 11, 0) },
    ];
    expect(busyMinutesOf(items)).toBe(120);
    expect(busyMinutesOf([])).toBe(0);
  });
});
