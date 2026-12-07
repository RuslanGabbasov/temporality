import { beforeAll, describe, expect, it } from "vitest";

import {
  addDays,
  dayKey,
  formatDayLabel,
  formatDue,
  formatMinutes,
  formatTime,
  isOverdue,
  isSameDay,
  startOfDay,
} from "./format";
import { setLocale } from "../i18n";

beforeAll(() => setLocale("en"));

const NOW = new Date(2026, 11, 6, 14, 30); // 6 Dec 2026, Sun

describe("day arithmetic", () => {
  it("starts of day and day keys", () => {
    expect(startOfDay(NOW).getHours()).toBe(0);
    expect(dayKey(NOW)).toBe("2026-12-06");
    expect(isSameDay(NOW, new Date(2026, 11, 6, 23, 59))).toBe(true);
    expect(isSameDay(NOW, addDays(NOW, 1))).toBe(false);
    expect(dayKey(addDays(NOW, 26))).toBe("2027-01-01");
  });
});

describe("formatDayLabel", () => {
  it("labels near days", () => {
    expect(formatDayLabel(NOW, NOW)).toBe("Today");
    expect(formatDayLabel(addDays(NOW, 1), NOW)).toBe("Tomorrow");
    expect(formatDayLabel(addDays(NOW, -1), NOW)).toBe("Yesterday");
    expect(formatDayLabel(addDays(NOW, 3), NOW)).toBe("Wed, 9 Dec");
    expect(formatDayLabel(addDays(NOW, 30), NOW)).toBe("5 Jan");
  });
});

describe("formatTime / formatDue / isOverdue", () => {
  it("formats times and due labels", () => {
    expect(formatTime(new Date(2026, 11, 6, 9, 5))).toBe("09:05");
    expect(formatDue(undefined, NOW)).toBe("");
    expect(formatDue(new Date(2026, 11, 6, 18, 0).toISOString(), NOW)).toBe("Today 18:00");
    expect(formatDue(new Date(2026, 11, 7, 18, 0).toISOString(), NOW)).toBe("Tomorrow");
  });

  it("detects overdue", () => {
    expect(isOverdue(new Date(2026, 11, 5, 18, 0).toISOString(), NOW)).toBe(true);
    expect(isOverdue(new Date(2026, 11, 7, 18, 0).toISOString(), NOW)).toBe(false);
    expect(isOverdue(undefined, NOW)).toBe(false);
  });
});

describe("formatMinutes", () => {
  it("formats durations", () => {
    expect(formatMinutes(45)).toBe("45m");
    expect(formatMinutes(60)).toBe("1h");
    expect(formatMinutes(90)).toBe("1h 30m");
    expect(formatMinutes(undefined)).toBe("");
    expect(formatMinutes(0)).toBe("");
  });
});
