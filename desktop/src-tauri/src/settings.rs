//! Настройки приложения. Источник истины для настроек интерфейса — Desktop (§15.2).

use serde::{Deserialize, Serialize};

use desktop_core::serverapi::DEFAULT_SERVER_URL;

fn default_server_url() -> String {
    DEFAULT_SERVER_URL.to_string()
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct AppSettings {
    /// Тема оформления: `system` | `light` | `dark`.
    pub theme: String,
    /// Адрес Temporality Server (agent-kernel); bearer-токен хранится в Secure Storage.
    #[serde(default = "default_server_url")]
    pub server_url: String,
    /// Активный профиль подключения к серверу.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub server_profile_id: Option<String>,
    /// Последний использованный логин (пароль хранится только в Secure Storage).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub last_login: Option<String>,
    /// Режим не беспокоить.
    pub do_not_disturb: bool,
    /// Автозапуск при входе в систему.
    pub launch_at_login: bool,
}

impl Default for AppSettings {
    fn default() -> Self {
        Self {
            theme: "system".to_string(),
            server_url: default_server_url(),
            server_profile_id: None,
            last_login: None,
            do_not_disturb: false,
            launch_at_login: true,
        }
    }
}
