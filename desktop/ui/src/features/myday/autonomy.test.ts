import { beforeAll, describe, expect, it } from "vitest";

import { setLocale, t } from "../../i18n";
import type { AutonomyLevel, SupervisorAction } from "./autonomy";
import {
  AUTONOMY_HINTS,
  AUTONOMY_LEVELS,
  actionRisk,
  evaluateAutonomy,
  isAutoAllowed,
  isForbiddenAuto,
} from "./autonomy";

const LEVELS: AutonomyLevel[] = [...AUTONOMY_LEVELS];

const ALL_ACTIONS: SupervisorAction[] = [
  "replan_day",
  "move_task",
  "change_priority",
  "delegate_to_agent",
  "ask_colleague",
  "reserve_time",
  "reduce_commitments",
  "custom",
  "cancel_meeting",
  "change_others_commitment",
  "legal_decision",
];

describe("уровни автономии Supervisor (§14.4)", () => {
  beforeAll(() => setLocale("ru"));
  it("Advisory — только анализ для любых действий", () => {
    for (const action of ALL_ACTIONS) {
      expect(evaluateAutonomy(action, "advisory")).toBe("analysis_only");
    }
  });

  it("Assisted — низкорисковые действия только после подтверждения", () => {
    expect(evaluateAutonomy("reserve_time", "assisted")).toBe("requires_confirmation");
    expect(evaluateAutonomy("ask_colleague", "assisted")).toBe("requires_confirmation");
  });

  it("Scoped — авто-действия только для низкорисковых", () => {
    expect(evaluateAutonomy("reserve_time", "scoped")).toBe("auto_allowed");
    expect(evaluateAutonomy("change_priority", "scoped")).toBe("auto_allowed");
    expect(evaluateAutonomy("ask_colleague", "scoped")).toBe("requires_confirmation");
    expect(evaluateAutonomy("move_task", "scoped", true)).toBe("requires_confirmation");
    expect(evaluateAutonomy("move_task", "scoped", false)).toBe("auto_allowed");
    expect(evaluateAutonomy("custom", "scoped", true)).toBe("requires_confirmation");
  });

  it("инвариант: авто-отмена встреч и чужих обязательств запрещена на любом уровне", () => {
    const forbidden: SupervisorAction[] = ["cancel_meeting", "change_others_commitment", "legal_decision"];
    for (const action of forbidden) {
      expect(isForbiddenAuto(action)).toBe(true);
      expect(actionRisk(action)).toBe("never_auto");
      for (const level of LEVELS) {
        expect(isAutoAllowed(action, level, false)).toBe(false);
        expect(isAutoAllowed(action, level, true)).toBe(false);
        expect(evaluateAutonomy(action, level, true)).not.toBe("auto_allowed");
      }
    }
  });

  it("действия, затрагивающие других, требуют подтверждения", () => {
    expect(actionRisk("ask_colleague")).toBe("affects_others");
    expect(actionRisk("reserve_time", true)).toBe("affects_others");
    expect(actionRisk("reserve_time", false)).toBe("low");
  });

  it("уровни имеют ограничения в подсказках", () => {
    for (const level of LEVELS) {
      expect(t(AUTONOMY_HINTS[level]).length).toBeGreaterThan(10);
    }
    expect(t(AUTONOMY_HINTS.scoped)).toContain("мандате");
    expect(t(AUTONOMY_HINTS.scoped)).toContain("автоматически");
  });
});
