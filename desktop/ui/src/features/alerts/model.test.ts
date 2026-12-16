/**
 * Тесты модели Alerts (docs/execution-control-plane.md §12): фильтрация §12.1,
 * группировка/сортировка и маппинг оснований §12.4 на бейджи. Ключевой
 * принцип §12.4: оценки (model_assessment/analyzer_finding/unknown) никогда не
 * показываются как подтверждённые нарушения.
 */

import { describe, expect, it } from "vitest";

import type { EcpAlert } from "../../api/ecpTypes";
import {
  alertAgeMs,
  alertBasis,
  alertSeverity,
  basisKey,
  basisTone,
  filterAlerts,
  groupAlerts,
  isClosedAlert,
  isConfirmedBasis,
  isDestructiveReaction,
  occurrenceCount,
  severityTone,
  sortAlerts,
} from "./model";

function alert(overrides: Partial<EcpAlert> = {}): EcpAlert {
  return {
    id: "alert-1",
    rule_id: "rule-net-1",
    source: "analyzer",
    severity: "attention",
    title: "Новое сетевое направление",
    run_id: "run-1",
    target_id: "ws-n1",
    basis: "model_assessment",
    confirmed: false,
    status: "open",
    occurrences: 1,
    first_seen_at: "2026-12-16T10:00:00Z",
    last_seen_at: "2026-12-16T10:05:00Z",
    ...overrides,
  };
}

describe("бейджи §12.2/§12.4", () => {
  it("уровни важности и основания маппятся в ярлыки и тона", () => {
    expect(alertSeverity(alert({ severity: "critical" }))).toBe("critical");
    expect(severityTone("critical")).toBe("danger");
    expect(severityTone("attention")).toBe("warning");
    expect(severityTone("informational")).toBe("info");

    expect(basisKey("confirmed")).toBe("ecp.alerts.basis.confirmed");
    expect(basisKey("policy_violation")).toBe("ecp.alerts.basis.policy_violation");
    expect(basisKey("analyzer_finding")).toBe("ecp.alerts.basis.analyzer_finding");
    expect(basisKey("model_assessment")).toBe("ecp.alerts.basis.model_assessment");
    expect(basisKey("unknown")).toBe("ecp.alerts.basis.unknown");
    // Неизвестные значения не додумываются — «Недостаточно данных».
    expect(basisKey("something_new")).toBe("ecp.alerts.basis.unknown");
    expect(alertBasis(alert({ basis: "something_new" }))).toBe("unknown");
  });

  it("model_assessment/analyzer_finding/unknown — НЕ подтверждённые нарушения", () => {
    expect(isConfirmedBasis(alert({ basis: "model_assessment", confirmed: false }))).toBe(false);
    expect(isConfirmedBasis(alert({ basis: "analyzer_finding", confirmed: false }))).toBe(false);
    expect(isConfirmedBasis(alert({ basis: "unknown", confirmed: false }))).toBe(false);
    // Оценки не получают «тревожных» тонов подтверждённого нарушения.
    expect(basisTone("model_assessment")).toBe("neutral");
    expect(basisTone("analyzer_finding")).toBe("info");
    expect(basisTone("confirmed")).toBe("success");
    expect(basisTone("policy_violation")).toBe("danger");
  });

  it("подтверждённые основания распознаются", () => {
    expect(isConfirmedBasis(alert({ basis: "confirmed", confirmed: true }))).toBe(true);
    expect(isConfirmedBasis(alert({ basis: "policy_violation", confirmed: true }))).toBe(true);
  });
});

describe("фильтрация §12.1", () => {
  const rows = [
    alert({ id: "a1", severity: "critical", status: "open" }),
    alert({ id: "a2", severity: "attention", status: "acknowledged" }),
    alert({ id: "a3", severity: "informational", status: "resolved" }),
  ];

  it("фильтр по важности и статусу; «all» — без ограничения", () => {
    expect(filterAlerts(rows, { severity: "critical", status: "all" }).map((a) => a.id)).toEqual(["a1"]);
    expect(filterAlerts(rows, { severity: "all", status: "acknowledged" }).map((a) => a.id)).toEqual(["a2"]);
    expect(filterAlerts(rows, { severity: "attention", status: "open" })).toEqual([]);
    expect(filterAlerts(rows, { severity: "all", status: "all" })).toHaveLength(3);
  });

  it("сортировка: открытые выше закрытых, критичные выше", () => {
    const sorted = sortAlerts([
      alert({ id: "closed", severity: "critical", status: "resolved" }),
      alert({ id: "info", severity: "informational", status: "open" }),
      alert({ id: "critical", severity: "critical", status: "open" }),
    ]);
    expect(sorted.map((a) => a.id)).toEqual(["critical", "info", "closed"]);
    expect(isClosedAlert(alert({ status: "resolved" }))).toBe(true);
    expect(isClosedAlert(alert({ status: "expired" }))).toBe(true);
    expect(isClosedAlert(alert({ status: "open" }))).toBe(false);
  });
});

describe("группировка", () => {
  const rows = [
    alert({ id: "a1", severity: "critical", run_id: "run-1", status: "open" }),
    alert({ id: "a2", severity: "critical", run_id: "run-1", status: "open" }),
    alert({ id: "a3", severity: "attention", run_id: "", status: "open" }),
  ];

  it("группировка по Run собирает пустые привязки в «без привязки»", () => {
    const groups = groupAlerts(rows, "run");
    expect(groups.map((group) => group.key)).toEqual(["run-1", ""]);
    expect(groups[0].alerts.map((a) => a.id)).toEqual(["a1", "a2"]);
    expect(groups[1].alerts.map((a) => a.id)).toEqual(["a3"]);
  });

  it("группировка по важности сохраняет сортировку срочности", () => {
    const groups = groupAlerts(rows, "severity");
    expect(groups.map((group) => group.key)).toEqual(["critical", "attention"]);
  });
});

describe("повторы и возраст (дедуп §12.5)", () => {
  it("occurrences >= 1; возраст — от первого появления", () => {
    expect(occurrenceCount(alert({ occurrences: 4 }))).toBe(4);
    expect(occurrenceCount(alert({ occurrences: undefined }))).toBe(1);
    const age = alertAgeMs(alert(), Date.parse("2026-12-16T10:07:00Z"));
    expect(age).toBe(7 * 60 * 1000);
    expect(alertAgeMs(alert({ first_seen_at: "" }), Date.now())).toBeNull();
  });
});

describe("реакции §12.6", () => {
  it("деструктивные реакции требуют подтверждения (§16.3)", () => {
    expect(isDestructiveReaction("block_operation")).toBe(true);
    expect(isDestructiveReaction("suspend_mandate")).toBe(true);
    expect(isDestructiveReaction("require_confirmation")).toBe(true);
    expect(isDestructiveReaction("notify")).toBe(false);
    expect(isDestructiveReaction("request_explanation")).toBe(false);
    expect(isDestructiveReaction("pause_run")).toBe(false);
  });
});
