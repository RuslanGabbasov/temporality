/**
 * Рекомендации Supervisor — карточки «проблема → рекомендация» (§14.3, §14.5).
 * Действия: «Применить» / «Позже» / «Не предлагать». Изменения, затрагивающие
 * других участников, применяются только с явного подтверждения (§4.5).
 */

import { useState } from "react";

import { Badge, Button, Card, EmptyState } from "../../design";
import type { AutonomyLevel, Clearance } from "./autonomy";
import { AUTONOMY_LABELS, evaluateAutonomy } from "./autonomy";
import type { RecommendationKind, Severity, SupervisorCard } from "./personal";

const KIND_LABELS: Record<RecommendationKind, string> = {
  replan_day: "Replan the day",
  move_task: "Move task",
  change_priority: "Change priority",
  delegate_to_agent: "Delegate to agent",
  ask_colleague: "Ask a colleague",
  reserve_time: "Reserve time",
  reduce_commitments: "Reduce commitments",
  custom: "Suggestion",
};

const SEVERITY_TONE: Record<Severity, "danger" | "warning" | "neutral" | "info"> = {
  critical: "danger",
  high: "warning",
  medium: "neutral",
  low: "info",
};

const CLEARANCE_HINTS: Record<Clearance, string> = {
  analysis_only: `${AUTONOMY_LABELS.advisory}: Supervisor only suggests — apply the change yourself.`,
  requires_confirmation: "Requires your confirmation before anything is changed.",
  auto_allowed: "Auto-allowed in Scoped Autonomy (within the mandate).",
};

export interface RecommendationsProps {
  cards: SupervisorCard[];
  autonomy: AutonomyLevel;
  onApply: (card: SupervisorCard) => void;
  onSnooze: (card: SupervisorCard) => void;
  onSuppress: (card: SupervisorCard) => void;
}

export function Recommendations({ cards, autonomy, onApply, onSnooze, onSuppress }: RecommendationsProps) {
  const [confirmingId, setConfirmingId] = useState<string | null>(null);

  if (cards.length === 0) {
    return (
      <EmptyState
        compact
        title="No suggestions"
        description="Supervisor will surface recommendations only when there is a real problem or opportunity."
      />
    );
  }

  return (
    <div className="recommendations">
      {cards.map((card) => {
        const { suggestion, problem, recommendation } = card;
        const clearance = evaluateAutonomy(recommendation.kind, autonomy, recommendation.requires_authority);
        const analysisOnly = clearance === "analysis_only";
        const confirming = confirmingId === suggestion.id;
        return (
          <Card
            key={suggestion.id}
            title={recommendation.summary}
            subtitle={recommendation.rationale}
            actions={
              <>
                {recommendation.requires_authority && (
                  <Badge tone="warning" title="Изменение затрагивает других участников">
                    Needs authority
                  </Badge>
                )}
                {confirming ? (
                  <>
                    <Button
                      size="sm"
                      variant="primary"
                      onClick={() => {
                        setConfirmingId(null);
                        onApply(card);
                      }}
                    >
                      Confirm
                    </Button>
                    <Button size="sm" variant="ghost" onClick={() => setConfirmingId(null)}>
                      Cancel
                    </Button>
                  </>
                ) : (
                  <>
                    <Button
                      size="sm"
                      variant="primary"
                      disabled={analysisOnly}
                      title={CLEARANCE_HINTS[clearance]}
                      onClick={() => {
                        if (recommendation.requires_authority && clearance !== "auto_allowed") {
                          setConfirmingId(suggestion.id);
                        } else {
                          onApply(card);
                        }
                      }}
                    >
                      Apply
                    </Button>
                    <Button size="sm" variant="ghost" onClick={() => onSnooze(card)}>
                      Later
                    </Button>
                    <Button size="sm" variant="ghost" onClick={() => onSuppress(card)}>
                      Never suggest
                    </Button>
                  </>
                )}
              </>
            }
          >
            <div className="recommendation-kind">
              <Badge tone={SEVERITY_TONE[card.severity]}>{card.severity}</Badge>
              <Badge tone="neutral">{KIND_LABELS[recommendation.kind]}</Badge>
              <span className="recommendation-problem">{problem.summary}</span>
            </div>
            {suggestion.target_ids.length > 0 && (
              <div className="recommendation-targets">
                {suggestion.target_ids.length} related item{suggestion.target_ids.length === 1 ? "" : "s"}
              </div>
            )}
          </Card>
        );
      })}
    </div>
  );
}
