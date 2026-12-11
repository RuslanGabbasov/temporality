// @vitest-environment jsdom
/**
 * Повестка (§4.3): перенос запланированного блока drag&drop'ом между
 * группами дней (мим BLOCK_DRAG_MIME, время суток сохраняется) и приём
 * задач лотка (TASK_DRAG_MIME, посадка в 9:00).
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { CalendarEvent, TimeBlock } from "../../api/types";
import { AgendaView } from "./AgendaView";
import { BLOCK_DRAG_MIME, type BlockDragPayload } from "./WeekView";
import { TASK_DRAG_MIME, type TaskDragPayload } from "./TaskTray";

// React 19 требует явной отметки тестового окружения для act(...).
;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

// Понедельник и среда одной недели (декабрь 2026); среда попадает в окно
// повестки (anchor + 3 дня), и обе группы дней гарантированно рендерятся —
// у каждой есть свой пункт.
const MONDAY = new Date(2026, 11, 7);
const WEDNESDAY = new Date(2026, 11, 9);

function makeBlock(id: string, day: Date): TimeBlock {
  return {
    id,
    title: id === "blk-1" ? "Рефакторинг" : "Обзор",
    start: new Date(day.getFullYear(), day.getMonth(), day.getDate(), 10, 0).toISOString(),
    end: new Date(day.getFullYear(), day.getMonth(), day.getDate(), 10, 30).toISOString(),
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

async function renderAgenda(
  props?: { events?: CalendarEvent[]; occurrences?: TimeBlock[] },
  options?: { onMove?: ReturnType<typeof vi.fn>; onCreate?: ReturnType<typeof vi.fn> },
): Promise<{ onMove: ReturnType<typeof vi.fn>; onCreate: ReturnType<typeof vi.fn> }> {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  const onMove = options?.onMove ?? vi.fn();
  const onCreate = options?.onCreate ?? vi.fn();
  await act(async () => {
    root.render(
      <AgendaView
        anchor={MONDAY}
        events={props?.events ?? []}
        occurrences={props?.occurrences ?? []}
        conflicts={[]}
        conflictsForDay={() => []}
        onCreateBlock={onCreate}
        onMoveOccurrence={onMove}
        onOpenDay={vi.fn()}
      />,
    );
  });
  return { onMove, onCreate };
}

afterEach(() => {
  act(() => root?.unmount());
  container?.remove();
});

/** Группа дня: с двумя пунктами рендерятся ровно понедельник и среда. */
function dayGroup(day: Date): HTMLElement {
  const groups = [...container.querySelectorAll<HTMLElement>(".cal-agenda-day")];
  expect(groups).toHaveLength(2);
  const title = day.getDay() === 1 ? "Рефакторинг" : "Обзор";
  const group = groups.find((candidate) => candidate.querySelector(".cal-agenda-title")?.textContent === title);
  expect(group).toBeDefined();
  return group!;
}

describe("AgendaView: перенос запланированного блока", () => {
  it("dragstart пункта блока отдаёт payload и помечает пункт; пункт события не таскается", async () => {
    await renderAgenda({ events: [makeEvent()], occurrences: [makeBlock("blk-1", MONDAY)] });

    const item = container.querySelector<HTMLElement>(".cal-agenda-item--block")!;
    const transfer = fakeDataTransfer();
    act(() => fire(item, "dragstart", transfer));

    expect(transfer.setData).toHaveBeenCalledTimes(1);
    const [mime, raw] = transfer.setData.mock.calls[0] as unknown as [string, string];
    expect(mime).toBe(BLOCK_DRAG_MIME);
    expect((JSON.parse(raw) as BlockDragPayload).id).toBe("blk-1");
    expect(item.classList.contains("cal-agenda-item--dragging")).toBe(true);
    expect(item.getAttribute("draggable")).toBe("true");

    const eventItem = container.querySelector<HTMLElement>(".cal-agenda-item--event")!;
    expect(eventItem.getAttribute("draggable")).toBe("false");

    act(() => fire(item, "dragend", transfer));
    expect(item.classList.contains("cal-agenda-item--dragging")).toBe(false);
  });

  it("дроп пункта на другой день переносит блок, сохраняя время суток и длительность", async () => {
    const { onMove } = await renderAgenda({ occurrences: [makeBlock("blk-1", MONDAY), makeBlock("blk-2", WEDNESDAY)] });

    const monday = dayGroup(MONDAY);
    const item = monday.querySelector<HTMLElement>(".cal-agenda-item--block")!;
    const transfer = fakeDataTransfer();
    act(() => fire(item, "dragstart", transfer));

    const wednesday = dayGroup(WEDNESDAY);
    act(() => fire(wednesday, "dragover", transfer));
    expect(wednesday.classList.contains("cal-agenda-day--drop")).toBe(true);

    act(() => fire(wednesday, "drop", transfer));

    expect(onMove).toHaveBeenCalledTimes(1);
    const [occurrence, start, end] = onMove.mock.calls[0] as unknown as [TimeBlock, Date, Date];
    expect(occurrence.id).toBe("blk-1");
    expect(start).toEqual(new Date(2026, 11, 9, 10, 0));
    expect(end.getTime() - start.getTime()).toBe(30 * 60_000);
    expect(wednesday.classList.contains("cal-agenda-day--drop")).toBe(false);
  });

  it("дроп задачи лотка на день создаёт блок в 9:00", async () => {
    const { onCreate } = await renderAgenda({ occurrences: [makeBlock("blk-1", MONDAY), makeBlock("blk-2", WEDNESDAY)] });
    const wednesday = dayGroup(WEDNESDAY);
    const transfer = fakeDataTransfer();
    transfer.setData(TASK_DRAG_MIME, JSON.stringify({ taskId: "task-1", title: "Ревью", durationMinutes: 45 } satisfies TaskDragPayload));

    act(() => fire(wednesday, "dragover", transfer));
    expect(wednesday.classList.contains("cal-agenda-day--drop")).toBe(true);
    act(() => fire(wednesday, "drop", transfer));

    expect(onCreate).toHaveBeenCalledTimes(1);
    const [input] = onCreate.mock.calls[0] as unknown as [{ title: string; start: Date; end: Date; taskId: string }];
    expect(input.taskId).toBe("task-1");
    expect(input.title).toBe("Ревью");
    expect(input.start).toEqual(new Date(2026, 11, 9, 9, 0));
    expect(input.end.getTime() - input.start.getTime()).toBe(45 * 60_000);
  });

  it("дроп без валидного мима ничего не делает", async () => {
    const { onMove, onCreate } = await renderAgenda({ occurrences: [makeBlock("blk-1", MONDAY), makeBlock("blk-2", WEDNESDAY)] });
    const monday = dayGroup(MONDAY);
    act(() => fire(monday, "drop", fakeDataTransfer()));
    expect(onMove).not.toHaveBeenCalled();
    expect(onCreate).not.toHaveBeenCalled();
  });
});
