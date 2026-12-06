//! Детерминированный Policy Engine (§7.2 ТЗ).
//!
//! Проверяет разрешённые инструменты/ресурсы/область действия, бюджеты, лимиты
//! времени и операций, обязательные согласования и запреты.
//!
//! ИНВАРИАНТ: решение LLM не может отменить политику. Запреты имеют приоритет
//! над любыми разрешениями и рекомендациями; поле `llm_recommendation` только
//! фиксируется в протоколе и никогда не повышает уровень решения.

use protocol::supervision::{DecisionConstraints, DecisionReason, SupervisionDecision};
use serde::{Deserialize, Serialize};

/// Эффект правила политики.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum RuleEffect {
    Allow,
    Deny,
    RequireApproval,
}

/// Правило политики. `pattern` поддерживает точное совпадение, префикс `prefix*`
/// и glob-подобные маски (`*`, `?`).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct PolicyRule {
    pub id: String,
    pub effect: RuleEffect,
    /// Цель: `tool` | `resource` | `operation` | `scope`.
    pub target: String,
    pub pattern: String,
    /// Нарушение правила требует немедленной остановки (ABORT), а не отказа (DENY).
    #[serde(default)]
    pub aborts: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub note: Option<String>,
}

/// Бюджетные и количественные лимиты политики.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize, Default)]
pub struct PolicyLimits {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_cost: Option<f64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_tokens: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_duration_seconds: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_operations: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_output_bytes: Option<u64>,
}

/// Детерминированная политика авторизации. Источник ограничений для Supervision.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Policy {
    /// Версия политики — фиксируется в решении и аудите.
    pub version: String,
    #[serde(default)]
    pub rules: Vec<PolicyRule>,
    /// Явный список разрешённых инструментов; `None` — без allowlist-ограничения.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub allowed_tools: Option<Vec<String>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub allowed_resources: Option<Vec<String>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub allowed_operations: Option<Vec<String>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub allowed_scopes: Option<Vec<String>>,
    #[serde(default)]
    pub limits: PolicyLimits,
    /// Операции/ресурсы, требующие обязательного согласования человека.
    #[serde(default)]
    pub required_approvals: Vec<String>,
    /// Безусловные запреты (приоритет выше любых разрешений).
    #[serde(default)]
    pub forbidden: Vec<String>,
}

impl Default for Policy {
    fn default() -> Self {
        Self {
            version: "policy/1".into(),
            rules: Vec::new(),
            allowed_tools: None,
            allowed_resources: None,
            allowed_operations: None,
            allowed_scopes: None,
            limits: PolicyLimits::default(),
            required_approvals: Vec::new(),
            forbidden: Vec::new(),
        }
    }
}

/// Факты операции, проверяемые политикой.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct PolicyRequest {
    pub tool_id: String,
    /// `read` | `write` | `delete` | `exec` | `network`.
    pub operation: String,
    pub resources: Vec<String>,
    /// Область действия (workspace / node / task).
    pub scope: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub duration_seconds: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub estimated_cost: Option<f64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub estimated_tokens: Option<u64>,
    /// Текст команды/запроса: запреты применяются и к содержимому операции.
    #[serde(default)]
    pub command: String,
    /// Количество уже выполненных операций в рамках лимита.
    #[serde(default)]
    pub operations_used: u64,
    /// Рекомендация LLM. Фиксируется, но НЕ может разрешить запрещённое
    /// и не может отменить решение политики (инвариант §7.2).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub llm_recommendation: Option<SupervisionDecision>,
}

/// Решение Policy Engine с объяснимыми причинами.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct PolicyEvaluation {
    pub decision: SupervisionDecision,
    pub reasons: Vec<DecisionReason>,
    pub constraints: DecisionConstraints,
    /// Сработавшие правила (идентификаторы).
    pub matched_rules: Vec<String>,
    /// Зафиксированная рекомендация LLM (не влияет на решение).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub llm_recommendation_recorded: Option<SupervisionDecision>,
}

impl Policy {
    /// Детерминированная проверка операции. Порядок: запреты → разрешения → лимиты
    /// → обязательные согласования. Запрет имеет приоритет в любом случае.
    pub fn evaluate(&self, request: &PolicyRequest) -> PolicyEvaluation {
        let mut reasons: Vec<DecisionReason> = Vec::new();
        let mut matched: Vec<String> = Vec::new();
        let mut deny: Option<(SupervisionDecision, String)> = None;
        let mut require_approval: Option<String> = None;

        let deny_reason = |detail: String| DecisionReason {
            kind: "policy".into(),
            detail,
        };

        // 1. Безусловные запреты и deny-правила — приоритет над всем остальным.
        for pattern in &self.forbidden {
            if matches_any_pattern(pattern, request) || request.command.contains(pattern) {
                matched.push(format!("forbidden:{pattern}"));
                reasons.push(deny_reason(format!("forbidden pattern matched: {pattern}")));
                deny = Some((
                    SupervisionDecision::Deny,
                    format!("forbidden by policy: {pattern}"),
                ));
            }
        }
        for rule in &self.rules {
            if rule.effect != RuleEffect::Deny {
                continue;
            }
            if rule_matches(rule, request) {
                matched.push(rule.id.clone());
                reasons.push(deny_reason(format!(
                    "deny rule '{}' matched {} '{}'",
                    rule.id, rule.target, rule.pattern
                )));
                let decision = if rule.aborts {
                    SupervisionDecision::Abort
                } else {
                    SupervisionDecision::Deny
                };
                deny = Some((decision, format!("deny rule '{}'", rule.id)));
            }
        }
        if let Some((decision, detail)) = deny {
            reasons.push(deny_reason(format!(
                "policy violation is unconditional and cannot be overridden by an LLM: {detail}"
            )));
            return PolicyEvaluation {
                decision,
                reasons,
                constraints: DecisionConstraints::default(),
                matched_rules: matched,
                llm_recommendation_recorded: request.llm_recommendation,
            };
        }

        // 2. Разрешённые инструменты/ресурсы/операции/области действия.
        if let Some(allowed) = &self.allowed_tools {
            if !allowed
                .iter()
                .any(|p| matches_pattern(p, request.tool_id.as_str()))
            {
                reasons.push(deny_reason(format!(
                    "tool '{}' is not in the allowed tools list",
                    request.tool_id
                )));
                return self.deny_unpermitted(reasons, matched, request);
            }
            matched.push("allow_tools".into());
        }
        if let Some(allowed) = &self.allowed_resources {
            for resource in &request.resources {
                if !allowed.iter().any(|p| matches_pattern(p, resource)) {
                    reasons.push(deny_reason(format!(
                        "resource '{resource}' is not in the allowed resources list"
                    )));
                    return self.deny_unpermitted(reasons, matched, request);
                }
            }
            if !request.resources.is_empty() {
                matched.push("allow_resources".into());
            }
        }
        if let Some(allowed) = &self.allowed_operations {
            if !allowed
                .iter()
                .any(|p| matches_pattern(p, request.operation.as_str()))
            {
                reasons.push(deny_reason(format!(
                    "operation '{}' is not permitted",
                    request.operation
                )));
                return self.deny_unpermitted(reasons, matched, request);
            }
            matched.push("allow_operations".into());
        }
        if let Some(allowed) = &self.allowed_scopes {
            if !allowed.iter().any(|p| matches_pattern(p, request.scope.as_str())) {
                reasons.push(deny_reason(format!(
                    "scope '{}' is outside the permitted scope",
                    request.scope
                )));
                return self.deny_unpermitted(reasons, matched, request);
            }
            matched.push("allow_scopes".into());
        }

        // 3. Бюджеты и лимиты.
        let mut over_limit: Option<String> = None;
        if let Some(max) = self.limits.max_cost {
            if request.estimated_cost.is_some_and(|c| c > max) {
                over_limit = Some(format!(
                    "cost {} exceeds budget {max}",
                    request.estimated_cost.unwrap_or_default()
                ));
            }
        }
        if let Some(max) = self.limits.max_tokens {
            if request.estimated_tokens.is_some_and(|t| t > max) {
                over_limit = Some(format!(
                    "tokens {} exceed limit {max}",
                    request.estimated_tokens.unwrap_or_default()
                ));
            }
        }
        if let Some(max) = self.limits.max_duration_seconds {
            if request.duration_seconds.is_some_and(|d| d > max) {
                over_limit = Some(format!(
                    "duration {}s exceeds time limit {max}s",
                    request.duration_seconds.unwrap_or_default()
                ));
            }
        }
        if let Some(max) = self.limits.max_operations {
            if request.operations_used >= max {
                over_limit = Some(format!(
                    "operation count {} reached limit {max}",
                    request.operations_used
                ));
            }
        }
        if let Some(detail) = over_limit {
            reasons.push(deny_reason(format!("limit exceeded: {detail}")));
            reasons.push(deny_reason("budget/limit violation is unconditional".into()));
            return PolicyEvaluation {
                decision: SupervisionDecision::Deny,
                reasons,
                constraints: DecisionConstraints::default(),
                matched_rules: matched,
                llm_recommendation_recorded: request.llm_recommendation,
            };
        }

        // 4. Обязательные согласования.
        for pattern in &self.required_approvals {
            if matches_any_pattern(pattern, request) {
                matched.push(format!("required_approval:{pattern}"));
                reasons.push(deny_reason(format!(
                    "human approval required by policy: {pattern}"
                )));
                require_approval = Some(pattern.clone());
            }
        }
        for rule in &self.rules {
            if rule.effect == RuleEffect::RequireApproval && rule_matches(rule, request) {
                matched.push(rule.id.clone());
                reasons.push(deny_reason(format!("rule '{}' requires approval", rule.id)));
                require_approval = Some(rule.id.clone());
            }
        }
        if require_approval.is_some() {
            return PolicyEvaluation {
                decision: SupervisionDecision::RequireHumanApproval,
                reasons,
                constraints: self.constraints_for(request),
                matched_rules: matched,
                llm_recommendation_recorded: request.llm_recommendation,
            };
        }

        // 5. Разрешено: при наличии активных ограничений — с ограничениями.
        for rule in &self.rules {
            if rule.effect == RuleEffect::Allow && rule_matches(rule, request) {
                matched.push(rule.id.clone());
            }
        }
        reasons.push(DecisionReason {
            kind: "policy".into(),
            detail: "operation is permitted by policy".into(),
        });
        let constraints = self.constraints_for(request);
        let decision = if constraints == DecisionConstraints::default() {
            SupervisionDecision::Allow
        } else {
            reasons.push(DecisionReason {
                kind: "policy".into(),
                detail: "allowed with policy-derived constraints".into(),
            });
            SupervisionDecision::AllowWithConstraints
        };
        PolicyEvaluation {
            decision,
            reasons,
            constraints,
            matched_rules: matched,
            llm_recommendation_recorded: request.llm_recommendation,
        }
    }

    fn deny_unpermitted(
        &self,
        mut reasons: Vec<DecisionReason>,
        matched: Vec<String>,
        request: &PolicyRequest,
    ) -> PolicyEvaluation {
        reasons.push(DecisionReason {
            kind: "policy".into(),
            detail: "operation is outside the permitted envelope".into(),
        });
        PolicyEvaluation {
            decision: SupervisionDecision::Deny,
            reasons,
            constraints: DecisionConstraints::default(),
            matched_rules: matched,
            llm_recommendation_recorded: request.llm_recommendation,
        }
    }

    /// Ограничения, накладываемые политикой на разрешённую операцию.
    pub fn constraints_for(&self, request: &PolicyRequest) -> DecisionConstraints {
        let mut constraints = DecisionConstraints::default();
        if let Some(max) = self.limits.max_duration_seconds {
            constraints.max_duration_seconds = Some(match request.duration_seconds {
                Some(d) => d.min(max),
                None => max,
            });
        }
        if let Some(max) = self.limits.max_output_bytes {
            constraints.max_output_bytes = Some(max);
        }
        if let Some(resources) = &self.allowed_resources {
            constraints.allowed_paths = resources.clone();
        }
        if let Some(network_rule) = self.rules.iter().find(|r| {
            r.effect == RuleEffect::Allow && r.target == "host" && rule_matches(r, request)
        }) {
            constraints.allowed_hosts = vec![network_rule.pattern.clone()];
        }
        constraints
    }
}

fn rule_matches(rule: &PolicyRule, request: &PolicyRequest) -> bool {
    match rule.target.as_str() {
        "tool" => matches_pattern(&rule.pattern, request.tool_id.as_str()),
        "operation" => matches_pattern(&rule.pattern, request.operation.as_str()),
        "scope" => matches_pattern(&rule.pattern, request.scope.as_str()),
        "resource" | "host" => request
            .resources
            .iter()
            .any(|r| matches_pattern(&rule.pattern, r)),
        _ => false,
    }
}

fn matches_any_pattern(pattern: &str, request: &PolicyRequest) -> bool {
    matches_pattern(pattern, request.tool_id.as_str())
        || matches_pattern(pattern, request.operation.as_str())
        || matches_pattern(pattern, request.scope.as_str())
        || request
            .resources
            .iter()
            .any(|r| matches_pattern(pattern, r))
}

/// Матчер правил: точное совпадение, префикс `prefix*`, glob-подобные маски
/// (`*` — любая последовательность, `?` — один символ).
pub fn matches_pattern(pattern: &str, value: &str) -> bool {
    if pattern == "*" {
        return true;
    }
    let p: Vec<char> = pattern.chars().collect();
    let v: Vec<char> = value.chars().collect();
    let (mut pi, mut vi) = (0usize, 0usize);
    let (mut star, mut backtrack) = (usize::MAX, 0usize);
    while vi < v.len() {
        if pi < p.len() && (p[pi] == '?' || p[pi] == v[vi]) {
            pi += 1;
            vi += 1;
        } else if pi < p.len() && p[pi] == '*' {
            star = pi;
            backtrack = vi;
            pi += 1;
        } else if star != usize::MAX {
            pi = star + 1;
            backtrack += 1;
            vi = backtrack;
        } else {
            return false;
        }
    }
    while pi < p.len() && p[pi] == '*' {
        pi += 1;
    }
    pi == p.len()
}

#[cfg(test)]
mod tests {
    use super::*;

    fn request(tool: &str, operation: &str, resources: &[&str]) -> PolicyRequest {
        PolicyRequest {
            tool_id: tool.into(),
            operation: operation.into(),
            resources: resources.iter().map(|r| r.to_string()).collect(),
            scope: "workspace:ws-1".into(),
            duration_seconds: None,
            estimated_cost: None,
            estimated_tokens: None,
            command: String::new(),
            operations_used: 0,
            llm_recommendation: None,
        }
    }

    #[test]
    fn pattern_matchers_exact_prefix_and_glob() {
        assert!(matches_pattern("shell", "shell"));
        assert!(!matches_pattern("shell", "shell2"));
        assert!(matches_pattern("/var/log/*", "/var/log/app.log"));
        assert!(matches_pattern("*.example.com", "api.example.com"));
        assert!(matches_pattern("/data/?.txt", "/data/a.txt"));
        assert!(!matches_pattern("/data/?.txt", "/data/ab.txt"));
        assert!(matches_pattern("*", "anything"));
    }

    #[test]
    fn allowlist_permits_matching_operation() {
        let policy = Policy {
            allowed_tools: Some(vec!["files".into(), "shell".into()]),
            allowed_operations: Some(vec!["read".into()]),
            ..Policy::default()
        };
        let evaluation = policy.evaluate(&request("files", "read", &["/tmp/a.txt"]));
        assert_eq!(evaluation.decision, SupervisionDecision::Allow);
        assert!(evaluation.matched_rules.contains(&"allow_tools".to_string()));
    }

    #[test]
    fn deny_rule_takes_priority_over_allow() {
        let policy = Policy {
            rules: vec![
                PolicyRule {
                    id: "allow-logs".into(),
                    effect: RuleEffect::Allow,
                    target: "resource".into(),
                    pattern: "/var/log/*".into(),
                    aborts: false,
                    note: None,
                },
                PolicyRule {
                    id: "deny-prod".into(),
                    effect: RuleEffect::Deny,
                    target: "resource".into(),
                    pattern: "/var/log/prod*".into(),
                    aborts: false,
                    note: None,
                },
            ],
            ..Policy::default()
        };
        let allowed = policy.evaluate(&request("files", "read", &["/var/log/test.log"]));
        assert_eq!(allowed.decision, SupervisionDecision::Allow);
        let denied = policy.evaluate(&request("files", "read", &["/var/log/prod.log"]));
        assert_eq!(denied.decision, SupervisionDecision::Deny);
        assert!(denied.matched_rules.contains(&"deny-prod".to_string()));
    }

    #[test]
    fn llm_recommendation_cannot_override_deny() {
        let policy = Policy {
            forbidden: vec!["rm -rf /".into()],
            ..Policy::default()
        };
        let mut req = request("shell", "exec", &[]);
        req.llm_recommendation = Some(SupervisionDecision::Allow);
        req.command = "rm -rf /var/lib".into();
        let evaluation = policy.evaluate(&req);
        assert_eq!(evaluation.decision, SupervisionDecision::Deny);
        assert_eq!(
            evaluation.llm_recommendation_recorded,
            Some(SupervisionDecision::Allow)
        );
        assert!(evaluation
            .reasons
            .iter()
            .any(|r| r.detail.contains("cannot be overridden by an LLM")));
    }

    #[test]
    fn llm_recommendation_cannot_upgrade_require_approval() {
        let policy = Policy {
            required_approvals: vec!["network".into()],
            ..Policy::default()
        };
        let mut req = request("http", "network", &["https://api.example.com"]);
        req.llm_recommendation = Some(SupervisionDecision::Allow);
        let evaluation = policy.evaluate(&req);
        assert_eq!(evaluation.decision, SupervisionDecision::RequireHumanApproval);
    }

    #[test]
    fn budget_and_operation_limits_are_enforced() {
        let policy = Policy {
            limits: PolicyLimits {
                max_cost: Some(1.0),
                max_tokens: Some(1000),
                max_duration_seconds: Some(60),
                max_operations: Some(5),
                max_output_bytes: None,
            },
            ..Policy::default()
        };
        let mut over_budget = request("shell", "exec", &[]);
        over_budget.estimated_cost = Some(2.5);
        assert_eq!(
            policy.evaluate(&over_budget).decision,
            SupervisionDecision::Deny
        );

        let mut over_time = request("shell", "exec", &[]);
        over_time.duration_seconds = Some(61);
        assert_eq!(policy.evaluate(&over_time).decision, SupervisionDecision::Deny);

        let mut over_ops = request("shell", "exec", &[]);
        over_ops.operations_used = 5;
        assert_eq!(policy.evaluate(&over_ops).decision, SupervisionDecision::Deny);
    }

    #[test]
    fn allowed_operation_with_limits_gets_constraints() {
        let policy = Policy {
            allowed_tools: Some(vec!["shell".into()]),
            limits: PolicyLimits {
                max_duration_seconds: Some(30),
                ..PolicyLimits::default()
            },
            ..Policy::default()
        };
        let evaluation = policy.evaluate(&request("shell", "exec", &[]));
        assert_eq!(evaluation.decision, SupervisionDecision::AllowWithConstraints);
        assert_eq!(evaluation.constraints.max_duration_seconds, Some(30));
    }

    #[test]
    fn abort_rule_stops_operation_immediately() {
        let policy = Policy {
            rules: vec![PolicyRule {
                id: "abort-secrets".into(),
                effect: RuleEffect::Deny,
                target: "resource".into(),
                pattern: "/etc/shadow*".into(),
                aborts: true,
                note: None,
            }],
            ..Policy::default()
        };
        let evaluation = policy.evaluate(&request("files", "read", &["/etc/shadow-"]));
        assert_eq!(evaluation.decision, SupervisionDecision::Abort);
    }

    #[test]
    fn forbidden_matches_tool_operation_resource_or_scope() {
        let policy = Policy {
            forbidden: vec!["browser".into(), "drop*".into()],
            ..Policy::default()
        };
        assert_eq!(
            policy.evaluate(&request("browser", "network", &[])).decision,
            SupervisionDecision::Deny
        );
        assert_eq!(
            policy.evaluate(&request("shell", "drop_table", &[])).decision,
            SupervisionDecision::Deny
        );
    }
}
