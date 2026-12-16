// @vitest-environment jsdom
/**
 * Activity UI (docs/agent-observability.md §9): модель (фильтры ленты,
 * шаги Semantic Stepper — только из реального плана) и разметка компонента.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, describe, expect, it } from "vitest";

import {
  ACTIVITY_FEED_FILTERS,
  activityCategoryLabel,
  activityFeedBucket,
  activityStatusLabel,
  semanticSteps,
  type ActivityEvent,
  type ActivitySnapshot,
} from "./model";
import { describeActivityEvent } from "./semantic";
import { ActivityView, type ActivityViewLabels } from "./view";

// React 19 требует явной отметки тестового окружения для act(...).
;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

const LABELS: ActivityViewLabels = {
  current: "Текущая активность",
  progress: (completed, total) => `Этапы: ${completed}/${total}`,
  steps: "Этапы",
  feed: "Лента",
  filters: {
    all: "Все",
    activity: "Активность",
    tools: "Инструменты",
    results: "Результаты",
    errors: "Ошибки",
    delegation: "Делегирование",
    human: "Человек",
  },
  raw: "Сырые данные",
  targets: "Объекты",
  agents: "Агенты",
  openFull: "Открыть полное наблюдение",
  stop: "Остановить",
};

function event(type: string, data: Record<string, unknown>, sequence: number): ActivityEvent {
  return {
    event_id: `evt-${sequence}`,
    run_id: "run-1",
    sequence,
    timestamp: new Date(1700000000000 + sequence * 1000).toISOString(),
    type,
    source: "harness",
    visibility: "user",
    data,
  };
}

const SNAPSHOT: ActivitySnapshot = {
  run_id: "run-1",
  version: 4,
  status: "running",
  current_activity: {
    id: "act-1",
    category: "analysis",
    label: "Проверяю варианты исправления",
    status: "running",
  },
  progress: { completed_steps: 1, total_steps: 3, percentage: 33.3 },
  health: { status: "healthy", issues: 0, warnings: 0 },
  active_agents: ["agent-001"],
  active_targets: [{ type: "file", id: "src/auth.ts", operation: "read", status: "running" }],
  artifacts: ["art-1"],
  pending_human_actions: [],
};

describe("модель Activity UI", () => {
  it("фильтры ленты держат словарь §9.5", () => {
    expect(ACTIVITY_FEED_FILTERS).toEqual(["all", "activity", "tools", "results", "errors", "delegation", "human"]);
    expect(activityFeedBucket(event("tool.started", {}, 1))).toBe("tools");
    expect(activityFeedBucket(event("tool.failed", {}, 2))).toBe("errors");
    expect(activityFeedBucket(event("human.approval_required", {}, 3))).toBe("human");
    expect(activityFeedBucket(event("node.created", {}, 4))).toBe("delegation");
    expect(activityFeedBucket(event("finding.created", {}, 5))).toBe("results");
    // Открытый словарь: неизвестный тип — в «Активность», не теряется.
    expect(activityFeedBucket(event("vendor.thing.happened", {}, 6))).toBe("activity");
  });

  it("описание события — человекочитаемое, без raw CoT (§5.1)", () => {
    expect(
      describeActivityEvent(
        {
          ...event("activity.started", {}, 1),
          activity: { id: "a1", category: "research", label: "Изучаю авторизацию", status: "running" },
        },
        "ru",
      ),
    ).toBe("Изучаю авторизацию");
    // Шаблон операции над целью («Читаю файл конфигурации») — Механизм A.
    expect(
      describeActivityEvent(
        {
          ...event("tool.completed", { tool: "local_shell" }, 2),
          targets: [{ type: "file", id: "src/a.ts", operation: "read" }],
        },
        "ru",
      ),
    ).toBe("Читаю src/a.ts");
    // Текст рассуждений модели не попадает в описание (§18.2).
    expect(describeActivityEvent(event("model.completed", { text: "рассуждение…" }, 3), "ru")).toBe(
      "Получен ответ модели",
    );
    // Неизвестный тип открытого словаря показывается как есть.
    expect(describeActivityEvent(event("vendor.thing.happened", {}, 4), "ru")).toBe("vendor.thing.happened");
  });

  it("шаги строятся только из реального плана", () => {
    const steps = semanticSteps([
      event("plan.step.started", { step_id: "s1", title: "Сверка гипотезы" }, 1),
      event("plan.step.completed", { step_id: "s1", result: "гипотеза подтверждена" }, 2),
      event("plan.step.started", { step_id: "s2", title: "Правка" }, 3),
      event("tool.started", { tool: "local_shell" }, 4),
      event("run.completed", {}, 5),
    ]);
    expect(steps.map((step) => [step.id, step.status])).toEqual([
      ["s1", "completed"],
      ["s2", "running"],
    ]);
    expect(steps[0]!.result).toBe("гипотеза подтверждена");
    // Тайминг шага — из тайминга событий плана.
    expect(steps[0]!.duration).toBe("1s");
    // Вне плана шаги не выдумываются (§9.4).
    expect(steps).toHaveLength(2);
  });

  it("категории и статусы локализуются, неизвестные проходят как есть", () => {
    expect(activityCategoryLabel("analysis", "ru")).toBe("Анализ");
    expect(activityCategoryLabel("analysis", "en")).toBe("Analysis");
    expect(activityCategoryLabel("custom-thing", "ru")).toBe("custom-thing");
    expect(activityStatusLabel("waiting_human", "ru")).toBe("Ждёт человека");
    expect(activityStatusLabel("weird", "en")).toBe("weird");
  });
});

let root: Root | undefined;
let container: HTMLElement | undefined;

function Harness({ snapshot, events }: { snapshot: ActivitySnapshot; events: ActivityEvent[] }) {
  return (
    <ActivityView
      snapshot={snapshot}
      events={events}
      locale="ru"
      title="Перезапуск demo-сервера"
      executor="agent-001"
      duration="2 min 3 s"
      labels={LABELS}
      onToggleCollapse={() => {}}
      onOpenFull={() => {}}
      canViewRaw
    />
  );
}

afterEach(async () => {
  await act(async () => {
    root?.unmount();
  });
  container?.remove();
  root = undefined;
  container = undefined;
});

describe("ActivityView", () => {
  it("рендерит зоны §9: шапка, текущая активность, прогресс, шаги, лента", async () => {
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    const events = [
      event("plan.step.started", { step_id: "s1", title: "Сверка гипотезы" }, 1),
      event("plan.step.completed", { step_id: "s1", result: "подтверждена" }, 2),
      event("plan.step.started", { step_id: "s2", title: "Правка" }, 3),
      event("tool.started", { tool: "local_shell" }, 4),
    ];
    await act(async () => {
      root!.render(<Harness snapshot={SNAPSHOT} events={events} />);
    });

    // Шапка (§9.2): задача, статус, длительность, исполнитель, агенты.
    expect(container.querySelector(".activity-view__title")!.textContent).toBe("Перезапуск demo-сервера");
    expect(container.querySelector(".activity-view__status")!.textContent).toBe("Выполняется");
    expect(container.querySelector(".activity-view__duration")!.textContent).toBe("2 min 3 s");
    expect(container.querySelector(".activity-view__executor")!.textContent).toBe("agent-001");
    expect(container.querySelector(".activity-view__agents")!.textContent).toContain("Агенты: 1");

    // Текущая активность (§9.3).
    expect(container.querySelector(".activity-current__text")!.textContent).toBe("Проверяю варианты исправления");
    expect(container.querySelector(".activity-current__category")!.textContent).toBe("Анализ");
    expect(container.querySelector(".activity-current__target")!.textContent).toContain("src/auth.ts");

    // Прогресс — со счётчиком и процентом (план известен).
    expect(container.querySelector(".activity-progress__text")!.textContent).toContain("Этапы: 1/3");
    expect(container.querySelector(".activity-progress__percent")!.textContent).toBe("33%");

    // Semantic Stepper: завершённый свёрнут, текущий раскрыт.
    const steps = container.querySelectorAll(".activity-step");
    expect(steps).toHaveLength(2);
    expect(steps[0]!.className).toContain("activity-step--completed");
    expect(steps[1]!.className).toContain("activity-step--running");
    expect(container.querySelector(".activity-step--running .activity-step__body")).toBeTruthy();

    // Лента: фильтры и события на месте.
    expect(container.querySelectorAll(".activity-feed__filter")).toHaveLength(7);
    expect(container.querySelectorAll(".activity-feed__event")).toHaveLength(4);
    expect(container.querySelector(".activity-feed__summary")!.textContent).toBe("Этап: Сверка гипотезы");
  });

  it("без плана процент не показывается (§4.3)", async () => {
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    const snapshot: ActivitySnapshot = {
      ...SNAPSHOT,
      current_activity: undefined,
      progress: { completed_steps: 0, total_steps: 0, percentage: null },
    };
    await act(async () => {
      root!.render(<Harness snapshot={snapshot} events={[]} />);
    });
    expect(container.querySelector(".activity-progress__percent")).toBeNull();
    // Нейтральный статус без данных (§18.2): без событий саммари не
    // выдумывает активность.
    expect(container.querySelector(".activity-current__body--idle")!.textContent).toBe("Нет данных об активности");
  });
});
