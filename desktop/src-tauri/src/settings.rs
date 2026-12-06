//! Настройки приложения. Источник истины для настроек интерфейса — Desktop (§15.2).

use serde::{Deserialize, Serialize};

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct AppSettings {
    /// Тема оформления: `system` | `light` | `dark`.
    pub theme: String,
    /// Активный профиль подключения к серверу.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub server_profile_id: Option<String>,
    /// Режим не беспокоить.
    pub do_not_disturb: bool,
    /// Автозапуск при входе в систему.
    pub launch_at_login: bool,
}

impl Default for AppSettings {
    fn default() -> Self {
        Self {
            theme: "system".to_string(),
            server_profile_id: None,
            do_not_disturb: false,
            launch_at_login: true,
        }
    }
}
