//! Команды реестра сред исполнения (§3, §13.1–13.2 ТЗ): среды, рабочие
//! области, управление доступностью (§3.5) и активные мандаты (§13.4).
//!
//! Server-first: все операции идут в agent-kernel (`/v1/desktop/execution-targets`,
//! `/v1/desktop/mandates`); локального фолбэка у реестра нет. Изменения при
//! недоступной сети ставятся в offline-очередь и повторяются при восстановлении
//! (§16.3). Секреты подключения через UI не проходят: передаются только
//! ссылки вида credential_ref (§3.4).

use serde_json::Value;
use tauri::State;

use desktop_core::serverapi::{
    CreateExecutionTargetCommand, CreateExecutionWorkspaceCommand, DesktopMandateRow,
    ExecutionTargetDetail, ExecutionTargetRow, ExecutionWorkspaceRow, ServerApiError,
    UpdateExecutionTargetCommand,
};

use crate::commands::server;
use crate::state::AppState;

const SERVER_REQUIRED: &str = "сервер не подключён";

/// Чтение через серверный API: недоступный сервер отмечается в индикаторе (§16.3).
pub(crate) async fn call_api<T>(
    state: &State<'_, AppState>,
    call: impl std::future::Future<Output = Result<T, ServerApiError>>,
) -> Result<T, String> {
    match call.await {
        Ok(value) => Ok(value),
        Err(error) => {
            if error.is_recoverable() {
                server::mark_unavailable(state, &error);
            }
            Err(error.to_string())
        }
    }
}

/// Изменение через серверный API: offline-сбой ставит мутацию в очередь (§16.3),
/// payload обязан совпадать с REST-телом маршрута из route_mutation.
async fn call_mutation<T>(
    state: &State<'_, AppState>,
    operation: &str,
    entity_type: &str,
    entity_id: String,
    payload: Value,
    call: impl std::future::Future<Output = Result<T, ServerApiError>>,
) -> Result<T, String> {
    match call.await {
        Ok(value) => Ok(value),
        Err(error) => {
            if error.is_recoverable() {
                server::mark_unavailable(state, &error);
            }
            if error.is_offline() {
                server::enqueue(state, operation, entity_type, entity_id, payload);
            }
            Err(error.to_string())
        }
    }
}

/// `GET /v1/desktop/execution-targets` — реестр сред пользователя (§3.1).
#[tauri::command]
pub async fn list_execution_targets(state: State<'_, AppState>) -> Result<Vec<ExecutionTargetRow>, String> {
    let api = server::api(&state).ok_or(SERVER_REQUIRED)?;
    call_api(&state, api.list_execution_targets()).await
}

/// `GET /v1/desktop/execution-targets/{id}` — карточка среды (§3.4).
#[tauri::command]
pub async fn get_execution_target(
    state: State<'_, AppState>,
    target_id: String,
) -> Result<ExecutionTargetDetail, String> {
    let api = server::api(&state).ok_or(SERVER_REQUIRED)?;
    call_api(&state, api.get_execution_target(&target_id)).await
}

/// `POST /v1/desktop/execution-targets` — регистрация среды (§3.1).
/// Регистрация без сервера не ставится в очередь: id назначает сервер.
#[tauri::command]
pub async fn create_execution_target(
    state: State<'_, AppState>,
    cmd: CreateExecutionTargetCommand,
) -> Result<ExecutionTargetRow, String> {
    let api = server::api(&state).ok_or(SERVER_REQUIRED)?;
    call_api(&state, api.create_execution_target(&cmd)).await
}

/// `PATCH /v1/desktop/execution-targets/{id}` — имя, доверие, доступность (§3.5).
#[tauri::command]
pub async fn update_execution_target(
    state: State<'_, AppState>,
    cmd: UpdateExecutionTargetCommand,
) -> Result<ExecutionTargetRow, String> {
    let api = server::api(&state).ok_or(SERVER_REQUIRED)?;
    let target_id = cmd.target_id.clone();
    let payload = server::payload(&cmd);
    call_mutation(
        &state,
        "targets.update",
        "execution_target",
        target_id,
        payload,
        api.update_execution_target(&cmd),
    )
    .await
}

/// `DELETE /v1/desktop/execution-targets/{id}` — отзыв регистрации (§3.5).
#[tauri::command]
pub async fn revoke_execution_target(
    state: State<'_, AppState>,
    target_id: String,
) -> Result<ExecutionTargetRow, String> {
    let api = server::api(&state).ok_or(SERVER_REQUIRED)?;
    let payload = serde_json::json!({ "target_id": target_id.clone() });
    call_mutation(
        &state,
        "targets.revoke",
        "execution_target",
        target_id.clone(),
        payload,
        api.revoke_execution_target(&target_id),
    )
    .await
}

/// `DELETE /v1/desktop/execution-targets/{id}/permanent` — безвозвратное
/// удаление отозванной среды. Не ставится в offline-очередь: удаление
/// обязано дойти до сервера (иначе запись «вернулась» бы после переподключения).
#[tauri::command]
pub async fn delete_execution_target(
    state: State<'_, AppState>,
    target_id: String,
) -> Result<(), String> {
    let api = server::api(&state).ok_or(SERVER_REQUIRED)?;
    call_api(&state, api.delete_execution_target(&target_id)).await
}

/// `POST /v1/desktop/nodes/{id}/reinstate` — вернуть свою машину в строй
/// (§3.5): снимает отзыв узла и восстанавливает workstation-цель. Использует
/// id узла приложения — возврат всегда относится к этой машине.
#[tauri::command]
pub async fn reinstate_workstation(state: State<'_, AppState>) -> Result<(), String> {
    let api = server::api(&state).ok_or(SERVER_REQUIRED)?;
    let node_id = state.runtime.node().id.as_str().to_string();
    call_api(&state, api.reinstate_workstation_node(&node_id)).await?;
    // Сразу выводим цикл heartbeat из паузы 409, не дожидаясь WS-события.
    state.core.node_heartbeat_wake.notify_one();
    Ok(())
}

/// `POST /v1/desktop/ssh/host-key` — отпечаток host key SSH-сервера (§15.1):
/// проба без аутентификации, чтобы заполнить поле пиннинга.
#[tauri::command]
pub async fn probe_ssh_host_key(
    state: State<'_, AppState>,
    host: String,
    port: Option<u16>,
) -> Result<String, String> {
    let api = server::api(&state).ok_or(SERVER_REQUIRED)?;
    call_api(&state, api.probe_ssh_host_key(host.trim(), port.unwrap_or(22))).await
}

/// `POST /v1/desktop/execution-targets/{id}/workspaces` — рабочая область (§2.2).
#[tauri::command]
pub async fn create_execution_workspace(
    state: State<'_, AppState>,
    cmd: CreateExecutionWorkspaceCommand,
) -> Result<ExecutionWorkspaceRow, String> {
    let api = server::api(&state).ok_or(SERVER_REQUIRED)?;
    let workspace_name = cmd.name.clone();
    let payload = server::payload(&cmd);
    call_mutation(
        &state,
        "targets.workspaces.create",
        "execution_workspace",
        workspace_name,
        payload,
        api.create_execution_workspace(&cmd),
    )
    .await
}

/// `DELETE /v1/desktop/execution-workspaces/{id}` — удаление рабочей области.
#[tauri::command]
pub async fn delete_execution_workspace(
    state: State<'_, AppState>,
    workspace_id: String,
) -> Result<ExecutionWorkspaceRow, String> {
    let api = server::api(&state).ok_or(SERVER_REQUIRED)?;
    let payload = serde_json::json!({ "workspace_id": workspace_id.clone() });
    call_mutation(
        &state,
        "targets.workspaces.delete",
        "execution_workspace",
        workspace_id.clone(),
        payload,
        api.delete_execution_workspace(&workspace_id),
    )
    .await
}

/// `GET /v1/desktop/mandates` — действительные мандаты пользователя (§13.4).
#[tauri::command]
pub async fn list_execution_mandates(state: State<'_, AppState>) -> Result<Vec<DesktopMandateRow>, String> {
    let api = server::api(&state).ok_or(SERVER_REQUIRED)?;
    call_api(&state, api.list_execution_mandates()).await
}

/// `POST /v1/desktop/mandates/{id}/revoke` — отзыв мандата одним действием (§13.4).
#[tauri::command]
pub async fn revoke_execution_mandate(
    state: State<'_, AppState>,
    mandate_id: String,
) -> Result<DesktopMandateRow, String> {
    let api = server::api(&state).ok_or(SERVER_REQUIRED)?;
    let payload = serde_json::json!({ "mandate_id": mandate_id.clone() });
    call_mutation(
        &state,
        "mandates.revoke",
        "mandate",
        mandate_id.clone(),
        payload,
        api.revoke_execution_mandate(&mandate_id),
    )
    .await
}
