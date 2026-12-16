/**
 * Smoke-тесты Intent Map (docs/execution-control-plane.md §5.2): честная
 * плашка «план не зафиксирован» (§2.5), заявленные действия со связями,
 * отклонения с основанием §12.4, риски и сводка операций по §14.2 с
 * таймлайном стадий. Рендер в строки — по образцу liveView/LiveExecutionView.test.tsx.
 */

import { describe, expect, it } from "vitest";
import { createElement } from "react";
import { renderToString } from "react-dom/server";

import type { EcpDeviationReport, EcpIntentMap, EcpOperationReport } from "../../api/ecpTypes";
import { setLocale } from "../../i18n";
import { IntentMapBody } from "./IntentMapBody";
import { RunAnalyticsView } from "./RunAnalyticsView";

const map: EcpIntentMap = {
  run_id: "run-42",
  generated_at: "2026-12-16T10:10:00Z",
  goal: {
    text: "Выкатить релиз на staging",
    source: "run.started.request",
    known: true,
  },
  current_stage: {
    kind: "executing_operation",
    label: "Выполняется shell.exec",
    since: "2026-12-16T10:09:00Z",
    run_status: "running",
    open_operations: ["op-9"],
    active_tasks: ["task-7"],
    last_activity: { at: "2026-12-16T10:09:30Z", event_type: "operation.started" },
  },
  plan: { recorded: false },
  declared_actions: [],
  actual_actions: [
    {
      kind: "operation",
      operation_id: "op-9",
      name: "shell.exec",
      command: "npm test",
      status: "running",
      actor: { type: "agent", id: "agent-1" },
      timeline: [
        {
          at: "2026-12-16T10:09:00Z",
          event_id: "ev-3",
          event_type: "operation.started",
          stage: "execution",
        },
      ],
      event_ids: ["ev-3"],
    },
  ],
  deviations: [
    {
      kind: "plan_not_recorded",
      basis: "unknown",
      confidence: "inferred",
      evidence_refs: ["ev-1"],
      description: "план не зафиксирован в событиях",
      suggested_action: "зафиксировать план перед исполнением",
    },
  ],
  unfinished_operations: [],
  risks: [
    {
      kind: "denied_operation",
      basis: "analyzer_finding",
      confidence: "confirmed",
      evidence_refs: [],
      description: "операция отклонена политикой",
      suggested_action: "проверить ограничения мандата",
    },
  ],
  observability: { events_total: 4, truncated: true, notes: ["события могли быть потеряны"] },
};

const report: EcpOperationReport = {
  run_id: "run-42",
  summary: { total: 2, by_status: { running: 1, failed: 1 }, unfinished: 1, denied: 1 },
  operations: [
    {
      kind: "operation",
      operation_id: "op-9",
      name: "shell.exec",
      status: "running",
      unfinished: true,
      actor: { type: "agent" },
      timeline: [],
      event_ids: [],
    },
  ],
};

describe("IntentMapBody (§5.2)", () => {
  it("plan.recorded=false — честная плашка без имитации плана (§2.5)", () => {
    setLocale("ru");
    const html = renderToString(createElement(IntentMapBody, { map }));
    expect(html).toContain("План не зафиксирован в событиях");
    expect(html).toContain("данные не домысливаются");
    // Пустые заявленные действия не подменяются выдуманными.
    expect(html).not.toContain("Заявленные действия");
  });

  it("цель, этап, отклонения и риски показываются раздельно (§12.4)", () => {
    setLocale("ru");
    const html = renderToString(createElement(IntentMapBody, { map }));
    expect(html).toContain("Выкатить релиз на staging");
    expect(html).toContain("Текущий этап");
    expect(html).toContain("Выполняется shell.exec");
    expect(html).toContain("op-9");
    // Отклонения: основание и достоверность — отдельными бейджами.
    expect(html).toContain("План не зафиксирован");
    expect(html).toContain("Недостаточно данных");
    expect(html).toContain("Выведено косвенно");
    // Риски §5.1 «Уровень 6».
    expect(html).toContain("Риски");
    expect(html).toContain("Отклонённая операция");
    // Наблюдаемость §2.5: усечение показано явно.
    expect(html).toContain("Проанализировано событий: 4");
    expect(html).toContain("Цепочка событий усечена");
    expect(html).toContain("события могли быть потеряны");
  });

  it("заявленные действия со связями и статусами §5.2", () => {
    setLocale("ru");
    const html = renderToString(
      createElement(IntentMapBody, {
        map: {
          ...map,
          plan: { recorded: true, mode: "incremental", status: "running", goal: "Выкатить релиз" },
          declared_actions: [
            {
              plan_operation_id: "plan-op-2",
              task_id: "task-7",
              depends_on: ["plan-op-1"],
              review_of: ["plan-op-1"],
              status: "rework",
              child_run_id: "run-43",
              event_ids: [],
            },
          ],
        },
      }),
    );
    expect(html).toContain("Заявленные действия");
    expect(html).toContain("plan-op-2");
    expect(html).toContain("Зависит от");
    expect(html).toContain("plan-op-1");
    expect(html).toContain("Ревью для");
    expect(html).toContain("Дочерний Run");
    expect(html).toContain("Доработка");
    expect(html).toContain("incremental");
  });

  it("сводка операций §14.2 с таймлайном стадий (§4.5)", () => {
    setLocale("ru");
    const html = renderToString(
      createElement(IntentMapBody, { map, report }),
    );
    expect(html).toContain("Сводка операций");
    expect(html).toContain("По статусам");
    expect(html).toContain("Выполняется: 1");
    expect(html).toContain("Ошибка: 1");
    expect(html).toContain("Таймлайн стадий");
    expect(html).toContain("Исполнение");
    expect(html).toContain("Незавершённые");
    expect(html).toContain("Отклонены политикой");
  });

  it("без данных — честные «нет данных» по разделам (§2.5)", () => {
    setLocale("en");
    const html = renderToString(createElement(IntentMapBody, {}));
    expect(html).toContain("Run goal");
    for (const section of [
      "Current stage",
      "Plan",
      "Actual actions",
      "Deviations from the plan",
      "Unfinished operations",
      "Risks",
      "Observability",
      "Operations summary",
    ]) {
      expect(html).toContain(section);
    }
    expect(html).toContain("No data for this section");
    expect(html).toContain("No actual actions recorded");
  });

  it("цель неизвестна — честно «не зафиксирована», без выдумывания", () => {
    setLocale("ru");
    const html = renderToString(
      createElement(IntentMapBody, {
        map: {
          run_id: "run-42",
          goal: { source: "unknown", known: false },
          plan: { recorded: true },
        },
      }),
    );
    expect(html).toContain("Цель не зафиксирована в событиях");
  });
});

describe("RunAnalyticsView (§5.2)", () => {
  it("вкладка аналитики рендерится в состоянии загрузки", () => {
    setLocale("ru");
    const html = renderToString(createElement(RunAnalyticsView, { runId: "run-42" }));
    expect(html).toContain("Загрузка");
    expect(html).toContain("Цель Run");
  });
});

describe("отклонения: отчёт plan-факт (§12.4)", () => {
  it("использует находки отчёта deviations", () => {
    setLocale("ru");
    const deviations: EcpDeviationReport = {
      run_id: "run-42",
      plan_recorded: true,
      findings: [
        {
          kind: "unexpected_action",
          basis: "model_assessment",
          confidence: "reported",
          evidence_refs: [],
          description: "действие вне плана",
          suggested_action: "",
        },
      ],
    };
    const html = renderToString(
      createElement(IntentMapBody, {
        map: { ...map, plan: { recorded: true }, deviations: [] },
        deviations,
      }),
    );
    expect(html).toContain("Незаявленное действие");
    expect(html).toContain("Оценка модели");
    expect(html).toContain("Сообщено");
  });
});
