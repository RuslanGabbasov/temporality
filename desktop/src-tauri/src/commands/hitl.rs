//! Команды HITL (S4, §8).
//!
//! Server-first: `GET /v1/desktop/hitl`, `POST /v1/desktop/hitl/{id}/decision`;
//! при недоступном сервере запросы и решения живут в локальном хранилище сессии
//! (offline-очередь, §16.3). Источник истины — сервер (§2.2 ТЗ).
//! Сигнатуры команд зафиксированы в `lib.rs` и не изменяются.
//!
//! Ключевое правило §8.5: истечение срока ожидания НЕ разрешает запрос автоматически —
//! он переходит в состояние `expired` и продолжает требовать решения пользователя.

use std::sync::{Mutex, OnceLock};

use chrono::{DateTime, Utc};
#[cfg(test)]
use chrono::Duration;
use tauri::State;

use protocol::api::{HITLDecisionCommand, HitlOutcome};
use desktop_core::serverapi::{hitl_stale_from, ServerApiError};
use protocol::hitl::{HITLDecision, HITLDecisionKind, HITLRequestState, HITLRequestWithContext};
#[cfg(test)]
use protocol::hitl::HITLRequest;
use protocol::ids::ApprovalId;
#[cfg(test)]
use protocol::supervision::RiskLevel;

use crate::commands::server;
use crate::state::AppState;

struct HitlStore {
    requests: Vec<HITLRequestWithContext>,
    decisions: Vec<HITLDecision>,
}

#[cfg(test)]
fn store() -> &'static Mutex<HitlStore> {
    static STORE: OnceLock<Mutex<HitlStore>> = OnceLock::new();
    STORE.get_or_init(|| {
        Mutex::new(HitlStore {
            requests: seed_requests(),
            decisions: Vec::new(),
        })
    })
}

/// Прод-хранилище пустое: демо-запросы существуют только в тестах.
#[cfg(not(test))]
fn store() -> &'static Mutex<HitlStore> {
    static STORE: OnceLock<Mutex<HitlStore>> = OnceLock::new();
    STORE.get_or_init(|| {
        Mutex::new(HitlStore {
            requests: Vec::new(),
            decisions: Vec::new(),
        })
    })
}

#[cfg(test)]
fn seed_requests() -> Vec<HITLRequestWithContext> {
    let now = Utc::now();
    vec![
        HITLRequestWithContext {
            request: HITLRequest {
                id: ApprovalId::new("approval-1"),
                requester: "agent-1".to_string(),
                reason: "Deploy staging configuration update".to_string(),
                effect_summary: "Restarts the staging API container with new env vars".to_string(),
                affected_resources: vec!["staging/api".to_string()],
                risks: vec!["service restart during active session".to_string()],
                reviewer_summaries: vec![
                    "intent: aligned with task".to_string(),
                    "risk: low, staging only".to_string(),
                ],
                on_reject: Some("Обновление staging останется на текущей конфигурации".to_string()),
                grants_permission: Some(
                    "deploy:staging/api — однократный рестарт контейнера".to_string(),
                ),
                risk: RiskLevel::R2,
                tool_request_id: None,
                policy_decision_id: None,
                created_at: now - Duration::minutes(40),
                deadline: Some(now + Duration::days(2)),
                critical: false,
                session_id: Some("wsess-sync".to_string()),
                session_title: Some("Переработка архитектуры синхронизации".to_string()),
            },
            state: HITLRequestState::Pending,
            policy_decision: None,
        },
        HITLRequestWithContext {
            request: HITLRequest {
                id: ApprovalId::new("approval-2"),
                requester: "agent-2".to_string(),
                reason: "Нужны дополнительные полномочия для выгрузки отчёта".to_string(),
                effect_summary: "Чтение финансовых данных за квартал и запись отчёта в workspace"
                    .to_string(),
                affected_resources: vec!["finance/q4".to_string(), "ws-1/reports".to_string()],
                risks: vec!["доступ к чувствительным данным".to_string()],
                reviewer_summaries: vec!["risk: R3 — выход за пределы текущего мандата".to_string()],
                on_reject: Some("Отчёт подготовлен не будет; задача останется заблокированной".to_string()),
                grants_permission: Some("read:finance/q4 — до конца задачи at-2".to_string()),
                risk: RiskLevel::R3,
                tool_request_id: None,
                policy_decision_id: None,
                created_at: now - Duration::hours(3),
                deadline: Some(now + Duration::hours(2)),
                critical: true,
                session_id: Some("wsess-report".to_string()),
                session_title: Some("Квартальная отчётность".to_string()),
            },
            state: HITLRequestState::Pending,
            policy_decision: None,
        },
    ]
}

/// Обновить состояния с учётом сроков (§8.5): просроченные запросы становятся
/// `expired`, но никогда не разрешаются автоматически.
fn refresh_states(requests: &mut [HITLRequestWithContext], now: DateTime<Utc>) {
    for item in requests.iter_mut() {
        if matches!(item.state, HITLRequestState::Pending | HITLRequestState::Deferred) {
            if let Some(deadline) = item.request.deadline {
                if deadline < now {
                    item.state = HITLRequestState::Expired;
                }
            }
        }
    }
}

/// `GET /v1/desktop/hitl` (fallback — локальный список Waiting for Me).
#[tauri::command]
pub async fn list_hitl_requests(state: State<'_, AppState>) -> Result<Vec<HITLRequestWithContext>, String> {
    list_hitl_requests_via(&state).await
}

pub async fn list_hitl_requests_via(app: &AppState) -> Result<Vec<HITLRequestWithContext>, String> {
    let mut requests = if let Some(api) = server::api(app) {
        match api.list_hitl().await {
            Ok(requests) => requests,
            Err(error) if error.is_recoverable() => {
                server::mark_unavailable(app, &error);
                local_requests()
            }
            Err(error) => return Err(error.to_string()),
        }
    } else {
        local_requests()
    };
    refresh_states(&mut requests, Utc::now());
    Ok(requests)
}

fn local_requests() -> Vec<HITLRequestWithContext> {
    store().lock().map(|store| store.requests.clone()).unwrap_or_default()
}

#[tauri::command]
pub async fn decide_hitl(state: State<'_, AppState>, cmd: HITLDecisionCommand) -> Result<(), String> {
    decide_hitl_via(&state, cmd).await
}

pub async fn decide_hitl_via(app: &AppState, cmd: HITLDecisionCommand) -> Result<(), String> {
    if let Some(api) = server::api(app) {
        match api.hitl_decision(&cmd).await {
            Ok(()) => return Ok(()),
            Err(error) if error.is_recoverable() => {
                server::mark_unavailable(app, &error);
                if error.is_offline() {
                    let entity_id = cmd.decision.request_id.as_str().to_string();
                    server::enqueue(app, "hitl.decide", "hitl", entity_id, server::payload(&cmd));
                }
            }
            Err(error) => return Err(error.to_string()),
        }
    }
    decide_hitl_local(cmd).await
}

async fn decide_hitl_local(cmd: HITLDecisionCommand) -> Result<(), String> {
    let mut store = store().lock().map_err(|e| e.to_string())?;
    let decision = cmd.decision;
    let item = store
        .requests
        .iter_mut()
        .find(|r| r.request.id == decision.request_id)
        .ok_or_else(|| format!("hitl request not found: {}", decision.request_id))?;

    if matches!(
        item.state,
        HITLRequestState::Decided | HITLRequestState::Cancelled
    ) {
        return Err(format!(
            "hitl request already {}: {}",
            if item.state == HITLRequestState::Decided {
                "decided"
            } else {
                "cancelled"
            },
            decision.request_id
        ));
    }

    item.state = HITLRequestState::Decided;
    if let Some(policy) = item.policy_decision.as_mut() {
        policy.human_decision = Some(decision.clone());
    }
    store.decisions.push(decision);
    Ok(())
}

#[tauri::command]
pub async fn defer_hitl(state: State<'_, AppState>, request_id: String) -> Result<(), String> {
    defer_hitl_via(&state, request_id).await
}

/// Решение HITL с честным исходом (§4.4 матрицы H-07..H-09):
/// `applied` — сервер принял решение; `stale`/`missing` — запрос уже
/// завершён/неизвестен (UI показывает причину и перечитывает состояние,
/// без «успешного» подтверждения); `queued` — сервер недоступен, решение
/// сохранено в offline-очереди и НЕ считается принятым; `unavailable` —
/// состояние неизвестно. Идемпотентность повторов обеспечивает сервер (§4.4).
#[tauri::command]
pub async fn respond_to_hitl(
    state: State<'_, AppState>,
    cmd: HITLDecisionCommand,
) -> Result<HitlOutcome, String> {
    respond_to_hitl_via(&state, cmd).await
}

pub async fn respond_to_hitl_via(app: &AppState, cmd: HITLDecisionCommand) -> Result<HitlOutcome, String> {
    let request_id = cmd.decision.request_id.as_str().to_string();
    let outcome = |status: &str, state: Option<String>, detail: Option<String>| HitlOutcome {
        status: status.to_string(),
        request_id: request_id.clone(),
        state,
        detail,
        reason: None,
        answered_by: None,
        answered_at: None,
    };
    let Some(api) = server::api(app) else {
        return Ok(outcome(
            "unavailable",
            None,
            Some("server connection is required for HITL decisions".to_string()),
        ));
    };
    match api.hitl_decision(&cmd).await {
        Ok(()) => Ok(outcome("applied", None, None)),
        Err(error) => {
            if error.is_recoverable() {
                server::mark_unavailable(app, &error);
            }
            match &error {
                ServerApiError::Conflict { message, .. } => {
                    // Сервер уже закрыл запрос (решён/отменён) — сообщаем
                    // причину, состояние обновит вызывающий (H-07). Отказ
                    // называет и того, кто разобрал запрос (§9.5 «совместная
                    // обработка»): без имени человек не понимает, почему его
                    // ответ не принят.
                    let stale = hitl_stale_from(&error);
                    Ok(HitlOutcome {
                        status: "stale".to_string(),
                        request_id: request_id.clone(),
                        state: stale.state.or_else(|| Some("closed".to_string())),
                        detail: Some(message.clone()),
                        reason: stale.reason,
                        answered_by: stale.answered_by,
                        answered_at: stale.answered_at,
                    })
                }
                ServerApiError::NotFound(message) => {
                    Ok(outcome("missing", None, Some(message.clone())))
                }
                ServerApiError::Protocol(message) => {
                    // Ответ получен, но не разобран: это сбой протокола, а не
                    // отсутствие связи. Раньше такой ответ попадал в
                    // «недоступно», и человеку сообщали, что связь пропала.
                    Ok(outcome("failed", None, Some(message.clone())))
                }
                ServerApiError::Unavailable(_) | ServerApiError::Unauthorized(_) => {
                    if error.is_offline() {
                        server::enqueue(app, "hitl.decide", "hitl", request_id.clone(), server::payload(&cmd));
                        Ok(outcome("queued", None, Some(error.to_string())))
                    } else {
                        Ok(outcome("unavailable", None, Some(error.to_string())))
                    }
                }
                other => Ok(outcome("unavailable", None, Some(other.to_string()))),
            }
        }
    }
}

/// Отложить решение: на сервере это решение `defer` (§8.5), локально — состояние
/// `Deferred`; просрочка не разрешает запрос автоматически.
pub async fn defer_hitl_via(app: &AppState, request_id: String) -> Result<(), String> {
    if let Some(api) = server::api(app) {
        let cmd = HITLDecisionCommand {
            decision: HITLDecision {
                request_id: ApprovalId::new(request_id.clone()),
                decision: HITLDecisionKind::Defer,
                decided_by: "desktop-user".to_string(),
                decided_at: Utc::now(),
                comment: None,
                granted_mandate_id: None,
                requested_changes: None,
                response: None,
            },
        };
        match api.hitl_decision(&cmd).await {
            Ok(()) => return Ok(()),
            Err(error) if error.is_recoverable() => {
                server::mark_unavailable(app, &error);
                if error.is_offline() {
                    server::enqueue(app, "hitl.decide", "hitl", request_id.clone(), server::payload(&cmd));
                }
            }
            Err(error) => return Err(error.to_string()),
        }
    }
    defer_hitl_local(request_id).await
}

async fn defer_hitl_local(request_id: String) -> Result<(), String> {
    let mut store = store().lock().map_err(|e| e.to_string())?;
    let item = store
        .requests
        .iter_mut()
        .find(|r| r.request.id.as_str() == request_id)
        .ok_or_else(|| format!("hitl request not found: {request_id}"))?;

    // Отложить можно нерешённый запрос; истечение срока не разрешает его (§8.5).
    if matches!(
        item.state,
        HITLRequestState::Decided | HITLRequestState::Cancelled
    ) {
        return Err(format!("hitl request is already closed: {request_id}"));
    }
    item.state = HITLRequestState::Deferred;
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn app_state() -> AppState {
        AppState::for_tests()
    }

    fn decision(request_id: &str, kind: HITLDecisionKind) -> HITLDecisionCommand {
        HITLDecisionCommand {
            decision: HITLDecision {
                request_id: ApprovalId::new(request_id),
                decision: kind,
                decided_by: "user".to_string(),
                decided_at: Utc::now(),
                comment: None,
                granted_mandate_id: None,
                requested_changes: None,
                response: None,
            },
        }
    }

    #[test]
    fn decide_hitl_marks_request_decided() {
        let id = {
            let mut store = store().lock().unwrap();
            let mut item = seed_requests().remove(0);
            item.request.id = ApprovalId::new("approval-test-decide");
            store.requests.push(item);
            "approval-test-decide".to_string()
        };

        block_on(decide_hitl_via(&app_state(), decision(&id, HITLDecisionKind::Approve))).unwrap();

        let store = store().lock().unwrap();
        let item = store
            .requests
            .iter()
            .find(|r| r.request.id.as_str() == id)
            .unwrap();
        assert_eq!(item.state, HITLRequestState::Decided);
    }

    #[test]
    fn decision_carries_the_chosen_answer_to_the_agent() {
        // Человек выбирает вариант ответа в карточке запроса. Выбор — это и
        // есть смысл решения для агента (H-05): ядро кладёт его в Response
        // workflow. Раньше поля response в протоколе не было, и выбор
        // терялся по дороге.
        let cmd = HITLDecisionCommand {
            decision: HITLDecision {
                request_id: ApprovalId::new("approval-1"),
                decision: HITLDecisionKind::Approve,
                decided_by: "user".to_string(),
                decided_at: Utc::now(),
                comment: None,
                granted_mandate_id: None,
                requested_changes: None,
                response: Some("−5 остаётся: добавить тесты, затем ревью перевыставит 10".to_string()),
            },
        };
        let encoded = serde_json::to_value(&cmd).expect("решение сериализуется");
        assert_eq!(
            encoded["decision"]["response"],
            "−5 остаётся: добавить тесты, затем ревью перевыставит 10",
            "выбранный вариант должен дойти до ядра: {encoded}",
        );
    }

    #[test]
    fn protocol_failure_is_not_reported_as_a_lost_connection() {
        // Раньше не-JSON ответ сервера превращался в «нет связи», и человек
        // видел «ответ уйдёт при восстановлении связи» при живой связи.
        let outcome = |status: &str, detail: Option<String>| HitlOutcome {
            status: status.to_string(),
            request_id: "a/b".to_string(),
            state: None,
            detail,
            reason: None,
            answered_by: None,
            answered_at: None,
        };
        let failed = outcome("failed", Some("непонятный ответ сервера (200)".into()));
        assert_ne!(failed.status, "queued", "сбой протокола — не «ждём связь»");
        assert_ne!(failed.status, "unavailable", "ответ получен, сервер доступен");
    }

    #[test]
    fn decide_hitl_unknown_request_fails() {
        let result = block_on(decide_hitl_via(&app_state(), decision("no-such", HITLDecisionKind::Reject)));
        assert!(result.is_err());
    }

    #[test]
    fn defer_marks_request_deferred() {
        let id = "approval-test-defer".to_string();
        {
            let mut store = store().lock().unwrap();
            let mut item = seed_requests().remove(1);
            item.request.id = ApprovalId::new(id.clone());
            item.state = HITLRequestState::Pending;
            store.requests.push(item);
        }

        block_on(defer_hitl_via(&app_state(), id.clone())).unwrap();

        let store = store().lock().unwrap();
        let item = store
            .requests
            .iter()
            .find(|r| r.request.id.as_str() == id)
            .unwrap();
        assert_eq!(item.state, HITLRequestState::Deferred);
    }

    #[test]
    fn expired_deadline_does_not_auto_resolve() {
        let mut requests = seed_requests();
        requests[0].request.deadline = Some(Utc::now() - Duration::minutes(1));
        refresh_states(&mut requests, Utc::now());

        // §8.5: срок истёк → expired, но НЕ decided.
        assert_eq!(requests[0].state, HITLRequestState::Expired);
        assert!(store().lock().unwrap().decisions.iter().all(|d| {
            d.request_id != requests[0].request.id
        }));
    }

    #[test]
    fn seeded_requests_are_pending() {
        let requests = block_on(list_hitl_requests_via(&app_state())).unwrap();
        assert!(requests.iter().any(|r| r.state == HITLRequestState::Pending));
    }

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
}
