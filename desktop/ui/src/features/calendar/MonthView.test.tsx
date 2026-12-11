// @vitest-environment jsdom
/**
 * Месяц (§4.3): перенос запланированного блока drag&drop'ом между ячейками-
 * днями (мим BLOCK_DRAG_MIME, время суток сохраняется) и приём задач лотка
 * (TASK_DRAG_MIME, посадка в 9:00).
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { CalendarEvent, TimeBlock } from "../../api/types";
import { MonthView, type MonthViewProps } from "./MonthView";
import { BLOCK_DRAG_MIME, type BlockDragPayload } from "./WeekView";
import { TASK_DRAG_MIME, type TaskDragPayload } from "./TaskTray";
import { isSameDay, monthGridDays } from "./time";

// React 19 требует явной отметки тестового окружения для act(...).
;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

// Понедельник и среда одного месяца (декабрь 2026).
const MONDAY = new Date(2026, 11, 7);
const WEDNESDAY = new Date(2026, 11, 9);

function makeBlock(): TimeBlock {
  return {
    id: "blk-1",
    title: "Рефакторинг",
    start: new Date(2026, 11, 7, 10, 0).toISOString(),
    end: new Date(2026, 11, 7, 10, 30).toISOString(),
    focus: false,
  };
}

function makeEvent(): CalendarEvent {
  return {
    id: "evt-1",
    calendar_id: "cal-1",
    title: "Встреча",
    start: new Date(2026, 11, 7, 15, 0).toISOString(),
    end: new Date(2026, 11, 7, 16, 0).toISOString(),
    all_day: false,
    attendees: [],
    recurring: false,
  };
}

/** Фейковый dataTransfer: jsdom DragEvent не реализует. */
function fakeDataTransfer(): DataTransfer & { setData: ReturnType<typeof vi.fn> } {
  const store = new Map<string, string>();
  return {
    setData: vi.fn((mime: string, value: string) => store.set(mime, value)),
    getData: (mime: string) => store.get(mime) ?? "",
    get types(): string[] {
      return [...store.keys()];
    },
    effectAllowed: "all",
    dropEffect: "none",
  } as unknown as DataTransfer & { setData: ReturnType<typeof vi.fn> };
}

function fire(element: Element, type: string, transfer: unknown): void {
  const event = new Event(type, { bubbles: true, cancelable: true });
  Object.defineProperty(event, "dataTransfer", { value: transfer });
  element.dispatchEvent(event);
}

let root: Root;
let container: HTMLElement;

async function renderMonth(
  props?: Partial<Pick<MonthViewProps, "events" | "occurrences">>,
  options?: { onMove?: ReturnType<typeof vi.fn>; onCreate?: ReturnType<typeof vi.fn> },
): Promise<{ onMove: ReturnType<typeof vi.fn>; onCreate: ReturnType<typeof vi.fn> }> {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  const onMove = options?.onMove ?? vi.fn();
  const onCreate = options?.onCreate ?? vi.fn();
  await act(async () => {
    root.render(
      <MonthView
        anchor={MONDAY}
        events={props?.events ?? []}
        occurrences={props?.occurrences ?? []}
        conflictsForDay={() => []}
        onCreateBlock={onCreate}
        onMoveOccurrence={onMove}
        onOpenDay={vi.fn()}
        workWeek={false}
      />,
    );
  });
  return { onMove, onCreate };
}

afterEach(() => {
  act(() => root?.unmount());
  container?.remove();
});

/** Ячейка дня: индекс в сетке месяца. */
function cellOfDay(day: Date): HTMLElement {
  const cells = [...container.querySelectorAll<HTMLElement>(".cal-month-cell")];
  const index = monthGridDays(MONDAY).findIndex((candidate) => isSameDay(candidate, day));
  return cells[index]!;
}

describe("MonthView: перенос запланированного блока", () => {
  it("dragstart чипа блока отдаёт payload и помечает чип; чип события не таскается", async () => {
    await renderMonth({ events: [makeEvent()], occurrences: [makeBlock()] });

    const chip = container.querySelector<HTMLElement>(".cal-month-chip--block")!;
    const transfer = fakeDataTransfer();
    act(() => fire(chip, "dragstart", transfer));

    expect(transfer.setData).toHaveBeenCalledTimes(1);
    const [mime, raw] = transfer.setData.mock.calls[0] as unknown as [string, string];
    expect(mime).toBe(BLOCK_DRAG_MIME);
    expect((JSON.parse(raw) as BlockDragPayload).id).toBe("blk-1");
    expect(chip.classList.contains("cal-month-chip--dragging")).toBe(true);
    expect(chip.getAttribute("draggable")).toBe("true");

    const eventChip = [...container.querySelectorAll<HTMLElement>(".cal-month-chip")].find(
      (candidate) => !candidate.classList.contains("cal-month-chip--block"),
    )!;
    expect(eventChip.getAttribute("draggable")).toBe("false");

    act(() => fire(chip, "dragend", transfer));
    expect(chip.classList.contains("cal-month-chip--dragging")).toBe(false);
  });

  it("дроп чипа на другой день переносит блок, сохраняя время суток и длительность", async () => {
    const { onMove } = await renderMonth({ occurrences: [makeBlock()] });

    const chip = container.querySelector<HTMLElement>(".cal-month-chip--block")!;
    const transfer = fakeDataTransfer();
    act(() => fire(chip, "dragstart", transfer));

    const wednesday = cellOfDay(WEDNESDAY);
    act(() => fire(wednesday, "dragover", transfer));
    expect(wednesday.classList.contains("cal-month-cell--drop")).toBe(true);

    act(() => fire(wednesday, "drop", transfer));

    expect(onMove).toHaveBeenCalledTimes(1);
    const [occurrence, start, end] = onMove.mock.calls[0] as unknown as [TimeBlock, Date, Date];
    expect(occurrence.id).toBe("blk-1");
    expect(start).toEqual(new Date(2026, 11, 9, 10, 0));
    expect(end.getTime() - start.getTime()).toBe(30 * 60_000);
    expect(wednesday.classList.contains("cal-month-cell--drop")).toBe(false);
  });

  it("дроп задачи лотка создаёт блок в 9:00 дня", async () => {
    const { onCreate } = await renderMonth();
    const wednesday = cellOfDay(WEDNESDAY);
    const transfer = fakeDataTransfer();
    transfer.setData(TASK_DRAG_MIME, JSON.stringify({ taskId: "task-1", title: "Ревью", durationMinutes: 45 } satisfies TaskDragPayload));

    act(() => fire(wednesday, "dragover", transfer));
    expect(wednesday.classList.contains("cal-month-cell--drop")).toBe(true);
    act(() => fire(wednesday, "drop", transfer));

    expect(onCreate).toHaveBeenCalledTimes(1);
    const [input] = onCreate.mock.calls[0] as unknown as [{ title: string; start: Date; end: Date; taskId: string }];
    expect(input.taskId).toBe("task-1");
    expect(input.title).toBe("Ревью");
    expect(input.start).toEqual(new Date(2026, 11, 9, 9, 0));
    expect(input.end.getTime() - input.start.getTime()).toBe(45 * 60_000);
  });

  it("дроп без валидного мима ничего не делает", async () => {
    const { onMove, onCreate } = await renderMonth({ occurrences: [makeBlock()] });
    const monday = cellOfDay(MONDAY);
    act(() => fire(monday, "drop", fakeDataTransfer()));
    expect(onMove).not.toHaveBeenCalled();
    expect(onCreate).not.toHaveBeenCalled();
  });
});
