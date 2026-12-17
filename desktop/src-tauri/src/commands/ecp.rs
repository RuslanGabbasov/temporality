//! Команды Execution Control Plane (docs/execution-control-plane.md §5–§13):
//! Control Room (§8), Runtime Control (§7), Intervention Management (§6),
//! события исполнения (§4), Operation Details (§5.3), аналитика (§5.2),
//! Alerts (§12), Watch (§13) и консоль операции (§5.5).
//!
//! Server-first: все операции идут в agent-kernel (`/v1/desktop/control-room`,
//! `/v1/desktop/runs/*`, `/v1/desktop/interventions`, `/v1/desktop/execution-events`,
//! `/v1/agent/console/*`); локального фолбэка у ECP нет — без сервера UI получает
//! честную ошибку (§2.5). Имена команд — префикс `ecp_`, чтобы не пересекаться
//! с параллельными потоками разработки.
//!
//! Особенность контура управления (§16.3): деструктивные действия без
//! `"confirm": true` возвращают НЕ ошибку, а `EcpActionResult.confirmation`
//! с анонсом затрагиваемых объектов (§9.5) — действие не выполнено, UI должен
//! показать подтверждение и повторить запрос с `confirm: true`.

use serde_json::Value;
use tauri::State;

use desktop_core::ecpapi::{EcpApi, EcpApiError};
use desktop_core::serverapi::ServerApiError;
use protocol::{
    EcpAcknowledgeBody, EcpActionResult, EcpAlert, EcpAlertReactBody, EcpConsoleTail,
    EcpControlBody, EcpControlRoom, EcpDeviationReport, EcpEventsPage, EcpIntervention,
    EcpInterventionDraft, EcpInterventionScope, EcpIntentMap, EcpOperationReport, EcpSession,
    EcpTargetPauseResult, EcpWatch, EcpWatchDeletion, EcpWatchDraft,
};

use crate::commands::server;
use crate::state::AppState;

/// Клиент ECP API: адрес и bearer-токен из Secure Storage (§16).
fn api(state: &State<'_, AppState>) -> Result<EcpApi, String> {
    let base_url = server::server_url(state);
    EcpApi::new(&base_url, server::stored_token(state)).map_err(|error| error.to_string())
}

/// Ошибка ECP API → строка команды + offline-индикатор (§16.3).
fn report(state: &State<'_, AppState>, error: &EcpApiError) -> String {
    if error.is_recoverable() {
        let mapped = if error.is_unauthenticated() {
            ServerApiError::Unauthorized(error.message.clone())
        } else {
            ServerApiError::Unavailable(error.message.clone())
        };
        server::mark_unavailable(state, &mapped);
    }
    error.to_string()
}

/// Пустые фильтры не отправляются: сервер различает «не задано» и пустоту.
fn query_pairs(pairs: Vec<(String, String)>) -> Vec<(String, String)> {
    pairs
        .into_iter()
        .filter(|(key, value)| !key.is_empty() && !value.is_empty())
        .collect()
}

// -- Control Room (§8) -------------------------------------------------------

/// `GET /v1/desktop/control-room` — список исполнений, группы внимания (§8).
#[tauri::command]
pub async fn ecp_control_room(state: State<'_, AppState>) -> Result<EcpControlRoom, String> {
    let api = api(&state)?;
    api.control_room().await.map_err(|error| report(&state, &error))
}

// -- Runtime Control (§7) ----------------------------------------------------

/// `POST /v1/desktop/runs/{id}/pause|resume|stop` (§7.1–7.4).
/// Без `confirm` деструктивное действие может вернуть `confirmation` (§16.3).
#[tauri::command]
#[allow(clippy::too_many_arguments)]
pub async fn ecp_run_action(
    state: State<'_, AppState>,
    run_id: String,
    action: String,
    reason: Option<String>,
    confirm: Option<bool>,
) -> Result<EcpActionResult, String> {
    let api = api(&state)?;
    let action = match action.as_str() {
        "pause" | "resume" | "stop" => action,
        other => return Err(format!("недопустимое действие Run: {other}")),
    };
    let body = EcpControlBody {
        reason,
        confirm,
        limits: None,
        client_request_id: None,
    };
    api.run_control(&run_id, &action, &body)
        .await
        .map_err(|error| report(&state, &error))
}

/// `POST /v1/desktop/operations/{id}/stop` — Stop Operation (§7.3).
#[tauri::command]
pub async fn ecp_stop_operation(
    state: State<'_, AppState>,
    operation_id: String,
    reason: Option<String>,
    confirm: Option<bool>,
) -> Result<EcpActionResult, String> {
    let api = api(&state)?;
    let body = EcpControlBody {
        reason,
        confirm,
        limits: None,
        client_request_id: None,
    };
    api.stop_operation(&operation_id, &body)
        .await
        .map_err(|error| report(&state, &error))
}

/// `POST /v1/desktop/targets/{id}/emergency-stop` — Emergency Stop (§7.8).
#[tauri::command]
pub async fn ecp_emergency_stop_target(
    state: State<'_, AppState>,
    target_id: String,
    reason: Option<String>,
    confirm: Option<bool>,
) -> Result<EcpActionResult, String> {
    let api = api(&state)?;
    let body = EcpControlBody {
        reason,
        confirm,
        limits: None,
        client_request_id: None,
    };
    api.emergency_stop_target(&target_id, &body)
        .await
        .map_err(|error| report(&state, &error))
}

/// `POST /v1/desktop/targets/{id}/pause` — составное управление (§7.9):
/// сервер приостанавливает все активные Run среды; ответ несёт per-run
/// результат (§22.5). Действие не деструктивно — без confirm.
#[tauri::command]
pub async fn ecp_pause_target(
    state: State<'_, AppState>,
    target_id: String,
    reason: Option<String>,
    client_request_id: Option<String>,
) -> Result<EcpTargetPauseResult, String> {
    let api = api(&state)?;
    let body = EcpControlBody {
        reason,
        confirm: None,
        limits: None,
        client_request_id,
    };
    api.pause_target(&target_id, &body)
        .await
        .map_err(|error| report(&state, &error))
}

/// Управление мандатом (§7.5–7.7): suspend | resume | restrict через маршруты
/// Control Service; restrict получает сужаемые `limits` (§7.6); revoke —
/// Intervention `revoke_mandate` (§7.7) с общим контуром подтверждения (§16.3).
#[tauri::command]
pub async fn ecp_mandate_action(
    state: State<'_, AppState>,
    mandate_id: String,
    action: String,
    reason: Option<String>,
    confirm: Option<bool>,
    limits: Option<Value>,
) -> Result<EcpActionResult, String> {
    let api = api(&state)?;
    let body = EcpControlBody {
        reason: reason.clone(),
        confirm,
        limits,
        client_request_id: None,
    };
    match action.as_str() {
        "suspend" | "resume" | "restrict" => api
            .mandate_control(&mandate_id, &action, &body)
            .await
            .map_err(|error| report(&state, &error)),
        "revoke" => {
            let draft = EcpInterventionDraft {
                intervention_type: "revoke_mandate".to_string(),
                scope: EcpInterventionScope {
                    scope_type: "mandate".to_string(),
                    mandate_id: mandate_id.clone(),
                    ..Default::default()
                },
                mandate_id: Some(mandate_id),
                reason,
                confirm: body.confirm,
                ..Default::default()
            };
            api.create_intervention(&draft)
                .await
                .map_err(|error| report(&state, &error))
        }
        other => Err(format!("недопустимое действие мандата: {other}")),
    }
}

// -- Intervention Management (§6) --------------------------------------------

/// `POST /v1/desktop/interventions` — инструкция или смешанное вмешательство
/// (§6.4/§11.2): текст + структурированные ограничения (§11.3).
#[tauri::command]
pub async fn ecp_create_intervention(
    state: State<'_, AppState>,
    draft: EcpInterventionDraft,
) -> Result<EcpActionResult, String> {
    let api = api(&state)?;
    api.create_intervention(&draft)
        .await
        .map_err(|error| report(&state, &error))
}

/// `GET /v1/desktop/interventions?...` — вмешательства по адресации (§6.2).
#[tauri::command]
#[allow(clippy::too_many_arguments)]
pub async fn ecp_list_interventions(
    state: State<'_, AppState>,
    run_id: Option<String>,
    target_id: Option<String>,
    operation_id: Option<String>,
    session_id: Option<String>,
    mandate_id: Option<String>,
    status: Option<String>,
    limit: Option<u32>,
) -> Result<Vec<EcpIntervention>, String> {
    let api = api(&state)?;
    let pairs = query_pairs(vec![
        ("run_id".into(), run_id.unwrap_or_default()),
        ("target_id".into(), target_id.unwrap_or_default()),
        ("operation_id".into(), operation_id.unwrap_or_default()),
        ("session_id".into(), session_id.unwrap_or_default()),
        ("mandate_id".into(), mandate_id.unwrap_or_default()),
        ("status".into(), status.unwrap_or_default()),
        (
            "limit".into(),
            limit.map(|value| value.to_string()).unwrap_or_default(),
        ),
    ]);
    let refs: Vec<(&str, &str)> = pairs
        .iter()
        .map(|(key, value)| (key.as_str(), value.as_str()))
        .collect();
    api.list_interventions(&refs)
        .await
        .map_err(|error| report(&state, &error))
}

/// `GET /v1/desktop/interventions/{id}` — карточка с обоснованием (§7.3).
#[tauri::command]
pub async fn ecp_get_intervention(
    state: State<'_, AppState>,
    intervention_id: String,
) -> Result<EcpActionResult, String> {
    let api = api(&state)?;
    api.get_intervention(&intervention_id)
        .await
        .map_err(|error| report(&state, &error))
}

/// `POST /v1/desktop/interventions/{id}/acknowledge` (§6.7).
#[tauri::command]
pub async fn ecp_acknowledge_intervention(
    state: State<'_, AppState>,
    intervention_id: String,
    understanding: Option<String>,
    plan_changes: Option<String>,
    applied: Option<bool>,
) -> Result<EcpActionResult, String> {
    let api = api(&state)?;
    let body = EcpAcknowledgeBody {
        understanding,
        plan_changes,
        applied,
    };
    api.acknowledge_intervention(&intervention_id, &body)
        .await
        .map_err(|error| report(&state, &error))
}

/// `POST /v1/desktop/interventions/{id}/cancel` — отмена инициатором (§6.5).
#[tauri::command]
pub async fn ecp_cancel_intervention(
    state: State<'_, AppState>,
    intervention_id: String,
    reason: Option<String>,
) -> Result<EcpActionResult, String> {
    let api = api(&state)?;
    let body = EcpControlBody {
        reason,
        confirm: None,
        limits: None,
        client_request_id: None,
    };
    api.cancel_intervention(&intervention_id, &body)
        .await
        .map_err(|error| report(&state, &error))
}

// -- Execution Events (§4) ---------------------------------------------------

/// `GET /v1/desktop/execution-events?...` — лента событий исполнения (§4.2).
#[tauri::command]
#[allow(clippy::too_many_arguments)]
pub async fn ecp_execution_events(
    state: State<'_, AppState>,
    run_id: Option<String>,
    target_id: Option<String>,
    event_type: Option<String>,
    since: Option<String>,
    limit: Option<u32>,
    cursor: Option<String>,
) -> Result<EcpEventsPage, String> {
    let api = api(&state)?;
    let pairs = query_pairs(vec![
        ("run_id".into(), run_id.unwrap_or_default()),
        ("target_id".into(), target_id.unwrap_or_default()),
        ("type".into(), event_type.unwrap_or_default()),
        ("since".into(), since.unwrap_or_default()),
        (
            "limit".into(),
            limit.map(|value| value.to_string()).unwrap_or_default(),
        ),
        ("cursor".into(), cursor.unwrap_or_default()),
    ]);
    let refs: Vec<(&str, &str)> = pairs
        .iter()
        .map(|(key, value)| (key.as_str(), value.as_str()))
        .collect();
    api.execution_events(&refs)
        .await
        .map_err(|error| report(&state, &error))
}

// -- Sessions (§3.5/§15.3) ---------------------------------------------------

/// `GET /v1/desktop/sessions?...` — сессии адаптеров (§3.5): состояние §14.3
/// деривативно, закрытые сессии несут причину разрыва.
#[tauri::command]
pub async fn ecp_list_sessions(
    state: State<'_, AppState>,
    target_id: Option<String>,
    mandate_id: Option<String>,
    run_id: Option<String>,
    limit: Option<u32>,
) -> Result<Vec<EcpSession>, String> {
    let api = api(&state)?;
    let pairs = query_pairs(vec![
        ("target_id".into(), target_id.unwrap_or_default()),
        ("mandate_id".into(), mandate_id.unwrap_or_default()),
        ("run_id".into(), run_id.unwrap_or_default()),
        (
            "limit".into(),
            limit.map(|value| value.to_string()).unwrap_or_default(),
        ),
    ]);
    let refs: Vec<(&str, &str)> = pairs
        .iter()
        .map(|(key, value)| (key.as_str(), value.as_str()))
        .collect();
    api.list_sessions(&refs)
        .await
        .map_err(|error| report(&state, &error))
}

// -- Operation Details (§5.3) ------------------------------------------------

/// `GET /v1/desktop/execution/analytics/runs/{id}/operations` — операции рана.
#[tauri::command]
pub async fn ecp_run_operations(
    state: State<'_, AppState>,
    run_id: String,
) -> Result<EcpOperationReport, String> {
    let api = api(&state)?;
    api.run_operations(&run_id)
        .await
        .map_err(|error| report(&state, &error))
}

// -- Analytics (§5.2) ---------------------------------------------------------

/// `GET /v1/desktop/execution/analytics/runs/{id}/intent-map` — Intent Map (§5.2).
#[tauri::command]
pub async fn ecp_run_intent_map(
    state: State<'_, AppState>,
    run_id: String,
) -> Result<EcpIntentMap, String> {
    let api = api(&state)?;
    api.run_intent_map(&run_id)
        .await
        .map_err(|error| report(&state, &error))
}

/// `GET /v1/desktop/execution/analytics/runs/{id}/deviations` — план-факт (§5.2/§12.4).
#[tauri::command]
pub async fn ecp_run_deviations(
    state: State<'_, AppState>,
    run_id: String,
) -> Result<EcpDeviationReport, String> {
    let api = api(&state)?;
    api.run_deviations(&run_id)
        .await
        .map_err(|error| report(&state, &error))
}

// -- Alerts (§12) --------------------------------------------------------------

/// `GET /v1/desktop/alerts?...` — карточки алертов с фильтрами (§15.3).
#[tauri::command]
#[allow(clippy::too_many_arguments)]
pub async fn ecp_list_alerts(
    state: State<'_, AppState>,
    status: Option<String>,
    severity: Option<String>,
    run_id: Option<String>,
    target_id: Option<String>,
    mandate_id: Option<String>,
    limit: Option<u32>,
) -> Result<Vec<EcpAlert>, String> {
    let api = api(&state)?;
    let pairs = query_pairs(vec![
        ("status".into(), status.unwrap_or_default()),
        ("severity".into(), severity.unwrap_or_default()),
        ("run_id".into(), run_id.unwrap_or_default()),
        ("target_id".into(), target_id.unwrap_or_default()),
        ("mandate_id".into(), mandate_id.unwrap_or_default()),
        (
            "limit".into(),
            limit.map(|value| value.to_string()).unwrap_or_default(),
        ),
    ]);
    let refs: Vec<(&str, &str)> = pairs
        .iter()
        .map(|(key, value)| (key.as_str(), value.as_str()))
        .collect();
    api.list_alerts(&refs)
        .await
        .map_err(|error| report(&state, &error))
}

/// `GET /v1/desktop/alerts/{id}` — карточка с обоснованием (§12.4).
#[tauri::command]
pub async fn ecp_get_alert(
    state: State<'_, AppState>,
    alert_id: String,
) -> Result<EcpAlert, String> {
    let api = api(&state)?;
    api.get_alert(&alert_id)
        .await
        .map_err(|error| report(&state, &error))
}

/// `POST /v1/desktop/alerts/{id}/acknowledge` — оператор подтвердил (§12.6).
/// Повтор идемпотентен; закрытый алерт — 409 `already_closed` (§15.5).
#[tauri::command]
pub async fn ecp_acknowledge_alert(
    state: State<'_, AppState>,
    alert_id: String,
    reason: Option<String>,
) -> Result<EcpAlert, String> {
    let api = api(&state)?;
    api.alert_transition(&alert_id, "acknowledge", reason.as_deref().unwrap_or(""))
        .await
        .map_err(|error| report(&state, &error))
}

/// `POST /v1/desktop/alerts/{id}/resolve` — разрешение алерта.
#[tauri::command]
pub async fn ecp_resolve_alert(
    state: State<'_, AppState>,
    alert_id: String,
    reason: Option<String>,
) -> Result<EcpAlert, String> {
    let api = api(&state)?;
    api.alert_transition(&alert_id, "resolve", reason.as_deref().unwrap_or(""))
        .await
        .map_err(|error| report(&state, &error))
}

/// `POST /v1/desktop/alerts/{id}/react` — реакция на алерт (§12.6).
/// Деструктивные реакции без `confirm` возвращают `confirmation` (§16.3) —
/// реакция НЕ применена, UI повторяет запрос с `confirm: true`.
#[tauri::command]
pub async fn ecp_react_alert(
    state: State<'_, AppState>,
    alert_id: String,
    action: String,
    reason: Option<String>,
    confirm: Option<bool>,
) -> Result<EcpActionResult, String> {
    let api = api(&state)?;
    let action = match action.as_str() {
        "notify"
        | "request_explanation"
        | "pause_run"
        | "block_operation"
        | "require_confirmation"
        | "suspend_mandate" => action,
        other => return Err(format!("недопустимая реакция на Alert: {other}")),
    };
    let body = EcpAlertReactBody {
        action,
        reason,
        confirm,
    };
    api.react_alert(&alert_id, &body)
        .await
        .map_err(|error| report(&state, &error))
}

// -- Watch (§13) ---------------------------------------------------------------

/// `GET /v1/desktop/watches` — подписки пользователя (self-scope §13.1).
#[tauri::command]
pub async fn ecp_list_watches(state: State<'_, AppState>) -> Result<Vec<EcpWatch>, String> {
    let api = api(&state)?;
    api.list_watches().await.map_err(|error| report(&state, &error))
}

/// `POST /v1/desktop/watches` — создание подписки (§13.2); 422 — валидация.
#[tauri::command]
pub async fn ecp_create_watch(
    state: State<'_, AppState>,
    draft: EcpWatchDraft,
) -> Result<EcpWatch, String> {
    let api = api(&state)?;
    api.create_watch(&draft)
        .await
        .map_err(|error| report(&state, &error))
}

/// `PATCH /v1/desktop/watches/{id}` — частичное обновление (§13.2):
/// `None` — поле не меняется, `clear_expires_at` снимает срок действия.
#[tauri::command]
pub async fn ecp_update_watch(
    state: State<'_, AppState>,
    watch_id: String,
    draft: EcpWatchDraft,
) -> Result<EcpWatch, String> {
    let api = api(&state)?;
    api.update_watch(&watch_id, &draft)
        .await
        .map_err(|error| report(&state, &error))
}

/// `DELETE /v1/desktop/watches/{id}` — удаление подписки (§13.2).
#[tauri::command]
pub async fn ecp_delete_watch(
    state: State<'_, AppState>,
    watch_id: String,
) -> Result<EcpWatchDeletion, String> {
    let api = api(&state)?;
    api.delete_watch(&watch_id)
        .await
        .map_err(|error| report(&state, &error))
}

// -- Terminal Output (§5.5) ---------------------------------------------------

/// `GET /v1/agent/console/{operationID}?project=` — снапшот вывода операции.
/// Консоль живёт в памяти ядра: 404 — честные `None` («нет данных»), не ошибка.
#[tauri::command]
pub async fn ecp_console_tail(
    state: State<'_, AppState>,
    operation_id: String,
    project: Option<String>,
) -> Result<Option<EcpConsoleTail>, String> {
    let api = api(&state)?;
    match api
        .console_tail(&operation_id, project.as_deref().unwrap_or(""))
        .await
    {
        Ok(tail) => Ok(Some(tail)),
        Err(error) if error.status == 404 => Ok(None),
        Err(error) => Err(report(&state, &error)),
    }
}

// -- Terminal Output: потоковое обновление (§9) -------------------------------

/// Событие потока консоли для UI (`desktop://console-stream`, §9.1): терминальный
/// вывод (chunk), маркеры потери (dropped), жизненный цикл (done) и статусы
/// переподключения (reconnecting/error) — раздельно, не смешивая.
#[derive(serde::Serialize, Clone)]
struct ConsoleStreamEnvelope {
    subscription_id: String,
    operation_id: String,
    #[serde(flatten)]
    event: desktop_core::ecpapi::ConsoleStreamEvent,
}

/// Живые подписки на поток: subscription_id → задача перекачки (§9).
static CONSOLE_STREAMS: std::sync::OnceLock<std::sync::Mutex<std::collections::HashMap<String, tauri::async_runtime::JoinHandle<()>>>> =
    std::sync::OnceLock::new();

fn console_streams() -> &'static std::sync::Mutex<std::collections::HashMap<String, tauri::async_runtime::JoinHandle<()>>> {
    CONSOLE_STREAMS.get_or_init(|| std::sync::Mutex::new(std::collections::HashMap::new()))
}

/// `ecp_console_stream_start` — подписка на поток stdout/stderr операции (§9.1):
/// SSE `/v1/agent/console/{id}/stream` перекачивается в Tauri-события
/// `desktop://console-stream`. Переподключение после потери связи — фоновое,
/// с cursor resume (без дублей и потерь); команды операции НЕ повторяются.
#[tauri::command]
pub async fn ecp_console_stream_start(
    app: tauri::AppHandle,
    state: State<'_, AppState>,
    subscription_id: String,
    operation_id: String,
    project: Option<String>,
    from_seq: Option<u64>,
) -> Result<(), String> {
    use tauri::Emitter;
    let api = api(&state)?;
    // Повторный старт той же подписки — перезапуск: старая задача гасится.
    if let Some(old) = console_streams().lock().unwrap().remove(&subscription_id) {
        old.abort();
    }
    let subscription = subscription_id.clone();
    let operation = operation_id.clone();
    let handle = tauri::async_runtime::spawn(async move {
        let _ = desktop_core::ecpapi::pump_console_stream(
            &api,
            &operation,
            project.as_deref().unwrap_or(""),
            from_seq.unwrap_or(0),
            &desktop_core::ecpapi::ConsoleStreamConfig::default(),
            |delay| tokio::time::sleep(delay),
            |event| {
                let envelope = ConsoleStreamEnvelope {
                    subscription_id: subscription.clone(),
                    operation_id: operation.clone(),
                    event,
                };
                let _ = app.emit("desktop://console-stream", envelope);
            },
        )
        .await;
        // Задача завершилась (done/ошибка) — вычищаем подписку из реестра.
        if let Ok(mut streams) = console_streams().lock() {
            streams.remove(&subscription);
        }
    });
    console_streams().lock().unwrap().insert(subscription_id, handle);
    Ok(())
}

/// `ecp_console_stream_stop` — отписка: поток закрывается, курсор сохранять не
/// нужно (следующая подписка продолжит с переданного from_seq).
#[tauri::command]
pub async fn ecp_console_stream_stop(subscription_id: String) -> Result<(), String> {
    if let Some(handle) = console_streams().lock().unwrap().remove(&subscription_id) {
        handle.abort();
    }
    Ok(())
}
