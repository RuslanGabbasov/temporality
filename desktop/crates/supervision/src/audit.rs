//! Аудит решений Supervision: append-only журнал с проверкой целостности (§21.4 ТЗ).
//!
//! Каждая запись фиксирует: кто проверял, что проверено, версии политик,
//! итог и решение человека. Записи связаны цепочкой хешей: изменение
//! любой записи обнаруживается проверкой [`AuditLog::verify`].

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};

use protocol::hitl::HITLDecision;
use protocol::ids::ToolRequestId;
use protocol::supervision::PolicyDecision;

/// Запись аудита (до хеширования).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AuditRecord {
    /// Кто: `supervisor` | `policy` | `human:<user>` | `runtime`.
    pub actor: String,
    /// Что проверено: компоненты Supervision (`risk`, `policy`, `mandate`, ...).
    #[serde(default)]
    pub checked: Vec<String>,
    /// Версии моделей и политик (§7.3).
    #[serde(default)]
    pub policy_versions: Vec<String>,
    /// Итог: строковое представление решения.
    pub outcome: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub tool_request_id: Option<ToolRequestId>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub decision: Option<PolicyDecision>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub human_decision: Option<HITLDecision>,
}

/// Запись журнала с хешем и ссылкой на предыдущую запись.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AuditEntry {
    pub seq: u64,
    pub recorded_at: DateTime<Utc>,
    pub record: AuditRecord,
    pub prev_hash: String,
    pub hash: String,
}

/// Хеш записи: sha256 от канонического JSON содержимого и предыдущего хеша.
pub fn entry_hash(
    seq: u64,
    recorded_at: &DateTime<Utc>,
    record: &AuditRecord,
    prev_hash: &str,
) -> String {
    let canonical = serde_json::json!({
        "seq": seq,
        "recorded_at": recorded_at.to_rfc3339(),
        "record": record,
        "prev_hash": prev_hash,
    });
    let bytes = serde_json::to_vec(&canonical).unwrap_or_default();
    format!("sha256:{:x}", Sha256::digest(bytes))
}

/// Начальный хеш цепочки.
pub const GENESIS_HASH: &str = "sha256:genesis";

/// Append-only журнал аудита. Мутация существующих записей невозможна API.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize, Default)]
pub struct AuditLog {
    entries: Vec<AuditEntry>,
}

impl AuditLog {
    pub fn new() -> Self {
        Self::default()
    }

    /// Добавление записи в конец журнала. Возвращает зафиксированную запись.
    pub fn append(&mut self, record: AuditRecord, recorded_at: DateTime<Utc>) -> &AuditEntry {
        let seq = self.entries.len() as u64;
        let prev_hash = self
            .entries
            .last()
            .map(|e| e.hash.clone())
            .unwrap_or_else(|| GENESIS_HASH.to_string());
        let hash = entry_hash(seq, &recorded_at, &record, &prev_hash);
        self.entries.push(AuditEntry {
            seq,
            recorded_at,
            record,
            prev_hash,
            hash,
        });
        self.entries.last().expect("just appended")
    }

    /// Записи журнала (только чтение).
    pub fn entries(&self) -> &[AuditEntry] {
        &self.entries
    }

    /// Проверка целостности цепочки: последовательность seq, связность
    /// `prev_hash` и корректность каждого хеша.
    pub fn verify(&self) -> Result<(), Vec<String>> {
        let mut problems = Vec::new();
        let mut prev_hash = GENESIS_HASH.to_string();
        for (index, entry) in self.entries.iter().enumerate() {
            if entry.seq != index as u64 {
                problems.push(format!(
                    "entry {index}: sequence break, expected seq {}",
                    index
                ));
            }
            if entry.prev_hash != prev_hash {
                problems.push(format!("entry {index}: prev_hash does not match chain"));
            }
            let expected = entry_hash(entry.seq, &entry.recorded_at, &entry.record, &entry.prev_hash);
            if entry.hash != expected {
                problems.push(format!("entry {index}: hash mismatch, entry was modified"));
            }
            prev_hash = entry.hash.clone();
        }
        if problems.is_empty() {
            Ok(())
        } else {
            Err(problems)
        }
    }

    /// Сериализация журнала в JSON Lines.
    pub fn to_jsonl(&self) -> String {
        self.entries
            .iter()
            .map(|e| serde_json::to_string(e).unwrap_or_default())
            .collect::<Vec<_>>()
            .join("\n")
    }

    /// Восстановление журнала из JSON Lines с проверкой целостности.
    pub fn from_jsonl(text: &str) -> Result<Self, Vec<String>> {
        let mut entries = Vec::new();
        let mut problems = Vec::new();
        for (index, line) in text.lines().filter(|l| !l.trim().is_empty()).enumerate() {
            match serde_json::from_str::<AuditEntry>(line) {
                Ok(entry) => entries.push(entry),
                Err(error) => problems.push(format!("line {index}: {error}")),
            }
        }
        if !problems.is_empty() {
            return Err(problems);
        }
        let log = Self { entries };
        log.verify()?;
        Ok(log)
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use protocol::ids::{new_id, PolicyDecisionId, ToolRequestId};
    use protocol::supervision::{
        DecisionReason, PolicyDecision, RiskLevel, SupervisionDecision, SupervisionStage,
    };

    fn record(outcome: &str) -> AuditRecord {
        AuditRecord {
            actor: "supervisor".into(),
            checked: vec!["risk".into(), "policy".into(), "mandate".into()],
            policy_versions: vec!["policy/1".into(), "intent-rules/1".into()],
            outcome: outcome.into(),
            tool_request_id: Some(ToolRequestId::new("req-1")),
            decision: Some(PolicyDecision {
                id: new_id::<PolicyDecisionId>(),
                tool_request_id: ToolRequestId::new("req-1"),
                stage: SupervisionStage::Preflight,
                risk: RiskLevel::R1,
                decision: SupervisionDecision::Allow,
                constraints: Default::default(),
                reasons: vec![DecisionReason {
                    kind: "policy".into(),
                    detail: "permitted".into(),
                }],
                reviewer_reports: vec![],
                human_decision: None,
                decided_at: Utc::now(),
                policy_versions: vec!["policy/1".into()],
            }),
            human_decision: None,
        }
    }

    #[test]
    fn append_builds_hash_chain() {
        let mut log = AuditLog::new();
        log.append(record("ALLOW"), Utc::now());
        log.append(record("REQUIRE_HUMAN_APPROVAL"), Utc::now());
        log.append(record("DENY"), Utc::now());
        assert_eq!(log.entries().len(), 3);
        assert!(log.verify().is_ok());
        assert_eq!(log.entries()[0].prev_hash, GENESIS_HASH);
        assert_eq!(log.entries()[1].prev_hash, log.entries()[0].hash);
    }

    #[test]
    fn tampering_is_detected() {
        let mut log = AuditLog::new();
        log.append(record("ALLOW"), Utc::now());
        log.append(record("DENY"), Utc::now());

        log.entries[0].record.actor = "attacker".into();
        let problems = log.verify().unwrap_err();
        assert!(problems.iter().any(|p| p.contains("hash mismatch")));

        log.entries[0].record.actor = "supervisor".into();
        log.entries[1].prev_hash = "sha256:forged".into();
        assert!(log.verify().is_err());
    }

    #[test]
    fn jsonl_roundtrip_preserves_and_verifies() {
        let mut log = AuditLog::new();
        log.append(record("ALLOW"), Utc::now());
        log.append(record("ABORT"), Utc::now());
        let text = log.to_jsonl();
        let restored = AuditLog::from_jsonl(&text).expect("valid jsonl");
        assert_eq!(restored, log);
        assert!(restored.verify().is_ok());

        let forged = text.replace("ALLOW", "DENY");
        assert!(AuditLog::from_jsonl(&forged).is_err());
    }

    #[test]
    fn record_keeps_human_decision_and_versions() {
        let mut log = AuditLog::new();
        let mut entry = record("ALLOW");
        entry.human_decision = Some(protocol::hitl::HITLDecision {
            request_id: protocol::ids::ApprovalId::new("approval-1"),
            decision: protocol::hitl::HITLDecisionKind::Approve,
            decided_by: "human:ruslan".into(),
            decided_at: Utc::now(),
            comment: Some("approved for task-1".into()),
            granted_mandate_id: None,
            requested_changes: None,
            response: None,
        });
        log.append(entry, Utc::now());
        let stored = &log.entries()[0].record;
        assert_eq!(stored.actor, "supervisor");
        assert!(stored.checked.contains(&"policy".to_string()));
        assert!(stored.policy_versions.contains(&"policy/1".to_string()));
        assert!(stored.human_decision.is_some());
    }
}
