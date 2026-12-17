//! Сессии исполнения (§10.5): журнал операций, отмена, таймауты, восстановление после
//! аварийного завершения. Оркестрация Tool Request → локальная политика → исполнитель →
//! Runtime Monitor → Result Inspection → передача результата.

use std::collections::HashMap;
use std::path::PathBuf;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use chrono::{DateTime, Utc};
use protocol::events::ExecutionStreamChunk;
use protocol::execution::{
    ExecutionNode, ExecutionSession, RuntimeObservation, ToolRequest, ToolRequestStatus,
    ToolResult,
};
use protocol::ids::{ExecutionSessionId, ToolRequestId};
use serde_json::{json, Value};
use thiserror::Error;
use tokio::sync::mpsc::Sender;

use crate::executor::compose::{self, ComposeAction};
use crate::executor::docker::{self, DockerAction};
use crate::executor::files::{self, FileOp};
use crate::executor::http::{self, HttpError, HttpLimits, HttpRequestSpec};
use crate::executor::shell::{self, ShellCommand};
use crate::executor::{CancelToken, ExecOutput, OutputChunk, OutputStream, RunLimits};
use crate::inspect::{build_tool_result, HandoffState, InspectionSummary, ResultInspector};
use crate::monitor::RuntimeMonitor;
use crate::node::LocalNode;
use crate::policy::{LocalPolicy, PolicyDecision};
use crate::tool_request::{
    self, HumanDecision, HumanVerdict, LifecycleError, ToolRequestLifecycle,
};

#[derive(Debug, Error)]
pub enum RunError {
    #[error("{0}")]
    InvalidRequest(String),
    #[error("запрос уже исполняется")]
    AlreadyRunning,
    #[error("внутренняя ошибка: {0}")]
    Internal(String),
}

/// Полная запись сессии: lifecycle, журнал, наблюдения, результат, передача.
#[derive(Debug, Clone)]
pub struct SessionRecord {
    pub session: ExecutionSession,
    pub request: ToolRequest,
    pub lifecycle: ToolRequestLifecycle,
    pub decision: Option<PolicyDecision>,
    pub human: Option<HumanDecision>,
    pub observation: RuntimeObservation,
    pub result: Option<ToolResult>,
    pub handoff: HandoffState,
    pub journal: Vec<String>,
}

impl SessionRecord {
    fn new(request: ToolRequest, node_id: &protocol::ids::ExecutionNodeId, now: DateTime<Utc>) -> Self {
        let session_id = protocol::ids::new_id::<ExecutionSessionId>();
        let session = ExecutionSession {
            id: session_id,
            request_id: request.request_id.clone(),
            node_id: node_id.clone(),
            started_at: now,
            finished_at: None,
            status: ToolRequestStatus::Pending,
            pid: None,
        };
        Self {
            session,
            lifecycle: ToolRequestLifecycle::new(request.clone()),
            request,
            decision: None,
            human: None,
            observation: RuntimeObservation::default(),
            result: None,
            handoff: HandoffState::Pending,
            journal: vec![format!("[{now}] запрос принят")],
        }
    }

    fn transition(&mut self, to: ToolRequestStatus) -> Result<(), LifecycleError> {
        self.lifecycle.transition(to)?;
        self.session.status = to;
        Ok(())
    }

    fn note(&mut self, message: impl Into<String>) {
        self.journal.push(format!("[{}] {}", Utc::now(), message.into()));
    }
}

#[derive(Default)]
struct ServiceState {
    sessions: Vec<SessionRecord>,
    running: HashMap<String, CancelToken>,
}

impl ServiceState {
    fn index_of(&self, request_id: &str) -> Option<usize> {
        self.sessions
            .iter()
            .position(|rec| rec.session.request_id.as_str() == request_id)
    }
}

/// Local Runtime: сервис исполнения Tool Request на узле пользователя.
pub struct LocalRuntimeService {
    node: ExecutionNode,
    policy: LocalPolicy,
    inspector: ResultInspector,
    state: Mutex<ServiceState>,
    seq: Arc<AtomicU64>,
}

impl LocalRuntimeService {
    pub fn new(policy: LocalPolicy) -> Self {
        Self::with_node(policy, LocalNode::detect(), ResultInspector::default())
    }

    /// Сервис с заранее определённым узлом: боевой путь передаёт узел со
    /// стабильным id installation identity (см. node.rs, §3.2).
    pub fn new_with_node(policy: LocalPolicy, node: ExecutionNode) -> Self {
        Self::with_node(policy, node, ResultInspector::default())
    }

    pub fn with_node(policy: LocalPolicy, node: ExecutionNode, inspector: ResultInspector) -> Self {
        Self {
            node,
            policy,
            inspector,
            state: Mutex::new(ServiceState::default()),
            seq: Arc::new(AtomicU64::new(0)),
        }
    }

    pub fn node(&self) -> ExecutionNode {
        self.node.clone()
    }

    pub fn policy(&self) -> &LocalPolicy {
        &self.policy
    }

    pub fn sessions(&self) -> Vec<ExecutionSession> {
        self.state
            .lock()
            .unwrap()
            .sessions
            .iter()
            .map(|rec| rec.session.clone())
            .collect()
    }

    pub fn record(&self, request_id: &str) -> Option<SessionRecord> {
        let state = self.state.lock().unwrap();
        state
            .sessions
            .iter()
            .find(|rec| rec.session.request_id.as_str() == request_id)
            .cloned()
    }

    pub fn journal(&self, request_id: &str) -> Vec<String> {
        self.record(request_id)
            .map(|rec| rec.journal)
            .unwrap_or_default()
    }

    /// Немедленная остановка операции (§17.2).
    pub fn cancel(&self, request_id: &str) -> bool {
        let mut state = self.state.lock().unwrap();
        if let Some(token) = state.running.get(request_id) {
            token.cancel();
            return true;
        }
        if let Some(idx) = state.index_of(request_id) {
            let rec = &mut state.sessions[idx];
            if !tool_request::is_terminal(rec.session.status) {
                rec.note("операция отменена пользователем");
                let _ = rec.transition(ToolRequestStatus::Cancelled);
                rec.session.finished_at = Some(Utc::now());
                return true;
            }
        }
        false
    }

    /// Восстановление после аварийного завершения клиента: незавершённые операции
    /// помечаются корректно, записи (серверное состояние) не теряются.
    pub fn recover_interrupted(&self) -> usize {
        let now = Utc::now();
        let mut state = self.state.lock().unwrap();
        let mut recovered = 0;
        for rec in &mut state.sessions {
            if tool_request::is_terminal(rec.session.status) {
                continue;
            }
            rec.note(
                "восстановление после аварийного завершения: операция не завершена на узле; серверное состояние сохранено",
            );
            let target = if rec.session.status == ToolRequestStatus::Running {
                ToolRequestStatus::Failed
            } else {
                ToolRequestStatus::Cancelled
            };
            let _ = rec.transition(target);
            rec.session.finished_at = Some(now);
            recovered += 1;
        }
        recovered
    }

    /// Асинхронный запуск: валидация синхронно (отказ — сразу), исполнение в фоне.
    pub fn begin_execution(
        self: Arc<Self>,
        request: ToolRequest,
        human: Option<HumanDecision>,
        tx: Sender<ExecutionStreamChunk>,
    ) -> Result<ExecutionSession, RunError> {
        let now = Utc::now();
        tool_request::validate_request(&request, now)
            .map_err(|e| RunError::InvalidRequest(e.to_string()))?;
        let snapshot = {
            let mut state = self.state.lock().unwrap();
            match state.index_of(request.request_id.as_str()) {
                Some(idx) => {
                    let rec = &mut state.sessions[idx];
                    if tool_request::is_terminal(rec.session.status) {
                        return Err(RunError::InvalidRequest(
                            "запрос уже завершён; требуется новый запрос".into(),
                        ));
                    }
                    if rec.session.status == ToolRequestStatus::Running {
                        return Err(RunError::AlreadyRunning);
                    }
                    tool_request::verify_authorization_binding(&rec.request, &request)
                        .map_err(|e| RunError::InvalidRequest(e.to_string()))?;
                    rec.session.clone()
                }
                None => {
                    let rec = SessionRecord::new(request.clone(), &self.node.id, now);
                    let snapshot = rec.session.clone();
                    state.sessions.push(rec);
                    snapshot
                }
            }
        };
        tokio::spawn(async move {
            let _ = self.run(request, human, &tx).await;
        });
        Ok(snapshot)
    }

    /// Полный жизненный цикл одного Tool Request (§10.5, 14 шагов схематично).
    pub async fn run(
        &self,
        request: ToolRequest,
        human: Option<HumanDecision>,
        tx: &Sender<ExecutionStreamChunk>,
    ) -> Result<ToolResult, RunError> {
        let now = Utc::now();
        let request_id = request.request_id.clone();

        // Регистрация сессии + повторная проверка неизменяемости запроса.
        let session_id = {
            let mut state = self.state.lock().unwrap();
            match state.index_of(request_id.as_str()) {
                Some(idx) => {
                    let rec = &mut state.sessions[idx];
                    if tool_request::is_terminal(rec.session.status) {
                        return Err(RunError::InvalidRequest(
                            "запрос уже завершён; требуется новый запрос".into(),
                        ));
                    }
                    if rec.session.status == ToolRequestStatus::Running {
                        return Err(RunError::AlreadyRunning);
                    }
                    tool_request::verify_authorization_binding(&rec.request, &request)
                        .map_err(|e| {
                            rec.note(format!("запрос отклонён: {e}"));
                            RunError::InvalidRequest(e.to_string())
                        })?;
                    rec.session.id.clone()
                }
                None => {
                    let rec = SessionRecord::new(request.clone(), &self.node.id, now);
                    let session_id = rec.session.id.clone();
                    state.sessions.push(rec);
                    session_id
                }
            }
        };

        if let Err(e) = tool_request::validate_request(&request, now) {
            self.mark_rejected(&request_id, &e.to_string());
            self.emit(tx, &request_id, &session_id, "status", json!({
                "kind": "error",
                "message": e.to_string(),
            }))
            .await;
            return Err(RunError::InvalidRequest(e.to_string()));
        }

        // Авторизация: разрешение запечатывается за точным запросом.
        {
            let mut state = self.state.lock().unwrap();
            if let Some(idx) = state.index_of(request_id.as_str()) {
                let rec = &mut state.sessions[idx];
                if rec.lifecycle.status() == ToolRequestStatus::Pending {
                    rec.lifecycle
                        .authorize(now)
                        .map_err(|e| RunError::InvalidRequest(e.to_string()))?;
                    rec.session.status = ToolRequestStatus::Authorized;
                    rec.note("запрос авторизован, хеш запечатан");
                }
            }
        }
        self.emit_lifecycle(tx, &request_id, &session_id, ToolRequestStatus::Authorized, "авторизован")
            .await;

        // Локальная политика: повторная проверка ДО исполнения (§17.2).
        let decision = self.policy.evaluate(&request);
        self.emit(tx, &request_id, &session_id, "status", json!({
            "kind": "policy",
            "allowed": decision.allowed,
            "require_human": decision.require_human,
            "reasons": decision.reasons,
        }))
        .await;
        {
            let mut state = self.state.lock().unwrap();
            if let Some(idx) = state.index_of(request_id.as_str()) {
                let rec = &mut state.sessions[idx];
                rec.decision = Some(decision.clone());
                rec.note(format!(
                    "локальная политика: {}",
                    if decision.allowed { "разрешено" } else { "отклонено" }
                ));
            }
        }
        if !decision.allowed {
            return Ok(self
                .finish_without_run(&request, &session_id, ToolRequestStatus::Denied, &decision, tx)
                .await);
        }

        // Решение человека (§10.5 п.4), если требуется.
        if decision.require_human {
            match human {
                Some(HumanDecision {
                    verdict: HumanVerdict::Reject,
                    decided_by,
                    ..
                }) => {
                    self.note(&request_id, format!("запрос отклонён пользователем {decided_by}"));
                    return Ok(self
                        .finish_without_run(&request, &session_id, ToolRequestStatus::Denied, &decision, tx)
                        .await);
                }
                Some(decision_human) => {
                    self.note(
                        &request_id,
                        format!("разрешение пользователя получено: {}", decision_human.decided_by),
                    );
                    self.set_human(&request_id, decision_human);
                }
                None => {
                    self.note(&request_id, "операция ожидает решения пользователя");
                    {
                        let mut state = self.state.lock().unwrap();
                        if let Some(idx) = state.index_of(request_id.as_str()) {
                            let rec = &mut state.sessions[idx];
                            let _ = rec.transition(ToolRequestStatus::AwaitingHuman);
                        }
                    }
                    self.emit(tx, &request_id, &session_id, "status", json!({
                        "kind": "human",
                        "required": true,
                    }))
                    .await;
                    self.emit_lifecycle(
                        tx,
                        &request_id,
                        &session_id,
                        ToolRequestStatus::AwaitingHuman,
                        "требуется разрешение пользователя",
                    )
                    .await;
                    let inspected = self
                        .inspector
                        .inspect_text("", &self.node.id, &session_id, &request.tool_id);
                    return Ok(build_tool_result(
                        &request_id,
                        ToolRequestStatus::AwaitingHuman,
                        None,
                        &inspected,
                        Utc::now(),
                    ));
                }
            }
        }

        // Исполнение.
        let cancel = CancelToken::new();
        {
            let mut state = self.state.lock().unwrap();
            state.running.insert(request_id.to_string(), cancel.clone());
            if let Some(idx) = state.index_of(request_id.as_str()) {
                let rec = &mut state.sessions[idx];
                let _ = rec.transition(ToolRequestStatus::Running);
                rec.note("исполнение начато");
            }
        }
        self.emit_lifecycle(tx, &request_id, &session_id, ToolRequestStatus::Running, "исполняется")
            .await;

        let limits = RunLimits {
            timeout: Duration::from_secs(
                request
                    .timeout_seconds
                    .unwrap_or(60)
                    .clamp(1, self.policy.max_timeout_seconds),
            ),
            max_output_bytes: self.policy.max_output_bytes,
        };

        let (chunk_tx, mut chunk_rx) = tokio::sync::mpsc::channel::<OutputChunk>(256);
        let forward = {
            let tx = tx.clone();
            let request_id = request_id.clone();
            let session_id = session_id.clone();
            let seq = self.seq.clone();
            tokio::spawn(async move {
                while let Some(chunk) = chunk_rx.recv().await {
                    let stream = match chunk.stream {
                        OutputStream::Stdout => "stdout",
                        OutputStream::Stderr => "stderr",
                    };
                    let n = seq.fetch_add(1, Ordering::SeqCst);
                    let _ = tx
                        .send(ExecutionStreamChunk {
                            tool_request_id: request_id.clone(),
                            session_id: Some(session_id.clone()),
                            stream: stream.to_string(),
                            chunk: chunk.text,
                            seq: Some(n),
                        })
                        .await;
                }
            })
        };

        let mut monitor = RuntimeMonitor::new(self.policy.max_output_bytes);
        let mut result_data: Option<Value> = None;
        let outcome = self
            .dispatch(&request, &limits, &cancel, &chunk_tx, &mut monitor, &mut result_data)
            .await;
        drop(chunk_tx);
        let _ = forward.await;
        self.state.lock().unwrap().running.remove(request_id.as_str());

        let out = match outcome {
            Ok(out) => out,
            Err(message) => {
                self.note(&request_id, format!("ошибка исполнения: {message}"));
                ExecOutput {
                    exit_code: None,
                    stdout: String::new(),
                    stderr: message,
                    truncated: false,
                    cancelled: cancel.is_cancelled(),
                    timed_out: false,
                }
            }
        };

        let raw = out.combined();
        monitor.note_output_bytes(raw.len());
        if out.timed_out {
            monitor.note_timeout();
        }
        let observation = monitor.into_observation();

        // Result Inspection: до передачи агенту/на сервер — всегда (§17.3).
        let inspected = self
            .inspector
            .inspect_text(&raw, &self.node.id, &session_id, &request.tool_id);
        let final_status = if out.cancelled {
            ToolRequestStatus::Cancelled
        } else if out.timed_out || out.exit_code != Some(0) {
            ToolRequestStatus::Failed
        } else {
            ToolRequestStatus::Completed
        };
        let finished_at = Utc::now();
        let mut tool_result = build_tool_result(&request_id, final_status, out.exit_code, &inspected, finished_at);
        tool_result.result_data = result_data;
        // Структурированная наблюдаемость (§6.3): таймаут — в result_data,
        // чтобы потребитель различал timeout и прочие ошибки без разбора
        // текста вывода.
        if out.timed_out {
            let mut data = tool_result
                .result_data
                .take()
                .unwrap_or_else(|| Value::Object(Default::default()));
            if let Some(map) = data.as_object_mut() {
                map.insert("timed_out".to_string(), Value::Bool(true));
            }
            tool_result.result_data = Some(data);
        }
        let summary = InspectionSummary::from(&inspected);

        self.emit(tx, &request_id, &session_id, "status", json!({
            "kind": "observation",
            "observation": observation,
        }))
        .await;
        self.emit(tx, &request_id, &session_id, "status", json!({
            "kind": "result",
            "result": tool_result,
            "inspection": summary,
            "handoff": "delivered",
        }))
        .await;

        let entries = {
            let mut state = self.state.lock().unwrap();
            match state.index_of(request_id.as_str()) {
                Some(idx) => {
                    let rec = &mut state.sessions[idx];
                    rec.observation = observation;
                    rec.result = Some(tool_result.clone());
                    rec.handoff = HandoffState::Delivered;
                    rec.note(format!("результат передан агенту, статус: {final_status:?}"));
                    let _ = rec.transition(final_status);
                    rec.session.finished_at = Some(finished_at);
                    Some(rec.journal.clone())
                }
                None => None,
            }
        };
        if let Some(entries) = entries {
            self.emit(tx, &request_id, &session_id, "status", json!({
                "kind": "journal",
                "entries": entries,
            }))
            .await;
        }

        Ok(tool_result)
    }

    async fn dispatch(
        &self,
        request: &ToolRequest,
        limits: &RunLimits,
        cancel: &CancelToken,
        chunk_tx: &Sender<OutputChunk>,
        monitor: &mut RuntimeMonitor,
        result_data: &mut Option<Value>,
    ) -> Result<ExecOutput, String> {
        let args = &request.arguments;
        let wd = request.working_directory.as_deref().map(PathBuf::from);
        match request.tool_id.as_str() {
            "shell" => {
                let command = args
                    .get("command")
                    .and_then(Value::as_str)
                    .unwrap_or_default()
                    .to_string();
                // Явный рабочий каталог аргумента `cwd` приоритетен
                // (§12.1); проверка разрешённых корней повторяется и здесь —
                // в глубину защиты (deny-by-default).
                let cwd = args
                    .get("cwd")
                    .and_then(Value::as_str)
                    .map(PathBuf::from)
                    .or(wd);
                if let Some(dir) = &cwd {
                    if let Err(decision) = self.policy.check_dir(dir) {
                        let detail = decision
                            .reasons
                            .iter()
                            .map(|r| format!("{}: {}", r.code, r.detail))
                            .collect::<Vec<_>>()
                            .join("; ");
                        return Err(format!("shell: рабочий каталог отклонён: {detail}"));
                    }
                }
                monitor.record_process(&format!("/bin/sh -c {command}"));
                let mut cmd = ShellCommand::sh(&command);
                cmd.cwd = cwd;
                cmd.stdin_data = args.get("stdin").and_then(Value::as_str).map(str::to_string);
                if let Some(env) = args.get("env").and_then(Value::as_object) {
                    for (key, value) in env {
                        if let Some(value) = value.as_str() {
                            cmd.env.insert(key.clone(), value.to_string());
                        }
                    }
                }
                shell::run(&cmd, limits, cancel, Some(chunk_tx))
                    .await
                    .map_err(|e| e.to_string())
            }
            "docker" => {
                let action = args
                    .get("action")
                    .and_then(Value::as_str)
                    .and_then(DockerAction::parse)
                    .ok_or("docker: некорректное действие")?;
                let container = args.get("container").and_then(Value::as_str);
                let command = args.get("command").and_then(Value::as_str);
                monitor.record_process(&format!("docker {}", action.as_str()));
                if action == DockerAction::Exec {
                    monitor.record_child(command.unwrap_or_default());
                }
                match docker::run(
                    action,
                    container,
                    command,
                    wd,
                    &self.policy.allowed_docker_containers,
                    limits,
                    cancel,
                    Some(chunk_tx),
                )
                .await
                {
                    Ok(out) => Ok(out),
                    Err(e) => {
                        if matches!(e, docker::DockerError::ContainerNotAllowed(_)) {
                            monitor.record_violation(&format!("container_not_allowed: {e}"));
                        }
                        Err(e.to_string())
                    }
                }
            }
            "docker_compose" => {
                let action = args
                    .get("action")
                    .and_then(Value::as_str)
                    .and_then(ComposeAction::parse)
                    .ok_or("docker_compose: некорректное действие")?;
                let dir = args
                    .get("directory")
                    .and_then(Value::as_str)
                    .map(PathBuf::from)
                    .or(wd);
                monitor.record_process(&format!("docker compose {}", action.as_str()));
                match compose::run(
                    action,
                    dir.as_deref(),
                    &self.policy.allowed_working_dirs,
                    &self.policy.allowed_compose_projects,
                    limits,
                    cancel,
                    Some(chunk_tx),
                )
                .await
                {
                    Ok(out) => Ok(out),
                    Err(e) => {
                        if matches!(
                            e,
                            compose::ComposeError::DirectoryNotAllowed(_)
                                | compose::ComposeError::ProjectNotAllowed(_)
                        ) {
                            monitor.record_violation(&format!("compose_limit_exceeded: {e}"));
                        }
                        Err(e.to_string())
                    }
                }
            }
            "http" => {
                let method = args
                    .get("method")
                    .and_then(Value::as_str)
                    .unwrap_or("GET")
                    .to_string();
                let url = args
                    .get("url")
                    .and_then(Value::as_str)
                    .unwrap_or_default()
                    .to_string();
                let mut headers = std::collections::BTreeMap::new();
                if let Some(obj) = args.get("headers").and_then(Value::as_object) {
                    for (key, value) in obj {
                        if let Some(value) = value.as_str() {
                            headers.insert(key.clone(), value.to_string());
                        }
                    }
                }
                let spec = HttpRequestSpec {
                    method,
                    url: url.clone(),
                    headers,
                    body: args.get("body").and_then(Value::as_str).map(str::to_string),
                    max_redirects: args
                        .get("max_redirects")
                        .and_then(Value::as_u64)
                        .unwrap_or(u64::from(self.policy.http_max_redirects)) as u32,
                };
                let http_limits = HttpLimits {
                    allowed_methods: self.policy.http_methods.clone(),
                    allowed_hosts: self.policy.http_allowed_hosts.clone(),
                    allowed_ports: self.policy.http_allowed_ports.clone(),
                    timeout: Duration::from_secs(self.policy.http_timeout_seconds),
                    max_body_bytes: self.policy.http_max_body_bytes,
                };
                monitor.record_process(&format!("http {} {}", spec.method, url));
                monitor.record_network(&url);
                match http::request(&spec, &http_limits, cancel).await {
                    Ok(resp) => {
                        *result_data = Some(json!({
                            "status": resp.status,
                            "final_url": resp.final_url,
                            "redirects_followed": resp.redirects_followed,
                            "headers": resp.headers,
                        }));
                        Ok(ExecOutput {
                            exit_code: Some(if resp.status < 400 { 0 } else { 1 }),
                            stdout: format!("HTTP {}\n{}", resp.status, resp.body),
                            stderr: String::new(),
                            truncated: resp.body_truncated,
                            cancelled: false,
                            timed_out: false,
                        })
                    }
                    Err(e) => {
                        if matches!(
                            e,
                            HttpError::HostNotAllowed(_)
                                | HttpError::PortNotAllowed(_)
                                | HttpError::MethodNotAllowed(_)
                                | HttpError::TooManyRedirects(_)
                        ) {
                            monitor.record_violation(&format!("network_limit_exceeded: {e}"));
                        }
                        Err(e.to_string())
                    }
                }
            }
            "files" => {
                let action = args
                    .get("action")
                    .and_then(Value::as_str)
                    .ok_or("files: отсутствует `action`")?;
                let path = PathBuf::from(
                    args.get("path")
                        .and_then(Value::as_str)
                        .ok_or("files: отсутствует `path`")?,
                );
                // Метаданные до операции (structured observability §6.2):
                // существование и размер уходят в result_data, содержимое
                // файла не хранится.
                let (existed, size_before) = match path.metadata() {
                    Ok(meta) => (true, meta.len()),
                    Err(_) => (false, 0),
                };
                let op = match action {
                    "read" => FileOp::Read { path },
                    "write" => FileOp::Write {
                        path,
                        content: args
                            .get("content")
                            .and_then(Value::as_str)
                            .unwrap_or_default()
                            .to_string(),
                    },
                    "append" => FileOp::Append {
                        path,
                        content: args
                            .get("content")
                            .and_then(Value::as_str)
                            .unwrap_or_default()
                            .to_string(),
                    },
                    "list" => FileOp::List { path },
                    other => return Err(format!("files: неизвестное действие `{other}`")),
                };
                monitor.record_file_op(&format!("{action}:{}", args.get("path").unwrap_or(&Value::Null)));
                match files::execute(&op, &self.policy.allowed_working_dirs, limits).await {
                    Ok(res) => {
                        *result_data = Some(json!({
                            "existed": existed,
                            "size_before": size_before,
                        }));
                        Ok(ExecOutput {
                            exit_code: Some(0),
                            stdout: res.output,
                            stderr: String::new(),
                            truncated: res.truncated,
                            cancelled: false,
                            timed_out: false,
                        })
                    }
                    Err(e) => {
                        if matches!(
                            e,
                            files::FilesError::PathNotAllowed(_) | files::FilesError::TooLarge(_)
                        ) {
                            monitor.record_violation(&format!("file_limit_exceeded: {e}"));
                        }
                        Err(e.to_string())
                    }
                }
            }
            other => Err(format!("неизвестный инструмент: {other}")),
        }
    }

    async fn finish_without_run(
        &self,
        request: &ToolRequest,
        session_id: &ExecutionSessionId,
        status: ToolRequestStatus,
        decision: &PolicyDecision,
        tx: &Sender<ExecutionStreamChunk>,
    ) -> ToolResult {
        let request_id = request.request_id.clone();
        let detail = decision
            .reasons
            .iter()
            .map(|r| format!("{}: {}", r.code, r.detail))
            .collect::<Vec<_>>()
            .join("; ");
        self.note(&request_id, format!("завершено без исполнения: {detail}"));
        {
            let mut state = self.state.lock().unwrap();
            if let Some(idx) = state.index_of(request_id.as_str()) {
                let rec = &mut state.sessions[idx];
                let _ = rec.transition(status);
                rec.session.finished_at = Some(Utc::now());
            }
        }
        self.emit_lifecycle(tx, &request_id, session_id, status, &detail).await;
        let inspected = self
            .inspector
            .inspect_text(&detail, &self.node.id, session_id, &request.tool_id);
        let result = build_tool_result(&request_id, status, None, &inspected, Utc::now());
        {
            // Результат фиксируется в записи сессии — как в основном пути run():
            // без этого наблюдатель шлёт серверу пустой fallback и причина
            // отказа («команда не в allowlist») не доходит до агента — запрос
            // выглядит безмолвным failed.
            let mut state = self.state.lock().unwrap();
            if let Some(idx) = state.index_of(request_id.as_str()) {
                let rec = &mut state.sessions[idx];
                rec.result = Some(result.clone());
                rec.handoff = HandoffState::Delivered;
                rec.note(format!("результат передан агенту, статус: {status:?}"));
            }
        }
        self.emit(tx, &request_id, session_id, "status", json!({
            "kind": "result",
            "result": result,
            "inspection": InspectionSummary::from(&inspected),
            "handoff": "delivered",
        }))
        .await;
        result
    }

    fn mark_rejected(&self, request_id: &ToolRequestId, reason: &str) {
        let mut state = self.state.lock().unwrap();
        if let Some(idx) = state.index_of(request_id.as_str()) {
            let rec = &mut state.sessions[idx];
            rec.note(format!("запрос отклонён: {reason}; требуется новый запрос"));
            let _ = rec.transition(ToolRequestStatus::Denied);
            rec.session.finished_at = Some(Utc::now());
        }
    }

    fn note(&self, request_id: &ToolRequestId, message: impl Into<String>) {
        let mut state = self.state.lock().unwrap();
        if let Some(idx) = state.index_of(request_id.as_str()) {
            state.sessions[idx].note(message);
        }
    }

    fn set_human(&self, request_id: &ToolRequestId, decision: HumanDecision) {
        let mut state = self.state.lock().unwrap();
        if let Some(idx) = state.index_of(request_id.as_str()) {
            state.sessions[idx].human = Some(decision);
        }
    }

    async fn emit_lifecycle(
        &self,
        tx: &Sender<ExecutionStreamChunk>,
        request_id: &ToolRequestId,
        session_id: &ExecutionSessionId,
        status: ToolRequestStatus,
        detail: &str,
    ) {
        let status_value = serde_json::to_value(status).unwrap_or(Value::Null);
        self.emit(tx, request_id, session_id, "status", json!({
            "kind": "lifecycle",
            "status": status_value,
            "detail": detail,
        }))
        .await;
    }

    async fn emit(
        &self,
        tx: &Sender<ExecutionStreamChunk>,
        request_id: &ToolRequestId,
        session_id: &ExecutionSessionId,
        stream: &str,
        payload: Value,
    ) {
        let n = self.seq.fetch_add(1, Ordering::SeqCst);
        let _ = tx
            .send(ExecutionStreamChunk {
                tool_request_id: request_id.clone(),
                session_id: Some(session_id.clone()),
                stream: stream.to_string(),
                chunk: payload.to_string(),
                seq: Some(n),
            })
            .await;
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn test_policy(root: &PathBuf) -> LocalPolicy {
        LocalPolicy {
            allowed_tools: vec!["shell".into(), "files".into(), "http".into()],
            allowed_working_dirs: vec![root.clone()],
            allowed_docker_containers: Vec::new(),
            allowed_compose_projects: Vec::new(),
            http_methods: vec!["GET".into()],
            http_allowed_hosts: vec!["127.0.0.1".into()],
            http_allowed_ports: vec![8080],
            http_max_redirects: 1,
            http_timeout_seconds: 5,
            http_max_body_bytes: 1024,
            max_timeout_seconds: 30,
            max_output_bytes: 64 * 1024,
            shell_allow_arbitrary: false,
            shell_command_allowlist: vec!["echo".into(), "cat".into(), "sleep".into(), "pwd".into()],
        }
    }

    fn temp_root() -> PathBuf {
        static SEQ: std::sync::atomic::AtomicU64 = std::sync::atomic::AtomicU64::new(0);
        let stamp = std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .unwrap()
            .as_nanos();
        let seq = SEQ.fetch_add(1, std::sync::atomic::Ordering::Relaxed);
        let dir = std::env::temp_dir().join(format!("localruntime-session-{stamp}-{seq}"));
        std::fs::create_dir_all(&dir).unwrap();
        dir.canonicalize().unwrap()
    }

    fn make_request(root: &PathBuf, tool: &str, args: Value) -> ToolRequest {
        let wd = root.display().to_string();
        let hash = ToolRequest::compute_payload_hash(tool, "1.0", &args, Some(&wd));
        ToolRequest {
            request_id: ToolRequestId::new(format!("req-{}", protocol::ids::new_id::<ToolRequestId>())),
            task_id: None,
            saga_id: None,
            agent_id: AgentId::new("agent-1"),
            supervisor_context_id: None,
            node_id: ExecutionNodeId::new("node-1"),
            tool_id: tool.into(),
            tool_version: "1.0".into(),
            arguments: args,
            working_directory: Some(wd),
            requested_resources: vec![],
            expected_effects: vec![],
            expected_result_schema: None,
            risk_context: None,
            requested_capabilities: vec![],
            timeout_seconds: Some(10),
            expiration: None,
            payload_hash: hash,
            created_at: Utc::now(),
        }
    }

    use protocol::ids::{AgentId, ExecutionNodeId, ToolRequestId};

    struct StreamCapture {
        chunks: Vec<ExecutionStreamChunk>,
    }

    async fn run_capture(
        service: &LocalRuntimeService,
        request: ToolRequest,
        human: Option<HumanDecision>,
    ) -> (Result<ToolResult, RunError>, StreamCapture) {
        let (tx, mut rx) = tokio::sync::mpsc::channel(1024);
        let collector = tokio::spawn(async move {
            let mut chunks = Vec::new();
            while let Some(chunk) = rx.recv().await {
                chunks.push(chunk);
            }
            StreamCapture { chunks }
        });
        let result = service.run(request, human, &tx).await;
        drop(tx);
        let capture = collector.await.unwrap();
        (result, capture)
    }

    fn kinds(capture: &StreamCapture) -> Vec<String> {
        capture
            .chunks
            .iter()
            .filter(|c| c.stream == "status")
            .filter_map(|c| {
                serde_json::from_str::<Value>(&c.chunk)
                    .ok()
                    .and_then(|v| v.get("kind").and_then(Value::as_str).map(str::to_string))
            })
            .collect()
    }

    #[tokio::test]
    async fn runs_shell_request_end_to_end() {
        let root = temp_root();
        let service = LocalRuntimeService::new(test_policy(&root));
        let request = make_request(&root, "shell", json!({"command": "echo hello"}));
        let (result, capture) = run_capture(&service, request.clone(), None).await;
        let result = result.unwrap();

        assert_eq!(result.status, ToolRequestStatus::Completed);
        assert_eq!(result.output.as_deref(), Some("hello\n"));
        assert_eq!(result.exit_code, Some(0));
        assert!(result.provenance.is_some());
        assert!(result.provenance.unwrap().content_hash.is_some());

        let stdout: Vec<&str> = capture
            .chunks
            .iter()
            .filter(|c| c.stream == "stdout")
            .map(|c| c.chunk.as_str())
            .collect();
        assert_eq!(stdout, vec!["hello\n"]);

        let seqs: Vec<u64> = capture.chunks.iter().filter_map(|c| c.seq).collect();
        assert!(seqs.windows(2).all(|w| w[0] < w[1]));

        let record = service.record(request.request_id.as_str()).unwrap();
        assert_eq!(record.session.status, ToolRequestStatus::Completed);
        assert_eq!(record.handoff, HandoffState::Delivered);
        assert!(record.session.finished_at.is_some());

        let status_kinds = kinds(&capture);
        assert!(status_kinds.contains(&"policy".to_string()));
        assert!(status_kinds.contains(&"lifecycle".to_string()));
        assert!(status_kinds.contains(&"observation".to_string()));
        assert!(status_kinds.contains(&"result".to_string()));
        assert!(status_kinds.contains(&"journal".to_string()));
    }

    #[tokio::test]
    async fn runs_shell_in_requested_cwd() {
        let root = temp_root();
        let service = LocalRuntimeService::new(test_policy(&root));
        // Явный рабочий каталог аргумента `cwd` (§12.1) — команда исполняется
        // в нём, а не в каталоге узла.
        let request = make_request(
            &root,
            "shell",
            json!({"command": "pwd", "cwd": root.display().to_string()}),
        );
        let (result, _) = run_capture(&service, request, None).await;
        let result = result.unwrap();
        assert_eq!(result.status, ToolRequestStatus::Completed);
        let expected = format!("{}\n", root.display());
        assert_eq!(result.output.as_deref(), Some(expected.as_str()));
    }

    #[tokio::test]
    async fn denies_shell_cwd_outside_allowed_dirs() {
        let root = temp_root();
        let service = LocalRuntimeService::new(test_policy(&root));
        let request = make_request(&root, "shell", json!({"command": "echo hi", "cwd": "/etc"}));
        let (result, _) = run_capture(&service, request, None).await;
        let result = result.unwrap();
        assert_eq!(result.status, ToolRequestStatus::Denied);
        assert!(result.output.unwrap().contains("working_dir_not_allowed"));
    }

    #[tokio::test]
    async fn masks_secrets_before_handoff() {
        let root = temp_root();
        let service = LocalRuntimeService::new(test_policy(&root));
        let request = make_request(
            &root,
            "shell",
            json!({"command": "echo sk-abc123def456ghi789jkl012"}),
        );
        let (result, _) = run_capture(&service, request, None).await;
        let result = result.unwrap();
        let output = result.output.unwrap();
        assert!(!output.contains("sk-abc123def456ghi789jkl012"));
        assert!(output.contains("***redacted:openai_api_key***"));
        assert!(result.redactions.iter().any(|r| r.kind == "openai_api_key"));
    }

    #[tokio::test]
    async fn denies_request_by_local_policy() {
        let root = temp_root();
        let service = LocalRuntimeService::new(test_policy(&root));
        let request = make_request(&root, "shell", json!({"command": "rm -rf /"}));
        let (result, capture) = run_capture(&service, request.clone(), None).await;
        let result = result.unwrap();
        assert_eq!(result.status, ToolRequestStatus::Denied);
        assert!(result.output.unwrap().contains("destructive_command"));

        let policy_chunks: Vec<Value> = capture
            .chunks
            .iter()
            .filter(|c| c.stream == "status")
            .filter_map(|c| serde_json::from_str::<Value>(&c.chunk).ok())
            .filter(|v| v.get("kind").and_then(Value::as_str) == Some("policy"))
            .collect();
        assert_eq!(policy_chunks[0].get("allowed"), Some(&json!(false)));

        let record = service.record(request.request_id.as_str()).unwrap();
        assert_eq!(record.session.status, ToolRequestStatus::Denied);
        // Результат фиксируется в записи: причина отказа доходит до агента
        // (раньше наблюдатель слал пустой fallback — «безмолвный failed»).
        let stored = record.result.expect("denial result recorded");
        assert_eq!(stored.status, ToolRequestStatus::Denied);
        assert!(stored.output.unwrap().contains("destructive_command"));
    }

    #[tokio::test]
    async fn allowlist_miss_awaits_human_instead_of_denial() {
        // Команда вне allowlist — не терминальный отказ, а согласование:
        // запрос уходит в awaiting_human и исполняется после approve.
        let root = temp_root();
        let service = LocalRuntimeService::new(test_policy(&root));
        let request = make_request(&root, "shell", json!({"command": "printf hi"}));

        let (result, capture) = run_capture(&service, request.clone(), None).await;
        let result = result.unwrap();
        assert_eq!(result.status, ToolRequestStatus::AwaitingHuman);
        assert!(capture.chunks.iter().all(|c| c.stream != "stdout"));
        assert_eq!(
            service.record(request.request_id.as_str()).unwrap().session.status,
            ToolRequestStatus::AwaitingHuman
        );

        let (result, _) = run_capture(
            &service,
            request,
            Some(HumanDecision::approve("user")),
        )
        .await;
        assert_eq!(result.unwrap().status, ToolRequestStatus::Completed);
    }

    #[tokio::test]
    async fn awaits_human_then_executes_on_approval() {
        let root = temp_root();
        let service = LocalRuntimeService::new(test_policy(&root));
        let mut request = make_request(&root, "shell", json!({"command": "echo approved"}));
        request.risk_context = Some(json!({"require_human": true}));

        let (result, capture) = run_capture(&service, request.clone(), None).await;
        let result = result.unwrap();
        assert_eq!(result.status, ToolRequestStatus::AwaitingHuman);
        assert!(capture.chunks.iter().all(|c| c.stream != "stdout"));
        assert_eq!(
            service.record(request.request_id.as_str()).unwrap().session.status,
            ToolRequestStatus::AwaitingHuman
        );

        let (result, capture) = run_capture(
            &service,
            request.clone(),
            Some(HumanDecision::approve("user")),
        )
        .await;
        let result = result.unwrap();
        assert_eq!(result.status, ToolRequestStatus::Completed);
        assert_eq!(result.output.as_deref(), Some("approved\n"));
        assert!(capture.chunks.iter().any(|c| c.stream == "stdout"));
    }

    #[tokio::test]
    async fn human_rejection_denies_request() {
        let root = temp_root();
        let service = LocalRuntimeService::new(test_policy(&root));
        let mut request = make_request(&root, "shell", json!({"command": "echo hi"}));
        request.risk_context = Some(json!({"require_human": true}));
        let (result, _) = run_capture(&service, request, Some(HumanDecision::reject("user"))).await;
        assert_eq!(result.unwrap().status, ToolRequestStatus::Denied);
    }

    #[tokio::test]
    async fn rejects_changed_request_after_authorization() {
        let root = temp_root();
        let service = LocalRuntimeService::new(test_policy(&root));
        let mut request = make_request(&root, "shell", json!({"command": "echo hi"}));
        request.risk_context = Some(json!({"require_human": true}));
        let (first, _) = run_capture(&service, request.clone(), None).await;
        assert_eq!(first.unwrap().status, ToolRequestStatus::AwaitingHuman);

        let mut changed = request.clone();
        changed.arguments = json!({"command": "echo pwned"});
        changed.payload_hash = ToolRequest::compute_payload_hash(
            "shell",
            "1.0",
            &changed.arguments,
            changed.working_directory.as_deref(),
        );
        let (second, _) = run_capture(&service, changed, None).await;
        let err = second.unwrap_err();
        assert!(err.to_string().contains("требуется новый запрос"));
    }

    #[tokio::test]
    async fn rejects_invalid_hash_and_expired_request() {
        let root = temp_root();
        let service = LocalRuntimeService::new(test_policy(&root));

        let mut bad_hash = make_request(&root, "shell", json!({"command": "echo hi"}));
        bad_hash.payload_hash = "sha256:0000".into();
        let (result, _) = run_capture(&service, bad_hash, None).await;
        assert!(matches!(result, Err(RunError::InvalidRequest(_))));

        let mut expired = make_request(&root, "shell", json!({"command": "echo hi"}));
        expired.expiration = Some(Utc::now() - chrono::Duration::minutes(5));
        let (result, _) = run_capture(&service, expired, None).await;
        let err = result.unwrap_err();
        assert!(err.to_string().contains("истёк"));
    }

    #[tokio::test]
    async fn cancel_stops_running_request() {
        let root = temp_root();
        let service = Arc::new(LocalRuntimeService::new(test_policy(&root)));
        let request = make_request(&root, "shell", json!({"command": "sleep 30"}));
        let request_id = request.request_id.to_string();
        let (tx, _rx) = tokio::sync::mpsc::channel(1024);
        let running = Arc::clone(&service);
        let handle =
            tokio::spawn(async move { running.run(request, None, &tx).await });

        for _ in 0..100 {
            let status = service
                .record(&request_id)
                .map(|rec| rec.session.status)
                .unwrap_or(ToolRequestStatus::Pending);
            if status == ToolRequestStatus::Running {
                break;
            }
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        assert!(service.cancel(&request_id));
        let result = tokio::time::timeout(Duration::from_secs(10), handle)
            .await
            .unwrap()
            .unwrap()
            .unwrap();
        assert_eq!(result.status, ToolRequestStatus::Cancelled);
    }

    #[tokio::test]
    async fn timeout_marks_failed_with_violation() {
        let root = temp_root();
        let service = LocalRuntimeService::new(test_policy(&root));
        let mut request = make_request(&root, "shell", json!({"command": "sleep 30"}));
        request.timeout_seconds = Some(1);
        request.payload_hash = ToolRequest::compute_payload_hash(
            "shell",
            "1.0",
            &request.arguments,
            request.working_directory.as_deref(),
        );
        let (result, _) = run_capture(&service, request.clone(), None).await;
        let result = result.unwrap();
        assert_eq!(result.status, ToolRequestStatus::Failed);
        let record = service.record(request.request_id.as_str()).unwrap();
        assert!(record
            .observation
            .violations
            .iter()
            .any(|v| v == "timeout_exceeded"));
    }

    #[tokio::test]
    async fn recover_interrupted_marks_incomplete_and_keeps_records() {
        let root = temp_root();
        let service = LocalRuntimeService::new(test_policy(&root));
        let request = make_request(&root, "shell", json!({"command": "echo hi"}));
        let request_id = request.request_id.to_string();
        {
            let mut state = service.state.lock().unwrap();
            let mut rec = SessionRecord::new(request, &service.node.id, Utc::now());
            rec.lifecycle.authorize(Utc::now()).unwrap();
            rec.session.status = ToolRequestStatus::Authorized;
            let _ = rec.transition(ToolRequestStatus::Running);
            state.sessions.push(rec);
        }
        assert_eq!(service.recover_interrupted(), 1);
        let record = service.record(&request_id).unwrap();
        assert_eq!(record.session.status, ToolRequestStatus::Failed);
        assert!(record.session.finished_at.is_some());
        assert!(record
            .journal
            .iter()
            .any(|entry| entry.contains("восстановление")));
        assert_eq!(service.sessions().len(), 1);
        assert_eq!(service.recover_interrupted(), 0);
    }

    #[tokio::test]
    async fn files_request_reads_and_reports_observation() {
        let root = temp_root();
        let service = LocalRuntimeService::new(test_policy(&root));
        let path = root.join("data.txt");
        std::fs::write(&path, "payload").unwrap();
        let request = make_request(
            &root,
            "files",
            json!({"action": "read", "path": path.display().to_string()}),
        );
        let (result, capture) = run_capture(&service, request.clone(), None).await;
        let result = result.unwrap();
        assert_eq!(result.status, ToolRequestStatus::Completed);
        assert_eq!(result.output.as_deref(), Some("payload"));
        let observation_chunks: Vec<Value> = capture
            .chunks
            .iter()
            .filter(|c| c.stream == "status")
            .filter_map(|c| serde_json::from_str::<Value>(&c.chunk).ok())
            .filter(|v| v.get("kind").and_then(Value::as_str) == Some("observation"))
            .collect();
        assert!(observation_chunks[0]
            .get("observation")
            .and_then(|o| o.get("file_operations"))
            .is_some());
    }
}
