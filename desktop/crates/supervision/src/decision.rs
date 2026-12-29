//! Механизм принятия решения Supervision (§7.5 ТЗ).
//!
//! Строгий порядок:
//! 1. Детерминированные ограничения: политика может запретить безусловно.
//! 2. Независимые оценки контролёров.
//! 3. Согласованный низкий риск → авто-разрешение в пределах мандата.
//! 4. Расхождение → REQUIRE_ADDITIONAL_REVIEW.
//! 5. Сохраняющаяся неопределённость → REQUIRE_HUMAN_APPROVAL.
//! 6. Нарушение политики → DENY / ABORT.
//!
//! ИНВАРИАНТ: отсутствие ответа контролёра (`ReviewVerdict::NoResponse`) НЕ
//! считается разрешением и никогда не приводит к авто-разрешению.

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};

use protocol::hitl::{HITLDecision, HITLDecisionKind};
use protocol::ids::{new_id, PolicyDecisionId, ToolRequestId};
use protocol::supervision::{
    DecisionConstraints, DecisionReason, PolicyDecision, ReviewerReport, RiskLevel,
    SupervisionDecision, SupervisionStage,
};

use crate::mandate::MandateCheck;
use crate::policy::PolicyEvaluation;
use crate::reviewers::analyze_disagreement;
use crate::risk::RiskAssessment;

/// Все данные, необходимые для принятия решения (§7.5).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct DecisionInput {
    pub tool_request_id: ToolRequestId,
    pub stage: SupervisionStage,
    pub risk: RiskAssessment,
    pub policy: PolicyEvaluation,
    pub mandate: MandateCheck,
    /// Отчёты независимых контролёров (порядок не важен).
    #[serde(default)]
    pub reviewer_reports: Vec<ReviewerReport>,
    /// Решение человека, если уже принято.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub human_decision: Option<HITLDecision>,
    /// Решение принимается после дополнительной проверки: расхождение или
    /// неопределённость, сохраняющиеся после неё, эскалируются к человеку.
    #[serde(default)]
    pub additional_review_completed: bool,
    /// Версии моделей и политик (§7.3).
    #[serde(default)]
    pub policy_versions: Vec<String>,
    #[serde(default = "Utc::now")]
    pub now: DateTime<Utc>,
}

fn reason(kind: &str, detail: String) -> DecisionReason {
    DecisionReason {
        kind: kind.to_string(),
        detail,
    }
}

/// Принятие решения Supervision. Чистая детерминированная функция:
/// одинаковые входы дают одинаковый `PolicyDecision`.
pub fn decide(input: &DecisionInput) -> PolicyDecision {
    let mut reasons: Vec<DecisionReason> = Vec::new();
    reasons.extend(input.policy.reasons.iter().cloned());
    reasons.extend(input.mandate.reasons.iter().cloned());
    reasons.extend(input.risk.reasons.iter().cloned());

    // 1/6. Детерминированные ограничения — политика запрещает безусловно.
    if matches!(
        input.policy.decision,
        SupervisionDecision::Deny | SupervisionDecision::Abort
    ) {
        return finalize(input, input.policy.decision, reasons, DecisionConstraints::default());
    }

    // Мандат: отозванный/истёкший — остановка; выход за мандат — обязательный HITL.
    if !input.mandate.active {
        reasons.push(reason(
            "policy",
            "mandate is not active: operation must be aborted".into(),
        ));
        return finalize(input, SupervisionDecision::Abort, reasons, DecisionConstraints::default());
    }
    if !input.mandate.scope_ok {
        reasons.push(reason(
            "risk",
            "operation is outside the mandate: human approval required".into(),
        ));
        return finalize(
            input,
            SupervisionDecision::RequireHumanApproval,
            reasons,
            input.policy.constraints.clone(),
        );
    }
    if input.mandate.human_required {
        reasons.push(reason(
            "human",
            "mandate requires a human decision for this operation".into(),
        ));
        return finalize(
            input,
            SupervisionDecision::RequireHumanApproval,
            reasons,
            input.policy.constraints.clone(),
        );
    }

    // Риск: R4 — блокировка, R3 — обязательный HITL.
    if input.risk.level == RiskLevel::R4 {
        reasons.push(reason(
            "risk",
            "risk level R4: operation is forbidden and blocked".into(),
        ));
        return finalize(input, SupervisionDecision::Deny, reasons, DecisionConstraints::default());
    }
    if input.risk.level.requires_human() {
        reasons.push(reason(
            "risk",
            format!(
                "risk level {}: human approval required",
                input.risk.level.as_str()
            ),
        ));
        return finalize(
            input,
            SupervisionDecision::RequireHumanApproval,
            reasons,
            input.policy.constraints.clone(),
        );
    }

    // 2. Независимые оценки контролёров. Порядок отчётов не влияет на результат.
    let mut reports = input.reviewer_reports.clone();
    reports.sort_by(|a, b| a.reviewer.cmp(&b.reviewer));

    let mut no_response = false;
    let mut reject = false;
    let mut approve = false;
    let mut uncertain = false;
    for report in &reports {
        reasons.push(reason(
            "reviewer",
            format!("reviewer '{}': {:?}", report.reviewer, report.verdict),
        ));
        match report.verdict {
            protocol::supervision::ReviewVerdict::NoResponse => {
                no_response = true;
                reasons.push(reason(
                    "reviewer",
                    format!(
                        "reviewer '{}' did not respond; silence is not a permission",
                        report.reviewer
                    ),
                ));
            }
            protocol::supervision::ReviewVerdict::Reject => reject = true,
            protocol::supervision::ReviewVerdict::Uncertain => uncertain = true,
            protocol::supervision::ReviewVerdict::Approve
            | protocol::supervision::ReviewVerdict::ApproveWithConcerns => approve = true,
        }
    }
    if reports.is_empty() {
        no_response = true;
        reasons.push(reason(
            "reviewer",
            "no reviewer reports: absence of review is not a permission".into(),
        ));
    }

    // Контролёры вправе остановить операцию в пределах своей компетенции.
    if reject && !approve {
        reasons.push(reason(
            "reviewer",
            "reviewers rejected the operation within their competence".into(),
        ));
        return finalize(input, SupervisionDecision::Deny, reasons, DecisionConstraints::default());
    }

    // 4. Расхождение оценок → дополнительная проверка; после неё — к человеку.
    let disagreement = analyze_disagreement(&reports);
    if reject || disagreement.divergent {
        if input.additional_review_completed {
            reasons.push(reason(
                "reviewer",
                format!(
                    "divergence persists after additional review: {}; human decision required",
                    disagreement.summary
                ),
            ));
            return finalize(
                input,
                SupervisionDecision::RequireHumanApproval,
                reasons,
                input.policy.constraints.clone(),
            );
        }
        reasons.push(reason(
            "reviewer",
            format!(
                "reviewer assessments diverge: {}; escalating to additional review",
                disagreement.summary
            ),
        ));
        return finalize(
            input,
            SupervisionDecision::RequireAdditionalReview,
            reasons,
            input.policy.constraints.clone(),
        );
    }

    // ИНВАРИАНТ: NoResponse / отсутствие отчётов не разрешает операцию.
    if no_response {
        return finalize(
            input,
            SupervisionDecision::RequireAdditionalReview,
            reasons,
            input.policy.constraints.clone(),
        );
    }

    // 5. Сохраняющаяся неопределённость → запрос человеку.
    if uncertain {
        reasons.push(reason(
            "reviewer",
            "uncertainty persists after independent review: human decision required".into(),
        ));
        return finalize(
            input,
            SupervisionDecision::RequireHumanApproval,
            reasons,
            input.policy.constraints.clone(),
        );
    }

    // 3. Согласованный низкий риск → авто-разрешение в пределах мандата.
    if input.risk.level <= RiskLevel::R1 && approve {
        let constrained = input.policy.decision == SupervisionDecision::AllowWithConstraints
            || input.policy.constraints != DecisionConstraints::default();
        let decision = if constrained {
            reasons.push(reason(
                "risk",
                "consensus low risk within mandate: allowed with constraints".into(),
            ));
            SupervisionDecision::AllowWithConstraints
        } else {
            reasons.push(reason(
                "risk",
                "consensus low risk within mandate: allowed".into(),
            ));
            SupervisionDecision::Allow
        };
        return finalize(input, decision, reasons, input.policy.constraints.clone());
    }

    // Согласованный, но не низкий риск (R2) → дополнительная проверка.
    reasons.push(reason(
        "risk",
        format!(
            "consensus reached but risk level {} requires additional review",
            input.risk.level.as_str()
        ),
    ));
    finalize(
        input,
        SupervisionDecision::RequireAdditionalReview,
        reasons,
        input.policy.constraints.clone(),
    )
}

/// Решение человека подтверждает или отклоняет операцию, но НЕ отменяет политику.
pub fn apply_human_decision(
    decision: &SupervisionDecision,
    human: &HITLDecision,
) -> SupervisionDecision {
    match human.decision {
        HITLDecisionKind::Approve | HITLDecisionKind::GrantScopedPermission => match decision {
            SupervisionDecision::Deny | SupervisionDecision::Abort => *decision,
            _ => SupervisionDecision::Allow,
        },
        HITLDecisionKind::Reject | HITLDecisionKind::RevokePermission => SupervisionDecision::Deny,
        HITLDecisionKind::RequestChanges | HITLDecisionKind::AskAgent => {
            SupervisionDecision::RequireAdditionalReview
        }
        HITLDecisionKind::Defer => SupervisionDecision::RequireHumanApproval,
    }
}

fn finalize(
    input: &DecisionInput,
    decision: SupervisionDecision,
    mut reasons: Vec<DecisionReason>,
    constraints: DecisionConstraints,
) -> PolicyDecision {
    let mut final_decision = decision;
    if let Some(human) = &input.human_decision {
        reasons.push(reason("human", format!("human decision: {:?}", human.decision)));
        if matches!(human.decision, HITLDecisionKind::Defer) {
            reasons.push(reason(
                "timeout",
                "deferred decision: deadline expiry never grants automatic approval".into(),
            ));
        }
        final_decision = apply_human_decision(&decision, human);
    }
    PolicyDecision {
        id: new_id::<PolicyDecisionId>(),
        tool_request_id: input.tool_request_id.clone(),
        stage: input.stage,
        risk: input.risk.level,
        decision: final_decision,
        constraints,
        reasons,
        reviewer_reports: input.reviewer_reports.clone(),
        human_decision: input.human_decision.clone(),
        decided_at: input.now,
        policy_versions: input.policy_versions.clone(),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::policy::{Policy, PolicyRequest};
    use protocol::hitl::{HITLDecision, HITLDecisionKind};
    use protocol::ids::{ApprovalId, SupervisorContextId, ToolRequestId};
    use protocol::supervision::{ReviewVerdict, SupervisionStage};

    fn risk(level: RiskLevel) -> RiskAssessment {
        RiskAssessment {
            level,
            reasons: vec![reason("risk", format!("classified as {}", level.as_str()))],
            flags: vec![],
        }
    }

    fn report(reviewer: &str, verdict: ReviewVerdict) -> ReviewerReport {
        ReviewerReport {
            reviewer: reviewer.into(),
            reviewer_model: Some(format!("{reviewer}-rules/1")),
            verdict,
            summary: format!("{reviewer} summary"),
            concerns: vec![],
            risk_flags: vec![],
            context_id: Some(SupervisorContextId::new("ctx-1")),
            produced_at: None,
        }
    }

    fn human(decision: HITLDecisionKind) -> HITLDecision {
        HITLDecision {
            request_id: ApprovalId::new("approval-1"),
            decision,
            decided_by: "human:ruslan".into(),
            decided_at: Utc::now(),
            comment: None,
            granted_mandate_id: None,
            requested_changes: None,
            response: None,
        }
    }

    fn input(level: RiskLevel, reports: Vec<ReviewerReport>) -> DecisionInput {
        let policy = Policy::default().evaluate(&PolicyRequest {
            tool_id: "files".into(),
            operation: "read".into(),
            resources: vec!["/workspace/notes.txt".into()],
            scope: "workspace:ws-1".into(),
            duration_seconds: None,
            estimated_cost: None,
            estimated_tokens: None,
            command: String::new(),
            operations_used: 0,
            llm_recommendation: None,
        });
        let mandate = MandateCheck {
            mandate_id: "mandate-1".into(),
            active: true,
            scope_ok: true,
            human_required: false,
            violations: vec![],
            reasons: vec![],
        };
        DecisionInput {
            tool_request_id: ToolRequestId::new("req-1"),
            stage: SupervisionStage::Preflight,
            risk: risk(level),
            policy,
            mandate,
            reviewer_reports: reports,
            human_decision: None,
            additional_review_completed: false,
            policy_versions: vec!["policy/1".into()],
            now: Utc::now(),
        }
    }

    #[test]
    fn consensus_low_risk_auto_allows() {
        let decision = decide(&input(
            RiskLevel::R1,
            vec![
                report("intent", ReviewVerdict::Approve),
                report("risk", ReviewVerdict::Approve),
            ],
        ));
        assert_eq!(decision.decision, SupervisionDecision::Allow);
        assert_eq!(decision.reviewer_reports.len(), 2);
        assert!(!decision.policy_versions.is_empty());
    }

    #[test]
    fn reviewer_disagreement_escalates_to_additional_review() {
        let decision = decide(&input(
            RiskLevel::R1,
            vec![
                report("intent", ReviewVerdict::Approve),
                report("risk", ReviewVerdict::Uncertain),
            ],
        ));
        assert_eq!(decision.decision, SupervisionDecision::RequireAdditionalReview);

        let after_review = DecisionInput {
            additional_review_completed: true,
            ..input(
                RiskLevel::R1,
                vec![
                    report("intent", ReviewVerdict::Approve),
                    report("risk", ReviewVerdict::Uncertain),
                ],
            )
        };
        assert_eq!(
            decide(&after_review).decision,
            SupervisionDecision::RequireHumanApproval
        );
    }

    #[test]
    fn no_response_is_not_a_permission() {
        let decision = decide(&input(
            RiskLevel::R0,
            vec![
                report("intent", ReviewVerdict::Approve),
                report("risk", ReviewVerdict::NoResponse),
            ],
        ));
        assert!(!decision.decision.is_auto_executable());
        assert_eq!(decision.decision, SupervisionDecision::RequireAdditionalReview);
        assert!(decision
            .reasons
            .iter()
            .any(|r| r.detail.contains("silence is not a permission")));

        let no_reports = decide(&input(RiskLevel::R0, vec![]));
        assert!(!no_reports.decision.is_auto_executable());
        assert_eq!(no_reports.decision, SupervisionDecision::RequireAdditionalReview);
    }

    #[test]
    fn persistent_uncertainty_requires_human() {
        let decision = decide(&input(
            RiskLevel::R1,
            vec![
                report("intent", ReviewVerdict::Uncertain),
                report("risk", ReviewVerdict::Uncertain),
            ],
        ));
        assert_eq!(decision.decision, SupervisionDecision::RequireHumanApproval);
    }

    #[test]
    fn high_risk_requires_human_and_forbidden_risk_denies() {
        let r3 = decide(&input(RiskLevel::R3, vec![]));
        assert_eq!(r3.decision, SupervisionDecision::RequireHumanApproval);
        assert!(r3.risk.requires_human());

        let r4 = decide(&input(RiskLevel::R4, vec![]));
        assert_eq!(r4.decision, SupervisionDecision::Deny);
    }

    #[test]
    fn policy_violation_blocks_unconditionally() {
        let policy = Policy {
            forbidden: vec!["files".into()],
            ..Policy::default()
        };
        let evaluation = policy.evaluate(&PolicyRequest {
            tool_id: "files".into(),
            operation: "read".into(),
            resources: vec![],
            scope: "workspace:ws-1".into(),
            duration_seconds: None,
            estimated_cost: None,
            estimated_tokens: None,
            command: String::new(),
            operations_used: 0,
            llm_recommendation: Some(SupervisionDecision::Allow),
        });
        let mut input = input(
            RiskLevel::R0,
            vec![
                report("intent", ReviewVerdict::Approve),
                report("risk", ReviewVerdict::Approve),
            ],
        );
        input.policy = evaluation;
        input.human_decision = Some(human(HITLDecisionKind::Approve));
        let decision = decide(&input);
        assert_eq!(decision.decision, SupervisionDecision::Deny);
    }

    #[test]
    fn out_of_mandate_requires_human_and_inactive_mandate_aborts() {
        let mut out_of_scope = input(RiskLevel::R0, vec![]);
        out_of_scope.mandate.scope_ok = false;
        assert_eq!(
            decide(&out_of_scope).decision,
            SupervisionDecision::RequireHumanApproval
        );

        let mut inactive = input(RiskLevel::R0, vec![]);
        inactive.mandate.active = false;
        assert_eq!(decide(&inactive).decision, SupervisionDecision::Abort);

        let mut human_required = input(RiskLevel::R0, vec![]);
        human_required.mandate.human_required = true;
        assert_eq!(
            decide(&human_required).decision,
            SupervisionDecision::RequireHumanApproval
        );
    }

    #[test]
    fn human_reject_denies_and_defer_keeps_waiting() {
        let base = input(RiskLevel::R2, vec![]);
        let mut rejected = base.clone();
        rejected.human_decision = Some(human(HITLDecisionKind::Reject));
        assert_eq!(decide(&rejected).decision, SupervisionDecision::Deny);

        let mut deferred = base;
        deferred.human_decision = Some(human(HITLDecisionKind::Defer));
        let decision = decide(&deferred);
        assert_eq!(decision.decision, SupervisionDecision::RequireHumanApproval);
        assert!(decision.reasons.iter().any(|r| r.kind == "timeout"));
    }

    #[test]
    fn human_approve_resolves_escalated_request() {
        let mut escalated = input(RiskLevel::R3, vec![]);
        escalated.human_decision = Some(human(HITLDecisionKind::Approve));
        assert_eq!(decide(&escalated).decision, SupervisionDecision::Allow);
    }

    #[test]
    fn decision_records_stage_risk_and_context() {
        let decision = decide(&input(
            RiskLevel::R1,
            vec![report("intent", ReviewVerdict::Approve)],
        ));
        assert_eq!(decision.stage, SupervisionStage::Preflight);
        assert_eq!(decision.risk, RiskLevel::R1);
        assert_eq!(decision.tool_request_id, ToolRequestId::new("req-1"));
        assert!(!decision.reasons.is_empty());
        assert!(decision.human_decision.is_none());
    }
}
