/**
 * Уровни автономии Supervisor (§14.4) на клиенте.
 *
 * - Advisory — только анализ и предложения;
 * - Assisted — низкорисковые действия после подтверждения пользователя;
 * - Scoped Autonomy — авто-операции строго в мандате (мандат проверяется в Core;
 *   без подтверждения мандата UI никогда не считает действие авто-допустимым).
 *
 * ИНВАРИАНТ: отмена встреч, изменение чужих обязательств и юридически значимые
 * решения никогда не выполняются автоматически — ни на одном уровне.
 */

import type { RecommendationKind } from "./personal";

export type AutonomyLevel = "advisory" | "assisted" | "scoped";

export const AUTONOMY_LEVELS: readonly AutonomyLevel[] = ["advisory", "assisted", "scoped"];

export const AUTONOMY_LABELS: Record<AutonomyLevel, string> = {
  advisory: "Advisory",
  assisted: "Assisted",
  scoped: "Scoped Autonomy",
};

export const AUTONOMY_HINTS: Record<AutonomyLevel, string> = {
  advisory: "Supervisor только анализирует и предлагает — действия выполняете вы.",
  assisted: "Низкорисковые действия выполняются после вашего подтверждения.",
  scoped: "Авто-действия строго в мандате; встречи и чужие обязательства не изменяются автоматически.",
};

export type SupervisorAction =
  | RecommendationKind
  | "cancel_meeting"
  | "change_others_commitment"
  | "legal_decision";

export type ActionRisk = "low" | "affects_others" | "never_auto";

export type Clearance = "analysis_only" | "requires_confirmation" | "auto_allowed";

const NEVER_AUTO: readonly SupervisorAction[] = ["cancel_meeting", "change_others_commitment", "legal_decision"];

/** Инвариант §14.4: эти действия запрещено выполнять автоматически. */
export function isForbiddenAuto(action: SupervisorAction): boolean {
  return NEVER_AUTO.includes(action);
}

export function actionRisk(action: SupervisorAction, requiresAuthority = false): ActionRisk {
  if (isForbiddenAuto(action)) return "never_auto";
  if (action === "ask_colleague" || action === "custom" || requiresAuthority) return "affects_others";
  return "low";
}

/**
 * Допуск действия по уровню автономии. Проверка мандата выполняется в Core
 * (`supervision::personal::mandate_permits`): UI не считает Scoped-действия
 * авто-допустимыми без явного подтверждения пользователя.
 */
export function evaluateAutonomy(
  action: SupervisorAction,
  level: AutonomyLevel,
  requiresAuthority = false,
): Clearance {
  if (isForbiddenAuto(action)) {
    return level === "advisory" ? "analysis_only" : "requires_confirmation";
  }
  switch (level) {
    case "advisory":
      return "analysis_only";
    case "assisted":
      return "requires_confirmation";
    case "scoped":
      return actionRisk(action, requiresAuthority) === "low" ? "auto_allowed" : "requires_confirmation";
  }
}

/** Действие может быть выполнено без участия пользователя. */
export function isAutoAllowed(
  action: SupervisorAction,
  level: AutonomyLevel,
  requiresAuthority = false,
): boolean {
  return evaluateAutonomy(action, level, requiresAuthority) === "auto_allowed";
}
