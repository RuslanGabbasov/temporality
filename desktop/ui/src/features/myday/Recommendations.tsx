/**
 * Рекомендации Supervisor — карточки «проблема → рекомендация» (§14.3, §14.5).
 * Действия: «Применить» / «Позже» / «Не предлагать». Изменения, затрагивающие
 * других участников, применяются только с явного подтверждения (§4.5).
 */

import { useState } from "react";

import { Badge, Button, Card, EmptyState } from "../../design";
import type { AutonomyLevel, Clearance } from "./autonomy";
import { evaluateAutonomy } from "./autonomy";
import type { RecommendationKind, Severity, SupervisorCard } from "./personal";
import { tPlural, useLocale } from "../../i18n";
import type { MessageKey } from "../../i18n";

const KIND_LABELS: Record<RecommendationKind, MessageKey> = {
  replan_day: "myday.kind.replanDay",
  move_task: "myday.kind.moveTask",
  change_priority: "myday.kind.changePriority",
  delegate_to_agent: "myday.kind.delegateToAgent",
  ask_colleague: "myday.kind.askColleague",
  reserve_time: "myday.kind.reserveTime",
  reduce_commitments: "myday.kind.reduceCommitments",
  custom: "myday.kind.custom",
};

const SEVERITY_TONE: Record<Severity, "danger" | "warning" | "neutral" | "info"> = {
  critical: "danger",
  high: "warning",
  medium: "neutral",
  low: "info",
};

const CLEARANCE_HINTS: Record<Clearance, MessageKey> = {
  analysis_only: "myday.clearance.analysisOnly",
  requires_confirmation: "myday.clearance.requiresConfirmation",
  auto_allowed: "myday.clearance.autoAllowed",
};

export interface RecommendationsProps {
  cards: SupervisorCard[];
  autonomy: AutonomyLevel;
  onApply: (card: SupervisorCard) => void;
  onSnooze: (card: SupervisorCard) => void;
  onSuppress: (card: SupervisorCard) => void;
}

export function Recommendations({ cards, autonomy, onApply, onSnooze, onSuppress }: RecommendationsProps) {
  const { t } = useLocale();
  const [confirmingId, setConfirmingId] = useState<string | null>(null);

  if (cards.length === 0) {
    return (
      <EmptyState
        compact
        title={t("myday.noSuggestions")}
        description={t("myday.noSuggestionsDesc")}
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
                  <Badge tone="warning" title={t("common.affectsOthers")}>
                    {t("myday.needsAuthority")}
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
                      {t("common.confirm")}
                    </Button>
                    <Button size="sm" variant="ghost" onClick={() => setConfirmingId(null)}>
                      {t("common.cancel")}
                    </Button>
                  </>
                ) : (
                  <>
                    <Button
                      size="sm"
                      variant="primary"
                      disabled={analysisOnly}
                      title={t(CLEARANCE_HINTS[clearance])}
                      onClick={() => {
                        if (recommendation.requires_authority && clearance !== "auto_allowed") {
                          setConfirmingId(suggestion.id);
                        } else {
                          onApply(card);
                        }
                      }}
                    >
                      {t("myday.apply")}
                    </Button>
                    <Button size="sm" variant="ghost" onClick={() => onSnooze(card)}>
                      {t("myday.later")}
                    </Button>
                    <Button size="sm" variant="ghost" onClick={() => onSuppress(card)}>
                      {t("myday.neverSuggest")}
                    </Button>
                  </>
                )}
              </>
            }
          >
            <div className="recommendation-kind">
              <Badge tone={SEVERITY_TONE[card.severity]}>{t(`severity.${card.severity}`)}</Badge>
              <Badge tone="neutral">{t(KIND_LABELS[recommendation.kind])}</Badge>
              <span className="recommendation-problem">{problem.summary}</span>
            </div>
            {suggestion.target_ids.length > 0 && (
              <div className="recommendation-targets">
                {tPlural("myday.relatedItems", suggestion.target_ids.length)}
              </div>
            )}
          </Card>
        );
      })}
    </div>
  );
}
