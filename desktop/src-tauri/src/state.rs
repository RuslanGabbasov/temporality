//! Состояние приложения: сервисы Rust Core и локального исполнения (§11.2).
//!
//! Сервисы создаются при старте и передаются командам через `State<'_, AppState>`.

use std::path::PathBuf;
use std::sync::atomic::AtomicBool;
use std::sync::{Arc, RwLock};

use desktop_core::auth::{CredentialVault, FileSecretStore, ServerProfile};
use desktop_core::connection::ConnectionManager;
use desktop_core::diagnostics::DiagnosticsCollector;
use desktop_core::events::EventRouter;
use desktop_core::persistence::SyncPersistence;
use desktop_core::serverapi::ServerApiClient;
use desktop_core::state::StateSync;
use desktop_core::sync::SyncRunner;
use desktop_core::transport::WsTransportFactory;
use localruntime::node::LocalNode;
use localruntime::{LocalPolicy, LocalRuntimeService, TerminalRegistry};
use protocol::ids::ExecutionNodeId;

use crate::commands::cockpit::CockpitStore;
use crate::notifications::NotificationStore;
use crate::settings::AppSettings;

/// Сервисы Rust Core (§11.2): соединение, авторизация, синхронизация, диагностика.
pub struct CoreServices {
    pub connection: Arc<ConnectionManager>,
    pub vault: CredentialVault,
    pub profile: RwLock<Option<ServerProfile>>,
    /// Типизированный клиент API сервера (server-first команды).
    pub server_api: RwLock<Option<Arc<ServerApiClient>>>,
    /// Состояние авторизации: `unconfigured` | `authenticated` | `unauthenticated`.
    pub auth_state: RwLock<String>,
    /// Пользователь (subject) последнего успешного входа.
    pub auth_user: RwLock<Option<String>>,
    pub state_sync: Arc<StateSync>,
    /// Разбор offline-очереди (§16.3): общий для всех поводов — событие
    /// соединения, успешный запрос, постановка изменения, тик.
    pub sync_runner: Arc<SyncRunner>,
    pub diagnostics: Arc<DiagnosticsCollector>,
    pub forwarder_started: AtomicBool,
    /// Фоновый тик разбора очереди уже запущен.
    pub sync_tick_started: AtomicBool,
    /// Фоновый цикл heartbeat локального узла уже запущен (один на приложение).
    pub node_heartbeat_started: AtomicBool,
    /// Пробуждение цикла heartbeat (переподключение, регистрация узла, возврат из отзыва, отключение).
    pub node_heartbeat_wake: Arc<tokio::sync::Notify>,
}

pub struct AppState {
    pub settings: RwLock<AppSettings>,
    pub settings_loaded: AtomicBool,
    /// Стабильный идентификатор клиента (installation id).
    pub client_id: String,
    pub core: Arc<CoreServices>,
    /// Локальное хранилище уведомлений (S6, §13).
    pub notifications: RwLock<NotificationStore>,
    /// Локальный профиль виджетов (S6/S7, §12).
    pub cockpit: RwLock<CockpitStore>,
    /// Local Runtime: узел, политика, сессии исполнения (S5, §10).
    pub runtime: Arc<LocalRuntimeService>,
    /// Пробуждение автоисполнителя при появлении tool request. Ядро эмитит
    /// события `tool.requested`/`tool.authorized` в поток, и форвардер
    /// сигналит сюда — без этого узел узнавал о запросе только очередным
    /// опросом раз в 5 секунд, и каждая локальная операция агента стоила
    /// этих секунд ожидания.
    pub tool_request_wake: Arc<tokio::sync::Notify>,
    /// Интерактивные терминалы рабочего места (§8.4 ТЗ next-ux-refactoring2).
    ///
    /// Терминал принадлежит машине и человеку, а не экрану: он переживает
    /// переключение рабочих сессий и закрывается только явным действием или
    /// выходом из приложения. Привязка к сессии — полем внутри самого
    /// терминала, поэтому терминалы разных сессий не смешиваются.
    pub terminals: Arc<TerminalRegistry>,
}

impl AppState {
    pub fn new() -> Self {
        Self::with_persistence(Arc::new(SyncPersistence::default()))
    }

    /// Изолированный экземпляр для тестов: offline-очередь живёт во временном
    /// файле, а не в состоянии пользователя (`~/.config/temporality-desktop`).
    pub fn for_tests() -> Self {
        Self::with_persistence(Arc::new(SyncPersistence::new(
            std::env::temp_dir().join(format!(
                "temporality-desktop-test-{}.json",
                protocol::ids::new_id::<protocol::ids::EventId>()
            )),
        )))
    }

    /// Offline-очередь и курсор событий прошлого запуска восстанавливаются
    /// с диска; соединение помечается как требующее reconcile (§16.3, §18.3).
    pub fn with_persistence(persistence: Arc<SyncPersistence>) -> Self {
        let diagnostics = Arc::new(DiagnosticsCollector::new());
        let state_sync = Arc::new(StateSync::new(Arc::clone(&diagnostics)));
        let connection = Arc::new(ConnectionManager::new(
            Arc::new(WsTransportFactory),
            Arc::new(EventRouter::new()),
            Arc::clone(&state_sync),
            Arc::clone(&diagnostics),
        ));
        let vault = CredentialVault::new(Arc::new(FileSecretStore::new(credentials_path())));
        if let Some(persisted) = state_sync.attach_persistence(persistence) {
            if let Some(cursor) = persisted.event_cursor {
                connection.router().set_cursor(cursor);
            }
        }
        let core = Arc::new(CoreServices {
            connection,
            vault,
            profile: RwLock::new(None),
            server_api: RwLock::new(None),
            auth_state: RwLock::new("unconfigured".to_string()),
            auth_user: RwLock::new(None),
            sync_runner: Arc::new(SyncRunner::new(Arc::clone(&state_sync))),
            state_sync,
            diagnostics,
            forwarder_started: AtomicBool::new(false),
            sync_tick_started: AtomicBool::new(false),
            node_heartbeat_started: AtomicBool::new(false),
            node_heartbeat_wake: Arc::new(tokio::sync::Notify::new()),
        });

        let (node_id, client_id) = load_or_create_identity();
        // Узел Local Runtime со стабильным id: повторные запуски не создают
        // новые среды в реестре (§3.2, node.rs).
        let runtime = Arc::new(LocalRuntimeService::new_with_node(
            LocalPolicy::desktop_default(),
            LocalNode::detect_with_id(ExecutionNodeId::new(node_id)),
        ));
        // Незавершённые операции прошлого запуска помечаются корректно (§10.5).
        runtime.recover_interrupted();

        Self {
            settings: RwLock::new(AppSettings::default()),
            settings_loaded: AtomicBool::new(false),
            client_id,
            core,
            notifications: RwLock::new(NotificationStore::new()),
            cockpit: RwLock::new(CockpitStore::new()),
            runtime,
            tool_request_wake: Arc::new(tokio::sync::Notify::new()),
            terminals: Arc::new(TerminalRegistry::new()),
        }
    }
}

fn credentials_path() -> PathBuf {
    let home = std::env::var("HOME")
        .map(PathBuf::from)
        .unwrap_or_else(|_| std::env::temp_dir());
    home.join(".config/temporality-desktop/credentials.json")
}

/// Путь файла стабильной идентичности установки: id узла Local Runtime и
/// client_id. Генерируются один раз — повторные запуски не должны плодить
/// новые среды в реестре (§3.2) и менять идентичность клиента.
fn identity_path() -> PathBuf {
    let home = std::env::var("HOME")
        .map(PathBuf::from)
        .unwrap_or_else(|_| std::env::temp_dir());
    home.join(".config/temporality-desktop/identity.json")
}

/// Идентичность установки: (node_id, client_id). Формат файла — JSON с
/// этими же ключами; чтение и запись без дополнительных зависимостей.
fn load_or_create_identity() -> (String, String) {
    load_or_create_identity_at(identity_path())
}

fn load_or_create_identity_at(path: PathBuf) -> (String, String) {
    let mut identity = serde_json::Map::new();
    if let Ok(raw) = std::fs::read_to_string(&path) {
        if let Ok(serde_json::Value::Object(parsed)) = serde_json::from_str::<serde_json::Value>(&raw) {
            identity = parsed;
        }
    }
    let node_id = identity
        .get("node_id")
        .and_then(|v| v.as_str())
        .filter(|v| !v.is_empty())
        .map(str::to_owned)
        .unwrap_or_else(|| format!("node-{}", protocol::ids::new_id::<protocol::ids::EventId>()));
    let client_id = identity
        .get("client_id")
        .and_then(|v| v.as_str())
        .filter(|v| !v.is_empty())
        .map(str::to_owned)
        .unwrap_or_else(|| format!("desktop-{}", protocol::ids::new_id::<protocol::ids::EventId>()));
    identity.insert(
        "node_id".to_owned(),
        serde_json::Value::String(node_id.clone()),
    );
    identity.insert(
        "client_id".to_owned(),
        serde_json::Value::String(client_id.clone()),
    );
    if let Some(dir) = path.parent() {
        let _ = std::fs::create_dir_all(dir);
    }
    if let Ok(serialized) = serde_json::to_string_pretty(&serde_json::Value::Object(identity)) {
        let _ = std::fs::write(&path, serialized);
    }
    (node_id, client_id)
}

impl Default for AppState {
    fn default() -> Self {
        Self::new()
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn identity_is_stable_across_loads() {
        let path = std::env::temp_dir().join(format!(
            "temporality-desktop-identity-test-{}.json",
            protocol::ids::new_id::<protocol::ids::EventId>()
        ));
        let (node_first, client_first) = load_or_create_identity_at(path.clone());
        let (node_second, client_second) = load_or_create_identity_at(path.clone());
        assert_eq!(node_first, node_second, "node id стабилен между запусками (§3.2)");
        assert_eq!(client_first, client_second, "client id стабилен между запусками");
        assert!(node_first.starts_with("node-"));
        assert!(client_first.starts_with("desktop-"));
        let _ = std::fs::remove_file(&path);
    }

    #[test]
    fn identity_keeps_existing_values() {
        let path = std::env::temp_dir().join(format!(
            "temporality-desktop-identity-keep-test-{}.json",
            protocol::ids::new_id::<protocol::ids::EventId>()
        ));
        let _ = std::fs::write(
            &path,
            r#"{"node_id":"node-existing","client_id":"desktop-existing"}"#,
        );
        let (node, client) = load_or_create_identity_at(path.clone());
        assert_eq!(node, "node-existing");
        assert_eq!(client, "desktop-existing");
        let _ = std::fs::remove_file(&path);
    }
}
