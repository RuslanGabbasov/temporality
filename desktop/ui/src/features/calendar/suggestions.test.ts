import { beforeAll, describe, expect, it } from "vitest";

import type {
  CalendarConflict,
  CalendarEvent,
  PlanningSuggestion,
  Task,
  TimeBlock,
} from "../../api/types";
import { setLocale } from "../../i18n";

import { deriveSuggestions, mergeSuggestions, personalSuggestions, pickSuggestions, planSuggestionAction } from "./suggestions";

const day = new Date(2026, 0, 5);

function event(id: string, startHour: number, endHour: number, attendees: string[] = []): CalendarEvent {
  return {
    id,
    title: `Встреча ${id}`,
    start: new Date(2026, 0, 5, startHour, 0).toISOString(),
    end: new Date(2026, 0, 5, endHour, 0).toISOString(),
    all_day: false,
    calendar_id: "work",
    attendees,
    recurring: false,
  };
}

function task(id: string, options: Partial<Task> = {}): Task {
  return {
    id,
    title: `Задача ${id}`,
    status: "planned",
    priority: "normal",
    workspace_ids: [],
    created_at: new Date(2026, 0, 1).toISOString(),
    updated_at: new Date(2026, 0, 1).toISOString(),
    ...options,
  };
}

function conflict(kind: CalendarConflict["kind"], ids: string[], message = "конфликт"): CalendarConflict {
  return {
    kind,
    subject: "s",
    start: new Date(2026, 0, 5, 10, 0).toISOString(),
    end: new Date(2026, 0, 5, 11, 0).toISOString(),
    overlapping_ids: ids,
    message,
  };
}

beforeAll(() => setLocale("ru"));

describe("mergeSuggestions: API + personal + локальные fallback (§4.5)", () => {
  const api: PlanningSuggestion[] = [
    { id: "api-1", kind: "move_task", summary: "из API", target_ids: ["t1"], requires_authority: false },
  ];
  const personal: PlanningSuggestion[] = [
    { id: "personal-1", kind: "reserve_time", summary: "из personal", target_ids: ["t2"], requires_authority: false },
  ];
  const local: PlanningSuggestion[] = [
    { id: "local-1", kind: "overload", summary: "локальное", target_ids: [], requires_authority: false },
  ];

  it("API и personal объединяются, локальные — только как fallback", () => {
    expect(mergeSuggestions(api, personal, local).map((s) => s.id)).toEqual(["api-1", "personal-1"]);
    expect(mergeSuggestions([], [], local).map((s) => s.id)).toEqual(["local-1"]);
  });

  it("дубли по id и отпечатку не показываются", () => {
    const duplicate: PlanningSuggestion = { ...api[0], id: "api-2" };
    expect(mergeSuggestions(api, [duplicate], [])).toHaveLength(1);
    expect(mergeSuggestions(api, [...api], [])).toHaveLength(1);
  });

  it("personalSuggestions выводятся из задач дня и помечены personal:", () => {
    const suggestions = personalSuggestions({
      day,
      tasks: [task("t1", { estimate_minutes: 90, priority: "low" })],
      events: [],
      blocks: [],
      conflicts: [],
    });
    expect(suggestions.some((s) => s.kind === "delegate_to_agent")).toBe(true);
    expect(suggestions.every((s) => s.id.startsWith("personal:"))).toBe(true);
  });

  it("изменения, затрагивающие участников, помечены requires_authority", () => {
    const suggestions = personalSuggestions({
      day,
      tasks: [],
      events: [event("e1", 10, 11, ["p1"])],
      blocks: [
        {
          id: "b1",
          title: "Блок",
          start: new Date(2026, 0, 5, 10, 30).toISOString(),
          end: new Date(2026, 0, 5, 11, 30).toISOString(),
          focus: false,
        },
      ],
      conflicts: [],
    });
    const conflictSuggestion = suggestions.find((s) => s.kind === "move_task");
    expect(conflictSuggestion).toBeDefined();
    expect(conflictSuggestion!.requires_authority).toBe(true);
    expect(conflictSuggestion!.rationale).toBeTruthy();
  });
});

describe("suggestions: клиентские предложения Supervisor", () => {
  it("предлагает освободить время под задачу при риске срока", () => {
    const suggestions = deriveSuggestions({
      day,
      tasks: [task("t1")],
      events: [event("e1", 10, 12)],
      blocks: [],
      conflicts: [conflict("deadline_risk", ["t1"], "не хватает времени")],
    });
    const move = suggestions.find((s) => s.kind === "move_task");
    expect(move).toBeDefined();
    expect(move!.target_ids).toEqual(["t1"]);
    expect(move!.requires_authority).toBe(false);
    expect(move!.rationale).toBe("не хватает времени");
  });

  it("перегрузка с чужими встречами требует полномочий", () => {
    const suggestions = deriveSuggestions({
      day,
      tasks: [],
      events: [event("e1", 9, 13, ["p1"])],
      blocks: [],
      conflicts: [conflict("overload", ["e1"], "слишком много")],
    });
    const overload = suggestions.find((s) => s.kind === "overload");
    expect(overload).toBeDefined();
    expect(overload!.requires_authority).toBe(true);
  });

  it("занятость участника даёт предложение с обязательным подтверждением", () => {
    const suggestions = deriveSuggestions({
      day,
      tasks: [],
      events: [event("e1", 10, 11, ["p1"]), event("e2", 10, 12, ["p1"])],
      blocks: [],
      conflicts: [conflict("attendee_busy", ["e1", "e2"], "p1 занят")],
    });
    const negotiate = suggestions.find((s) => s.kind === "negotiate_time");
    expect(negotiate).toBeDefined();
    expect(negotiate!.requires_authority).toBe(true);
  });

  it("предлагает фокус-время, когда свободно окно и блока фокуса нет", () => {
    const suggestions = deriveSuggestions({
      day,
      tasks: [],
      events: [event("e1", 10, 11)],
      blocks: [],
      conflicts: [],
    });
    const focus = suggestions.find((s) => s.kind === "reserve_focus");
    expect(focus).toBeDefined();
    expect(focus!.requires_authority).toBe(false);
  });

  it("не предлагает фокус-время, если оно уже зарезервировано", () => {
    const block: TimeBlock = {
      id: "b1",
      title: "Фокус",
      start: new Date(2026, 0, 5, 9, 0).toISOString(),
      end: new Date(2026, 0, 5, 10, 0).toISOString(),
      focus: true,
    };
    const suggestions = deriveSuggestions({
      day,
      tasks: [],
      events: [event("e1", 11, 12)],
      blocks: [block],
      conflicts: [],
    });
    expect(suggestions.find((s) => s.kind === "reserve_focus")).toBeUndefined();
  });

  it("предлагает делегирование для крупной рутинной задачи", () => {
    const suggestions = deriveSuggestions({
      day,
      tasks: [task("t1", { estimate_minutes: 90, priority: "low" })],
      events: [event("e1", 11, 12)],
      blocks: [],
      conflicts: [],
    });
    const delegate = suggestions.find((s) => s.kind === "delegate");
    expect(delegate).toBeDefined();
    expect(delegate!.target_ids).toEqual(["t1"]);
    expect(delegate!.requires_authority).toBe(false);
  });

  it("резервирует время под задачу со сроком без запланированного времени", () => {
    const suggestions = deriveSuggestions({
      day,
      tasks: [
        task("t1", {
          due_at: new Date(2026, 0, 5, 18, 0).toISOString(),
          estimate_minutes: 30,
        }),
      ],
      events: [],
      blocks: [],
      conflicts: [],
    });
    expect(suggestions.find((s) => s.kind === "reserve_time")).toBeDefined();
  });
});

describe("suggestions: приоритет API и действия", () => {
  it("данные API приоритетнее клиентских", () => {
    const api: PlanningSuggestion[] = [
      {
        id: "api-1",
        kind: "move_task",
        summary: "из API",
        target_ids: ["t1"],
        requires_authority: false,
      },
    ];
    const local: PlanningSuggestion[] = [
      {
        id: "local-1",
        kind: "overload",
        summary: "локальное",
        target_ids: [],
        requires_authority: false,
      },
    ];
    expect(pickSuggestions(api, local)).toEqual(api);
    expect(pickSuggestions([], local)).toEqual(local);
  });

  it("reserve_focus создаёт блок фокуса в первом свободном окне", () => {
    const action = planSuggestionAction(
      {
        id: "s",
        kind: "reserve_focus",
        summary: "фокус",
        target_ids: [],
        requires_authority: false,
      },
      { day, events: [event("e1", 10, 11)], blocks: [], tasks: [] },
    );
    expect(action.kind).toBe("create_block");
    if (action.kind === "create_block") {
      expect(action.input.focus).toBe(true);
      expect(action.input.start.getHours()).toBe(9);
      expect(action.input.end.getHours()).toBe(10);
    }
  });

  it("move_task резервирует блок под задачу и связывает его с задачей", () => {
    const action = planSuggestionAction(
      {
        id: "s",
        kind: "move_task",
        summary: "перенос",
        target_ids: ["t1"],
        requires_authority: false,
      },
      {
        day,
        events: [event("e1", 9, 10)],
        blocks: [],
        tasks: [task("t1", { estimate_minutes: 45 })],
      },
    );
    expect(action.kind).toBe("create_block");
    if (action.kind === "create_block") {
      expect(action.input.taskId).toBe("t1");
      expect(action.input.start.getHours()).toBe(10);
      expect(action.input.end.getTime() - action.input.start.getTime()).toBe(45 * 60_000);
    }
  });

  it("действия, затрагивающие участников, только подтверждаются", () => {
    const action = planSuggestionAction(
      {
        id: "s",
        kind: "negotiate_time",
        summary: "согласование",
        target_ids: ["e1"],
        requires_authority: true,
      },
      { day, events: [event("e1", 10, 11, ["p1"])], blocks: [], tasks: [] },
    );
    expect(action.kind).toBe("acknowledge");
    if (action.kind === "acknowledge") {
      expect(action.note).toContain("полномочий");
    }
  });

  it("при отсутствии свободного окна ничего не создаёт", () => {
    const action = planSuggestionAction(
      {
        id: "s",
        kind: "move_task",
        summary: "перенос",
        target_ids: ["t1"],
        requires_authority: false,
      },
      {
        day,
        events: [event("e1", 8, 20)],
        blocks: [],
        tasks: [task("t1", { estimate_minutes: 45 })],
      },
    );
    expect(action.kind).toBe("acknowledge");
  });
});
