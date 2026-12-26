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
    ///
    /// Идентичность узла стабильна между запусками: id назначает снаружи
    /// хранимая installation identity (state.rs) — случайный id на каждый
    /// запуск создавал бы новую среду в реестре при каждом старте (§3.2).
    pub fn detect_with_id(id: ExecutionNodeId) -> ExecutionNode {
        let os = match std::env::consts::OS {
            "macos" => "macos",
            "windows" => "windows",
            "linux" => "linux",
            other => other,
        };
        let owner = std::env::var("USER")
            .or_else(|_| std::env::var("USERNAME"))
            .unwrap_or_else(|_| "local".to_string());
        // Домашний каталог для карточки среды (§3.2): ядро по нему раскрывает
        // ведущую ~ в путях операций workstation, агент не выдумывает $HOME.
        let home = std::env::var("HOME")
            .or_else(|_| std::env::var("USERPROFILE"))
            .ok()
            .map(|value| value.trim().to_owned())
            .filter(|value| !value.is_empty());
        ExecutionNode {
            id,
            owner,
            os: os.to_string(),
            client_version: CLIENT_VERSION.to_string(),
            available_tools: AVAILABLE_TOOLS.iter().map(|t| t.to_string()).collect(),
            connection_state: NodeConnectionState::Connected,
            security_status: NodeSecurityStatus::Ok,
            last_seen_at: Some(Utc::now()),
            name: machine_name(),
            home,
        }
    }

    /// Регистрация с случайным id: для тестов и случаев без installation
    /// identity (боевой путь — detect_with_id со стабильным id).
    pub fn detect() -> ExecutionNode {
        Self::detect_with_id(ExecutionNodeId::new(format!(
            "node-{}",
            protocol::ids::new_id::<ExecutionNodeId>()
        )))
    }
}

/// machine_name — hostname машины для отображения (best-effort, без новых
/// зависимостей: переменная окружения → команда hostname → None).
fn machine_name() -> Option<String> {
    for var in ["HOSTNAME", "COMPUTERNAME"] {
        if let Ok(name) = std::env::var(var) {
            let name = name.trim();
            if !name.is_empty() {
                return Some(name.to_owned());
            }
        }
    }
    std::process::Command::new("hostname")
        .output()
        .ok()
        .and_then(|out| String::from_utf8(out.stdout).ok())
        .map(|name| name.trim().to_owned())
        .filter(|name| !name.is_empty())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn detect_with_id_keeps_stable_identity() {
        let node = LocalNode::detect_with_id(ExecutionNodeId::new("node-stable-1"));
        assert_eq!(node.id.as_str(), "node-stable-1");
        assert!(matches!(node.os.as_str(), "macos" | "windows" | "linux" | _));
        // Имя машины — best-effort: значение или None, но паники нет.
        if let Some(name) = node.name {
            assert!(!name.trim().is_empty());
        }
    }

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
        // Домашний каталог — best-effort: HOME/USERPROFILE или None, но не
        // пустая строка (пустой home у ядра означает «неизвестно»).
        if let Some(home) = node.home {
            assert!(!home.trim().is_empty());
        }
    }
}
