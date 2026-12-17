/**
 * Контракт событий (docs/web-desktop-parity.md §4.3): устойчивый ключ
 * (event_id + seq), scope Run, курсор восстановления в формате серверного
 * параметра ?after= (occurred_at|event_id — workspace.ParseStreamCursor).
 */

import { describe, expect, it } from "vitest";

import {
  TERMINAL_RUN_EVENTS,
  compareEventCursors,
  eventCursor,
  eventKey,
  eventSeq,
  formatEventCursor,
  parseEventCursor,
} from "./types";

describe("eventKey", () => {
  it("устойчивый ключ = scope + event_id + seq", () => {
    const event = { event_id: "e-1", seq: 7, run_id: "run-1" };
    expect(eventKey(event)).toBe("run-1|e-1|7");
    // Повторная доставка того же события даёт тот же ключ.
    expect(eventKey({ ...event })).toBe(eventKey(event));
  });

  it("scope из аргумента защищает от смешивания Run (п.7)", () => {
    const left = { event_id: "e-1", seq: 1 };
    const right = { event_id: "e-1", seq: 1 };
    expect(eventKey(left, "run-a")).not.toBe(eventKey(right, "run-b"));
  });

  it("sequence (Activity API) и seq — эквивалентные написания", () => {
    expect(eventKey({ event_id: "e", sequence: 3 }, "run")).toBe(eventKey({ event_id: "e", seq: 3 }, "run"));
  });

  it("событие без event_id получает слабый составной ключ", () => {
    const key = eventKey({ type: "tool.started", occurred_at: "2026-01-01T00:00:00Z" }, "run");
    expect(key).toContain("tool.started");
    expect(eventKey({ type: "tool.started", occurred_at: "2026-01-01T00:00:00Z" }, "run")).toBe(key);
    expect(eventKey({ type: "tool.failed", occurred_at: "2026-01-01T00:00:00Z" }, "run")).not.toBe(key);
  });
});

describe("eventSeq", () => {
  it("нормализует seq/sequence и отбрасывает мусор", () => {
    expect(eventSeq({ seq: 5 })).toBe(5);
    expect(eventSeq({ sequence: 6 })).toBe(6);
    expect(eventSeq({ seq: "9" })).toBe("");
    expect(eventSeq({})).toBe("");
    expect(eventSeq({ seq: Number.NaN })).toBe("");
  });
});

describe("курсор потока", () => {
  it("formatEventCursor печатает tuple серверного параметра after", () => {
    const cursor = eventCursor({ event_id: "e-2", occurred_at: "2026-12-07T10:00:00.5Z" });
    expect(formatEventCursor(cursor)).toBe("2026-12-07T10:00:00.5Z|e-2");
  });

  it("parseEventCursor разбирает tuple и голый event_id (легаси)", () => {
    expect(parseEventCursor("2026-12-07T10:00:00Z|e-2")).toEqual({
      occurredAt: "2026-12-07T10:00:00Z",
      eventId: "e-2",
    });
    expect(parseEventCursor("e-2")).toEqual({ occurredAt: "", eventId: "e-2" });
    expect(parseEventCursor("")).toBeNull();
    expect(parseEventCursor("  ")).toBeNull();
  });

  it("round-trip не теряет позицию", () => {
    const raw = "2026-12-07T10:00:00.123456789Z|evt";
    expect(formatEventCursor(parseEventCursor(raw))).toBe(raw);
  });

  it("compareEventCursors следует порядку журнала (occurred_at, event_id)", () => {
    const older = { occurredAt: "2026-01-01T00:00:00Z", eventId: "b" };
    const newer = { occurredAt: "2026-01-02T00:00:00Z", eventId: "a" };
    const tie = { occurredAt: "2026-01-01T00:00:00Z", eventId: "a" };
    expect(compareEventCursors(older, newer)).toBeLessThan(0);
    expect(compareEventCursors(newer, older)).toBeGreaterThan(0);
    expect(compareEventCursors(tie, older)).toBeLessThan(0);
    expect(compareEventCursors(tie, { ...tie })).toBe(0);
  });

  it("событие без event_id не даёт курсора", () => {
    expect(eventCursor({ occurred_at: "2026-01-01T00:00:00Z" })).toBeNull();
    expect(formatEventCursor(null)).toBe("");
  });
});

describe("TERMINAL_RUN_EVENTS", () => {
  it("после них сервер закрывает run-stream (done)", () => {
    for (const type of ["run.completed", "run.failed", "run.cancelled"]) {
      expect(TERMINAL_RUN_EVENTS.has(type)).toBe(true);
    }
    expect(TERMINAL_RUN_EVENTS.has("turn.completed")).toBe(false);
  });
});
