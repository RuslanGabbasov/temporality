//! Команды HITL (S4, §8).
//!
//! Минимальная реализация до подключения к Temporality Server: локальное in-memory
//! хранилище запросов и решений. Источник истины — сервер (§2.2 ТЗ).
//! Сигнатуры команд зафиксированы в `lib.rs` и не изменяются.
//!
//! Ключевое правило §8.5: истечение срока ожидания НЕ разрешает запрос автоматически —
//! он переходит в состояние `expired` и продолжает требовать решения пользователя.

use std::sync::{Mutex, OnceLock};

use chrono::{DateTime, Duration, Utc};

use protocol::api::HITLDecisionCommand;
use protocol::hitl::{HITLDecision, HITLRequest, HITLRequestState, HITLRequestWithContext};
use protocol::ids::ApprovalId;
use protocol::supervision::RiskLevel;

struct HitlStore {
    requests: Vec<HITLRequestWithContext>,
    decisions: Vec<HITLDecision>,
}

fn store() -> &'static Mutex<HitlStore> {
    static STORE: OnceLock<Mutex<HitlStore>> = OnceLock::new();
    STORE.get_or_init(|| {
        Mutex::new(HitlStore {
            requests: seed_requests(),
            decisions: Vec::new(),
        })
    })
}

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

#[tauri::command]
pub fn list_hitl_requests() -> Result<Vec<HITLRequestWithContext>, String> {
    let mut store = store().lock().map_err(|e| e.to_string())?;
    refresh_states(&mut store.requests, Utc::now());
    Ok(store.requests.clone())
}

#[tauri::command]
pub async fn decide_hitl(cmd: HITLDecisionCommand) -> Result<(), String> {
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
pub async fn defer_hitl(request_id: String) -> Result<(), String> {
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
    use protocol::hitl::HITLDecisionKind;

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

        block_on(decide_hitl(decision(&id, HITLDecisionKind::Approve))).unwrap();

        let store = store().lock().unwrap();
        let item = store
            .requests
            .iter()
            .find(|r| r.request.id.as_str() == id)
            .unwrap();
        assert_eq!(item.state, HITLRequestState::Decided);
    }

    #[test]
    fn decide_hitl_unknown_request_fails() {
        let result = block_on(decide_hitl(decision("no-such", HITLDecisionKind::Reject)));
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

        block_on(defer_hitl(id.clone())).unwrap();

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
        let requests = list_hitl_requests().unwrap();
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
