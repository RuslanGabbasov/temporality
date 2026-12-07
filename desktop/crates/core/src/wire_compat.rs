//! Совместимость со старыми серверными формами протокола.
//!
//! Развёрнутые серверы могут отдавать данные прежних версий wire-форм:
//! `current_version` числом, версии артефактов без `id`, `source_kind` плоским
//! полем вместо `source`, `scope_kind`/`scope_id` вместо `scope`, `null` вместо
//! пустых массивов. Адаптер приводит значения к текущему контракту до
//! типизированного разбора, чтобы клиент работал с любым совместимым сервером.

use serde_json::{Map, Value};

const ARRAY_KEYS: &[&str] = &[
    "affected_resources",
    "risks",
    "reviewer_summaries",
    "members",
    "attendees",
    "workspace_ids",
    "task_ids",
    "goal_ids",
    "artifact_ids",
    "attachment_ids",
    "linked_task_ids",
    "versions",
    "triage_hints",
    "evidence",
    "by_weekday",
    "requested_resources",
    "expected_effects",
    "requested_capabilities",
    "overlapping_ids",
    "target_ids",
    "allowed_paths",
    "allowed_hosts",
    "allowed_tools",
    "allowed_resources",
    "allowed_data",
    "allowed_operations",
    "allowed_side_effects",
    "required_checks",
    "human_required",
    "reviewer_reports",
    "concerns",
    "risk_flags",
    "policy_versions",
    "reasons",
    "redactions",
];

/// Приводит wire-значение к текущим формам контракта (идемпотентно).
pub fn normalize_wire(value: &mut Value) {
    match value {
        Value::Object(map) => {
            normalize_object(map);
            for nested in map.values_mut() {
                normalize_wire(nested);
            }
        }
        Value::Array(items) => {
            for item in items {
                normalize_wire(item);
            }
        }
        _ => {}
    }
}

fn normalize_object(map: &mut Map<String, Value>) {
    // Артефакты прежних версий: current_version числом → id версии ("v2").
    if let Some(Value::Number(version)) = map.get("current_version") {
        let text = if let Some(int) = version.as_i64() {
            format!("v{int}")
        } else {
            format!("v{}", version)
        };
        map.insert("current_version".into(), Value::String(text));
    }
    // Версии артефактов без id → "v{version}".
    if let Some(Value::Array(versions)) = map.get_mut("versions") {
        for (index, item) in versions.iter_mut().enumerate() {
            if let Value::Object(version) = item {
                let has_id = version.get("id").is_some_and(|id| !id.is_null());
                if !has_id {
                    let id = version
                        .get("version")
                        .and_then(Value::as_i64)
                        .map(|n| format!("v{n}"))
                        .unwrap_or_else(|| format!("v{}", index + 1));
                    version.insert("id".into(), Value::String(id));
                }
            }
        }
    }
    // Inbox прежних версий: плоский source_kind → объект source (serde tag = kind).
    if !map.contains_key("source") {
        if let Some(Value::String(kind)) = map.get("source_kind") {
            let mut source = Map::new();
            let ref_value = map.get("source_ref").and_then(Value::as_str).unwrap_or("").to_string();
            let wire_kind = match kind.as_str() {
                "agent_dialog" => {
                    source.insert("agent_id".into(), Value::String(ref_value));
                    "agent_dialog"
                }
                "workspace" => {
                    source.insert("workspace_id".into(), Value::String(ref_value));
                    "workspace"
                }
                "email" | "calendar_event" | "external_task_system" | "meeting" | "note" | "manual" => {
                    kind.as_str()
                }
                _ => "note",
            };
            source.insert("kind".into(), Value::String(wire_kind.into()));
            map.insert("source".into(), Value::Object(source));
        }
    }
    // Мандаты прежних версий: плоская пара scope_kind/scope_id → объект scope.
    if !map.contains_key("scope") {
        if let Some(Value::String(kind)) = map.get("scope_kind") {
            let mut scope = Map::new();
            scope.insert("kind".into(), Value::String(kind.clone()));
            let id = map.get("scope_id").cloned().unwrap_or(Value::Null);
            let id_key = match kind.as_str() {
                "agent" => "agent_id",
                "task" => "task_id",
                "saga" => "saga_id",
                "workspace" => "workspace_id",
                "node" => "node_id",
                _ => "task_id",
            };
            if !id.is_null() {
                scope.insert(id_key.into(), id);
            }
            map.insert("scope".into(), Value::Object(scope));
        }
    }
    // null вместо пустых массивов (Go отдаёт null для nil-слайсов).
    for key in ARRAY_KEYS {
        if let Some(Value::Null) = map.get(*key) {
            map.insert((*key).into(), Value::Array(Vec::new()));
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn normalizes_legacy_artifact_versions() {
        let mut value = json!({
            "artifacts": [{
                "id": "art-1", "kind": "document", "title": "t",
                "current_version": 2,
                "versions": [{"version": 2, "created_at": "2026-01-01T00:00:00Z"}],
                "created_at": "2026-01-01T00:00:00Z",
                "review_state": "pending"
            }]
        });
        normalize_wire(&mut value);
        let artifact = &value["artifacts"][0];
        assert_eq!(artifact["current_version"], json!("v2"));
        assert_eq!(artifact["versions"][0]["id"], json!("v2"));
    }

    #[test]
    fn normalizes_legacy_inbox_source() {
        let mut value = json!({"id": "wi-1", "source_kind": "agent_dialog", "source_ref": "agent-7"});
        normalize_wire(&mut value);
        assert_eq!(value["source"]["kind"], json!("agent_dialog"));
        assert_eq!(value["source"]["agent_id"], json!("agent-7"));
    }

    #[test]
    fn normalizes_legacy_mandate_scope() {
        let mut value = json!({"id": "mand-1", "scope_kind": "task", "scope_id": "task-1"});
        normalize_wire(&mut value);
        assert_eq!(value["scope"]["kind"], json!("task"));
        assert_eq!(value["scope"]["task_id"], json!("task-1"));
    }

    #[test]
    fn replaces_null_arrays_recursively() {
        let mut value = json!({"request": {"affected_resources": null, "risks": null}, "deep": [{"members": null}]});
        normalize_wire(&mut value);
        assert_eq!(value["request"]["affected_resources"], json!([]));
        assert_eq!(value["request"]["risks"], json!([]));
        assert_eq!(value["deep"][0]["members"], json!([]));
    }

    #[test]
    fn keeps_current_shapes_untouched() {
        let mut value = json!({
            "current_version": "v3",
            "source": {"kind": "email"},
            "scope": {"kind": "task", "task_id": "t-1"},
            "affected_resources": ["x"]
        });
        let before = value.clone();
        normalize_wire(&mut value);
        assert_eq!(value, before);
    }
}
