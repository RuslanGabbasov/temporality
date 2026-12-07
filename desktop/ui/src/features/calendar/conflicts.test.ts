import { describe, expect, it } from "vitest";

import type { CalendarEvent, CalendarConflict, Task, TimeBlock } from "../../api/types";

import {
  conflictIdSet,
  conflictMinutes,
  detectConflicts,
  mergeConflicts,
  planOverlapRestack,
} from "./conflicts";

const day = new Date(2026, 0, 5);
const now = new Date(2026, 0, 5, 8, 0);

function event(
  id: string,
  startHour: number,
  endHour: number,
  attendees: string[] = [],
  calendarId = "work",
): CalendarEvent {
  return {
    id,
    title: `Встреча ${id}`,
    start: new Date(2026, 0, 5, startHour, 0).toISOString(),
    end: new Date(2026, 0, 5, endHour, 0).toISOString(),
    all_day: false,
    calendar_id: calendarId,
    attendees,
    recurring: false,
  };
}

function block(id: string, startHour: number, endHour: number): TimeBlock {
  return {
    id,
    title: `Блок ${id}`,
    start: new Date(2026, 0, 5, startHour, 0).toISOString(),
    end: new Date(2026, 0, 5, endHour, 0).toISOString(),
    focus: false,
  };
}

function task(id: string, dueHour: number, estimate?: number, status: Task["status"] = "planned"): Task {
  return {
    id,
    title: `Задача ${id}`,
    status,
    priority: "normal",
    due_at: new Date(2026, 0, 5, dueHour, 0).toISOString(),
    estimate_minutes: estimate,
    workspace_ids: [],
    created_at: now.toISOString(),
    updated_at: now.toISOString(),
  };
}

describe("conflicts: детекция", () => {
  it("находит пересечение событий", () => {
    const conflicts = detectConflicts({
      day,
      events: [event("e1", 10, 11), event("e2", 10, 12)],
      blocks: [],
      tasks: [],
      now,
    });
    const overlaps = conflicts.filter((conflict) => conflict.kind === "event_overlap");
    expect(overlaps).toHaveLength(1);
    expect(overlaps[0]!.overlapping_ids).toEqual(["e1", "e2"]);
  });

  it("встреча и временной блок тоже конфликтуют", () => {
    const conflicts = detectConflicts({
      day,
      events: [event("e1", 10, 11)],
      blocks: [block("b1", 10, 11)],
      tasks: [],
      now,
    });
    expect(conflicts.some((conflict) => conflict.kind === "event_overlap")).toBe(true);
  });

  it("не считает касание границ пересечением", () => {
    const conflicts = detectConflicts({
      day,
      events: [event("e1", 10, 11), event("e2", 11, 12)],
      blocks: [],
      tasks: [],
      now,
    });
    expect(conflicts.filter((conflict) => conflict.kind === "event_overlap")).toHaveLength(0);
  });

  it("обнаруживает перегрузку дня", () => {
    const conflicts = detectConflicts({
      day,
      events: [event("e1", 9, 13), event("e2", 13, 18)],
      blocks: [],
      tasks: [],
      workingMinutes: 4 * 60,
      now,
    });
    const overload = conflicts.find((conflict) => conflict.kind === "overload");
    expect(overload).toBeDefined();
    expect(overload!.overlapping_ids).toEqual(["e1", "e2"]);
  });

  it("обнаруживает риск срока при нехватке свободного времени", () => {
    const conflicts = detectConflicts({
      day,
      events: [event("e1", 9, 11)],
      blocks: [],
      tasks: [task("t1", 12, 150)],
      now,
    });
    const risk = conflicts.find((conflict) => conflict.kind === "deadline_risk");
    expect(risk).toBeDefined();
    expect(risk!.overlapping_ids).toEqual(["t1"]);
  });

  it("не ругается, когда времени достаточно", () => {
    const conflicts = detectConflicts({
      day,
      events: [event("e1", 9, 11)],
      blocks: [],
      tasks: [task("t1", 18, 30)],
      now,
    });
    expect(conflicts.filter((conflict) => conflict.kind === "deadline_risk")).toHaveLength(0);
  });

  it("игнорирует завершённые задачи и задачи без срока", () => {
    const conflicts = detectConflicts({
      day,
      events: [event("e1", 9, 18)],
      blocks: [],
      tasks: [task("t1", 10, 60, "completed"), task("t2", 10, 60, "cancelled")],
      now,
    });
    expect(conflicts.filter((conflict) => conflict.kind === "deadline_risk")).toHaveLength(0);
  });

  it("находит занятость участника в пересекающихся событиях", () => {
    const conflicts = detectConflicts({
      day,
      events: [event("e1", 10, 11, ["p1"]), event("e2", 10, 12, ["p1", "p2"])],
      blocks: [],
      tasks: [],
      now,
    });
    const busy = conflicts.find((conflict) => conflict.kind === "attendee_busy");
    expect(busy).toBeDefined();
    expect(busy!.message).toContain("p1");
    expect(busy!.overlapping_ids).toEqual(["e1", "e2"]);
  });

  it("не создаёт attendee_busy без общих участников", () => {
    const conflicts = detectConflicts({
      day,
      events: [event("e1", 10, 11, ["p1"]), event("e2", 10, 12, ["p2"])],
      blocks: [],
      tasks: [],
      now,
    });
    expect(conflicts.filter((conflict) => conflict.kind === "attendee_busy")).toHaveLength(0);
  });
});

describe("conflicts: приоритет данных API", () => {
  const api: CalendarConflict[] = [
    {
      kind: "event_overlap",
      subject: "e1",
      start: new Date(2026, 0, 5, 10, 0).toISOString(),
      end: new Date(2026, 0, 5, 11, 0).toISOString(),
      overlapping_ids: ["e1", "e2"],
      message: "из API",
    },
  ];
  const local: CalendarConflict[] = [
    {
      kind: "event_overlap",
      subject: "e1",
      start: new Date(2026, 0, 5, 10, 0).toISOString(),
      end: new Date(2026, 0, 5, 11, 0).toISOString(),
      overlapping_ids: ["e2", "e1"],
      message: "локальный",
    },
    {
      kind: "deadline_risk",
      subject: "t1",
      start: new Date(2026, 0, 5, 8, 0).toISOString(),
      end: new Date(2026, 0, 5, 12, 0).toISOString(),
      overlapping_ids: ["t1"],
      message: "риск",
    },
  ];

  it("клиентский дубль отбрасывается, непокрытые конфликты остаются", () => {
    const merged = mergeConflicts(api, local);
    expect(merged).toHaveLength(2);
    expect(merged[0]!.message).toBe("из API");
    expect(merged[1]!.kind).toBe("deadline_risk");
  });

  it("conflictIdSet собирает все id, conflictMinutes — длительность", () => {
    expect(conflictIdSet(api)).toEqual(new Set(["e1", "e2"]));
    expect(conflictMinutes(api[0]!)).toBe(60);
  });
});

describe("кластеризация пересечений", () => {
  it("три блока в одном окне — один конфликт, а не три пары", () => {
    const conflicts = detectConflicts({
      day,
      events: [],
      blocks: [
        { ...block("b1", 14.5, 15.5), title: "Фокус-время" },
        { ...block("b2", 14.5, 15.5), title: "Фокус-время" },
        { ...block("b3", 14.5, 15.5), title: "Фокус-время" },
      ],
      tasks: [],
      now,
    });
    const overlaps = conflicts.filter((conflict) => conflict.kind === "event_overlap");
    expect(overlaps).toHaveLength(1);
    expect(overlaps[0]!.overlapping_ids).toEqual(["b1", "b2", "b3"]);
    expect(overlaps[0]!.message).toContain("×3"); // одинаковые заголовки сжимаются в счётчик
  });

  it("цепочка пересечений сливается в один кластер", () => {
    const conflicts = detectConflicts({
      day,
      events: [],
      blocks: [block("b1", 10, 12), block("b2", 11, 13), block("b3", 12, 14)],
      tasks: [],
      now,
    });
    const overlaps = conflicts.filter((conflict) => conflict.kind === "event_overlap");
    expect(overlaps).toHaveLength(1);
    expect(overlaps[0]!.overlapping_ids).toEqual(["b1", "b2", "b3"]);
  });
});

describe("planOverlapRestack", () => {
  const at = (hour: number) => new Date(2026, 0, 5, hour, 0);

  it("раскладывает блоки в очередь, сохраняя длительности", () => {
    const moves = planOverlapRestack([
      { id: "b1", start: at(14.5), end: at(15.5), movable: true },
      { id: "b2", start: at(14.5), end: at(15.5), movable: true },
      { id: "b3", start: at(14.5), end: at(15.5), movable: true },
    ]);
    // Первый блок остаётся, следующие уезжают после него по очереди.
    expect(moves.map((move) => move.id)).toEqual(["b2", "b3"]);
    expect(moves[0]!.start).toEqual(at(15.5));
    expect(moves[0]!.end).toEqual(at(16.5));
    expect(moves[1]!.start).toEqual(at(16.5));
    expect(moves[1]!.end).toEqual(at(17.5));
  });

  it("встречи неподвижны — блоки обтекают их", () => {
    const moves = planOverlapRestack([
      { id: "e1", start: at(14), end: at(16), movable: false },
      { id: "b1", start: at(14.5), end: at(15.5), movable: true },
    ]);
    expect(moves).toEqual([{ id: "b1", start: at(16), end: at(17) }]);
  });

  it("не трогает блоки, которым хватает места", () => {
    expect(
      planOverlapRestack([{ id: "b1", start: at(9), end: at(10), movable: true }]),
    ).toEqual([]);
  });
});
