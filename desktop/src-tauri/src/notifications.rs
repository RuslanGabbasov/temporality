//! Система уведомлений (§13 ТЗ): управление вниманием, а не информационный шум.
//!
//! Классы и приоритеты, агрегация по `group_key`, режим Focus / Do Not Disturb,
//! отсутствие дублирования каналов, настройки per-agent/per-workspace,
//! глубокие ссылки (`action_route`) и нативные уведомления ОС.
#![allow(dead_code)]

use std::collections::HashMap;
use std::sync::OnceLock;
use std::time::Duration;

use chrono::{DateTime, Utc};
use protocol::ids::{new_id, NotificationId};
use protocol::{Notification, NotificationClass, NotificationPriority, NotificationSettings};
use tauri::{App, AppHandle, Emitter, Manager};
use tauri_plugin_notification::NotificationExt;

/// Окно дедупликации: одинаковые события из разных каналов не дублируются.
const DEDUP_WINDOW: Duration = Duration::from_secs(60);

/// Значимость класса уведомления для порога нативного показа.
pub fn class_severity(class: NotificationClass) -> u8 {
    match class {
        NotificationClass::Informational => 0,
        NotificationClass::Progress => 1,
        NotificationClass::Runtime => 2,
        NotificationClass::Success => 3,
        NotificationClass::Attention => 4,
        NotificationClass::Critical => 5,
    }
}

/// Настройки уведомлений по умолчанию: нативно — только требующие внимания.
pub fn default_settings() -> NotificationSettings {
    NotificationSettings {
        do_not_disturb: false,
        min_native_class: NotificationClass::Attention,
        per_origin: Vec::new(),
    }
}

/// Результат публикации уведомления.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum PushOutcome {
    /// Уведомление добавлено.
    Added(NotificationId),
    /// Событие агрегировано в существующее уведомление группы.
    Aggregated { into: NotificationId, total: u32 },
    /// Дубликат недавнего события — повторно не показывается.
    Duplicate,
    /// Источник отключён в настройках.
    Suppressed,
}

/// Хранилище уведомлений локального профиля.
#[derive(Debug, Clone)]
pub struct NotificationStore {
    items: Vec<Notification>,
    settings: NotificationSettings,
    recent_keys: Vec<(DateTime<Utc>, String)>,
    group_counts: HashMap<String, u32>,
}

impl Default for NotificationStore {
    fn default() -> Self {
        Self {
            items: Vec::new(),
            settings: default_settings(),
            recent_keys: Vec::new(),
            group_counts: HashMap::new(),
        }
    }
}

impl NotificationStore {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn settings(&self) -> &NotificationSettings {
        &self.settings
    }

    pub fn set_settings(&mut self, settings: NotificationSettings) -> NotificationSettings {
        self.settings = settings;
        self.settings.clone()
    }

    /// Список уведомлений: новые первыми.
    pub fn list(&self) -> Vec<Notification> {
        self.items.clone()
    }

    pub fn unread_count(&self) -> usize {
        self.items.iter().filter(|n| !n.read).count()
    }

    /// Уведомления, требующие решения/внимания (Attention + Critical, непрочитанные).
    pub fn attention_required(&self) -> usize {
        self.items
            .iter()
            .filter(|n| {
                !n.read
                    && matches!(
                        n.class,
                        NotificationClass::Attention | NotificationClass::Critical
                    )
            })
            .count()
    }

    pub fn critical_unread(&self) -> usize {
        self.items
            .iter()
            .filter(|n| !n.read && n.class == NotificationClass::Critical)
            .count()
    }

    /// Пометить уведомление прочитанным; `false` — идентификатор не найден.
    pub fn mark_read(&mut self, notification_id: &str) -> bool {
        match self
            .items
            .iter_mut()
            .find(|n| n.id.as_str() == notification_id)
        {
            Some(item) => {
                item.read = true;
                true
            }
            None => false,
        }
    }

    /// Включён ли источник в настройках (точное имя или префикс `agent:*`).
    pub fn origin_enabled(&self, origin: Option<&str>) -> bool {
        let Some(origin) = origin else {
            return true;
        };
        let mut decision = true;
        for (pattern, enabled) in &self.settings.per_origin {
            let matched = if let Some(prefix) = pattern.strip_suffix('*') {
                origin.starts_with(prefix)
            } else {
                pattern == origin
            };
            if matched {
                decision = *enabled;
            }
        }
        decision
    }

    /// Показывать ли уведомление нативно с учётом DND и настроек.
    pub fn native_allowed(&self, notification: &Notification) -> bool {
        if !self.origin_enabled(notification.origin.as_deref()) {
            return false;
        }
        if self.settings.do_not_disturb {
            // Focus: только критичные события прерывают пользователя.
            return notification.class == NotificationClass::Critical
                || notification.priority == NotificationPriority::Urgent;
        }
        class_severity(notification.class) >= class_severity(self.settings.min_native_class)
    }

    /// Публикация уведомления: дедупликация, агрегация по `group_key`, добавление.
    pub fn push(&mut self, mut event: Notification, now: DateTime<Utc>) -> PushOutcome {
        if !self.origin_enabled(event.origin.as_deref()) {
            return PushOutcome::Suppressed;
        }
        let key = dedup_key(&event);
        self.recent_keys
            .retain(|(at, _)| now.signed_duration_since(*at) <= chrono::Duration::from_std(DEDUP_WINDOW).unwrap_or_default());
        if self.recent_keys.iter().any(|(_, k)| k == &key) {
            return PushOutcome::Duplicate;
        }
        self.recent_keys.push((now, key));

        if let Some(group_key) = event.group_key.clone() {
            let existing = self.items.iter_mut().find(|n| {
                !n.read && n.group_key.as_deref() == Some(group_key.as_str())
            });
            if let Some(existing) = existing {
                let count = self.group_counts.entry(group_key).or_insert(1);
                *count += 1;
                let total = *count;
                existing.body = Some(match existing.body.take() {
                    Some(body) => format!("{body} (всего: {total})"),
                    None => format!("Всего событий: {total}"),
                });
                if event.priority > existing.priority {
                    existing.priority = event.priority;
                }
                return PushOutcome::Aggregated {
                    into: existing.id.clone(),
                    total,
                };
            }
            self.group_counts.entry(group_key).or_insert(1);
        }

        event.read = false;
        let id = event.id.clone();
        self.items.insert(0, event);
        PushOutcome::Added(id)
    }
}

fn dedup_key(event: &Notification) -> String {
    format!(
        "{:?}|{}|{}|{}",
        event.class,
        event.title,
        event.body.as_deref().unwrap_or(""),
        event.origin.as_deref().unwrap_or("")
    )
}

/// Создание уведомления с глубокой ссылкой на диалог/операцию (§13.3).
pub fn make_notification(
    class: NotificationClass,
    priority: NotificationPriority,
    title: &str,
    body: Option<&str>,
    action_route: Option<&str>,
    group_key: Option<&str>,
    origin: Option<&str>,
) -> Notification {
    Notification {
        id: new_id::<NotificationId>(),
        class,
        priority,
        title: title.to_string(),
        body: body.map(str::to_string),
        created_at: Utc::now(),
        action_route: action_route.map(str::to_string),
        group_key: group_key.map(str::to_string),
        read: false,
        origin: origin.map(str::to_string),
    }
}

/// Локальное исполнение на машине пользователя (§5.2 плана UX): tool_id
/// протокола — любой из них агент решается запустить только осознанно,
/// поэтому вызов виден в центре уведомлений и нативно (класс Attention).
pub fn is_local_execution_tool(tool_id: &str) -> bool {
    matches!(tool_id, "shell" | "docker" | "docker_compose" | "http" | "browser" | "files")
}

/// Короткое человеческое описание вызова из аргументов тула: что именно
/// собирается делать агент (команда/путь/URL). Одна строка, до 80 символов —
/// тело уведомления, не журнал.
fn local_tool_detail(args: &serde_json::Value) -> String {
    let value = ["command", "path", "file_path", "url", "query", "pattern"]
        .iter()
        .find_map(|key| args.get(*key))
        .cloned()
        .unwrap_or(serde_json::Value::Null);
    let raw = match value {
        serde_json::Value::String(text) => text,
        serde_json::Value::Array(items) => items
            .iter()
            .filter_map(|item| item.as_str())
            .collect::<Vec<_>>()
            .join(" "),
        _ => String::new(),
    };
    let line = raw.split_whitespace().collect::<Vec<_>>().join(" ");
    let mut line = line.chars().take(80).collect::<String>();
    if raw.chars().count() > 80 {
        line.push('…');
    }
    line
}

/// Уведомление о вызове агентом локального тула (§13): класс Attention —
/// нативно по умолчанию (min_native_class), агрегация по агенту в group_key,
/// источник runtime (глушится per-origin настройками).
pub fn local_tool_event(request: &protocol::ToolRequest) -> Notification {
    let detail = local_tool_detail(&request.arguments);
    let body = if detail.is_empty() {
        request.tool_id.clone()
    } else {
        format!("{}: {detail}", request.tool_id)
    };
    make_notification(
        NotificationClass::Attention,
        NotificationPriority::Normal,
        "Локальная операция",
        Some(&body),
        request
            .task_id
            .as_ref()
            .map(|task| format!("task://{}", task.as_str()).to_string())
            .as_deref(),
        Some(&format!("local-exec:{}", request.agent_id.as_str())),
        Some("runtime"),
    )
}

/// Операция остановлена до решения пользователя (§5.2 шаг 5): команда вне
/// allowlist уходит в awaiting_human, карточка разрешения поднимается в чате —
/// уведомление класса Attention доносит это в центр и нативно. Без group_key:
/// каждая ожидающая операция видна отдельно (агрегация скрыла бы команду).
/// Оценка риска супервайзера видна в теле — опасность видна до открытия чата.
pub fn awaiting_human_event(
    request: &protocol::ToolRequest,
    assessment: &supervision::risk::RiskAssessment,
) -> Notification {
    let detail = local_tool_detail(&request.arguments);
    let base = if detail.is_empty() {
        request.tool_id.clone()
    } else {
        format!("{}: {detail}", request.tool_id)
    };
    let body = format!(
        "{base} — ожидает вашего решения · риск {}",
        assessment.level.as_str()
    );
    make_notification(
        NotificationClass::Attention,
        NotificationPriority::Normal,
        "Требуется решение: локальная операция",
        Some(&body),
        request
            .task_id
            .as_ref()
            .map(|task| {
                // Фрагмент — id карточки HITL (hreq-{request_id}): переход из
                // уведомления скроллит к карточке решения в ленте диалога.
                format!("task://{}#hreq-{}", task.as_str(), request.request_id.as_str())
            })
            .as_deref(),
        None,
        Some("runtime"),
    )
}

static APP_HANDLE: OnceLock<AppHandle> = OnceLock::new();

/// Событие приложения «открыть то, о чём было уведомление». Фронтенд слушает
/// его и переходит к месту возникновения события (§5.3 «из любого элемента
/// должно быть возможно вернуться к месту возникновения события»).
pub const NOTIFICATION_OPEN_EVENT: &str = "desktop://notification-open";

/// Ключ, под которым глубокая ссылка лежит в данных нативного уведомления.
const DEEP_LINK_KEY: &str = "deep_link";

/// Инициализация системы уведомлений: сохранение хэндла приложения для
/// нативных уведомлений ОС и обработка нажатия на уведомление.
pub fn init(app: &App) -> tauri::Result<()> {
    let _ = APP_HANDLE.set(app.handle().clone());
    register_action_handler(app.handle());
    Ok(())
}

/// Нажатие на уведомление открывает то, о чём оно было.
///
/// Раньше уведомление только показывалось: deep link (`task://…`,
/// `task://…#hreq-…`) формировался, но не передавался системе и некому было
/// обработать нажатие. Клик по уведомлению ничего не открывал, и человек
/// видел в центре уведомлений операции агента, к которым нельзя перейти.
fn register_action_handler(app: &AppHandle) {
    let handle = app.clone();
    let _ = app.notification().on_action(move |performed| {
        // "tap" — нажатие на само уведомление; кнопки действий мы не заводим.
        if performed.action_id() != "tap" {
            return;
        }
        let link = performed
            .notification()
            .and_then(|notification| notification.extra().get(DEEP_LINK_KEY))
            .and_then(|value| value.as_str())
            .map(str::to_string);
        let Some(link) = link else { return };
        // Окно приложения выводится на передний план: человек нажал на
        // уведомление, чтобы попасть в приложение, а не остаться в фоне.
        focus_main_window(&handle);
        let _ = handle.emit(NOTIFICATION_OPEN_EVENT, link);
    });
}

/// Вывести главное окно приложения на передний план.
fn focus_main_window(app: &AppHandle) {
    if let Some(window) = app.get_webview_window("main") {
        let _ = window.unminimize();
        let _ = window.show();
        let _ = window.set_focus();
    }
}

/// Нативное уведомление ОС через `tauri-plugin-notification`.
///
/// В данные уведомления кладётся глубокая ссылка (`action_route`) — по ней
/// нажатие открывает нужную сессию, диалог или карточку решения.
pub fn show_native(event: &Notification) {
    let Some(app) = APP_HANDLE.get() else {
        return;
    };
    let mut builder = app.notification().builder().title(event.title.clone());
    if let Some(body) = &event.body {
        builder = builder.body(body.clone());
    }
    if let Some(link) = &event.action_route {
        builder = builder.extra(DEEP_LINK_KEY, link.clone());
    }
    let _ = builder.show();
}

/// Публикация уведомления с показом нативного уведомления по настройкам.
pub fn dispatch(
    store: &mut NotificationStore,
    event: Notification,
    now: DateTime<Utc>,
) -> PushOutcome {
    let native = store.native_allowed(&event);
    let outcome = store.push(event.clone(), now);
    if native && matches!(outcome, PushOutcome::Added(_)) {
        show_native(&event);
    }
    outcome
}

#[cfg(test)]
mod tests {
    use super::*;
    use protocol::ids::new_id;

    fn notification(group_key: Option<&str>, origin: Option<&str>) -> Notification {
        make_notification(
            NotificationClass::Attention,
            NotificationPriority::Normal,
            "Требуется решение",
            Some("агент ожидает согласования"),
            Some("hitl://request/1"),
            group_key,
            origin,
        )
    }

    #[test]
    fn aggregates_events_by_group_key() {
        let mut store = NotificationStore::new();
        let now = Utc::now();
        let first = store.push(notification(Some("agent-1:progress"), None), now);
        assert!(matches!(first, PushOutcome::Added(_)));

        let second = store.push(
            make_notification(
                NotificationClass::Attention,
                NotificationPriority::Normal,
                "Требуется решение",
                Some("этап 2: агент ожидает согласования"),
                None,
                Some("agent-1:progress"),
                None,
            ),
            now,
        );
        assert!(matches!(second, PushOutcome::Aggregated { total: 2, .. }));
        assert_eq!(store.list().len(), 1);
        assert!(store.list()[0]
            .body
            .as_deref()
            .unwrap()
            .contains("всего: 2"));
    }

    #[test]
    fn duplicates_from_multiple_channels_are_not_repeated() {
        let mut store = NotificationStore::new();
        let now = Utc::now();
        let mut original = notification(None, Some("workspace:ws-1"));
        original.id = new_id::<NotificationId>();
        let mut duplicate = original.clone();
        duplicate.id = new_id::<NotificationId>();

        assert!(matches!(
            store.push(original, now),
            PushOutcome::Added(_)
        ));
        assert_eq!(store.push(duplicate, now), PushOutcome::Duplicate);
        assert_eq!(store.list().len(), 1);

        // После окна дедупликации событие может повториться.
        let later = now + chrono::Duration::seconds(61);
        let mut later_notification = notification(None, Some("workspace:ws-1"));
        later_notification.id = new_id::<NotificationId>();
        assert!(matches!(
            store.push(later_notification, later),
            PushOutcome::Added(_)
        ));
    }

    #[test]
    fn focus_mode_suppresses_all_but_critical() {
        let mut store = NotificationStore::new();
        store.set_settings(NotificationSettings {
            do_not_disturb: true,
            ..default_settings()
        });

        let attention = notification(None, None);
        assert!(!store.native_allowed(&attention));

        let critical = make_notification(
            NotificationClass::Critical,
            NotificationPriority::Urgent,
            "Сбой локального исполнения",
            None,
            None,
            None,
            Some("runtime"),
        );
        assert!(store.native_allowed(&critical));
    }

    #[test]
    fn per_origin_settings_suppress_sources() {
        let mut store = NotificationStore::new();
        store.set_settings(NotificationSettings {
            do_not_disturb: false,
            min_native_class: NotificationClass::Attention,
            per_origin: vec![("agent:noisy".into(), false), ("workspace:*".into(), true)],
        });

        let noisy = notification(None, Some("agent:noisy"));
        assert_eq!(store.push(noisy, Utc::now()), PushOutcome::Suppressed);
        assert_eq!(store.list().len(), 0);

        let workspace = notification(None, Some("workspace:ws-9"));
        assert!(store.native_allowed(&workspace));
    }

    #[test]
    fn mark_read_and_counts() {
        let mut store = NotificationStore::new();
        let id = match store.push(notification(None, None), Utc::now()) {
            PushOutcome::Added(id) => id,
            other => panic!("unexpected outcome: {other:?}"),
        };
        store.push(
            make_notification(
                NotificationClass::Critical,
                NotificationPriority::Urgent,
                "Сбой",
                None,
                None,
                None,
                Some("runtime"),
            ),
            Utc::now(),
        );
        assert_eq!(store.unread_count(), 2);
        assert_eq!(store.attention_required(), 2);
        assert_eq!(store.critical_unread(), 1);

        assert!(store.mark_read(id.as_str()));
        assert!(!store.mark_read("missing"));
        assert_eq!(store.unread_count(), 1);
    }

    fn request(tool_id: &str, arguments: serde_json::Value) -> protocol::ToolRequest {
        let hash = protocol::ToolRequest::compute_payload_hash(tool_id, "1.0", &arguments, None);
        protocol::ToolRequest {
            request_id: protocol::ids::ToolRequestId::new("req-1"),
            task_id: None,
            saga_id: None,
            agent_id: protocol::ids::AgentId::new("agent-1"),
            supervisor_context_id: None,
            node_id: protocol::ids::ExecutionNodeId::new("node-1"),
            tool_id: tool_id.into(),
            tool_version: "1.0".into(),
            arguments,
            working_directory: None,
            requested_resources: vec![],
            expected_effects: vec![],
            expected_result_schema: None,
            risk_context: None,
            requested_capabilities: vec![],
            timeout_seconds: None,
            expiration: None,
            payload_hash: hash,
            created_at: Utc::now(),
        }
    }

    #[test]
    fn local_tools_are_recognized_by_protocol_tool_id() {
        for tool in ["shell", "docker", "docker_compose", "http", "browser", "files"] {
            assert!(is_local_execution_tool(tool), "{tool} — локальное исполнение");
        }
        assert!(!is_local_execution_tool("run_command"));
        assert!(!is_local_execution_tool(""));
    }

    #[test]
    fn local_tool_event_carries_command_and_aggregates_by_agent() {
        let event = local_tool_event(&request(
            "shell",
            serde_json::json!({ "command": ["cargo", "test", "./..."] }),
        ));
        assert_eq!(event.class, NotificationClass::Attention);
        assert_eq!(event.title, "Локальная операция");
        assert_eq!(event.body.as_deref(), Some("shell: cargo test ./..."));
        assert_eq!(event.origin.as_deref(), Some("runtime"));
        assert_eq!(event.group_key.as_deref(), Some("local-exec:agent-1"));
        // Нативно по умолчанию: Attention >= min_native_class.
        let mut store = NotificationStore::new();
        assert!(store.native_allowed(&event));
        // Повторный вызов агрегируется в одно уведомление группы.
        assert!(matches!(store.push(event, Utc::now()), PushOutcome::Added(_)));
        let outcome = store.push(local_tool_event(&request("shell", serde_json::json!({ "command": "ls" }))), Utc::now());
        assert!(matches!(outcome, PushOutcome::Aggregated { total: 2, .. }));
    }

    #[test]
    fn local_tool_detail_reads_path_and_caps_length() {
        assert_eq!(
            local_tool_detail(&serde_json::json!({ "path": "/workspace/report.md" })),
            "/workspace/report.md"
        );
        let long = "x".repeat(120);
        let detail = local_tool_detail(&serde_json::json!({ "command": long }));
        assert_eq!(detail.chars().count(), 81); // 80 + многоточие
        assert!(detail.ends_with('…'));
        // Нет известных ключей — пустое описание, тело станет просто именем тула.
        assert_eq!(local_tool_detail(&serde_json::json!({ "other": 1 })), "");
    }

    #[test]
    fn awaiting_human_event_names_command_and_stays_separate() {
        let req = request("shell", serde_json::json!({ "command": "npm run dev" }));
        let assessment = supervision::risk::classify(&req);
        let event = awaiting_human_event(&req, &assessment);
        assert_eq!(event.class, NotificationClass::Attention);
        assert_eq!(event.title, "Требуется решение: локальная операция");
        assert_eq!(
            event.body.as_deref(),
            Some(
                format!(
                    "shell: npm run dev — ожидает вашего решения · риск {}",
                    assessment.level.as_str()
                )
                .as_str()
            )
        );
        assert_eq!(event.origin.as_deref(), Some("runtime"));
        // Нативно по умолчанию: Attention >= min_native_class.
        let mut store = NotificationStore::new();
        assert!(store.native_allowed(&event));
        // Без group_key: разные операции одного агента не агрегируются —
        // каждую нужно решить отдельно.
        assert!(matches!(store.push(event, Utc::now()), PushOutcome::Added(_)));
        let other = request("shell", serde_json::json!({ "command": "export PATH=..." }));
        let outcome = store.push(
            awaiting_human_event(&other, &supervision::risk::classify(&other)),
            Utc::now(),
        );
        assert!(matches!(outcome, PushOutcome::Added(_)));
    }

    #[test]
    fn awaiting_human_event_route_points_at_the_question_card() {
        // Переход из уведомления должен попадать в карточку решения (§13):
        // фрагмент — id карточки hreq-{request_id} в ленте диалога.
        let mut req = request("shell", serde_json::json!({ "command": "npm run dev" }));
        req.task_id = Some(protocol::ids::TaskId::new("task-9"));
        let event = awaiting_human_event(&req, &supervision::risk::classify(&req));
        assert_eq!(event.action_route.as_deref(), Some("task://task-9#hreq-req-1"));
    }
}
