//! Локальная политика исполнения (§10.7, §17.2): независима от серверных решений,
//! повторная проверка ДО исполнения, deny-by-default. Решение содержит причины.

use std::path::{Path, PathBuf};

use serde::{Deserialize, Serialize};
use serde_json::Value;

use protocol::execution::ToolRequest;

use crate::executor::compose::ComposeAction;
use crate::executor::docker::DockerAction;
use crate::executor::files::normalize;

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct PolicyReason {
    pub code: String,
    pub detail: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct PolicyDecision {
    pub allowed: bool,
    /// Операция требует явного решения пользователя (§10.5 п.4).
    pub require_human: bool,
    pub reasons: Vec<PolicyReason>,
}

impl PolicyDecision {
    fn deny(code: &str, detail: impl Into<String>) -> Self {
        Self {
            allowed: false,
            require_human: false,
            reasons: vec![PolicyReason {
                code: code.to_string(),
                detail: detail.into(),
            }],
        }
    }

    fn allow(require_human: bool, reasons: Vec<PolicyReason>) -> Self {
        Self {
            allowed: true,
            require_human,
            reasons,
        }
    }
}

/// Локальная политика узла. `Default` — deny-by-default: пустые allowlist-и означают,
/// что ни один инструмент, каталог, контейнер или хост не разрешён.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct LocalPolicy {
    pub allowed_tools: Vec<String>,
    pub allowed_working_dirs: Vec<PathBuf>,
    pub allowed_docker_containers: Vec<String>,
    pub allowed_compose_projects: Vec<String>,
    pub http_methods: Vec<String>,
    pub http_allowed_hosts: Vec<String>,
    pub http_allowed_ports: Vec<u16>,
    pub http_max_redirects: u32,
    pub http_timeout_seconds: u64,
    pub http_max_body_bytes: usize,
    pub max_timeout_seconds: u64,
    pub max_output_bytes: usize,
    /// Неограниченный shell выключен по умолчанию (§10.7).
    pub shell_allow_arbitrary: bool,
    pub shell_command_allowlist: Vec<String>,
}

impl Default for LocalPolicy {
    fn default() -> Self {
        Self {
            allowed_tools: Vec::new(),
            allowed_working_dirs: Vec::new(),
            allowed_docker_containers: Vec::new(),
            allowed_compose_projects: Vec::new(),
            http_methods: Vec::new(),
            http_allowed_hosts: Vec::new(),
            http_allowed_ports: Vec::new(),
            http_max_redirects: 0,
            http_timeout_seconds: 30,
            http_max_body_bytes: 2 * 1024 * 1024,
            max_timeout_seconds: 600,
            max_output_bytes: 256 * 1024,
            shell_allow_arbitrary: false,
            shell_command_allowlist: Vec::new(),
        }
    }
}

impl LocalPolicy {
    /// Разумная стартовая политика десктопа: известные read-only/безопасные команды,
    /// каталоги пользователя, loopback-HTTP. Всё остальное — deny.
    pub fn desktop_default() -> Self {
        let home = std::env::var("HOME")
            .map(PathBuf::from)
            .unwrap_or_else(|_| PathBuf::from("/"));
        let cwd = std::env::current_dir().unwrap_or_else(|_| home.clone());
        Self {
            allowed_tools: vec![
                "shell".into(),
                "docker".into(),
                "docker_compose".into(),
                "http".into(),
                "files".into(),
            ],
            allowed_working_dirs: vec![home, cwd],
            allowed_docker_containers: Vec::new(),
            allowed_compose_projects: Vec::new(),
            http_methods: vec!["GET".into(), "HEAD".into(), "POST".into()],
            http_allowed_hosts: vec!["127.0.0.1".into(), "localhost".into(), "*.local".into()],
            http_allowed_ports: vec![80, 443, 3000, 5173, 8000, 8080, 8443],
            http_max_redirects: 3,
            http_timeout_seconds: 30,
            http_max_body_bytes: 2 * 1024 * 1024,
            max_timeout_seconds: 600,
            max_output_bytes: 256 * 1024,
            shell_allow_arbitrary: false,
            shell_command_allowlist: vec![
                "ls".into(),
                "cat".into(),
                "echo".into(),
                "pwd".into(),
                "head".into(),
                "tail".into(),
                "grep".into(),
                "find".into(),
                "git".into(),
                "docker".into(),
                "npm".into(),
                "npx".into(),
                "node".into(),
                "cargo".into(),
                "rustc".into(),
                "uname".into(),
                "whoami".into(),
                "date".into(),
                "env".into(),
                "ps".into(),
                "sleep".into(),
            ],
        }
    }

    pub fn evaluate(&self, request: &ToolRequest) -> PolicyDecision {
        if !self.allowed_tools.iter().any(|t| t == &request.tool_id) {
            return PolicyDecision::deny(
                "tool_not_allowed",
                format!("инструмент `{}` не входит в allowlist узла", request.tool_id),
            );
        }
        if let Some(timeout) = request.timeout_seconds {
            if timeout > self.max_timeout_seconds {
                return PolicyDecision::deny(
                    "timeout_exceeded",
                    format!("таймаут {timeout}s превышает лимит {}s", self.max_timeout_seconds),
                );
            }
        }
        if let Some(dir) = request.working_directory.as_deref() {
            if let Err(detail) = self.check_dir(Path::new(dir)) {
                return detail;
            }
        }

        let mut human_reasons = Vec::new();
        let decision = match request.tool_id.as_str() {
            "shell" => self.check_shell(&request.arguments),
            "docker" => self.check_docker(&request.arguments),
            "docker_compose" => self.check_compose(request, &request.arguments),
            "http" => self.check_http(&request.arguments),
            "files" => self.check_files(&request.arguments),
            other => PolicyDecision::deny("tool_not_allowed", format!("неизвестный инструмент: {other}")),
        };
        if !decision.allowed {
            return decision;
        }
        let mut require_human = decision.require_human;
        if request
            .risk_context
            .as_ref()
            .and_then(|ctx| ctx.get("require_human"))
            .and_then(Value::as_bool)
            .unwrap_or(false)
            || request.requested_capabilities.iter().any(|c| c == "human_approval")
        {
            require_human = true;
            human_reasons.push(PolicyReason {
                code: "human_approval_required".into(),
                detail: "запрос помечен как требующий решения пользователя".into(),
            });
        }
        let mut reasons = decision.reasons;
        reasons.extend(human_reasons);
        PolicyDecision::allow(require_human, reasons)
    }

    fn check_dir(&self, dir: &Path) -> Result<(), PolicyDecision> {
        let normalized = normalize(dir).map_err(|e| {
            PolicyDecision::deny("invalid_arguments", format!("некорректный рабочий каталог: {e}"))
        })?;
        if self
            .allowed_working_dirs
            .iter()
            .any(|root| normalized.starts_with(root))
        {
            Ok(())
        } else {
            Err(PolicyDecision::deny(
                "working_dir_not_allowed",
                format!("каталог `{}` вне allowlist", normalized.display()),
            ))
        }
    }

    fn check_shell(&self, args: &Value) -> PolicyDecision {
        let Some(command) = args.get("command").and_then(Value::as_str) else {
            return PolicyDecision::deny("invalid_arguments", "shell: отсутствует `command`");
        };
        let first = command
            .split_whitespace()
            .next()
            .unwrap_or_default()
            .rsplit('/')
            .next()
            .unwrap_or_default();
        if first.is_empty() {
            return PolicyDecision::deny("invalid_arguments", "shell: пустая команда");
        }
        if self.shell_allow_arbitrary {
            return PolicyDecision::allow(
                true,
                vec![PolicyReason {
                    code: "arbitrary_shell".into(),
                    detail: "неограниченный shell требует решения пользователя".into(),
                }],
            );
        }
        if self
            .shell_command_allowlist
            .iter()
            .any(|allowed| allowed == first)
        {
            PolicyDecision::allow(false, Vec::new())
        } else {
            PolicyDecision::deny(
                "command_not_allowed",
                format!("команда `{first}` не входит в allowlist shell"),
            )
        }
    }

    fn check_docker(&self, args: &Value) -> PolicyDecision {
        let Some(action) = args.get("action").and_then(Value::as_str) else {
            return PolicyDecision::deny("invalid_arguments", "docker: отсутствует `action`");
        };
        if DockerAction::parse(action).is_none() {
            return PolicyDecision::deny("invalid_arguments", format!("docker: неизвестное действие `{action}`"));
        }
        if action == "ps" {
            return PolicyDecision::allow(false, Vec::new());
        }
        let Some(container) = args.get("container").and_then(Value::as_str) else {
            return PolicyDecision::deny("invalid_arguments", "docker: отсутствует `container`");
        };
        if !self
            .allowed_docker_containers
            .iter()
            .any(|c| c == container)
        {
            return PolicyDecision::deny(
                "container_not_allowed",
                format!("контейнер `{container}` не входит в allowlist"),
            );
        }
        if action == "exec" {
            let command = args.get("command").and_then(Value::as_str).unwrap_or_default();
            if command.trim().is_empty() {
                return PolicyDecision::deny("invalid_arguments", "docker exec: отсутствует `command`");
            }
            let first = command.split_whitespace().next().unwrap_or_default();
            if !self.shell_allow_arbitrary
                && !self.shell_command_allowlist.iter().any(|a| a == first)
            {
                return PolicyDecision::deny(
                    "command_not_allowed",
                    format!("команда `{first}` не входит в allowlist для exec"),
                );
            }
        }
        PolicyDecision::allow(false, Vec::new())
    }

    fn check_compose(&self, request: &ToolRequest, args: &Value) -> PolicyDecision {
        let Some(action) = args.get("action").and_then(Value::as_str) else {
            return PolicyDecision::deny("invalid_arguments", "compose: отсутствует `action`");
        };
        if ComposeAction::parse(action).is_none() {
            return PolicyDecision::deny("invalid_arguments", format!("compose: неизвестное действие `{action}`"));
        }
        let dir = args
            .get("directory")
            .and_then(Value::as_str)
            .map(PathBuf::from)
            .or_else(|| request.working_directory.as_ref().map(PathBuf::from));
        let Some(dir) = dir else {
            return PolicyDecision::deny("invalid_arguments", "compose: не указан каталог проекта");
        };
        if let Err(decision) = self.check_dir(&dir) {
            return decision;
        }
        if !self.allowed_compose_projects.is_empty() {
            let name = dir.file_name().map(|n| n.to_string_lossy().to_string()).unwrap_or_default();
            if !self.allowed_compose_projects.iter().any(|p| p == &name) {
                return PolicyDecision::deny(
                    "project_not_allowed",
                    format!("проект `{name}` не входит в allowlist"),
                );
            }
        }
        PolicyDecision::allow(false, Vec::new())
    }

    fn check_http(&self, args: &Value) -> PolicyDecision {
        let Some(method) = args.get("method").and_then(Value::as_str) else {
            return PolicyDecision::deny("invalid_arguments", "http: отсутствует `method`");
        };
        if !self.http_methods.iter().any(|m| m.eq_ignore_ascii_case(method)) {
            return PolicyDecision::deny("method_not_allowed", format!("метод `{method}` не разрешён"));
        }
        let Some(url) = args.get("url").and_then(Value::as_str) else {
            return PolicyDecision::deny("invalid_arguments", "http: отсутствует `url`");
        };
        let Some((scheme, rest)) = url.split_once("://") else {
            return PolicyDecision::deny("invalid_arguments", format!("некорректный URL: {url}"));
        };
        if !scheme.eq_ignore_ascii_case("http") && !scheme.eq_ignore_ascii_case("https") {
            return PolicyDecision::deny("scheme_not_allowed", format!("схема `{scheme}` не поддерживается"));
        }
        let authority = rest.split('/').next().unwrap_or_default();
        let (host, port) = match authority.rsplit_once(':') {
            Some((host, port)) => {
                let Some(port) = port.parse::<u16>().ok() else {
                    return PolicyDecision::deny("invalid_arguments", format!("некорректный порт в {url}"));
                };
                (host.to_string(), port)
            }
            None => {
                let default = if scheme.eq_ignore_ascii_case("https") { 443 } else { 80 };
                (authority.to_string(), default)
            }
        };
        let host_ok = self.http_allowed_hosts.iter().any(|pattern| {
            let pattern = pattern.to_ascii_lowercase();
            let host = host.to_ascii_lowercase();
            match pattern.strip_prefix("*.") {
                Some(suffix) => host.ends_with(suffix) && host.len() > suffix.len(),
                None => pattern == "*" || pattern == host,
            }
        });
        if !host_ok {
            return PolicyDecision::deny("host_not_allowed", format!("хост `{host}` не разрешён"));
        }
        if !self.http_allowed_ports.contains(&port) {
            return PolicyDecision::deny("port_not_allowed", format!("порт `{port}` не разрешён"));
        }
        if let Some(redirects) = args.get("max_redirects").and_then(Value::as_u64) {
            if redirects > u64::from(self.http_max_redirects) {
                return PolicyDecision::deny(
                    "redirects_exceeded",
                    format!("редиректы {redirects} превышают лимит {}", self.http_max_redirects),
                );
            }
        }
        PolicyDecision::allow(false, Vec::new())
    }

    fn check_files(&self, args: &Value) -> PolicyDecision {
        let Some(action) = args.get("action").and_then(Value::as_str) else {
            return PolicyDecision::deny("invalid_arguments", "files: отсутствует `action`");
        };
        if !matches!(action, "read" | "write" | "append" | "list") {
            return PolicyDecision::deny("invalid_arguments", format!("files: неизвестное действие `{action}`"));
        }
        let Some(path) = args.get("path").and_then(Value::as_str) else {
            return PolicyDecision::deny("invalid_arguments", "files: отсутствует `path`");
        };
        if let Err(decision) = self.check_dir(Path::new(path)) {
            return decision;
        }
        if matches!(action, "write" | "append") {
            let content_len = args
                .get("content")
                .and_then(Value::as_str)
                .map(str::len)
                .unwrap_or(0);
            if content_len > self.max_output_bytes {
                return PolicyDecision::deny(
                    "output_limit_exceeded",
                    format!("размер записи {content_len} байт превышает лимит {}", self.max_output_bytes),
                );
            }
        }
        PolicyDecision::allow(false, Vec::new())
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use chrono::Utc;
    use protocol::ids::{AgentId, ExecutionNodeId, ToolRequestId};
    use serde_json::json;

    fn make_request(tool: &str, args: Value, wd: Option<&str>) -> ToolRequest {
        let hash = ToolRequest::compute_payload_hash(tool, "1.0", &args, wd);
        ToolRequest {
            request_id: ToolRequestId::new("req-1"),
            task_id: None,
            saga_id: None,
            agent_id: AgentId::new("agent-1"),
            supervisor_context_id: None,
            node_id: ExecutionNodeId::new("node-1"),
            tool_id: tool.into(),
            tool_version: "1.0".into(),
            arguments: args,
            working_directory: wd.map(str::to_string),
            requested_resources: vec![],
            expected_effects: vec![],
            expected_result_schema: None,
            risk_context: None,
            requested_capabilities: vec![],
            timeout_seconds: None,
            expiration: None,
            payload_hash: hash,
            created_at: Utc::now(),
        }
    }

    fn permissive() -> LocalPolicy {
        LocalPolicy {
            allowed_tools: vec![
                "shell".into(),
                "docker".into(),
                "docker_compose".into(),
                "http".into(),
                "files".into(),
            ],
            allowed_working_dirs: vec![PathBuf::from("/work")],
            allowed_docker_containers: vec!["app".into()],
            allowed_compose_projects: vec!["myproj".into()],
            http_methods: vec!["GET".into(), "POST".into()],
            http_allowed_hosts: vec!["127.0.0.1".into(), "*.internal".into()],
            http_allowed_ports: vec![80, 8080],
            http_max_redirects: 2,
            http_timeout_seconds: 5,
            http_max_body_bytes: 1024,
            max_timeout_seconds: 60,
            max_output_bytes: 1024,
            shell_allow_arbitrary: false,
            shell_command_allowlist: vec!["echo".into(), "ls".into()],
        }
    }

    #[test]
    fn default_policy_denies_everything() {
        let policy = LocalPolicy::default();
        let req = make_request("shell", json!({"command": "echo hi"}), None);
        let decision = policy.evaluate(&req);
        assert!(!decision.allowed);
        assert_eq!(decision.reasons[0].code, "tool_not_allowed");
    }

    #[test]
    fn denies_unknown_tool() {
        let decision = permissive().evaluate(&make_request("browser", json!({}), None));
        assert!(!decision.allowed);
        assert_eq!(decision.reasons[0].code, "tool_not_allowed");
    }

    #[test]
    fn allows_shell_command_in_allowlist() {
        let decision =
            permissive().evaluate(&make_request("shell", json!({"command": "echo hi"}), Some("/work")));
        assert!(decision.allowed);
        assert!(!decision.require_human);
    }

    #[test]
    fn denies_shell_command_outside_allowlist() {
        let decision =
            permissive().evaluate(&make_request("shell", json!({"command": "rm -rf /"}), Some("/work")));
        assert!(!decision.allowed);
        assert_eq!(decision.reasons[0].code, "command_not_allowed");
    }

    #[test]
    fn arbitrary_shell_requires_human_when_enabled() {
        let mut policy = permissive();
        policy.shell_allow_arbitrary = true;
        let decision =
            policy.evaluate(&make_request("shell", json!({"command": "anything --go"}), Some("/work")));
        assert!(decision.allowed);
        assert!(decision.require_human);
    }

    #[test]
    fn denies_missing_or_invalid_arguments() {
        let policy = permissive();
        assert_eq!(
            policy.evaluate(&make_request("shell", json!({}), None)).reasons[0].code,
            "invalid_arguments"
        );
        assert_eq!(
            policy
                .evaluate(&make_request("files", json!({"action": "chmod"}), None))
                .reasons[0]
                .code,
            "invalid_arguments"
        );
    }

    #[test]
    fn denies_working_dir_outside_allowlist() {
        let decision =
            permissive().evaluate(&make_request("shell", json!({"command": "echo hi"}), Some("/etc")));
        assert!(!decision.allowed);
        assert_eq!(decision.reasons[0].code, "working_dir_not_allowed");
    }

    #[test]
    fn denies_timeout_over_limit() {
        let mut req = make_request("shell", json!({"command": "echo hi"}), Some("/work"));
        req.timeout_seconds = Some(3600);
        let decision = permissive().evaluate(&req);
        assert!(!decision.allowed);
        assert_eq!(decision.reasons[0].code, "timeout_exceeded");
    }

    #[test]
    fn docker_container_allowlist() {
        let policy = permissive();
        let allowed = policy.evaluate(&make_request("docker", json!({"action": "logs", "container": "app"}), None));
        assert!(allowed.allowed);
        let denied = policy.evaluate(&make_request("docker", json!({"action": "stop", "container": "db"}), None));
        assert!(!denied.allowed);
        assert_eq!(denied.reasons[0].code, "container_not_allowed");
        let ps = policy.evaluate(&make_request("docker", json!({"action": "ps"}), None));
        assert!(ps.allowed);
    }

    #[test]
    fn docker_exec_command_allowlist() {
        let policy = permissive();
        let ok = policy.evaluate(&make_request(
            "docker",
            json!({"action": "exec", "container": "app", "command": "ls -la"}),
            None,
        ));
        assert!(ok.allowed);
        let denied = policy.evaluate(&make_request(
            "docker",
            json!({"action": "exec", "container": "app", "command": "nc -e /bin/sh evil"}),
            None,
        ));
        assert!(!denied.allowed);
    }

    #[test]
    fn compose_project_allowlist() {
        let policy = permissive();
        let ok = policy.evaluate(&make_request(
            "docker_compose",
            json!({"action": "up", "directory": "/work/myproj"}),
            None,
        ));
        assert!(ok.allowed);
        let denied = policy.evaluate(&make_request(
            "docker_compose",
            json!({"action": "up", "directory": "/work/other"}),
            None,
        ));
        assert!(!denied.allowed);
        assert_eq!(denied.reasons[0].code, "project_not_allowed");
    }

    #[test]
    fn http_method_host_port_and_redirects() {
        let policy = permissive();
        let ok = policy.evaluate(&make_request(
            "http",
            json!({"method": "GET", "url": "http://127.0.0.1:8080/health"}),
            None,
        ));
        assert!(ok.allowed);

        let method = policy.evaluate(&make_request(
            "http",
            json!({"method": "DELETE", "url": "http://127.0.0.1:8080/x"}),
            None,
        ));
        assert_eq!(method.reasons[0].code, "method_not_allowed");

        let host = policy.evaluate(&make_request(
            "http",
            json!({"method": "GET", "url": "http://evil.com/"}),
            None,
        ));
        assert_eq!(host.reasons[0].code, "host_not_allowed");

        let port = policy.evaluate(&make_request(
            "http",
            json!({"method": "GET", "url": "http://127.0.0.1:22/"}),
            None,
        ));
        assert_eq!(port.reasons[0].code, "port_not_allowed");

        let redirects = policy.evaluate(&make_request(
            "http",
            json!({"method": "GET", "url": "http://127.0.0.1:80/x", "max_redirects": 9}),
            None,
        ));
        assert_eq!(redirects.reasons[0].code, "redirects_exceeded");
    }

    #[test]
    fn files_paths_and_write_limits() {
        let policy = permissive();
        let ok = policy.evaluate(&make_request(
            "files",
            json!({"action": "read", "path": "/work/notes.txt"}),
            None,
        ));
        assert!(ok.allowed);

        let denied = policy.evaluate(&make_request(
            "files",
            json!({"action": "read", "path": "/etc/passwd"}),
            None,
        ));
        assert_eq!(denied.reasons[0].code, "working_dir_not_allowed");

        let big = policy.evaluate(&make_request(
            "files",
            json!({"action": "write", "path": "/work/big.bin", "content": "x".repeat(4096)}),
            None,
        ));
        assert_eq!(big.reasons[0].code, "output_limit_exceeded");
    }

    #[test]
    fn human_required_by_risk_context() {
        let mut req = make_request("shell", json!({"command": "echo hi"}), Some("/work"));
        req.risk_context = Some(json!({"require_human": true}));
        let decision = permissive().evaluate(&req);
        assert!(decision.allowed);
        assert!(decision.require_human);
        assert!(decision
            .reasons
            .iter()
            .any(|r| r.code == "human_approval_required"));
    }
}
