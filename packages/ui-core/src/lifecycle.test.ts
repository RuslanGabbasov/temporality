/**
 * Единый словарь жизненного цикла (§4.2 R-02 «Единый набор статусов»,
 * §6.1): значения согласованы с серверными состояниями workspace.Run.Status,
 * ToolRequestStatus и human_request; лейблы RU/EN обязательны для каждого
 * статуса словаря.
 */

import { describe, expect, it } from "vitest";

import {
  HITL_DECISIONS,
  HITL_DECISION_LABELS,
  HITL_OPEN_STATUSES,
  HITL_QUESTION_STATE_LABELS,
  HITL_STATE_LABELS,
  RUN_ACTIVE_STATUSES,
  RUN_STATUS_LABELS,
  RUN_TERMINAL_STATUSES,
  TOOL_OPERATION_LABELS,
  TOOL_OPERATION_TERMINAL_STATUSES,
  hitlAcceptsDecision,
  hitlDecisionLabel,
  hitlProtocolState,
  hitlQuestionStateLabel,
  hitlStateLabel,
  isRunActive,
  isRunTerminal,
  isToolOperationTerminal,
  normalizeRunStatus,
  runStatusLabel,
  runStatusTone,
  toolOperationStatusLabel,
} from "./lifecycle";

describe("Run-словарь", () => {
  it("все статусы сервера (workspace.Run.Status) имеют лейблы RU/EN", () => {
    for (const status of [
      "started",
      "running",
      "completed",
      "succeeded",
      "failed",
      "cancelled",
      "turn_limit",
      "time_limit",
      "token_limit",
      "budget_limit",
    ]) {
      expect(RUN_STATUS_LABELS[status], status).toBeDefined();
      expect(RUN_STATUS_LABELS[status].ru.length, status).toBeGreaterThan(0);
      expect(RUN_STATUS_LABELS[status].en.length, status).toBeGreaterThan(0);
    }
  });

  it("активные и терминальные множества разделяют жизненный цикл", () => {
    expect(isRunActive("started")).toBe(true);
    expect(isRunActive("running")).toBe(true);
    expect(isRunActive("completed")).toBe(false);
    expect(isRunTerminal("turn_limit")).toBe(true);
    expect(isRunTerminal("running")).toBe(false);
    for (const status of RUN_ACTIVE_STATUSES) expect(RUN_TERMINAL_STATUSES.has(status)).toBe(false);
  });

  it("normalizeRunStatus сводит canceled (Temporal) к cancelled", () => {
    expect(normalizeRunStatus("canceled")).toBe("cancelled");
    expect(normalizeRunStatus("cancelled")).toBe("cancelled");
    expect(normalizeRunStatus(undefined)).toBe("");
    expect(normalizeRunStatus(42)).toBe("");
  });

  it("лейблы переживают нормализацию и неизвестные значения", () => {
    expect(runStatusLabel("canceled", "ru")).toBe(RUN_STATUS_LABELS.cancelled.ru);
    expect(runStatusLabel("canceled", "en")).toBe(RUN_STATUS_LABELS.cancelled.en);
    expect(runStatusLabel("turn_limit", "ru")).toBe("Лимит ходов");
    expect(runStatusLabel("weird", "en")).toBe("weird");
    expect(runStatusTone("failed")).toBe("danger");
    expect(runStatusTone("unknown")).toBe("neutral");
  });
});

describe("Tool Operation-словарь", () => {
  it("все статусы ToolRequestStatus имеют лейблы RU/EN", () => {
    for (const status of ["authorized", "awaiting_human", "running", "completed", "failed", "denied", "cancelled"]) {
      expect(TOOL_OPERATION_LABELS[status], status).toBeDefined();
      expect(TOOL_OPERATION_LABELS[status].ru.length, status).toBeGreaterThan(0);
      expect(TOOL_OPERATION_LABELS[status].en.length, status).toBeGreaterThan(0);
    }
  });

  it("терминальные статусы совпадают с desktopTerminalStatusesSQL", () => {
    for (const status of ["completed", "failed", "denied", "cancelled"]) {
      expect(isToolOperationTerminal(status)).toBe(true);
    }
    expect(isToolOperationTerminal("running")).toBe(false);
    expect(isToolOperationTerminal("awaiting_human")).toBe(false);
    expect(TOOL_OPERATION_TERMINAL_STATUSES.has("authorized")).toBe(false);
    expect(toolOperationStatusLabel("awaiting_human", "ru")).toBe("Ждёт человека");
    expect(toolOperationStatusLabel("denied", "en")).toBe("Denied");
  });
});

describe("HITL-словарь", () => {
  it("статусы human_request отображаются в состояния протокола (desktopHitlState)", () => {
    expect(hitlProtocolState("pending")).toBe("pending");
    expect(hitlProtocolState("delivered")).toBe("pending");
    expect(hitlProtocolState("answered")).toBe("decided");
    expect(hitlProtocolState("expired")).toBe("expired");
    expect(hitlProtocolState("cancelled")).toBe("cancelled");
    // «Отклонён системой» показывается как cancelled — решению не подлежит.
    expect(hitlProtocolState("rejected")).toBe("cancelled");
    expect(hitlProtocolState("junk")).toBe("pending");
  });

  it("решения принимают только открытые статусы (desktopHitlOpenStatuses)", () => {
    expect(hitlAcceptsDecision("pending")).toBe(true);
    expect(hitlAcceptsDecision("delivered")).toBe(true);
    expect(hitlAcceptsDecision("answered")).toBe(false);
    expect(hitlAcceptsDecision("expired")).toBe(false);
    expect(HITL_OPEN_STATUSES.has("cancelled")).toBe(false);
  });

  it("все состояния и решения имеют лейблы RU/EN", () => {
    for (const state of ["pending", "decided", "expired", "cancelled"]) {
      expect(HITL_STATE_LABELS[state].ru.length, state).toBeGreaterThan(0);
      expect(HITL_STATE_LABELS[state].en.length, state).toBeGreaterThan(0);
    }
    for (const state of ["pending", "answered", "cancelled", "timed_out", "rejected"]) {
      expect(HITL_QUESTION_STATE_LABELS[state].ru.length, state).toBeGreaterThan(0);
      expect(HITL_QUESTION_STATE_LABELS[state].en.length, state).toBeGreaterThan(0);
    }
    for (const decision of HITL_DECISIONS) {
      expect(HITL_DECISION_LABELS[decision], decision).toBeDefined();
      expect(HITL_DECISION_LABELS[decision].ru.length, decision).toBeGreaterThan(0);
      expect(HITL_DECISION_LABELS[decision].en.length, decision).toBeGreaterThan(0);
    }
  });

  it("лейблы выбирают язык и не изобретают статусов", () => {
    expect(hitlStateLabel("decided", "ru")).toBe("Решено");
    expect(hitlStateLabel("decided", "en")).toBe("Decided");
    expect(hitlQuestionStateLabel("timed_out", "ru")).toBe("Срок истёк");
    expect(hitlDecisionLabel("defer", "ru")).toBe("Отложить");
    expect(hitlDecisionLabel("unknown-decision", "en")).toBe("unknown-decision");
  });
});
