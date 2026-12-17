//! Команды учётных данных Credential Broker
//! (docs/unified-execution-enviroment.md §9): список метаданных, создание,
//! запись значения и удаление.
//!
//! Значения секретов — write-only (§9.1): команда передаёт значение серверу
//! один раз, но никогда не возвращает его в UI и не ставит в offline-очередь
//! (секрет не должен храниться вне зашифрованного хранилища сервера).

use serde::{Deserialize, Serialize};
use tauri::State;

use desktop_core::serverapi::{SecretCreateCommand, SecretRow};

use crate::commands::server;
use crate::commands::targets::call_api;
use crate::state::AppState;

const SERVER_REQUIRED: &str = "сервер не подключён";

/// Аргументы создания учётной записи: значение — только на запись.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SecretCreateArgs {
    pub name: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub description: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub value: Option<String>,
}

/// `GET /v1/workspace/secrets` — метаданные учётных данных (без значений).
#[tauri::command]
pub async fn list_secrets(state: State<'_, AppState>) -> Result<Vec<SecretRow>, String> {
    let api = server::api(&state).ok_or(SERVER_REQUIRED)?;
    call_api(&state, api.list_secrets()).await
}

/// `POST /v1/workspace/secrets` — создать учётную запись (provider=builtin;
/// значение передаётся только на запись и не возвращается).
#[tauri::command]
pub async fn create_secret(
    state: State<'_, AppState>,
    args: SecretCreateArgs,
) -> Result<SecretRow, String> {
    let api = server::api(&state).ok_or(SERVER_REQUIRED)?;
    let name = args.name.trim().to_owned();
    if name.is_empty() {
        return Err("имя учётной записи не может быть пустым".to_owned());
    }
    call_api(
        &state,
        api.create_secret(&SecretCreateCommand {
            name,
            provider: Some("builtin".to_owned()),
            description: args.description.filter(|d| !d.trim().is_empty()),
            value: args.value.filter(|v| !v.is_empty()),
        }),
    )
    .await
}

/// `POST /v1/workspace/secrets/{id}/value` — записать или сменить значение.
/// Значение не логируется и не кэшируется на клиенте.
#[tauri::command]
pub async fn set_secret_value(
    state: State<'_, AppState>,
    secret_id: String,
    value: String,
) -> Result<(), String> {
    if value.is_empty() {
        return Err("значение не может быть пустым".to_owned());
    }
    let api = server::api(&state).ok_or(SERVER_REQUIRED)?;
    call_api(&state, api.set_secret_value(&secret_id, &value)).await
}

/// `DELETE /v1/workspace/secrets/{id}` — удалить учётную запись.
#[tauri::command]
pub async fn delete_secret(state: State<'_, AppState>, secret_id: String) -> Result<(), String> {
    let api = server::api(&state).ok_or(SERVER_REQUIRED)?;
    call_api(&state, api.delete_secret(&secret_id)).await
}
