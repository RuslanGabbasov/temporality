// @vitest-environment jsdom
/**
 * Лоток задач: запланированные (блоками) задачи скрываются из списка,
 * dragstart публикует длительность задачи для призрака посадки.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { Task } from "../../api/types";
import {
  TASK_DRAG_MIME,
  TaskTray,
  draggingTaskDuration,
  setDraggingTaskDuration,
} from "./TaskTray";

// React 19 требует явной отметки тестового окружения для act(...).
;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

const DAY = new Date(2026, 11, 7); // 2026-12-07

function makeTask(id: string, title: string): Task {
  return {
    id,
    title,
    status: "planned",
    priority: "normal",
    workspace_ids: [],
    created_at: DAY.toISOString(),
    updated_at: DAY.toISOString(),
    due_at: new Date(2026, 11, 7, 18, 0).toISOString(),
  };
}

/** Фейковый dataTransfer: jsdom DragEvent не реализует. */
function fakeDataTransfer(): DataTransfer {
  const store = new Map<string, string>();
  return {
    setData: vi.fn((mime: string, value: string) => store.set(mime, value)),
    getData: (mime: string) => store.get(mime) ?? "",
    get types(): string[] {
      return [...store.keys()];
    },
    effectAllowed: "all",
    dropEffect: "none",
  } as unknown as DataTransfer;
}

function fire(element: Element, type: string, transfer: unknown): void {
  const event = new Event(type, { bubbles: true, cancelable: true });
  Object.defineProperty(event, "dataTransfer", { value: transfer });
  element.dispatchEvent(event);
}

let root: Root;
let container: HTMLElement;

async function renderTray(scheduledTaskIds?: ReadonlySet<string>): Promise<void> {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  await act(async () => {
    root.render(
      <TaskTray
        tasks={[makeTask("t1", "Свободная задача"), makeTask("t2", "Запланированная задача")]}
        day={DAY}
        conflicts={[]}
        durationMinutes={60}
        onDurationChange={vi.fn()}
        onPlanTask={vi.fn()}
        scheduledTaskIds={scheduledTaskIds}
      />,
    );
  });
}

afterEach(() => {
  act(() => root?.unmount());
  container?.remove();
  setDraggingTaskDuration(null);
});

describe("TaskTray: скрытие запланированных задач", () => {
  it("задача, запланированная блоком, исчезает из лотка", async () => {
    await renderTray(new Set(["t2"]));
    const text = container.textContent ?? "";
    expect(text).toContain("Свободная задача");
    expect(text).not.toContain("Запланированная задача");
  });

  it("без метки планирования обе задачи на месте", async () => {
    await renderTray();
    const text = container.textContent ?? "";
    expect(text).toContain("Свободная задача");
    expect(text).toContain("Запланированная задача");
  });
});

describe("TaskTray: длительность для призрака посадки", () => {
  it("dragstart публикует длительность, dragend снимает", async () => {
    await renderTray();
    const item = container.querySelector<HTMLElement>('[data-task-id="t1"]')!;
    const transfer = fakeDataTransfer();

    act(() => fire(item, "dragstart", transfer));
    // estimate_minutes нет — берётся длительность лотка (60).
    expect(draggingTaskDuration()).toBe(60);
    const [mime, raw] = (transfer.setData as ReturnType<typeof vi.fn>).mock.calls[0] as unknown as [
      string,
      string,
    ];
    expect(mime).toBe(TASK_DRAG_MIME);
    expect((JSON.parse(raw) as { durationMinutes: number }).durationMinutes).toBe(60);

    act(() => fire(item, "dragend", transfer));
    expect(draggingTaskDuration()).toBeNull();
  });
});
