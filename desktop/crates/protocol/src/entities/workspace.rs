//! Team OS: workspace, цели, участники (§5 ТЗ) + этапы (§8), обсуждения (§9),
//! лента активности (§10), бюджеты и затраты (§12). Формы соответствуют
//! десктоп-проекциям agent-kernel (`cmd/agent-kernel/desktop_teamos.go`).

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};
use serde_json::Value;

use crate::ids::{AgentId, ArtifactId, GoalId, PersonId, ProjectId, TaskId, WorkspaceId};

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum WorkspaceRole {
    Owner,
    Member,
    Observer,
    Agent,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct WorkspaceMember {
    pub person_id: PersonId,
    pub role: WorkspaceRole,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub display_name: Option<String>,
}

/// Workspace — устойчивый контекст совместной работы, а не задача и не формальный процесс.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Workspace {
    pub id: WorkspaceId,
    pub name: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub purpose: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub expected_outcome: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub owner_id: Option<PersonId>,
    /// Жизненный цикл Team OS (§4.2): `active` | `archived`.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub status: Option<String>,
    #[serde(default)]
    pub members: Vec<WorkspaceMember>,
    #[serde(default)]
    pub goal_ids: Vec<GoalId>,
    #[serde(default)]
    pub task_ids: Vec<TaskId>,
    #[serde(default)]
    pub project_ids: Vec<ProjectId>,
    #[serde(default)]
    pub agent_ids: Vec<AgentId>,
    #[serde(default)]
    pub artifact_ids: Vec<ArtifactId>,
    /// Этапы workspace (§8): порядок id = позиция этапа.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub stage_ids: Vec<String>,
    /// Прогресс в ПРОЦЕНТАХ 0..100, считает сервер (§14.4); absent = задач нет.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub progress: Option<f32>,
    pub created_at: DateTime<Utc>,
    pub updated_at: DateTime<Utc>,
}

/// Статус цели — машина состояний §5.3: draft→active|cancelled;
/// active→paused|achieved|missed|cancelled; paused→active|cancelled;
/// achieved/missed/cancelled→active. `proposed`/`at_risk` — легаси саг.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum GoalStatus {
    Proposed,
    Draft,
    Active,
    Paused,
    Achieved,
    AtRisk,
    Missed,
    Cancelled,
}

impl GoalStatus {
    /// Допустимые следующие статусы по машине §5.3 (легаси-статусы — без переходов).
    pub fn transitions(self) -> &'static [GoalStatus] {
        match self {
            GoalStatus::Draft => &[GoalStatus::Active, GoalStatus::Cancelled],
            GoalStatus::Active => &[
                GoalStatus::Paused,
                GoalStatus::Achieved,
                GoalStatus::Missed,
                GoalStatus::Cancelled,
            ],
            GoalStatus::Paused => &[GoalStatus::Active, GoalStatus::Cancelled],
            GoalStatus::Achieved | GoalStatus::Missed | GoalStatus::Cancelled => &[GoalStatus::Active],
            GoalStatus::Proposed | GoalStatus::AtRisk => &[],
        }
    }
}

/// Критерий достижения цели (§5.2): `checkbox{done}` | `count{target,current}` | `percent{current}`.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct GoalCriterion {
    #[serde(default)]
    pub id: String,
    /// checkbox | count | percent.
    #[serde(default)]
    pub kind: String,
    #[serde(default)]
    pub title: String,
    #[serde(default)]
    pub weight: f64,
    #[serde(default)]
    pub done: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub current: Option<f64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub target: Option<f64>,
}

/// Цель (§5.2). Прогресс `progress` — ПРОЦЕНТЫ 0..100, считает СЕРВЕР
/// (criteria/tasks/manual); absent = «не вычислим» — клиент показывает «—».
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Goal {
    pub id: GoalId,
    pub workspace_id: WorkspaceId,
    pub title: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub description: Option<String>,
    pub status: GoalStatus,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub owner_id: Option<PersonId>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub priority: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub parent_goal_id: Option<GoalId>,
    /// Связь с исполнительным представлением (сага проекта).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub saga_id: Option<String>,
    /// Как считается прогресс: criteria | tasks | manual.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub progress_kind: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub due_at: Option<DateTime<Utc>>,
    /// Проценты 0..100 с сервера (§5.2); absent — не вычислим.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub progress: Option<f32>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub criteria: Vec<GoalCriterion>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub created_at: Option<DateTime<Utc>>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub task_ids: Vec<TaskId>,
    pub updated_at: DateTime<Utc>,
}

/// Этап workspace/цели (§8): плановая фаза с порядком и машиной
/// planned→active→completed (done открывается только в active; skipped→active|planned).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct WorkspaceStage {
    pub id: String,
    #[serde(default, rename = "workspace_id")]
    pub workspace_id: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub goal_id: Option<String>,
    pub title: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub description: Option<String>,
    #[serde(default)]
    pub position: i64,
    /// planned | active | completed | skipped.
    #[serde(default)]
    pub status: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub entry_criteria: Vec<String>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub exit_criteria: Vec<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub starts_at: Option<DateTime<Utc>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub ends_at: Option<DateTime<Utc>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub created_by: Option<String>,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub archived: bool,
    #[serde(default)]
    pub created_at: Option<DateTime<Utc>>,
    #[serde(default)]
    pub updated_at: Option<DateTime<Utc>>,
}

impl WorkspaceStage {
    /// Машина переходов этапа (§8.2).
    pub fn transitions(status: &str) -> &'static [&'static str] {
        match status {
            "planned" => &["active", "skipped"],
            "active" => &["completed", "skipped", "planned"],
            "completed" => &["active"],
            "skipped" => &["active", "planned"],
            _ => &[],
        }
    }
}

/// Обсуждение (§9): ветка рядом с объектом, закрывается при решении вопроса.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct WorkspaceDiscussion {
    pub id: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub workspace_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub goal_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub task_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub artifact_id: Option<String>,
    pub title: String,
    /// open | closed.
    #[serde(default)]
    pub state: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub created_by: Option<String>,
    /// Заполняется в списках.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub message_count: Option<u64>,
    #[serde(default)]
    pub created_at: Option<DateTime<Utc>>,
    #[serde(default)]
    pub updated_at: Option<DateTime<Utc>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub closed_at: Option<DateTime<Utc>>,
}

/// Сообщение обсуждения (§9.3); в закрытое писать нельзя (409).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct DiscussionMessage {
    pub id: i64,
    #[serde(default)]
    pub discussion_id: String,
    #[serde(default)]
    pub author_id: String,
    /// human | agent.
    #[serde(default)]
    pub author_kind: String,
    pub body: String,
    #[serde(default)]
    pub created_at: Option<DateTime<Utc>>,
}

/// Запись ленты активности workspace (§10) — серверная форма `work_activity`.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct WorkActivity {
    pub id: i64,
    /// Тип события (`task.updated`, `goal.created`, `workspace.created`, ...).
    #[serde(default)]
    pub kind: String,
    #[serde(default)]
    pub actor: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub actor_kind: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub workspace_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub goal_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub task_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub artifact_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub discussion_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub run_id: Option<String>,
    #[serde(default)]
    pub summary: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub payload: Option<Value>,
    pub occurred_at: DateTime<Utc>,
}

/// Страница ленты активности: `{items, next_cursor, has_more}` — назад по курсору.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct ActivityPage {
    #[serde(default)]
    pub items: Vec<WorkActivity>,
    #[serde(default)]
    pub next_cursor: String,
    #[serde(default)]
    pub has_more: bool,
}

/// Бюджет-ЛИМИТ (§12.3): отдельно от фактических затрат журнала стоимости.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct WorkBudget {
    pub id: String,
    /// workspace | goal | task.
    #[serde(default)]
    pub scope_kind: String,
    #[serde(default)]
    pub scope_id: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub limit_usd: Option<f64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub limit_tokens: Option<i64>,
    /// total | day | month.
    #[serde(default)]
    pub period_kind: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub owner_id: Option<String>,
    #[serde(default)]
    pub warn_threshold_pct: i64,
    /// warn | pause | ask.
    #[serde(default)]
    pub on_exceed: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub created_by: Option<String>,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub archived: bool,
    #[serde(default)]
    pub created_at: Option<DateTime<Utc>>,
    #[serde(default)]
    pub updated_at: Option<DateTime<Utc>>,
}

/// Суммарные затраты из журнала стоимости (§12.4).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct CostSpend {
    #[serde(default)]
    pub total_cost_usd: f64,
    #[serde(default)]
    pub total_tokens: i64,
    #[serde(default)]
    pub prompt_tokens: i64,
    #[serde(default)]
    pub completion_tokens: i64,
    #[serde(default)]
    pub cached_tokens: i64,
    #[serde(default)]
    pub run_count: i64,
    #[serde(default)]
    pub model_calls: i64,
    #[serde(default)]
    pub elapsed_ms: i64,
    #[serde(default)]
    pub active_ms: i64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub first_started_at: Option<DateTime<Utc>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub last_ended_at: Option<DateTime<Utc>>,
}

/// `GET /v1/desktop/cost/summary` — затраты и бюджеты scope (§12.4).
/// `complete: false` — журнал неполон: `note` объясняет, чего не хватает.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct CostSummary {
    /// workspace | goal | task.
    #[serde(default)]
    pub scope: String,
    #[serde(default)]
    pub scope_id: String,
    #[serde(default)]
    pub workspace_id: String,
    #[serde(default)]
    pub complete: bool,
    #[serde(default)]
    pub note: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub source: Option<String>,
    #[serde(default)]
    pub spend: CostSpend,
    #[serde(default)]
    pub budgets: Vec<WorkBudget>,
}

/// Запись ленты активности workspace (легаси-проекция UI).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct ActivityEntry {
    pub id: String,
    pub workspace_id: WorkspaceId,
    pub occurred_at: DateTime<Utc>,
    pub actor: String,
    /// Тип события журнала (`task.updated`, `agent.completed`, ...).
    pub event_type: String,
    pub summary: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub correlation_id: Option<crate::ids::CorrelationId>,
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn goal_parses_teamos_statuses_and_percent_progress() {
        let raw = serde_json::json!({
            "id": "goal-1",
            "workspace_id": "ws-1",
            "title": "Успеть к запуску",
            "status": "draft",
            "owner_id": "user-1",
            "priority": "high",
            "progress_kind": "criteria",
            "progress": 75.0,
            "criteria": [
                {"id": "c1", "kind": "checkbox", "title": "Обзор", "weight": 1, "done": true},
                {"id": "c2", "kind": "count", "title": "Прототипы", "weight": 1, "done": false,
                 "current": 2.0, "target": 4.0}
            ],
            "task_ids": ["task-1"],
            "created_at": "2026-12-01T00:00:00Z",
            "updated_at": "2026-12-07T00:00:00Z"
        });
        let goal: Goal = serde_json::from_value(raw).expect("draft-цель разбирается");
        assert_eq!(goal.status, GoalStatus::Draft);
        assert_eq!(goal.progress, Some(75.0));
        assert_eq!(goal.criteria.len(), 2);
        assert_eq!(goal.criteria[0].current, None);
        assert_eq!(goal.criteria[1].target, Some(4.0));
        assert_eq!(goal.status.transitions(), &[GoalStatus::Active, GoalStatus::Cancelled]);
    }

    #[test]
    fn goal_absent_progress_means_not_computable() {
        let raw = serde_json::json!({
            "id": "goal-2", "workspace_id": "ws-1", "title": "X",
            "status": "active", "updated_at": "2026-12-07T00:00:00Z"
        });
        let goal: Goal = serde_json::from_value(raw).expect("минимальная цель разбирается");
        assert_eq!(goal.progress, None);
        assert_eq!(goal.criteria, Vec::new());
        assert_eq!(goal.created_at, None);
        assert_eq!(
            goal.status.transitions(),
            &[
                GoalStatus::Paused,
                GoalStatus::Achieved,
                GoalStatus::Missed,
                GoalStatus::Cancelled
            ]
        );
    }

    #[test]
    fn stage_and_transition_machine_matches_server() {
        let stage: WorkspaceStage = serde_json::from_value(serde_json::json!({
            "id": "stage-1", "workspace_id": "ws-1", "goal_id": "goal-1",
            "title": "Проектирование", "position": 0, "status": "planned",
            "entry_criteria": ["спека заморожена"], "exit_criteria": [],
            "starts_at": null, "ends_at": null,
            "created_at": "2026-12-01T00:00:00Z", "updated_at": "2026-12-01T00:00:00Z"
        }))
        .expect("этап разбирается");
        assert_eq!(stage.goal_id.as_deref(), Some("goal-1"));
        assert!(stage.starts_at.is_none());
        assert_eq!(WorkspaceStage::transitions("planned"), &["active", "skipped"]);
        assert_eq!(WorkspaceStage::transitions("active"), &["completed", "skipped", "planned"]);
        assert_eq!(WorkspaceStage::transitions("completed"), &["active"]);
        assert_eq!(WorkspaceStage::transitions("skipped"), &["active", "planned"]);
    }

    #[test]
    fn activity_page_and_cost_summary_parse() {
        let page: ActivityPage = serde_json::from_value(serde_json::json!({
            "items": [{"id": 5, "kind": "goal.created", "actor": "writer",
                       "actor_kind": "human", "workspace_id": "ws-1",
                       "summary": "событие", "occurred_at": "2026-12-07T00:00:00Z"}],
            "next_cursor": "3", "has_more": true
        }))
        .expect("страница активности разбирается");
        assert_eq!(page.items[0].id, 5);
        assert_eq!(page.next_cursor, "3");
        assert!(page.has_more);

        let summary: CostSummary = serde_json::from_value(serde_json::json!({
            "scope": "workspace", "scope_id": "ws-1", "workspace_id": "ws-1",
            "complete": false, "note": "журнал стоимости недоступен",
            "spend": {"total_cost_usd": 1.5, "total_tokens": 42000, "prompt_tokens": 40000,
                      "completion_tokens": 2000, "cached_tokens": 0, "run_count": 2,
                      "model_calls": 4, "elapsed_ms": 9000, "active_ms": 3000},
            "budgets": []
        }))
        .expect("сводка затрат разбирается");
        assert!(!summary.complete);
        assert_eq!(summary.spend.total_tokens, 42000);
        assert_eq!(summary.budgets, Vec::new());
    }
}
