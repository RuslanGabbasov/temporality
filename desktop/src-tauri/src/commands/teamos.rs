//! Команды Team OS (§4–§13): workspaces, этапы, цели, обсуждения, активность,
//! бюджеты и затраты — прямой REST agent-kernel (`/v1/desktop/...`).
//!
//! Server-first без offline-фолбэка: командные сущности живут на сервере
//! (права владельца/участника проверяются там), маскирование чужих сущностей —
//! 404. При недоступном сервере ошибка отдаётся в UI, состояние помечается
//! offline (§16.3); очередь реплея для этих операций не применяется.

use protocol::{
    ActivityPage, CostSummary, DiscussionMessage, Goal, WorkBudget, Workspace, WorkspaceDiscussion,
    WorkspaceMember, WorkspaceStage,
};
use serde_json::Value;
use tauri::State;

use crate::commands::server;
use crate::state::AppState;

/// Вызывает метод API; при ошибке помечает состояние соединения и отдаёт текст.
macro_rules! api_call {
    ($state:expr, $api:expr, $call:expr) => {
        match $call.await {
            Ok(value) => Ok(value),
            Err(error) => {
                server::mark_unavailable($state, &error);
                Err(error.to_string())
            }
        }
    };
}

// -- Workspaces (§4) ---------------------------------------------------------

#[tauri::command(rename_all = "snake_case")]
pub async fn team_list_workspaces(state: State<'_, AppState>) -> Result<Vec<Workspace>, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(&state, api, api.list_workspaces())
}

#[tauri::command(rename_all = "snake_case")]
pub async fn team_create_workspace(
    state: State<'_, AppState>,
    name: String,
    description: Option<String>,
) -> Result<Value, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(&state, api, api.create_workspace(&name, description.as_deref()))
}

#[tauri::command(rename_all = "snake_case")]
pub async fn team_update_workspace(
    state: State<'_, AppState>,
    workspace_id: String,
    body: Value,
) -> Result<Value, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(&state, api, api.update_workspace(&workspace_id, &body))
}

#[tauri::command(rename_all = "snake_case")]
pub async fn team_workspace_members(
    state: State<'_, AppState>,
    workspace_id: String,
) -> Result<Vec<WorkspaceMember>, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(&state, api, api.workspace_members(&workspace_id))
}

#[tauri::command(rename_all = "snake_case")]
pub async fn team_add_workspace_member(
    state: State<'_, AppState>,
    workspace_id: String,
    user_id: String,
    role: Option<String>,
) -> Result<(), String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(
        &state,
        api,
        api.add_workspace_member(&workspace_id, &user_id, role.as_deref())
    )
}

#[tauri::command(rename_all = "snake_case")]
pub async fn team_remove_workspace_member(
    state: State<'_, AppState>,
    workspace_id: String,
    user_id: String,
) -> Result<(), String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(&state, api, api.remove_workspace_member(&workspace_id, &user_id))
}

// -- Stages (§8) -------------------------------------------------------------

#[tauri::command(rename_all = "snake_case")]
pub async fn team_list_stages(
    state: State<'_, AppState>,
    workspace_id: String,
) -> Result<Vec<WorkspaceStage>, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(&state, api, api.list_stages(&workspace_id))
}

#[tauri::command(rename_all = "snake_case")]
pub async fn team_create_stage(
    state: State<'_, AppState>,
    workspace_id: String,
    body: Value,
) -> Result<WorkspaceStage, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(&state, api, api.create_stage(&workspace_id, &body))
}

#[tauri::command(rename_all = "snake_case")]
pub async fn team_reorder_stages(
    state: State<'_, AppState>,
    workspace_id: String,
    stage_ids: Vec<String>,
) -> Result<(), String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(&state, api, api.reorder_stages(&workspace_id, &stage_ids))
}

#[tauri::command(rename_all = "snake_case")]
pub async fn team_update_stage(
    state: State<'_, AppState>,
    stage_id: String,
    body: Value,
) -> Result<WorkspaceStage, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(&state, api, api.update_stage(&stage_id, &body))
}

#[tauri::command(rename_all = "snake_case")]
pub async fn team_transition_stage(
    state: State<'_, AppState>,
    stage_id: String,
    status: String,
) -> Result<WorkspaceStage, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(&state, api, api.transition_stage(&stage_id, &status))
}

#[tauri::command(rename_all = "snake_case")]
pub async fn team_archive_stage(state: State<'_, AppState>, stage_id: String) -> Result<(), String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(&state, api, api.archive_stage(&stage_id))
}

// -- Goals (§5) ---------------------------------------------------------------

#[tauri::command(rename_all = "snake_case")]
pub async fn team_list_goals(
    state: State<'_, AppState>,
    workspace_id: Option<String>,
    status: Option<String>,
    include_archived: Option<bool>,
) -> Result<Vec<Goal>, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(
        &state,
        api,
        api.list_goals(
            workspace_id.as_deref(),
            status.as_deref(),
            include_archived.unwrap_or(false)
        )
    )
}

#[tauri::command(rename_all = "snake_case")]
pub async fn team_update_goal(
    state: State<'_, AppState>,
    goal_id: String,
    body: Value,
) -> Result<Goal, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(&state, api, api.update_goal(&goal_id, &body))
}

#[tauri::command(rename_all = "snake_case")]
pub async fn team_archive_goal(state: State<'_, AppState>, goal_id: String) -> Result<(), String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(&state, api, api.archive_goal(&goal_id))
}

#[tauri::command(rename_all = "snake_case")]
pub async fn team_set_goal_status(
    state: State<'_, AppState>,
    goal_id: String,
    status: String,
) -> Result<Goal, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(&state, api, api.set_goal_status(&goal_id, &status))
}

// -- Discussions (§9) ---------------------------------------------------------

#[tauri::command(rename_all = "snake_case")]
pub async fn team_list_discussions(
    state: State<'_, AppState>,
    workspace_id: String,
) -> Result<Vec<WorkspaceDiscussion>, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(&state, api, api.list_discussions(&workspace_id))
}

#[tauri::command(rename_all = "snake_case")]
pub async fn team_create_discussion(
    state: State<'_, AppState>,
    workspace_id: String,
    title: String,
    body: Option<String>,
) -> Result<WorkspaceDiscussion, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(
        &state,
        api,
        api.create_discussion(&workspace_id, &title, body.as_deref())
    )
}

#[tauri::command(rename_all = "snake_case")]
pub async fn team_discussion_messages(
    state: State<'_, AppState>,
    discussion_id: String,
) -> Result<Vec<DiscussionMessage>, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(&state, api, api.discussion_messages(&discussion_id))
}

#[tauri::command(rename_all = "snake_case")]
pub async fn team_post_discussion_message(
    state: State<'_, AppState>,
    discussion_id: String,
    body: String,
    author_kind: Option<String>,
) -> Result<DiscussionMessage, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(
        &state,
        api,
        api.post_discussion_message(&discussion_id, &body, author_kind.as_deref())
    )
}

#[tauri::command(rename_all = "snake_case")]
pub async fn team_close_discussion(
    state: State<'_, AppState>,
    discussion_id: String,
) -> Result<WorkspaceDiscussion, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(&state, api, api.close_discussion(&discussion_id))
}

#[tauri::command(rename_all = "snake_case")]
pub async fn team_reopen_discussion(
    state: State<'_, AppState>,
    discussion_id: String,
) -> Result<WorkspaceDiscussion, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(&state, api, api.reopen_discussion(&discussion_id))
}

// -- Activity (§10) -----------------------------------------------------------

/// Лента активности: нужен хотя бы один scope (workspace/goal/task), иначе 422.
#[tauri::command(rename_all = "snake_case")]
#[allow(clippy::too_many_arguments)]
pub async fn team_activity(
    state: State<'_, AppState>,
    workspace_id: Option<String>,
    goal_id: Option<String>,
    task_id: Option<String>,
    kinds: Option<String>,
    actor: Option<String>,
    from: Option<String>,
    to: Option<String>,
    cursor: Option<String>,
    since: Option<String>,
    limit: Option<u32>,
) -> Result<ActivityPage, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(
        &state,
        api,
        api.team_activity(
            workspace_id.as_deref(),
            goal_id.as_deref(),
            task_id.as_deref(),
            kinds.as_deref(),
            actor.as_deref(),
            from.as_deref(),
            to.as_deref(),
            cursor.as_deref(),
            since.as_deref(),
            limit
        )
    )
}

// -- Budgets and cost (§12) ---------------------------------------------------

#[tauri::command(rename_all = "snake_case")]
pub async fn team_list_budgets(
    state: State<'_, AppState>,
    scope_kind: String,
    scope_id: String,
) -> Result<Vec<WorkBudget>, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(&state, api, api.list_budgets(&scope_kind, &scope_id))
}

#[tauri::command(rename_all = "snake_case")]
pub async fn team_create_budget(
    state: State<'_, AppState>,
    body: Value,
) -> Result<WorkBudget, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(&state, api, api.create_budget(&body))
}

#[tauri::command(rename_all = "snake_case")]
pub async fn team_update_budget(
    state: State<'_, AppState>,
    budget_id: String,
    body: Value,
) -> Result<WorkBudget, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(&state, api, api.update_budget(&budget_id, &body))
}

#[tauri::command(rename_all = "snake_case")]
pub async fn team_archive_budget(state: State<'_, AppState>, budget_id: String) -> Result<(), String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(&state, api, api.archive_budget(&budget_id))
}

#[tauri::command(rename_all = "snake_case")]
pub async fn team_cost_summary(
    state: State<'_, AppState>,
    scope: String,
    scope_id: String,
) -> Result<CostSummary, String> {
    let api = server::api(&state).ok_or("сервер не подключён")?;
    api_call!(&state, api, api.cost_summary(&scope, &scope_id))
}
