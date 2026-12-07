//! Интеграционный smoke клиента против `desktop/mock-server` (эталон протокола).
//!
//! Полный цикл: снимок состояния → WS-события (hello/subscribe/ack) → gap →
//! перезапрос snapshot → команда → offline-очередь → поток исполнения.
//! Требует `node` с установленными зависимостями mock-server; без них тест
//! пропускается (не падает).

use std::path::PathBuf;
use std::process::{Child, Command};
use std::sync::Arc;
use std::time::Duration;

use desktop_core::connection::{ConnectionConfig, ConnectionManager, CoreEvent};
use desktop_core::diagnostics::DiagnosticsCollector;
use desktop_core::events::EventRouter;
use desktop_core::http::HttpClient;
use desktop_core::serverapi::{ServerApiClient, ServerApiError};
use desktop_core::state::{QueuedMutation, StateSync};
use desktop_core::transport::WsTransportFactory;
use protocol::api::{CreateTaskCommand, UpdateTaskCommand};
use protocol::{Priority, ServerMessage};
use serde_json::json;
use tokio::time::timeout;

struct MockServer {
    child: Child,
    base_url: String,
}

impl Drop for MockServer {
    fn drop(&mut self) {
        let _ = self.child.kill();
        let _ = self.child.wait();
    }
}

fn start_mock_server() -> Option<MockServer> {
    let dir = PathBuf::from(env!("CARGO_MANIFEST_DIR")).join("../../mock-server");
    if !dir.join("server.js").exists() {
        eprintln!("smoke пропущен: mock-server не найден в {}", dir.display());
        return None;
    }
    if Command::new("node").arg("--version").output().is_err() {
        eprintln!("smoke пропущен: node недоступен");
        return None;
    }
    let port = std::net::TcpListener::bind("127.0.0.1:0").ok()?.local_addr().ok()?.port();
    let child = Command::new("node")
        .arg("server.js")
        .current_dir(&dir)
        .env("PORT", port.to_string())
        .env("EMIT_INTERVAL_MS", "0")
        .stdout(std::process::Stdio::null())
        .stderr(std::process::Stdio::null())
        .spawn()
        .ok()?;
    Some(MockServer {
        child,
        base_url: format!("http://127.0.0.1:{port}"),
    })
}

async fn wait_ready(base_url: &str) -> bool {
    let http = HttpClient::new(base_url).expect("http url");
    for _ in 0..100 {
        if let Ok((200, _)) = http.request_status("GET", "/health", None).await {
            return true;
        }
        tokio::time::sleep(Duration::from_millis(100)).await;
    }
    false
}

async fn next_event(events: &mut tokio::sync::broadcast::Receiver<CoreEvent>) -> CoreEvent {
    loop {
        let event = match timeout(Duration::from_secs(10), events.recv()).await {
            Ok(Ok(event)) => event,
            Ok(Err(tokio::sync::broadcast::error::RecvError::Lagged(_))) => continue,
            Ok(Err(error)) => panic!("canal событий закрыт: {error}"),
            Err(_) => panic!("событие не пришло за 10 секунд"),
        };
        match event {
            CoreEvent::Status(_)
            | CoreEvent::Message(ServerMessage::Subscribed(_))
            | CoreEvent::Message(ServerMessage::Pong) => continue,
            other => return other,
        }
    }
}

fn task_event_data(title: &str) -> serde_json::Value {
    json!({
        "task": {
            "id": "task-1",
            "title": title,
            "status": "in_progress",
            "priority": "normal",
            "created_at": "2026-01-01T00:00:00Z",
            "updated_at": "2026-01-01T00:00:00Z"
        },
        "version": 2
    })
}

#[tokio::test]
async fn client_full_cycle_against_mock_server() {
    let Some(server) = start_mock_server() else {
        return;
    };
    assert!(
        wait_ready(&server.base_url).await,
        "mock-server не поднялся на {}",
        server.base_url
    );
    let api = ServerApiClient::new(&server.base_url).unwrap();

    // 1. Снимок состояния.
    let snapshot = api.fetch_state().await.unwrap();
    assert!(!snapshot.tasks.is_empty(), "mock-server отдаёт задачи");
    assert!(snapshot.event_cursor.is_some());

    // 2. WS-цикл: hello/subscribe → события → ack; gap → перезапрос snapshot.
    let diagnostics = Arc::new(DiagnosticsCollector::new());
    let state_sync = Arc::new(StateSync::new(Arc::clone(&diagnostics)));
    let manager = Arc::new(ConnectionManager::new(
        Arc::new(WsTransportFactory),
        Arc::new(EventRouter::new()),
        Arc::clone(&state_sync),
        Arc::clone(&diagnostics),
    ));
    let mut events = manager.subscribe();
    manager
        .connect(ConnectionConfig::new(server.base_url.clone(), "smoke-client"))
        .await
        .expect("ws handshake");

    api.call(
        "POST",
        "/v1/desktop/dev/emit",
        Some(&json!({ "event_type": "task.updated", "data": task_event_data("Обновлено событием") })),
    )
    .await
    .unwrap();

    let batch = match next_event(&mut events).await {
        CoreEvent::Message(ServerMessage::Events(batch)) => batch,
        other => panic!("ожидалась пачка событий: {other:?}"),
    };
    assert_eq!(batch.cursor, "1");
    assert_eq!(batch.events[0].event_type, "task.updated");
    let titles: Vec<String> = state_sync.snapshot().tasks.into_iter().map(|t| t.title).collect();
    assert_eq!(titles, vec!["Обновлено событием".to_string()], "событие применилось к состоянию");

    api.call("POST", "/v1/desktop/dev/gap", None).await.unwrap();
    api.call(
        "POST",
        "/v1/desktop/dev/emit",
        Some(&json!({ "event_type": "task.updated", "data": task_event_data("После gap") })),
    )
    .await
    .unwrap();

    let mut saw_gap = false;
    let mut saw_snapshot = false;
    for _ in 0..4 {
        match next_event(&mut events).await {
            CoreEvent::Gap { .. } => saw_gap = true,
            CoreEvent::Snapshot(snapshot) => {
                saw_snapshot = true;
                assert!(snapshot.event_cursor.is_some());
            }
            CoreEvent::Message(ServerMessage::Events(_)) => {}
            other => panic!("неожиданное событие после gap: {other:?}"),
        }
        if saw_gap && saw_snapshot {
            break;
        }
    }
    assert!(saw_gap && saw_snapshot, "gap должен приводить к перезапросу snapshot");

    // 3. Команда: REST-маршрут → fallback операционного стиля mock-сервера.
    let task = api
        .create_task(&CreateTaskCommand {
            text: "Задача из smoke".into(),
            title: None,
            description: None,
            project_id: None,
            due_at: None,
            scheduled_at: None,
            priority: Some("high".into()),
            estimate_minutes: Some(30),
            source_inbox_item_id: None,
        })
        .await
        .expect("create_task");
    assert_eq!(task.title, "Задача из smoke");
    assert_eq!(task.priority, Priority::High);

    // Конфликт версий возвращается типизированно.
    let conflict = api
        .update_task(&UpdateTaskCommand {
            task_id: task.id.clone(),
            title: None,
            description: None,
            status: Some("completed".into()),
            priority: None,
            assignee: None,
            due_at: None,
            scheduled_at: None,
            estimate_minutes: None,
            clear_due_at: false,
            clear_scheduled_at: false,
            expected_version: Some(999),
        })
        .await
        .unwrap_err();
    match conflict {
        ServerApiError::Conflict { server_version, .. } => assert_eq!(server_version, Some(1)),
        other => panic!("ожидался конфликт версий: {other:?}"),
    }

    // 4. Offline-очередь: replay мутации при восстановлении.
    let queued = QueuedMutation::new("task", "", "tasks.create", json!({ "text": "Из очереди" }));
    state_sync.enqueue_mutation(queued.clone());
    let outcome = state_sync.connection_restored(&api).await;
    assert_eq!(outcome.applied, vec![queued.id.clone()]);
    assert_eq!(state_sync.queued_mutations(), 0);

    // 5. Потоковый вывод исполнения (WS /v1/desktop/execution).
    let chunks = timeout(Duration::from_secs(15), api.execution_stream("tool-smoke"))
        .await
        .expect("execution stream timeout")
        .expect("execution stream");
    assert!(!chunks.is_empty());
    assert_eq!(chunks.last().unwrap().chunk, "completed");

    manager.disconnect().await;
}
