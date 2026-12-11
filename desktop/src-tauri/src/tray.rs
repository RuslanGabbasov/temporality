//! Системный tray / menu bar и Quick Panel (§13.3, §19.6 ТЗ).
//!
//! Quick Panel показывает: количество активных агентов, ожидающие решения,
//! критические уведомления, активные локальные операции, быстрый ввод задачи
//! и быстрый переход к Supervisor / Waiting for Me.

use std::sync::RwLock;

use tauri::menu::{Menu, MenuItem, PredefinedMenuItem};
use tauri::tray::{TrayIcon, TrayIconBuilder, TrayIconEvent};
use tauri::{App, AppHandle, Emitter, Manager, Wry};

use crate::state::AppState;

/// Сводка состояния для Quick Panel и счётчика в tray (§13.3).
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub struct ShellSummary {
    pub active_agents: u32,
    pub pending_decisions: u32,
    pub critical_notifications: u32,
    pub active_operations: u32,
}

static SUMMARY: RwLock<ShellSummary> = RwLock::new(ShellSummary {
    active_agents: 0,
    pending_decisions: 0,
    critical_notifications: 0,
    active_operations: 0,
});

/// Элементы меню со счётчиками — для обновления текста без пересоздания меню.
struct StatusItems {
    agents: MenuItem<Wry>,
    decisions: MenuItem<Wry>,
    critical: MenuItem<Wry>,
    operations: MenuItem<Wry>,
}

static STATUS: RwLock<Option<StatusItems>> = RwLock::new(None);
static TRAY: RwLock<Option<TrayIcon<Wry>>> = RwLock::new(None);

/// Локаль оболочки (tray): "ru" | "en"; устанавливается из настроек при
/// старте и из UI командой set_ui_locale.
static LOCALE: RwLock<String> = RwLock::new(String::new());

/// Строки tray: та же схема ru/en, что в UI-словарях.
fn tr(locale: &str, key: &str) -> &'static str {
    let ru = locale == "ru";
    match key {
        "status_agents" => {
            if ru {
                "Активные агенты"
            } else {
                "Active agents"
            }
        }
        "status_decisions" => {
            if ru {
                "Ожидают решения"
            } else {
                "Awaiting decisions"
            }
        }
        "status_critical" => {
            if ru {
                "Критические уведомления"
            } else {
                "Critical notifications"
            }
        }
        "status_operations" => {
            if ru {
                "Активные локальные операции"
            } else {
                "Active local operations"
            }
        }
        "quick_task" => {
            if ru {
                "Быстрый ввод задачи…"
            } else {
                "Quick task…"
            }
        }
        "nav_supervisor" => {
            if ru {
                "Мой день"
            } else {
                "My Day"
            }
        }
        "nav_waiting" => {
            if ru {
                "Ждут меня"
            } else {
                "Waiting for Me"
            }
        }
        "open_main" => {
            if ru {
                "Открыть Temporality"
            } else {
                "Open Temporality"
            }
        }
        "refresh" => {
            if ru {
                "Обновить"
            } else {
                "Refresh"
            }
        }
        "quit" => {
            if ru {
                "Выход"
            } else {
                "Quit"
            }
        }
        _ => "",
    }
}

fn locale() -> String {
    LOCALE
        .read()
        .map(|value| value.clone())
        .unwrap_or_else(|_| "en".to_string())
}

/// Подсказка иконки трея со счётчиком ожидающих решений.
fn tooltip(locale: &str, pending: u32) -> String {
    if locale == "ru" {
        format!("Temporality — ожидают решения: {pending}")
    } else {
        format!("Temporality — awaiting decisions: {pending}")
    }
}

/// Локаль из сохранённых настроек приложения (system → по LANG/LC_ALL).
fn settings_locale(app: &AppHandle) -> &'static str {
    let saved = crate::commands::settings::settings_path(app)
        .ok()
        .and_then(|path| std::fs::read(path).ok())
        .and_then(|bytes| serde_json::from_slice::<crate::settings::AppSettings>(&bytes).ok());
    saved
        .as_ref()
        .map(|settings| settings.resolve_ui_language())
        .unwrap_or_else(|| crate::settings::AppSettings::default().resolve_ui_language())
}

/// Применение локали оболочки: пересобирает меню tray с новыми подписями.
pub fn apply_locale(app: &AppHandle, locale: &str) {
    if let Ok(mut current) = LOCALE.write() {
        *current = locale.to_string();
    }
    if let Ok(menu) = build_menu(app) {
        if let Ok(guard) = TRAY.read() {
            if let Some(tray) = guard.as_ref() {
                let _ = tray.set_menu(Some(menu));
            }
        }
    }
    apply_summary();
}

/// Обновление сводки состояния (вызывается другими контурами).
pub fn set_summary(summary: ShellSummary) {
    if let Ok(mut current) = SUMMARY.write() {
        *current = summary;
    }
}

pub fn summary() -> ShellSummary {
    SUMMARY.read().map(|s| *s).unwrap_or_default()
}

/// Пересчёт сводки по состоянию приложения и обновление меню tray.
pub fn refresh(app: &AppHandle) {
    let mut next = summary();
    if let Some(state) = app.try_state::<AppState>() {
        if let Ok(store) = state.notifications.read() {
            next.critical_notifications = store.critical_unread() as u32;
        }
    }
    set_summary(next);
    apply_summary();
}

fn apply_summary() {
    let summary = summary();
    let locale = locale();
    if let Ok(guard) = STATUS.read() {
        if let Some(items) = guard.as_ref() {
            let _ = items
                .agents
                .set_text(format!("{}: {}", tr(&locale, "status_agents"), summary.active_agents));
            let _ = items.decisions.set_text(format!(
                "{}: {}",
                tr(&locale, "status_decisions"),
                summary.pending_decisions
            ));
            let _ = items.critical.set_text(format!(
                "{}: {}",
                tr(&locale, "status_critical"),
                summary.critical_notifications
            ));
            let _ = items.operations.set_text(format!(
                "{}: {}",
                tr(&locale, "status_operations"),
                summary.active_operations
            ));
        }
    }
    if let Ok(guard) = TRAY.read() {
        if let Some(tray) = guard.as_ref() {
            let _ = tray.set_tooltip(Some(tooltip(&locale, summary.pending_decisions)));
        }
    }
}

/// Меню Quick Panel текущей локали; обновляет STATUS для живых счётчиков.
fn build_menu(app: &AppHandle) -> tauri::Result<Menu<Wry>> {
    let locale = locale();
    let agents = MenuItem::with_id(
        app,
        "status-agents",
        format!("{}: 0", tr(&locale, "status_agents")),
        false,
        None::<&str>,
    )?;
    let decisions = MenuItem::with_id(
        app,
        "status-decisions",
        format!("{}: 0", tr(&locale, "status_decisions")),
        false,
        None::<&str>,
    )?;
    let critical = MenuItem::with_id(
        app,
        "status-critical",
        format!("{}: 0", tr(&locale, "status_critical")),
        false,
        None::<&str>,
    )?;
    let operations = MenuItem::with_id(
        app,
        "status-operations",
        format!("{}: 0", tr(&locale, "status_operations")),
        false,
        None::<&str>,
    )?;
    let separator_1 = PredefinedMenuItem::separator(app)?;
    let quick_task = MenuItem::with_id(
        app,
        "quick-task",
        tr(&locale, "quick_task"),
        true,
        None::<&str>,
    )?;
    let supervisor = MenuItem::with_id(app, "nav-supervisor", tr(&locale, "nav_supervisor"), true, None::<&str>)?;
    let waiting = MenuItem::with_id(app, "nav-waiting", tr(&locale, "nav_waiting"), true, None::<&str>)?;
    let separator_2 = PredefinedMenuItem::separator(app)?;
    let open = MenuItem::with_id(app, "open-main", tr(&locale, "open_main"), true, None::<&str>)?;
    let refresh_item = MenuItem::with_id(app, "refresh", tr(&locale, "refresh"), true, None::<&str>)?;
    let quit = MenuItem::with_id(app, "quit", tr(&locale, "quit"), true, None::<&str>)?;

    let menu = Menu::with_items(
        app,
        &[
            &agents,
            &decisions,
            &critical,
            &operations,
            &separator_1,
            &quick_task,
            &supervisor,
            &waiting,
            &separator_2,
            &open,
            &refresh_item,
            &quit,
        ],
    )?;

    if let Ok(mut status) = STATUS.write() {
        *status = Some(StatusItems {
            agents,
            decisions,
            critical,
            operations,
        });
    }
    Ok(menu)
}

/// Инициализация tray: иконка, Quick Panel меню и обработчики действий.
pub fn init(app: &App) -> tauri::Result<()> {
    if let Ok(mut current) = LOCALE.write() {
        *current = settings_locale(app.handle()).to_string();
    }
    let menu = build_menu(app.handle())?;

    let mut builder = TrayIconBuilder::with_id("temporality-tray")
        .tooltip("Temporality")
        .menu(&menu)
        .show_menu_on_left_click(true)
        .on_menu_event(|app: &AppHandle, event| match event.id().as_ref() {
            "quick-task" => {
                show_main_window(app);
                let _ = app.emit("shell://quick-task", ());
            }
            "nav-supervisor" => {
                show_main_window(app);
                let _ = app.emit("shell://navigate", "supervisor");
            }
            "nav-waiting" => {
                show_main_window(app);
                let _ = app.emit("shell://navigate", "waiting-for-me");
            }
            "open-main" => show_main_window(app),
            "refresh" => refresh(app),
            "quit" => app.exit(0),
            _ => {}
        })
        .on_tray_icon_event(|tray, event| {
            if let TrayIconEvent::DoubleClick { .. } = event {
                show_main_window(tray.app_handle());
            }
        });
    // Монохромная иконка трея: macOS рендерит template-иконки своим цветом
    // меню-бара; цветная остаётся иконкой приложения.
    if let Some(icon) = app.default_window_icon().cloned() {
        builder = builder.icon_templated(icon);
    }
    let tray = builder.build(app)?;
    if let Ok(mut slot) = TRAY.write() {
        *slot = Some(tray);
    }

    refresh(app.handle());
    Ok(())
}

fn show_main_window(app: &AppHandle) {
    if let Some(window) = app.get_webview_window("main") {
        let _ = window.show();
        let _ = window.unminimize();
        let _ = window.set_focus();
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn summary_is_shared_and_updatable() {
        set_summary(ShellSummary {
            active_agents: 3,
            pending_decisions: 2,
            critical_notifications: 1,
            active_operations: 4,
        });
        let current = summary();
        assert_eq!(current.active_agents, 3);
        assert_eq!(current.pending_decisions, 2);
        assert_eq!(current.critical_notifications, 1);
        assert_eq!(current.active_operations, 4);
        set_summary(ShellSummary::default());
        assert_eq!(summary(), ShellSummary::default());
    }

    #[test]
    fn tray_strings_localized_in_both_locales() {
        for key in [
            "status_agents",
            "status_decisions",
            "status_critical",
            "status_operations",
            "quick_task",
            "nav_supervisor",
            "nav_waiting",
            "open_main",
            "refresh",
            "quit",
        ] {
            assert!(!tr("ru", key).is_empty(), "missing ru: {key}");
            assert!(!tr("en", key).is_empty(), "missing en: {key}");
        }
        assert!(tooltip("ru", 2).contains('2'));
        assert!(tooltip("en", 2).contains('2'));
    }
}
