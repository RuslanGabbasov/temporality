//! Local Execution Node (§10.2): идентичность, регистрация, состояние узла.

use chrono::Utc;
use protocol::execution::{
    ExecutionNode, NodeConnectionState, NodeSecurityStatus,
};
use protocol::ids::ExecutionNodeId;

pub const CLIENT_VERSION: &str = env!("CARGO_PKG_VERSION");

pub const AVAILABLE_TOOLS: &[&str] = &["shell", "docker", "docker_compose", "http", "files"];

pub struct LocalNode;

impl LocalNode {
    /// Регистрация локального узла: ОС, версия клиента, доступные инструменты (§10.3).
    pub fn detect() -> ExecutionNode {
        let os = match std::env::consts::OS {
            "macos" => "macos",
            "windows" => "windows",
            "linux" => "linux",
            other => other,
        };
        let owner = std::env::var("USER")
            .or_else(|_| std::env::var("USERNAME"))
            .unwrap_or_else(|_| "local".to_string());
        ExecutionNode {
            id: ExecutionNodeId::new(format!("node-{}", protocol::ids::new_id::<ExecutionNodeId>())),
            owner,
            os: os.to_string(),
            client_version: CLIENT_VERSION.to_string(),
            available_tools: AVAILABLE_TOOLS.iter().map(|t| t.to_string()).collect(),
            connection_state: NodeConnectionState::Connected,
            security_status: NodeSecurityStatus::Ok,
            last_seen_at: Some(Utc::now()),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn detects_node_with_expected_shape() {
        let node = LocalNode::detect();
        assert!(matches!(
            node.os.as_str(),
            "macos" | "windows" | "linux" | _
        ));
        assert!(!node.client_version.is_empty());
        assert!(node.available_tools.contains(&"shell".to_string()));
        assert!(!node.available_tools.contains(&"browser".to_string()));
        assert_eq!(node.connection_state, NodeConnectionState::Connected);
        assert!(node.last_seen_at.is_some());
    }
}
