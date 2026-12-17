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
  activityEventVisible,
  activityFeedBucket,
  activityStatusLabel,
  semanticSteps,
  type ActivityEvent,
  type ActivitySnapshot,
  type ExecutionGraphData,
  type ExecutionHealth,
  type FocusMapData,
  type SupervisorReport,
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
  annotation: {
    badge: "Аннотация модели",
    types: {
      progress: "прогресс",
      summary: "сводка",
      explanation: "пояснение",
      warning: "предупреждение",
      decision_context: "контекст решения",
      result: "результат",
    },
    related: "Основания",
    operations: "Операции",
    openEvent: "Перейти к событию",
  },
  connection: {
    connected: "Соединение",
    reconnecting: "Переподключение…",
    disconnected: "Нет соединения",
  },
  feedMore: "Показать ранние события",
  focus: {
    title: "Фокус",
    empty: "Нет активных объектов",
    modified: "изменён",
    history: "История операций",
    showAll: "Показать все",
    openEvent: "Перейти к событию",
    filterAll: "Все ресурсы",
    kinds: {
      file: "Файлы",
      directory: "Каталоги",
      repository: "Репозитории",
      process: "Процессы",
      service: "Сеть",
      url: "URL",
    },
  },
  health: {
    title: "Состояние выполнения",
    warnings: "предупреждений",
    humanRequests: "запросов человеку",
    errors: "Ошибки",
    retries: "Повторные попытки",
    budget: "Бюджет",
    validations: "Проверки",
    unresolved: "Нерешённых проблем",
    anomalies: "Аномалии",
    anomalyKinds: {
      repeated_tool_calls: "Повторяющиеся вызовы",
      no_progress: "Нет прогресса",
    },
    sinceProgress: "Без прогресса",
    activeAgents: "Активных агентов",
    pendingSubtasks: "Ожидающих подзадач",
    tokens: "Токены",
    cost: "Стоимость",
    expand: "Подробнее",
  },
  graph: {
    title: "Граф исполнения",
    empty: "Нет этапов",
    nodes: "Узлы",
    artifacts: "Артефакты",
    result: "Результат",
    executor: "Исполнитель",
    dependencies: "Зависимости",
    openEvent: "К событию",
    nodeTypes: {
      root: "Задача",
      step: "Этап",
      branch: "Ветка",
      agent: "Агент",
      artifact: "Артефакт",
      validation: "Проверка",
    },
  },
  supervisor: {
    title: "Рекомендации Supervisor",
    empty: "Отклонений не обнаружено",
    manage: "Управление",
    kinds: {
      cycle: "Цикл вызовов",
      plan_deviation: "Отклонение от плана",
      budget_risk: "Риск бюджета",
      no_progress: "Нет прогресса",
      repeated_tool_calls: "Повторяющиеся вызовы",
    },
    actions: {
      pause_run: "Приостановить",
      stop_run: "Остановить",
      stop_operation: "Остановить операцию",
      clarification: "Уточнить",
      request_explanation: "Потребовать проверку",
      restrict_mandate: "Ограничить полномочия",
    },
    reason: "Причина",
    openEvent: "Перейти к событию",
  },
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

  it("видимость события держит словарь §14: restricted — как raw", () => {
    const base = event("tool.started", {}, 1);
    expect(activityEventVisible({ ...base, visibility: "user" }, false)).toBe(true);
    // team — уровень команды: модели членства нет, показывается в пределах
    // доступа к run (ограничение задокументировано).
    expect(activityEventVisible({ ...base, visibility: "team" }, false)).toBe(true);
    // internal и restricted — только с правом на технические данные (как raw).
    expect(activityEventVisible({ ...base, visibility: "internal" }, false)).toBe(false);
    expect(activityEventVisible({ ...base, visibility: "internal" }, true)).toBe(true);
    expect(activityEventVisible({ ...base, visibility: "restricted" }, false)).toBe(false);
    expect(activityEventVisible({ ...base, visibility: "restricted" }, true)).toBe(true);
    // Устаревший debug (до приведения словаря к §14) — никогда.
    expect(activityEventVisible({ ...base, visibility: "debug" }, true)).toBe(false);
  });
});

let root: Root | undefined;
let container: HTMLElement | undefined;

function Harness({
  snapshot,
  events,
  focus,
  health,
  graph,
  supervisor,
  onAction,
  onManage,
  onOpenEvent,
  connection,
  canViewRaw = true,
}: {
  snapshot: ActivitySnapshot;
  events: ActivityEvent[];
  focus?: FocusMapData;
  health?: ExecutionHealth;
  graph?: ExecutionGraphData;
  supervisor?: SupervisorReport;
  onAction?: (action: string) => void;
  onManage?: () => void;
  onOpenEvent?: (eventID: string) => void;
  connection?: "connected" | "reconnecting" | "disconnected";
  canViewRaw?: boolean;
}) {
  return (
    <ActivityView
      snapshot={snapshot}
      events={events}
      locale="ru"
      title="Перезапуск demo-сервера"
      executor="agent-001"
      duration="2 min 3 s"
      focus={focus}
      health={health}
      graph={graph}
      supervisor={supervisor}
      onAction={onAction}
      onManage={onManage}
      onOpenEvent={onOpenEvent}
      connection={connection}
      labels={LABELS}
      onToggleCollapse={() => {}}
      onOpenFull={() => {}}
      canViewRaw={canViewRaw}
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

  it("restricted-события скрыты без права (как raw, §14)", async () => {
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    const events = [
      event("tool.started", { tool: "local_shell" }, 1),
      { ...event("vendor.thing.happened", { detail: "секретные детали" }, 2), visibility: "restricted" as const },
    ];
    // Без права на технические данные restricted-событие не показывается.
    await act(async () => {
      root!.render(<Harness snapshot={SNAPSHOT} events={events} canViewRaw={false} />);
    });
    expect(container.querySelectorAll(".activity-feed__event")).toHaveLength(1);
    expect(container.querySelector(".activity-feed__summary")!.textContent).toBe("Выполняю: local_shell");

    // С правом (как raw-данные) — показывается.
    await act(async () => {
      root!.render(<Harness snapshot={SNAPSHOT} events={events} canViewRaw />);
    });
    expect(container.querySelectorAll(".activity-feed__event")).toHaveLength(2);
  });

  it("рендерит Focus Map и Execution Health (§9.6–§9.7)", async () => {
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    const focus: FocusMapData = {
      run_id: "run-1",
      targets: [
        {
          target: { type: "file", id: "src/auth.ts", operation: "update", status: "completed" },
          first_at: new Date(1700000000000).toISOString(),
          last_at: new Date(1700000001000).toISOString(),
          modified: true,
          operations: [
            { event_id: "evt-1", type: "tool.completed", operation: "update", status: "completed", at: new Date(1700000001000).toISOString() },
          ],
        },
        {
          target: { type: "file", id: "docs/spec.md", operation: "read", status: "running" },
          first_at: new Date(1700000002000).toISOString(),
          last_at: new Date(1700000002000).toISOString(),
          modified: false,
          operations: [],
        },
        {
          // Сырые значения словаря (custom/execute) показываются
          // локализованными подписями, а не английским текстом (§7.2).
          target: { type: "custom", id: "run_command", operation: "execute", status: "completed" },
          first_at: new Date(1700000003000).toISOString(),
          last_at: new Date(1700000003000).toISOString(),
          modified: false,
          operations: [],
        },
      ],
    };
    const health: ExecutionHealth = {
      run_id: "run-1",
      status: "degraded",
      metrics: {
        elapsed_ms: 120000,
        since_progress_ms: 30000,
        errors: 1,
        retries: 0,
        validations_passed: 2,
        unresolved_issues: 1,
        active_agents: 1,
        pending_subtasks: 1,
        tokens: 321,
        cost_usd: 0.01,
        budget_used_pct: 0,
        human_requests: 1,
      },
      issues: [{ event_id: "evt-1", type: "tool.failed", detail: "exit code 1", resolved: false }],
      anomalies: [{ kind: "no_progress", evidence: ["evt-1"], at: new Date(1700000001000).toISOString() }],
    };
    await act(async () => {
      root!.render(<Harness snapshot={SNAPSHOT} events={[]} focus={focus} health={health} />);
    });

    // Focus Map: изменённый объект выделен, история раскрывается (§7.2).
    const items = container.querySelectorAll(".activity-focus__item");
    expect(items).toHaveLength(3);
    expect(items[0]!.className).toContain("activity-focus__item--modified");
    expect(container.querySelector(".activity-focus__badge")!.textContent).toBe("изменён");
    // Сырые значения custom/execute не утекают в подписи — только
    // локализованные «Прочее»/«выполнение»; идентификаторы остаются кодом.
    const focusText = container.querySelector(".activity-focus")!.textContent ?? "";
    expect(focusText).toContain("Прочее");
    expect(focusText).toContain("выполнение");
    expect(focusText).toContain("чтение");
    expect(focusText).not.toMatch(/\bcustom\b/);
    expect(focusText).not.toMatch(/\bexecute\b/);
    await act(async () => {
      (container!.querySelector(".activity-focus__head") as HTMLElement).dispatchEvent(new MouseEvent("click", { bubbles: true }));
    });
    expect(container.querySelector(".activity-focus__history")!.textContent).toContain("evt-1");

    // Execution Health: компактно статус/предупреждения/человек, в раскрытии —
    // метрики и аномалии с доказательствами (§8.4).
    expect(container.querySelector(".activity-health__status")!.textContent).toBe("Деградация");
    expect(container.querySelector(".activity-health__warnings")!.textContent).toContain("2");
    await act(async () => {
      (container!.querySelector(".activity-health__head") as HTMLElement).dispatchEvent(new MouseEvent("click", { bubbles: true }));
    });
    expect(container.querySelector(".activity-health__metrics")!.textContent).toContain("Проверки: 2");
    expect(container.querySelector(".activity-health__anomaly-kind")!.textContent).toBe("Нет прогресса");
    expect(container.querySelector(".activity-health__issues")!.textContent).toContain("exit code 1");
  });

  it("рендерит Execution Graph: дерево, сворачивание, подробности (§6)", async () => {
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    const graph: ExecutionGraphData = {
      run_id: "run-1",
      nodes: [
        { id: "root", type: "root", title: "Перезапуск demo-сервера", status: "running", event_id: "evt-1" },
        { id: "s1", parent_id: "root", type: "step", title: "Сверка гипотезы", status: "completed", result: "подтверждена", event_id: "evt-2" },
        { id: "s2", parent_id: "s1", type: "branch", title: "Параллельная проверка", status: "running", edges: ["e1"] },
      ],
      edges: [{ id: "e1", from: "s1", to: "s2", kind: "depends" }],
    };
    await act(async () => {
      root!.render(<Harness snapshot={SNAPSHOT} events={[]} graph={graph} />);
    });

    // Дерево: корень → этап → ветка; активная ветка выделяется (§6.3).
    const nodes = container.querySelectorAll(".activity-graph__node");
    expect(nodes).toHaveLength(3);
    expect(nodes[0]!.className).toContain("activity-graph__node--running");
    expect(nodes[1]!.className).toContain("activity-graph__node--completed");
    // Завершённую ветку свернуть можно (§6.3).
    await act(async () => {
      (container!.querySelector(".activity-graph__toggle") as HTMLElement).dispatchEvent(new MouseEvent("click", { bubbles: true }));
    });
    expect(container.querySelectorAll(".activity-graph__node")).toHaveLength(1);
    await act(async () => {
      (container!.querySelector(".activity-graph__toggle") as HTMLElement).dispatchEvent(new MouseEvent("click", { bubbles: true }));
    });
    // Выбор узла открывает подробности: результат и связи (§6.3).
    const heads = container.querySelectorAll<HTMLElement>(".activity-graph__head");
    await act(async () => {
      heads[1]!.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    });
    const details = container.querySelector(".activity-graph__details")!;
    expect(details.textContent).toContain("Сверка гипотезы");
    expect(details.textContent).toContain("подтверждена");
    await act(async () => {
      heads[2]!.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    });
    expect(container.querySelector(".activity-graph__details")!.textContent).toContain("Зависимости: e1");
  });

  it("рендерит рекомендации Supervisor: доказательства и действия (§13, §17)", async () => {
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    const supervisor: SupervisorReport = {
      run_id: "run-1",
      findings: [
        {
          kind: "cycle",
          severity: "warning",
          detail: "run_command|npm test",
          evidence: ["evt-1", "evt-2"],
          at: new Date(1700000000000).toISOString(),
          recommendation: "stop_operation",
          reason: "повторяющийся цикл одинаковых вызовов",
        },
      ],
    };
    const actions: string[] = [];
    let managed = 0;
    await act(async () => {
      root!.render(
        <Harness
          snapshot={SNAPSHOT}
          events={[]}
          supervisor={supervisor}
          onAction={(action) => actions.push(action)}
          onManage={() => (managed += 1)}
        />,
      );
    });

    // Наблюдение с доказательствами (§8.4) и рекомендацией (§13.1).
    const finding = container.querySelector(".activity-supervisor__finding")!;
    expect(finding.className).toContain("activity-supervisor__finding--warning");
    expect(finding.textContent).toContain("Цикл вызовов");
    expect(finding.textContent).toContain("повторяющийся цикл");
    expect(container.querySelectorAll(".activity-supervisor__event")).toHaveLength(2);
    // Управляющее действие уходит платформе (§13.1: действие исполняет ECP).
    await act(async () => {
      (container!.querySelector(".activity-supervisor__action") as HTMLElement).dispatchEvent(
        new MouseEvent("click", { bubbles: true }),
      );
    });
    expect(actions).toEqual(["stop_operation"]);
    // «Перейти к управлению run» (§18.5).
    await act(async () => {
      (container!.querySelector(".activity-supervisor__manage") as HTMLElement).dispatchEvent(
        new MouseEvent("click", { bubbles: true }),
      );
    });
    expect(managed).toBe(1);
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

  it("аннотации модели отличаются от событий и ведут к событиям-основаниям (§7.5)", async () => {
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    const opened: string[] = [];
    const events: ActivityEvent[] = [
      event("tool.completed", { tool: "read_file", operation_id: "op-9" }, 1),
      {
        ...event("annotation.progress", {}, 2),
        event_id: "annotation/run-1/evt-1",
        data: {
          annotation_id: "annotation/run-1/evt-1",
          annotation_type: "progress",
          text: "Читаю src/a.ts перед правкой",
          related_event_ids: ["evt-1", "evt-gone"],
          related_operation_ids: ["op-9"],
          model: "test-model",
          prompt_version: "activity-annotations/v1",
          generation_status: "ok",
          observation_method: "model",
          observation_confidence: "inferred",
        },
      },
    ];
    await act(async () => {
      root!.render(<Harness snapshot={SNAPSHOT} events={events} onOpenEvent={(id) => opened.push(id)} />);
    });

    // Аннотация визуально отличается от факта: бейдж и отдельный стиль строки.
    const rows = container.querySelectorAll(".activity-feed__event");
    expect(rows).toHaveLength(2);
    const annotationRow = container.querySelector(".activity-feed__event--annotation")!;
    expect(annotationRow.querySelector(".activity-feed__annotation-badge")!.textContent).toBe("Аннотация модели");
    expect(annotationRow.querySelector(".activity-feed__annotation-type")!.textContent).toBe("прогресс");
    expect(annotationRow.querySelector(".activity-feed__summary")!.textContent).toBe("Читаю src/a.ts перед правкой");
    // Provenance честно «выведено моделью» (§6.6), не «подтверждено».
    expect(annotationRow.querySelector(".activity-feed__provenance")!.textContent).toBe("выведено моделью");

    // Клик по аннотации раскрывает related_event_ids (§7.5) без CoT-текста.
    await act(async () => {
      (annotationRow.querySelector(".activity-feed__head") as HTMLElement).dispatchEvent(
        new MouseEvent("click", { bubbles: true }),
      );
    });
    const related = container.querySelectorAll(".activity-feed__annotation-event");
    expect([...related].map((el) => el.textContent)).toEqual(["evt-1", "evt-gone"]);
    expect(container.querySelector(".activity-feed__annotation-ops")!.textContent).toBe("op-9");

    // Переход к событию-основанию уходит платформе (onOpenEvent).
    await act(async () => {
      (related[0] as HTMLElement).dispatchEvent(new MouseEvent("click", { bubbles: true }));
    });
    expect(opened).toEqual(["evt-1"]);
  });

  it("длинная лента рендерится окном с догрузкой (§15.3)", async () => {
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    const events = Array.from({ length: 230 }, (_, index) =>
      event("tool.completed", { tool: `tool-${index}` }, index + 1),
    );
    await act(async () => {
      root!.render(<Harness snapshot={SNAPSHOT} events={events} />);
    });
    // Окно отрисовки держит число живых узлов константой: анимации и работа
    // рендера не зависят от количества событий (§15.3).
    expect(container.querySelectorAll(".activity-feed__event")).toHaveLength(200);
    const more = container.querySelector(".activity-feed__more")!;
    expect(more.textContent).toBe("Показать ранние события");
    await act(async () => {
      (more as HTMLElement).dispatchEvent(new MouseEvent("click", { bubbles: true }));
    });
    expect(container.querySelectorAll(".activity-feed__event")).toHaveLength(230);
    expect(container.querySelector(".activity-feed__more")).toBeNull();
  });

  it("state-бейдж соединения единый для Web и Desktop (§9.8, §16)", async () => {
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    await act(async () => {
      root!.render(<Harness snapshot={SNAPSHOT} events={[]} connection="reconnecting" />);
    });
    const badge = container.querySelector(".activity-view__connection")!;
    expect(badge.className).toContain("activity-view__connection--reconnecting");
    // Состояние различается текстом, а не только цветом (§10.2).
    expect(badge.textContent).toBe("Переподключение…");
    await act(async () => {
      root!.render(<Harness snapshot={SNAPSHOT} events={[]} connection="disconnected" />);
    });
    expect(container.querySelector(".activity-view__connection")!.textContent).toBe("Нет соединения");
    // Без состояния бейджа нет — панель не выдумывает проблемы соединения.
    await act(async () => {
      root!.render(<Harness snapshot={SNAPSHOT} events={[]} />);
    });
    expect(container.querySelector(".activity-view__connection")).toBeNull();
  });
});
