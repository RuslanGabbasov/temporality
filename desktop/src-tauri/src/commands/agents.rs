//! Команды Agent Workspace (S4, §6).
//!
//! Минимальная реализация до подключения к Temporality Server: локальное in-memory
//! хранилище с демо-данными. Источник истины — сервер (§2.2 ТЗ); хранилище здесь
//! существует только чтобы экраны Agent Workspace были функциональны в сборке.
//! Сигнатуры команд зафиксированы в `lib.rs` и не изменяются.

use std::collections::HashMap;
use std::sync::{Mutex, OnceLock};

use chrono::{Duration, Utc};
use serde_json::json;

use protocol::api::{ArtifactReviewCommand, SendMessageCommand};
use protocol::entities::agent::{AgentActivity, AgentStatus, DialogMessage};
use protocol::entities::artifact::{ArtifactKind, ArtifactReviewState, ArtifactVersion};
use protocol::ids::{AgentId, AgentTaskId, ArtifactId, ArtifactVersionId, MessageId};
use protocol::{AgentTask, Artifact};

struct AgentStore {
    agent_tasks: Vec<AgentTask>,
    dialog: HashMap<String, Vec<DialogMessage>>,
    activity: Vec<AgentActivity>,
    artifacts: HashMap<ArtifactId, Artifact>,
    seq: u64,
}

impl AgentStore {
    fn next_id(&mut self, prefix: &str) -> String {
        self.seq += 1;
        format!("{prefix}-{}", self.seq)
    }
}

fn store() -> &'static Mutex<AgentStore> {
    static STORE: OnceLock<Mutex<AgentStore>> = OnceLock::new();
    STORE.get_or_init(|| Mutex::new(seed()))
}

fn seed() -> AgentStore {
    let now = Utc::now();
    let agent_task = AgentTask {
        id: AgentTaskId::new("at-1"),
        agent_id: AgentId::new("agent-1"),
        saga_id: None,
        source_task_id: Some("task-2".into()),
        workspace_id: Some("ws-1".into()),
        title: "Summarize meeting notes".to_string(),
        status: AgentStatus::Running,
        stage: Some("extracting action items".to_string()),
        expected_result: Some("Сводка встречи с пунктами действий".to_string()),
        blocked_reason: None,
        progress: Some(0.4),
        budget_used: Some(json!({ "tokens": 12400, "cost_usd": 0.85, "limit_tokens": 50000 })),
        artifact_ids: vec![ArtifactId::new("art-1")],
        created_at: now - Duration::hours(2),
        updated_at: now,
        completed_at: None,
    };

    let mut dialog = HashMap::new();
    dialog.insert(
        "at-1".to_string(),
        vec![DialogMessage {
            id: MessageId::new("msg-1"),
            role: "user".to_string(),
            content: "Summarize yesterday's meeting notes".to_string(),
            created_at: now - Duration::hours(2),
            done: true,
            attachment_ids: vec![],
            linked_task_ids: vec!["task-2".into()],
            correlation_id: None,
        }],
    );

    let activity = vec![
        AgentActivity {
            agent_id: AgentId::new("agent-1"),
            agent_task_id: Some(AgentTaskId::new("at-1")),
            occurred_at: now - Duration::hours(2),
            kind: "started".to_string(),
            summary: "Начата работа над сводкой встречи".to_string(),
            detail: None,
        },
        AgentActivity {
            agent_id: AgentId::new("agent-1"),
            agent_task_id: Some(AgentTaskId::new("at-1")),
            occurred_at: now - Duration::minutes(30),
            kind: "artifact".to_string(),
            summary: "Подготовлен черновик сводки (v1)".to_string(),
            detail: Some("art-1".to_string()),
        },
    ];

    let mut artifacts = HashMap::new();
    artifacts.insert(
        ArtifactId::new("art-1"),
        Artifact {
            id: ArtifactId::new("art-1"),
            kind: ArtifactKind::Report,
            title: "Meeting notes summary".to_string(),
            mime_type: Some("text/markdown".to_string()),
            size_bytes: Some(2048),
            created_at: now - Duration::minutes(30),
            created_by: Some("agent-1".to_string()),
            current_version: ArtifactVersionId::new("art-1-v2"),
            versions: vec![
                ArtifactVersion {
                    id: ArtifactVersionId::new("art-1-v1"),
                    version: 1,
                    content_hash: None,
                    uri: None,
                    summary: Some("# Сводка\nЧерновик без пунктов действий.".to_string()),
                    created_at: now - Duration::hours(1),
                },
                ArtifactVersion {
                    id: ArtifactVersionId::new("art-1-v2"),
                    version: 2,
                    content_hash: None,
                    uri: None,
                    summary: Some(
                        "# Сводка\nПункты действия:\n- подготовить бюджет\n- назначить ревью"
                            .to_string(),
                    ),
                    created_at: now - Duration::minutes(30),
                },
            ],
            agent_task_id: Some(AgentTaskId::new("at-1")),
            task_id: Some("task-2".into()),
            workspace_id: Some("ws-1".into()),
            review_state: ArtifactReviewState::Pending,
        },
    );

    AgentStore {
        agent_tasks: vec![agent_task],
        dialog,
        activity,
        artifacts,
        seq: 1,
    }
}

#[tauri::command]
pub fn list_agent_tasks() -> Result<Vec<AgentTask>, String> {
    let store = store().lock().map_err(|e| e.to_string())?;
    Ok(store.agent_tasks.clone())
}

#[tauri::command]
pub fn list_dialog(agent_task_id: String) -> Result<Vec<DialogMessage>, String> {
    let store = store().lock().map_err(|e| e.to_string())?;
    Ok(store.dialog.get(&agent_task_id).cloned().unwrap_or_default())
}

#[tauri::command]
pub async fn send_message(cmd: SendMessageCommand) -> Result<DialogMessage, String> {
    let mut store = store().lock().map_err(|e| e.to_string())?;
    let thread = cmd
        .agent_task_id
        .as_ref()
        .map(|id| id.as_str().to_string())
        .or_else(|| cmd.agent_id.as_ref().map(|id| format!("agent:{}", id.as_str())))
        .unwrap_or_else(|| "adhoc".to_string());

    let now = Utc::now();
    let user_msg_id = store.next_id("msg");
    store
        .dialog
        .entry(thread.clone())
        .or_default()
        .push(DialogMessage {
            id: MessageId::new(user_msg_id.clone()),
            role: "user".to_string(),
            content: cmd.text.clone(),
            created_at: now,
            done: true,
            attachment_ids: cmd.attachment_ids.clone(),
            linked_task_ids: vec![],
            correlation_id: None,
        });

    // Локальная заглушка до подключения к серверу: настоящий ответ агента придёт
    // потоком событий. Здесь фиксируется приём сообщения, чтобы диалог оставался рабочим.
    let reply_id = store.next_id("msg");
    let reply = DialogMessage {
        id: MessageId::new(reply_id),
        role: "agent".to_string(),
        content: format!(
            "Сообщение принято (локальная заглушка до подключения к серверу): «{}»",
            cmd.text
        ),
        created_at: now,
        done: true,
        attachment_ids: vec![],
        linked_task_ids: vec![],
        correlation_id: Some(user_msg_id.into()),
    };
    store.dialog.entry(thread).or_default().push(reply.clone());
    Ok(reply)
}

#[tauri::command]
pub fn list_agent_activity() -> Result<Vec<AgentActivity>, String> {
    let store = store().lock().map_err(|e| e.to_string())?;
    Ok(store.activity.clone())
}

#[tauri::command]
pub async fn review_artifact(cmd: ArtifactReviewCommand) -> Result<Artifact, String> {
    let mut store = store().lock().map_err(|e| e.to_string())?;
    let state = match cmd.action.as_str() {
        "approve" => ArtifactReviewState::Approved,
        "reject" => ArtifactReviewState::Rejected,
        "request_changes" => ArtifactReviewState::ChangesRequested,
        other => return Err(format!("unknown review action: {other}")),
    };

    let artifact = store
        .artifacts
        .get_mut(&cmd.artifact_id)
        .ok_or_else(|| format!("artifact not found: {}", cmd.artifact_id))?;
    artifact.review_state = state;
    let updated = artifact.clone();

    store.activity.push(AgentActivity {
        agent_id: AgentId::new(updated.created_by.clone().unwrap_or_else(|| "user".into())),
        agent_task_id: updated.agent_task_id.clone(),
        occurred_at: Utc::now(),
        kind: "artifact_review".to_string(),
        summary: format!(
            "Артефакт «{}»: {}",
            updated.title,
            match state {
                ArtifactReviewState::Approved => "согласован",
                ArtifactReviewState::Rejected => "отклонён",
                ArtifactReviewState::ChangesRequested => "возвращён на доработку",
                ArtifactReviewState::Pending => "ожидает решения",
            }
        ),
        detail: cmd.comment.clone(),
    });
    Ok(updated)
}

#[cfg(test)]
mod tests {
    use super::*;

    /// Блокирующий запуск async-команды в тестах без tokio-рантайма.
    fn block_on<F: std::future::Future>(fut: F) -> F::Output {
        let mut fut = std::pin::pin!(fut);
        let waker = std::task::Waker::noop();
        let mut cx = std::task::Context::from_waker(waker);
        loop {
            if let std::task::Poll::Ready(v) = fut.as_mut().poll(&mut cx) {
                return v;
            }
            std::thread::yield_now();
        }
    }

    #[test]
    fn send_message_appends_dialog_and_returns_reply() {
        let cmd = SendMessageCommand {
            agent_id: None,
            agent_task_id: Some(AgentTaskId::new("at-test-send")),
            text: "проверка".to_string(),
            attachment_ids: vec![],
        };
        let reply = block_on(send_message(cmd)).unwrap();
        assert_eq!(reply.role, "agent");
        assert!(reply.content.contains("проверка"));

        let dialog = list_dialog("at-test-send".to_string()).unwrap();
        assert_eq!(dialog.len(), 2);
        assert_eq!(dialog[0].role, "user");
        assert_eq!(
            dialog[1].correlation_id.as_ref().map(|c| c.as_str()),
            Some(dialog[0].id.as_str())
        );
    }

    #[test]
    fn review_artifact_updates_state() {
        let cmd = ArtifactReviewCommand {
            artifact_id: ArtifactId::new("art-1"),
            version_id: ArtifactVersionId::new("art-1-v2"),
            action: "approve".to_string(),
            comment: Some("ok".to_string()),
        };
        let artifact = block_on(review_artifact(cmd)).unwrap();
        assert_eq!(artifact.review_state, ArtifactReviewState::Approved);
    }

    #[test]
    fn review_artifact_rejects_unknown_action() {
        let cmd = ArtifactReviewCommand {
            artifact_id: ArtifactId::new("art-1"),
            version_id: ArtifactVersionId::new("art-1-v2"),
            action: "flying".to_string(),
            comment: None,
        };
        assert!(block_on(review_artifact(cmd)).is_err());
    }

    #[test]
    fn seeded_task_lists_are_non_empty() {
        assert!(!list_agent_tasks().unwrap().is_empty());
        assert!(!list_agent_activity().unwrap().is_empty());
    }
}
