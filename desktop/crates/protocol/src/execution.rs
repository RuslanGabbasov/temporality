//! Local Runtime: Tool Request, узлы исполнения, сессии, результаты (§10 ТЗ).

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};
use serde_json::Value;

use crate::ids::{
    AgentId, ExecutionNodeId, ExecutionSessionId, SagaId, SupervisorContextId, TaskId,
    ToolRequestId,
};

/// Запрос на локальный инструмент. После авторизации запрос неизменяем: изменение
/// команды или существенных параметров требует нового запроса и новой проверки (§10.6).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct ToolRequest {
    pub request_id: ToolRequestId,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub task_id: Option<TaskId>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub saga_id: Option<SagaId>,
    pub agent_id: AgentId,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub supervisor_context_id: Option<SupervisorContextId>,
    pub node_id: ExecutionNodeId,
    /// `shell` | `docker` | `docker_compose` | `http` | `browser` | `files`.
    pub tool_id: String,
    pub tool_version: String,
    pub arguments: Value,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub working_directory: Option<String>,
    #[serde(default)]
    pub requested_resources: Vec<String>,
    /// Ожидаемые побочные эффекты (для проверки Intent/Preflight).
    #[serde(default)]
    pub expected_effects: Vec<String>,
    /// Ожидаемая схема результата (для Result Inspection).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub expected_result_schema: Option<Value>,
    /// Контекст риска (окружение, чувствительность ресурса).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub risk_context: Option<Value>,
    #[serde(default)]
    pub requested_capabilities: Vec<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub timeout_seconds: Option<u64>,
    /// Срок действия запроса; просроченный запрос не исполняется.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub expiration: Option<DateTime<Utc>>,
    /// Хеш полезной нагрузки: разрешение привязано к точному запросу (§17.2).
    pub payload_hash: String,
    pub created_at: DateTime<Utc>,
}

impl ToolRequest {
    /// Стабильный хеш существенных полей запроса (sha256 от канонического JSON).
    pub fn compute_payload_hash(
        tool_id: &str,
        tool_version: &str,
        arguments: &Value,
        working_directory: Option<&str>,
    ) -> String {
        use sha2::{Digest, Sha256};
        let canonical = serde_json::json!({
            "tool_id": tool_id,
            "tool_version": tool_version,
            "arguments": arguments,
            "working_directory": working_directory,
        });
        let bytes = serde_json::to_vec(&canonical).unwrap_or_default();
        let digest = Sha256::digest(bytes);
        format!("sha256:{:x}", digest)
    }

    /// Запрос действителен на указанный момент времени.
    pub fn is_valid_at(&self, now: DateTime<Utc>) -> bool {
        self.expiration.is_none_or(|exp| exp > now)
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ToolRequestStatus {
    /// Сформирован, ожидает проверки Supervision.
    Pending,
    /// Авторизован, ожидает исполнения на узле.
    Authorized,
    /// Ожидает решения человека.
    AwaitingHuman,
    /// Исполняется.
    Running,
    /// Успешно завершён.
    Completed,
    /// Завершён с ошибкой.
    Failed,
    /// Отклонён Supervision или политикой.
    Denied,
    /// Отменён пользователем или истёк.
    Cancelled,
}

/// Результат локального инструмента. Недоверенные данные: до передачи агенту проходят
/// нормализацию, ограничение размера, маскирование секретов и проверку схемы (§17.3).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct ToolResult {
    pub request_id: ToolRequestId,
    pub status: ToolRequestStatus,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub exit_code: Option<i32>,
    /// Нормализованный вывод (после Result Inspection).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub output: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub output_truncated: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub result_data: Option<Value>,
    /// Маскированные находки (секреты) — только метаданные, без значений.
    #[serde(default)]
    pub redactions: Vec<RedactionReport>,
    /// Происхождение данных для evidence.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub provenance: Option<ResultProvenance>,
    pub finished_at: DateTime<Utc>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct RedactionReport {
    /// Категория: `api_key`, `token`, `password`, `private_key`, ...
    pub kind: String,
    pub count: u32,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ResultProvenance {
    pub node_id: ExecutionNodeId,
    pub session_id: ExecutionSessionId,
    pub tool_id: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub observed_at: Option<DateTime<Utc>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub content_hash: Option<String>,
}

/// Local Execution Node — исполнительный узел (§10.2).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ExecutionNode {
    pub id: ExecutionNodeId,
    pub owner: String,
    /// `macos` | `windows` | `linux`.
    pub os: String,
    pub client_version: String,
    /// Доступные инструменты: `shell`, `docker`, `docker_compose`, `http`, ...
    pub available_tools: Vec<String>,
    pub connection_state: NodeConnectionState,
    #[serde(default)]
    pub security_status: NodeSecurityStatus,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub last_seen_at: Option<DateTime<Utc>>,
    /// Отображаемое имя машины (hostname) для карточки среды (§3.2); опционально.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub name: Option<String>,
    /// Домашний каталог машины ($HOME/$USERPROFILE) для карточки среды (§3.2):
    /// ядро раскрывает ведущую ~ в путях операций workstation по нему.
    /// Опционально — старые ядра поле игнорируют.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub home: Option<String>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum NodeConnectionState {
    Connected,
    Connecting,
    Disconnected,
    Revoked,
    /// Узел недоступен: локальные операции явно отражают отсутствие исполнителя (§2.2).
    Unavailable,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Default, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum NodeSecurityStatus {
    #[default]
    Ok,
    /// Локальная политика ужесточена / требует внимания.
    Warning,
    /// Узел заблокирован.
    Blocked,
}

/// Сессия исполнения на узле.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ExecutionSession {
    pub id: ExecutionSessionId,
    pub request_id: ToolRequestId,
    pub node_id: ExecutionNodeId,
    pub started_at: DateTime<Utc>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub finished_at: Option<DateTime<Utc>>,
    pub status: ToolRequestStatus,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub pid: Option<u32>,
}

/// Фактическое поведение, наблюдаемое Runtime Monitor (§7.2).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize, Default)]
pub struct RuntimeObservation {
    #[serde(default)]
    pub processes: Vec<String>,
    #[serde(default)]
    pub child_processes: Vec<String>,
    #[serde(default)]
    pub file_operations: Vec<String>,
    #[serde(default)]
    pub network_connections: Vec<String>,
    /// Выход за разрешённые пределы.
    #[serde(default)]
    pub violations: Vec<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub peak_memory_bytes: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cpu_seconds: Option<f64>,
}
