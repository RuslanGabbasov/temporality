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
    /// Язык интерфейса: `system` | `ru` | `en` (та же шкала, что в UI).
    #[serde(default = "default_language")]
    pub language: String,
    /// Текущий проект пользователя: контекст для новых задач и запусков
    /// работ агентом (§5.5). Пусто — проект не выбран.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub active_project_id: Option<String>,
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
            language: default_language(),
            active_project_id: None,
            server_url: default_server_url(),
            server_profile_id: None,
            last_login: None,
            do_not_disturb: false,
            launch_at_login: true,
        }
    }
}

fn default_language() -> String {
    "system".to_string()
}

impl AppSettings {
    /// Разрешённая локаль оболочки (`ru` | `en`): явная настройка либо
    /// системная (по LANG/LC_ALL — та же эвристика, что navigator.language в UI).
    pub fn resolve_ui_language(&self) -> &'static str {
        match self.language.as_str() {
            "ru" => "ru",
            "en" => "en",
            _ => {
                let env = std::env::var("LC_ALL")
                    .or_else(|_| std::env::var("LANG"))
                    .unwrap_or_default();
                if env.to_lowercase().starts_with("ru") {
                    "ru"
                } else {
                    "en"
                }
            }
        }
    }
}
