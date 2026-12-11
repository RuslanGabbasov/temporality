// @vitest-environment jsdom
/**
 * Неделя (§4.3): перенос уже запланированного блока drag&drop'ом между
 * колонками-днями (нативный DnD, мим BLOCK_DRAG_MIME) и приём задач лотка.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { TimeBlock } from "../../api/types";
import type { CreateBlockInput } from "./model";
import { TASK_DRAG_MIME, setDraggingTaskDuration } from "./TaskTray";
import { WeekView, BLOCK_DRAG_MIME, type BlockDragPayload } from "./WeekView";
import { fitWindow } from "./weekWindow";

// React 19 требует явной отметки тестового окружения для act(...).
;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

// Понедельник рабочей недели (Пн–Пт — пять колонок).
const MONDAY = new Date(2026, 11, 7); // 2026-12-07
const WEDNESDAY = new Date(2026, 11, 9); // 2026-12-09

function makeBlock(): TimeBlock {
  return {
    id: "blk-1",
    title: "Рефакторинг",
    start: new Date(2026, 11, 7, 10, 0).toISOString(),
    end: new Date(2026, 11, 7, 10, 30).toISOString(),
    focus: false,
  };
}

/** Фейковый dataTransfer: jsdom DragEvent не реализует. */
interface FakeTransfer extends Record<string, unknown> {
  setData: ReturnType<typeof vi.fn>;
  getData: ReturnType<typeof vi.fn>;
}

function fakeDataTransfer(): FakeTransfer {
  const store = new Map<string, string>();
  return {
    setData: vi.fn((mime: string, value: string) => store.set(mime, value)),
    getData: vi.fn((mime: string) => store.get(mime) ?? ""),
    get types(): string[] {
      return [...store.keys()];
    },
    effectAllowed: "all",
    dropEffect: "none",
  } as unknown as FakeTransfer;
}

function fire(element: Element, type: string, transfer: unknown, clientY = 0): void {
  const event = new Event(type, { bubbles: true, cancelable: true });
  Object.defineProperty(event, "dataTransfer", { value: transfer });
  Object.defineProperty(event, "clientY", { value: clientY });
  element.dispatchEvent(event);
}

let root: Root;
let container: HTMLElement;

async function renderWeek(
  occurrences: TimeBlock[],
  options?: {
    onMove?: ReturnType<typeof vi.fn>;
    onCreate?: ReturnType<typeof vi.fn>;
    onDelete?: ReturnType<typeof vi.fn>;
    onSelect?: ReturnType<typeof vi.fn>;
    selectedId?: string | null;
  },
) {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  const onMove = options?.onMove ?? vi.fn();
  const onCreate = options?.onCreate ?? vi.fn();
  const onDelete = options?.onDelete ?? vi.fn();
  const onSelect = options?.onSelect ?? vi.fn();
  await act(async () => {
    root.render(
      <WeekView
        anchor={MONDAY}
        events={[]}
        occurrences={occurrences}
        conflictsForDay={() => []}
        onCreateBlock={onCreate}
        onMoveOccurrence={onMove}
        onDeleteOccurrence={onDelete}
        selectedId={options?.selectedId}
        onSelect={onSelect}
        onOpenDay={vi.fn()}
      />,
    );
  });
  return { onMove, onCreate, onDelete, onSelect };
}

afterEach(() => {
  act(() => root?.unmount());
  container?.remove();
});

/** Колонка дня: рабочая неделя — Пн первая, индекс = getDay() - 1. */
function columnOfDay(day: Date): HTMLElement {
  const columns = [...container.querySelectorAll<HTMLElement>(".cal-week-col")];
  return columns[day.getDay() - 1]!;
}

describe("WeekView: перенос запланированного блока", () => {
  it("dragstart отдаёт payload с id блока и помечает бар", async () => {
    await renderWeek([makeBlock()]);

    const bar = container.querySelector<HTMLElement>(".cal-week-bar--block")!;
    const transfer = fakeDataTransfer();
    act(() => fire(bar, "dragstart", transfer));

    expect(transfer.setData).toHaveBeenCalledTimes(1);
    const [mime, raw] = transfer.setData.mock.calls[0] as unknown as [string, string];
    expect(mime).toBe(BLOCK_DRAG_MIME);
    expect((JSON.parse(raw) as BlockDragPayload).id).toBe("blk-1");
    expect(bar.classList.contains("cal-week-bar--dragging")).toBe(true);

    act(() => fire(bar, "dragend", transfer));
    expect(bar.classList.contains("cal-week-bar--dragging")).toBe(false);
  });

  it("дроп на другой день переносит блок, сохраняя длительность", async () => {
    const { onMove } = await renderWeek([makeBlock()]);

    const bar = container.querySelector<HTMLElement>(".cal-week-bar--block")!;
    const transfer = fakeDataTransfer();
    act(() => fire(bar, "dragstart", transfer));

    const wednesday = columnOfDay(WEDNESDAY);
    act(() => fire(wednesday, "dragover", transfer));
    expect(wednesday.classList.contains("cal-week-col--drop")).toBe(true);

    // Дроп у верха колонки (clientY 0, захват от начала бара): посадка на
    // начало окна дня, длительность 30 минут сохраняется.
    act(() => fire(wednesday, "drop", transfer));

    expect(onMove).toHaveBeenCalledTimes(1);
    const [occurrence, start, end] = onMove.mock.calls[0] as unknown as [TimeBlock, Date, Date];
    expect(occurrence.id).toBe("blk-1");
    const windowStart = fitWindow(10 * 60, 10 * 60 + 30).startMinutes;
    expect(start).toEqual(new Date(2026, 11, 9, Math.floor(windowStart / 60), windowStart % 60));
    expect(end.getTime() - start.getTime()).toBe(30 * 60_000);
    expect(wednesday.classList.contains("cal-week-col--drop")).toBe(false);
  });

  it("дроп мимо кнопки переноса без валидного мима ничего не делает", async () => {
    const { onMove, onCreate } = await renderWeek([makeBlock()]);
    const monday = columnOfDay(MONDAY);
    act(() => fire(monday, "drop", fakeDataTransfer()));
    expect(onMove).not.toHaveBeenCalled();
    expect(onCreate).not.toHaveBeenCalled();
  });
});

describe("WeekView: выделение и удаление блока", () => {
  it("клик по бару выделяет блок, клик по колонке снимает", async () => {
    const { onSelect } = await renderWeek([makeBlock()]);

    const bar = container.querySelector<HTMLElement>(".cal-week-bar--block")!;
    act(() => bar.dispatchEvent(new Event("click", { bubbles: true })));
    expect(onSelect).toHaveBeenCalledWith("blk-1");
    // Клик всплывает в колонку — выделение не снимается (stopPropagation).
    expect(onSelect).toHaveBeenCalledTimes(1);
  });

  it("выделенный бар показывает кнопку удаления; клик удаляет вхождение", async () => {
    const { onDelete, onSelect } = await renderWeek([makeBlock()], {
      selectedId: "blk-1",
      onDelete: vi.fn(),
    });

    const bar = container.querySelector<HTMLElement>(".cal-week-bar--block")!;
    expect(bar.classList.contains("cal-week-bar--selected")).toBe(true);

    const remove = bar.querySelector<HTMLButtonElement>(".cal-block-delete")!;
    expect(remove).not.toBeNull();
    act(() => remove.dispatchEvent(new Event("click", { bubbles: true })));

    expect(onDelete).toHaveBeenCalledTimes(1);
    expect((onDelete.mock.calls[0] as unknown as [TimeBlock])[0].id).toBe("blk-1");
    expect(onSelect).toHaveBeenCalledWith(null);
  });

  it("клик по пустому месту колонки снимает выделение", async () => {
    const { onSelect } = await renderWeek([makeBlock()], { selectedId: "blk-1" });

    const monday = columnOfDay(MONDAY);
    act(() => monday.dispatchEvent(new Event("click", { bubbles: true })));
    expect(onSelect).toHaveBeenCalledWith(null);
  });
});

describe("WeekView: призрак посадки", () => {
  it("dragover с блоком показывает призрак на месте посадки; dragleave и drop прячут", async () => {
    const { onMove } = await renderWeek([makeBlock()]);

    const bar = container.querySelector<HTMLElement>(".cal-week-bar--block")!;
    const transfer = fakeDataTransfer();
    act(() => fire(bar, "dragstart", transfer));

    const wednesday = columnOfDay(WEDNESDAY);
    act(() => fire(wednesday, "dragover", transfer));
    const ghost = container.querySelector<HTMLElement>(".cal-drop-ghost");
    expect(ghost).not.toBeNull();
    // Дроп у верха колонки: призрак в начале окна дня, высота 30 минут
    // (30 мин × 40px/ч ÷ 60 = 20px).
    expect(ghost!.style.top).toBe("0px");
    expect(ghost!.style.height).toBe("20px");

    act(() => fire(wednesday, "dragleave", transfer));
    expect(container.querySelector(".cal-drop-ghost")).toBeNull();

    act(() => fire(wednesday, "dragover", transfer));
    act(() => fire(wednesday, "drop", transfer));
    expect(onMove).toHaveBeenCalledTimes(1);
    expect(container.querySelector(".cal-drop-ghost")).toBeNull();
  });

  it("перенос задачи из лотка: призрак учитывает длительность задачи", async () => {
    const { onCreate } = await renderWeek([]);
    setDraggingTaskDuration(45);

    const monday = columnOfDay(MONDAY);
    const transfer = fakeDataTransfer();
    transfer.setData(TASK_DRAG_MIME, JSON.stringify({ taskId: "t1", title: "Задача", durationMinutes: 45 }));
    act(() => fire(monday, "dragover", transfer));
    const ghost = container.querySelector<HTMLElement>(".cal-drop-ghost");
    expect(ghost).not.toBeNull();
    // 45 мин × 40px/ч ÷ 60 = 30px.
    expect(ghost!.style.height).toBe("30px");

    act(() => fire(monday, "drop", transfer));
    expect(onCreate).toHaveBeenCalledTimes(1);
    const [input] = onCreate.mock.calls[0] as unknown as [CreateBlockInput];
    const windowStart = fitWindow(undefined, undefined).startMinutes;
    expect(input.start).toEqual(new Date(2026, 11, 7, Math.floor(windowStart / 60), windowStart % 60));
    expect(input.end.getTime() - input.start.getTime()).toBe(45 * 60_000);
  });

  it("dragover постороннего содержимого призрака не создаёт", async () => {
    await renderWeek([]);
    const monday = columnOfDay(MONDAY);
    act(() => fire(monday, "dragover", fakeDataTransfer()));
    expect(container.querySelector(".cal-drop-ghost")).toBeNull();
    // Подсветка колонки при этом остаётся.
    expect(monday.classList.contains("cal-week-col--drop")).toBe(true);
  });
});
