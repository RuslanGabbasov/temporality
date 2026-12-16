/**
 * Юнит-тесты модели Live Execution View (§10–§11): классификация событий
 * (§4.4), текущая операция (§5.3), преобразование инструкции в политику
 * (§11.3: без однозначного преобразования — честный null) и стадии результата
 * вмешательства (§11.4: не объединять в одно «Успешно»).
 */

import { describe, expect, it } from "vitest";

import type { EcpExecutionEvent, EcpIntervention, EcpOperationSummary } from "../../api/ecpTypes";
import {
  buildInstructionDraft,
  eventFamily,
  eventSummary,
  eventsOfFamilies,
  filterEvents,
  interventionStages,
  relatedMandateIds,
  selectCurrentOperation,
  suggestConstraint,
} from "./model";

function event(overrides: Partial<EcpExecutionEvent> = {}): EcpExecutionEvent {
  return {
    event_id: "ev-1",
    event_type: "operation.started",
    timestamp: "2026-12-16T10:00:00Z",
    source: { component: "execution_dispatcher" },
    correlation: {},
    actor: { type: "agent", id: "agent-1" },
    severity: "info",
    observation: { method: "adapter", confidence: "confirmed" },
    ...overrides,
  };
}

function operation(overrides: Partial<EcpOperationSummary> = {}): EcpOperationSummary {
  return {
    kind: "operation",
    operation_id: "op-1",
    status: "completed",
    actor: { type: "agent" },
    timeline: [],
    event_ids: [],
    ...overrides,
  };
}

function intervention(overrides: Partial<EcpIntervention> = {}): EcpIntervention {
  return {
    id: "iv-1",
    type: "instruction",
    scope: { type: "run", run_id: "run-1" },
    created_by: "u1",
    created_at: "2026-12-16T10:00:00Z",
    status: "delivered",
    ...overrides,
  };
}

describe("события (§4.4)", () => {
  it("семейства и неизвестные типы", () => {
    expect(eventFamily("run.started")).toBe("run");
    expect(eventFamily("file.modified")).toBe("file");
    expect(eventFamily("network.denied")).toBe("network");
    expect(eventFamily("tool.completed")).toBe("other");
  });

  it("сводка события — из payload, без данных — тип события (§2.5)", () => {
    expect(eventSummary(event({ payload: { path: "/srv/app.yaml" } }))).toBe("/srv/app.yaml");
    expect(eventSummary(event({ payload: { summary: "команда завершена" } }))).toBe("команда завершена");
    expect(eventSummary(event({ payload: {} }))).toBe("operation.started");
  });

  it("фильтры ленты", () => {
    const events = [
      event({ event_id: "a", event_type: "run.started" }),
      event({ event_id: "b", event_type: "file.modified" }),
      event({ event_id: "c", event_type: "operation.completed" }),
    ];
    expect(filterEvents(events, "all")).toHaveLength(3);
    expect(filterEvents(events, "file").map((item) => item.event_id)).toEqual(["b"]);
    expect(eventsOfFamilies(events, ["run", "operation"]).map((item) => item.event_id)).toEqual(["a", "c"]);
  });
});

describe("текущая операция (§5.3)", () => {
  it("предпочитается незавершённая, иначе — последняя; без операций — null", () => {
    expect(selectCurrentOperation(null)).toBeNull();
    expect(
      selectCurrentOperation({ run_id: "r", summary: { total: 0, by_status: {}, unfinished: 0, denied: 0 }, operations: [] }),
    ).toBeNull();
    const report = {
      run_id: "r",
      summary: { total: 2, by_status: {}, unfinished: 1, denied: 0 },
      operations: [
        operation({ operation_id: "op-old", started_at: "2026-12-16T09:00:00Z" }),
        operation({ operation_id: "op-unfinished", unfinished: true, started_at: "2026-12-16T10:00:00Z" }),
      ],
    };
    expect(selectCurrentOperation(report)?.operation_id).toBe("op-unfinished");
    expect(selectCurrentOperation({ ...report, operations: [report.operations[0]] })?.operation_id).toBe("op-old");
  });
});

describe("преобразование инструкции в политику (§11.3)", () => {
  it("запрет изменения каталога → files.write deny", () => {
    expect(suggestConstraint("Не изменяй каталог deployment")).toEqual({
      operation: "files.write",
      scope: { paths: ["deployment/**"] },
      effect: "deny",
    });
    expect(suggestConstraint("don't modify the folder /srv/app")).toEqual({
      operation: "files.write",
      scope: { paths: ["/srv/app/**"] },
      effect: "deny",
    });
  });

  it("запрет запуска → shell.exec deny", () => {
    expect(suggestConstraint("Не запускай миграции")?.operation).toBe("shell.exec");
    expect(suggestConstraint("don't run deploy.sh")?.effect).toBe("deny");
  });

  it("без однозначного преобразования — честный null, инструкция текстовая", () => {
    expect(suggestConstraint("сначала покажи план")).toBeNull();
    expect(suggestConstraint("используй отдельную тестовую базу")).toBeNull();
    expect(suggestConstraint("   ")).toBeNull();
  });

  it("черновик инструкции адресуется только Run (§10.4)", () => {
    const draft = buildInstructionDraft({
      type: "instruction",
      runId: "run-1",
      content: "Покажи план",
      constraint: { operation: "files.write", scope: { paths: ["x/**"] }, effect: "deny" },
      requestId: "req-1",
    });
    expect(draft.scope).toEqual({ type: "run", run_id: "run-1" });
    expect(draft.run_id).toBe("run-1");
    expect(draft.constraints).toEqual({ operation: "files.write", scope: { paths: ["x/**"] }, effect: "deny" });
    expect(draft.client_request_id).toBe("req-1");
  });
});

describe("результат вмешательства (§11.4)", () => {
  it("стадии не сливаются в одно «Успешно»", () => {
    const stages = interventionStages(
      intervention({
        status: "acknowledged",
        delivered_at: "2026-12-16T10:01:00Z",
        acknowledged_at: "2026-12-16T10:02:00Z",
        plan_changes: "миграции вынесены в тестовую базу",
      }),
    );
    const byKey = new Map(stages.map((stage) => [stage.key, stage.state]));
    expect(byKey.get("ecp.live.result.accepted")).toBe("done");
    expect(byKey.get("ecp.live.result.delivered")).toBe("done");
    expect(byKey.get("ecp.live.result.acknowledged")).toBe("done");
    expect(byKey.get("ecp.live.result.planChanged")).toBe("done");
    expect(byKey.get("ecp.live.result.resumed")).toBeUndefined();
  });

  it("применённое ограничение — отдельная стадия, неизвестное — «unknown»", () => {
    const stages = interventionStages(
      intervention({
        status: "applied",
        constraints: { operation: "files.write", effect: "deny" },
        delivered_at: "2026-12-16T10:01:00Z",
        acknowledged_at: "2026-12-16T10:02:00Z",
        applied_at: "2026-12-16T10:03:00Z",
      }),
    );
    const byKey = new Map(stages.map((stage) => [stage.key, stage.state]));
    expect(byKey.get("ecp.live.result.constraintApplied")).toBe("done");
    // план изменениями не подтверждён, но подтверждение получено — состояние неизвестно
    expect(byKey.get("ecp.live.result.planChanged")).toBe("unknown");
  });

  it("ошибка применения показывается отдельно", () => {
    const stages = interventionStages(
      intervention({ status: "failed", failed_reason: "workflow gone" }),
    );
    expect(stages.some((stage) => stage.key === "ecp.live.result.failed" && stage.state === "failed")).toBe(true);
    expect(stages.find((stage) => stage.key === "ecp.live.result.delivered")?.state).toBe("failed");
  });
});

describe("связанные мандаты (§10.2 H)", () => {
  it("собирают идентификаторы корреляции, операций и событий без дублей", () => {
    const ids = relatedMandateIds(
      { mandate_id: "m-1" },
      [operation({ mandate_id: "m-2" }), operation({ mandate_id: "m-1" })],
      [event({ correlation: { mandate_id: "m-3" } }), event({ correlation: {} })],
    );
    expect(ids.sort()).toEqual(["m-1", "m-2", "m-3"]);
  });
});
