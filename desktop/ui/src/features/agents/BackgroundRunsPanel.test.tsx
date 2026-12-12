// @vitest-environment jsdom
/**
 * Панель фоновых ранов: список со статусами из журнала, переход в карточку с
 * итогом (agent.summary) и трейсом, возврат к списку.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

// React 19 требует явной отметки тестового окружения для act(...).
;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

const loadAgentRuns = vi.fn()
const loadAgentRunDetail = vi.fn()

vi.mock("./api", () => ({
  loadAgentRuns: (...args: unknown[]) => loadAgentRuns(...args),
  loadAgentRunDetail: (...args: unknown[]) => loadAgentRunDetail(...args),
}));

import { BackgroundRunsPanel } from "./BackgroundRunsPanel";
import { setLocale } from "../../i18n";

const RUNS = [
  {
    run_id: "bgtask-1-run",
    task_id: "bgtask-1",
    project: "rd",
    agent_id: "agent-1",
    title: "Минимальные тесты к PR 2519",
    status: "completed",
    started_at: "2026-12-11T13:20:00Z",
    completed_at: "2026-12-11T13:24:00Z",
  },
  {
    run_id: "bgtask-2-run",
    task_id: "bgtask-2",
    title: "Поднять dev-сервер",
    status: "running",
    started_at: "2026-12-11T13:25:00Z",
  },
];

const DETAIL = {
  run_id: "bgtask-1-run",
  task_id: "bgtask-1",
  project: "rd",
  title: "Минимальные тесты к PR 2519",
  status: "completed",
  started_at: "2026-12-11T13:20:00Z",
  completed_at: "2026-12-11T13:24:00Z",
  answer: "Тесты написаны, всё зелёное",
  trace: [
    { occurred_at: "2026-12-11T13:20:00Z", event: "run.started", text: "" },
    { occurred_at: "2026-12-11T13:21:00Z", event: "tool.failed", text: "run_command" },
    { occurred_at: "2026-12-11T13:24:01Z", event: "agent.summary", text: "" },
  ],
};

let root: Root;
let container: HTMLElement;

async function renderPanel() {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  await act(async () => {
    root.render(<BackgroundRunsPanel />);
  });
}

async function clickRow(index: number) {
  const rows = container.querySelectorAll<HTMLButtonElement>(".runs-row");
  await act(async () => {
    rows[index].dispatchEvent(new MouseEvent("click", { bubbles: true }));
  });
}

beforeEach(() => {
  // jsdom-локаль en-US: фиксируем ru, чтобы текстовые ассерты были однозначны.
  setLocale("ru");
  loadAgentRuns.mockResolvedValue(RUNS);
  loadAgentRunDetail.mockResolvedValue(DETAIL);
});

afterEach(() => {
  act(() => root.unmount());
  container.remove();
});

describe("BackgroundRunsPanel", () => {
  it("shows the journal runs with statuses", async () => {
    await renderPanel();
    const rows = container.querySelectorAll(".runs-row");
    expect(rows).toHaveLength(2);
    expect(rows[0].textContent).toContain("Минимальные тесты к PR 2519");
    expect(rows[0].textContent).toContain("rd");
    expect(rows[1].querySelector(".stream-dot")).not.toBeNull();
  });

  it("opens the run detail with the answer and the trace", async () => {
    await renderPanel();
    await clickRow(0);
    expect(loadAgentRunDetail).toHaveBeenCalledWith("bgtask-1-run");
    expect(container.querySelector(".runs-card__title")?.textContent).toContain("Минимальные тесты к PR 2519");
    expect(container.querySelector(".runs-card__answer")?.textContent).toContain("Тесты написаны, всё зелёное");
    const trace = container.querySelectorAll(".runs-trace__row");
    expect(trace).toHaveLength(3);
    expect(trace[0].textContent).toContain("run.started");
    expect(trace[2].textContent).toContain("agent.summary");
  });

  it("returns from the detail back to the list", async () => {
    await renderPanel();
    await clickRow(0);
    await act(async () => {
      container.querySelector<HTMLButtonElement>(".runs-board__back")?.dispatchEvent(
        new MouseEvent("click", { bubbles: true }),
      );
    });
    expect(container.querySelectorAll(".runs-row")).toHaveLength(2);
  });

  it("shows the empty state without runs", async () => {
    loadAgentRuns.mockResolvedValue([]);
    await renderPanel();
    expect(container.querySelectorAll(".runs-row")).toHaveLength(0);
    expect(container.textContent).toContain("Фоновых ранов нет");
  });

  it("shows the load error banner", async () => {
    loadAgentRuns.mockRejectedValue(new Error("server down"));
    await renderPanel();
    expect(container.querySelector(".error-banner")?.textContent).toContain("server down");
  });
});
