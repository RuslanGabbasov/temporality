/**
 * Тесты модели аналитики (docs/execution-control-plane.md §5.2/§14.2): сводка
 * операций по состояниям §14.2 и словари стадий/находок. Неизвестные значения
 * не додумываются: маппинг возвращает `null`, UI показывает сырое значение.
 */

import { describe, expect, it } from "vitest";

import type { EcpFinding, EcpOperationSummary } from "../../api/ecpTypes";
import {
  confidenceKey,
  declaredStatusKey,
  findingKindKey,
  findingTone,
  opStatusKey,
  opStatusTone,
  operationsByStatus,
} from "./model";

function operation(overrides: Partial<EcpOperationSummary> = {}): EcpOperationSummary {
  return {
    kind: "operation",
    operation_id: "op-1",
    status: "running",
    actor: { type: "agent", id: "agent-1" },
    timeline: [],
    event_ids: [],
    ...overrides,
  };
}

describe("сводка операций по состояниям §14.2", () => {
  it("считает по операциям и по серверной сводке, порядок — словарь §14.2", () => {
    const rows = operationsByStatus(
      [
        operation({ status: "running" }),
        operation({ status: "running" }),
        operation({ status: "failed" }),
        operation({ status: "mystery" }),
      ],
      { completed: 2 },
    );
    expect(rows).toEqual([
      { status: "running", count: 2 },
      { status: "completed", count: 2 },
      { status: "failed", count: 1 },
      // Неизвестный статус не выбрасывается — честно в конце.
      { status: "mystery", count: 1 },
    ]);
  });

  it("без операций — пустая сводка без имитации", () => {
    expect(operationsByStatus([])).toEqual([]);
  });
});

describe("словари статусов и находок", () => {
  it("состояния Operation §14.2 и статусы плана сопоставлены", () => {
    expect(opStatusKey("requested")).toBe("ecp.analytics.opStatus.requested");
    expect(opStatusKey("timed_out")).toBe("ecp.analytics.opStatus.timed_out");
    expect(opStatusKey("something_new")).toBeNull();
    expect(declaredStatusKey("rework")).toBe("ecp.analytics.declaredStatus.rework");
    expect(declaredStatusKey("???")).toBeNull();
  });

  it("категории находок §5.2 и достоверность §12.4 сопоставлены", () => {
    expect(findingKindKey("plan_not_recorded")).toBe("ecp.analytics.deviationKind.plan_not_recorded");
    expect(findingKindKey("unexpected_action")).toBe("ecp.analytics.deviationKind.unexpected_action");
    expect(findingKindKey("tunnel_operation")).toBe("ecp.analytics.riskKind.tunnel_operation");
    expect(findingKindKey("brand_new_kind")).toBeNull();
    expect(confidenceKey("inferred")).toBe("ecp.analytics.confidence.inferred");
    expect(confidenceKey("maybe")).toBeNull();
  });

  it("тоны: статусы операций и категории рисков различаются", () => {
    expect(opStatusTone("completed")).toBe("success");
    expect(opStatusTone("failed")).toBe("danger");
    expect(opStatusTone("timed_out")).toBe("warning");
    expect(opStatusTone("unknown")).toBe("neutral");

    const risk = (kind: string): EcpFinding => ({
      kind,
      basis: "analyzer_finding",
      confidence: "reported",
      evidence_refs: [],
      description: "",
      suggested_action: "",
    });
    expect(findingTone(risk("denied_operation"))).toBe("danger");
    expect(findingTone(risk("unexpected_action"))).toBe("warning");
    expect(findingTone(risk("network_operation"))).toBe("neutral");
  });
});
