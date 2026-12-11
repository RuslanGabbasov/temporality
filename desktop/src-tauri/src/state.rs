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
use desktop_core::transport::WsTransportFactory;
use localruntime::{LocalPolicy, LocalRuntimeService};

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
    pub diagnostics: Arc<DiagnosticsCollector>,
    pub forwarder_started: AtomicBool,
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
            state_sync,
            diagnostics,
            forwarder_started: AtomicBool::new(false),
        });

        let runtime = Arc::new(LocalRuntimeService::new(LocalPolicy::desktop_default()));
        // Незавершённые операции прошлого запуска помечаются корректно (§10.5).
        runtime.recover_interrupted();

        Self {
            settings: RwLock::new(AppSettings::default()),
            settings_loaded: AtomicBool::new(false),
            client_id: format!("desktop-{}", protocol::ids::new_id::<protocol::ids::EventId>()),
            core,
            notifications: RwLock::new(NotificationStore::new()),
            cockpit: RwLock::new(CockpitStore::new()),
            runtime,
        }
    }
}

fn credentials_path() -> PathBuf {
    let home = std::env::var("HOME")
        .map(PathBuf::from)
        .unwrap_or_else(|_| std::env::temp_dir());
    home.join(".config/temporality-desktop/credentials.json")
}

impl Default for AppState {
    fn default() -> Self {
        Self::new()
    }
}
