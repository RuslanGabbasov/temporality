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
const loadAgentRunActivity = vi.fn()

vi.mock("./api", () => ({
  loadAgentRuns: (...args: unknown[]) => loadAgentRuns(...args),
  loadAgentRunDetail: (...args: unknown[]) => loadAgentRunDetail(...args),
  loadAgentRunActivity: (...args: unknown[]) => loadAgentRunActivity(...args),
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
  answer: "## Итог\n\nТесты **зелёные**",
  trace: [
    { occurred_at: "2026-12-11T13:20:00Z", event: "run.started", text: "Минимальные тесты к PR 2519" },
    { occurred_at: "2026-12-11T13:21:00Z", event: "tool.completed", turn: 1, text: "run_command", detail: "3 tests passed", duration_ms: 4200, exit_code: 0 },
    { occurred_at: "2026-12-11T13:22:00Z", event: "tool.running", turn: 1, text: "apply_patch", running: true },
    { occurred_at: "2026-12-11T13:22:30Z", event: "hint.offered", text: "Подсказка: прогонять тесты фильтром" },
    { occurred_at: "2026-12-11T13:23:00Z", event: "model.completed", turn: 1, tokens: 321, detail: "## Прогресс\n\nВсё по плану", markdown: true },
    { occurred_at: "2026-12-11T13:24:01Z", event: "agent.summary", detail: "# Готово", markdown: true },
  ],
};

// Activity UI (docs/agent-observability.md §4.3, §9): снапшот и события
// Unified Activity Protocol того же рана.
const ACTIVITY = {
  snapshot: {
    run_id: "bgtask-1-run",
    version: 2,
    status: "running",
    current_activity: { id: "act-1", category: "analysis", label: "Проверяю тесты", status: "running" },
    progress: { completed_steps: 1, total_steps: 3, percentage: 33.3 },
    health: { status: "healthy", issues: 0, warnings: 0 },
    active_agents: ["agent-1"],
    active_targets: [],
    artifacts: [],
    pending_human_actions: [],
  },
  events: [
    {
      event_id: "evt-1",
      run_id: "bgtask-1-run",
      sequence: 1,
      timestamp: "2026-12-11T13:21:00Z",
      type: "plan.step.started",
      source: "harness",
      visibility: "user",
      data: { step_id: "s1", title: "Прогнать тесты" },
    },
    {
      event_id: "evt-2",
      run_id: "bgtask-1-run",
      sequence: 2,
      timestamp: "2026-12-11T13:21:30Z",
      type: "tool.started",
      source: "harness",
      visibility: "user",
      data: { tool: "run_command" },
    },
    // LLM-аннотация Activity (docs/uee-execution-control-fixes.md §7.5):
    // в ленте отличается от фактов и ведёт к событиям-основаниям.
    {
      event_id: "annotation/bgtask-1-run/evt-2",
      run_id: "bgtask-1-run",
      sequence: 3,
      timestamp: "2026-12-11T13:21:45Z",
      type: "annotation.progress",
      source: "harness",
      visibility: "user",
      data: {
        annotation_id: "annotation/bgtask-1-run/evt-2",
        annotation_type: "progress",
        text: "Прогоняю тесты пакета",
        related_event_ids: ["evt-1", "evt-2"],
        model: "test-model",
        prompt_version: "activity-annotations/v1",
        generation_status: "ok",
        observation_method: "model",
        observation_confidence: "inferred",
      },
    },
  ],
  // Агрегаты §7–§8 приходят тем же ответом моста.
  focus: {
    run_id: "bgtask-1-run",
    targets: [
      {
        target: { type: "file", id: "src/auth.ts", operation: "update", status: "completed" },
        first_at: "2026-12-11T13:20:00Z",
        last_at: "2026-12-11T13:21:30Z",
        modified: true,
        operations: [],
      },
    ],
  },
  health: {
    run_id: "bgtask-1-run",
    status: "degraded",
    metrics: {
      elapsed_ms: 60000,
      since_progress_ms: 5000,
      errors: 1,
      retries: 0,
      validations_passed: 0,
      unresolved_issues: 1,
      active_agents: 1,
      pending_subtasks: 1,
      tokens: 321,
      cost_usd: 0,
      budget_used_pct: 0,
      human_requests: 0,
    },
    issues: [{ event_id: "evt-2", type: "tool.failed", detail: "exit code 1", resolved: false }],
    anomalies: [],
  },
  graph: {
    run_id: "bgtask-1-run",
    nodes: [
      { id: "root", type: "root", title: "Минимальные тесты к PR 2519", status: "completed" },
      { id: "s1", parent_id: "root", type: "step", title: "Прогнать тесты", status: "completed" },
    ],
    edges: [],
  },
  supervisor: {
    run_id: "bgtask-1-run",
    findings: [
      {
        kind: "plan_deviation",
        severity: "warning",
        detail: "провал этапов плана",
        evidence: ["evt-1"],
        at: "2026-12-11T13:21:30Z",
        recommendation: "request_explanation",
        reason: "этапы плана завершились ошибкой",
      },
    ],
  },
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
  loadAgentRunActivity.mockResolvedValue(ACTIVITY);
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

  it("opens the run detail with the markdown answer and the trace", async () => {
    await renderPanel();
    await clickRow(0);
    expect(loadAgentRunDetail).toHaveBeenCalledWith("bgtask-1-run");
    expect(container.querySelector(".runs-card__title")?.textContent).toContain("Минимальные тесты к PR 2519");
    // Итог — markdown (заголовки и жирный), а не плоский pre.
    expect(container.querySelector(".runs-card__answer h2")?.textContent).toContain("Итог");
    expect(container.querySelector(".runs-card__answer strong")?.textContent).toContain("зелёные");
    // Трасса свёрнута в группы как в вебе: строки без хода снаружи, ход —
    // под шапкой «Ход N», поток знаний — сводкой (свёрнутой по умолчанию).
    const trace = container.querySelectorAll(".runs-trace__row");
    expect(trace).toHaveLength(5);
    expect(trace[0].textContent).toContain("Запуск");
    expect(trace[0].className).toContain("runs-trace__row--muted");
    expect(trace[1].textContent).toContain("⚙ run_command");
    expect(trace[1].textContent).toContain("4 с");
    expect(trace[2].textContent).toContain("выполняется…");
    expect(trace[3].textContent).toContain("Ответ модели");
    expect(trace[3].textContent).toContain("321 токенов");
    expect(trace[4].textContent).toContain("Итог");
    // Шапка хода несёт номер и суммарные токены.
    const turnHead = container.querySelector(".runs-trace__group-head");
    expect(turnHead?.textContent).toContain("Ход 1");
    expect(turnHead?.textContent).toContain("321 токенов");
    // Сводка знаний свёрнута: подсказка видна после раскрытия.
    const knowledgeHead = container.querySelectorAll(".runs-trace__group-head")[1];
    expect(knowledgeHead.textContent).toContain("Знания и подсказки");
    expect(knowledgeHead.textContent).toContain("подсказок: 1");
    await act(async () => {
      knowledgeHead.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    });
    expect(container.querySelectorAll(".runs-trace__row")[5].textContent).toContain("Подсказка");
  });

  it("expands a markdown trace body and resets on reopen", async () => {
    await renderPanel();
    await clickRow(0);
    // Тела свёрнуты: модельный текст не виден до клика по строке.
    expect(container.querySelector(".runs-trace__body")).toBeNull();
    const head = container.querySelectorAll<HTMLButtonElement>(".runs-trace__head")[3];
    await act(async () => {
      head.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    });
    const body = container.querySelector(".runs-trace__body");
    expect(body?.textContent).toContain("Прогресс");
    expect(body?.querySelector("h2")?.textContent).toContain("Прогресс");
    // Сырое тело тулза — pre, не markdown.
    const toolHead = container.querySelectorAll<HTMLButtonElement>(".runs-trace__head")[1];
    await act(async () => {
      toolHead.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    });
    expect(container.querySelector(".runs-trace__body--raw")?.textContent).toContain("3 tests passed");
    // Возврат к списку и повторное открытие: разворот сброшен.
    await act(async () => {
      container.querySelector<HTMLButtonElement>(".runs-board__back")?.dispatchEvent(
        new MouseEvent("click", { bubbles: true }),
      );
    });
    await clickRow(0);
    expect(container.querySelector(".runs-trace__body")).toBeNull();
  });

  it("renders the Activity UI panel and collapses it (§9, §11.2)", async () => {
    await renderPanel();
    await clickRow(0);
    expect(loadAgentRunActivity).toHaveBeenCalledWith("bgtask-1-run");
    // Зоны §9: шапка, текущая активность, прогресс, шаги и лента с фильтрами.
    expect(container.querySelector(".activity-view__title")?.textContent).toContain("Минимальные тесты к PR 2519");
    expect(container.querySelector(".activity-current__text")?.textContent).toBe("Проверяю тесты");
    expect(container.querySelector(".activity-progress__percent")?.textContent).toBe("33%");
    expect(container.querySelector(".activity-step")?.textContent).toContain("Прогнать тесты");
    expect(container.querySelectorAll(".activity-feed__event")).toHaveLength(3);
    expect(container.querySelectorAll(".activity-feed__filter")).toHaveLength(7);
    // Аннотация модели (§7.5): бейдж отличает её от фактов, раскрытие ведёт
    // к событиям-основаниям (related_event_ids).
    const annotationRow = container.querySelector(".activity-feed__event--annotation");
    expect(annotationRow?.querySelector(".activity-feed__annotation-badge")?.textContent).toBe("Аннотация модели");
    expect(annotationRow?.querySelector(".activity-feed__summary")?.textContent).toBe("Прогоняю тесты пакета");
    expect(annotationRow?.querySelector(".activity-feed__provenance")?.textContent).toBe("выведено моделью");
    await act(async () => {
      annotationRow?.querySelector<HTMLButtonElement>(".activity-feed__head")?.click();
    });
    expect(
      [...(annotationRow?.querySelectorAll(".activity-feed__annotation-event") ?? [])].map((el) => el.textContent),
    ).toEqual(["evt-1", "evt-2"]);
    // Зоны §9.6–§9.7: Focus Map с изменённым объектом и Execution Health.
    expect(container.querySelector(".activity-focus__badge")?.textContent).toBe("изменён");
    expect(container.querySelector(".activity-health__status")?.textContent).toBe("Деградация");
    // Граф исполнения (§6): дерево этапов на месте.
    expect(container.querySelectorAll(".activity-graph__node")).toHaveLength(2);
    // Supervisor (§17): наблюдение с доказательством и рекомендацией.
    expect(container.querySelector(".activity-supervisor__kind")?.textContent).toBe("Отклонение от плана");
    expect(container.querySelector(".activity-supervisor__event")?.textContent).toBe("evt-1");
    // Сворачиваемая панель (§11.2): тело прячется, повторный клик возвращает.
    const toggle = container.querySelector<HTMLButtonElement>(".activity-view__toggle");
    expect(toggle).not.toBeNull();
    await act(async () => {
      toggle!.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    });
    expect(container.querySelector(".activity-current")).toBeNull();
    await act(async () => {
      toggle!.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    });
    expect(container.querySelector(".activity-current")).not.toBeNull();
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
