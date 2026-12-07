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
    if let Ok(guard) = STATUS.read() {
        if let Some(items) = guard.as_ref() {
            let _ = items
                .agents
                .set_text(format!("Активные агенты: {}", summary.active_agents));
            let _ = items
                .decisions
                .set_text(format!("Ожидают решения: {}", summary.pending_decisions));
            let _ = items
                .critical
                .set_text(format!("Критические уведомления: {}", summary.critical_notifications));
            let _ = items
                .operations
                .set_text(format!("Активные локальные операции: {}", summary.active_operations));
        }
    }
    if let Ok(guard) = TRAY.read() {
        if let Some(tray) = guard.as_ref() {
            let _ = tray.set_tooltip(Some(format!(
                "Temporality — ожидают решения: {}",
                summary.pending_decisions
            )));
        }
    }
}

/// Инициализация tray: иконка, Quick Panel меню и обработчики действий.
pub fn init(app: &App) -> tauri::Result<()> {
    let agents = MenuItem::with_id(
        app,
        "status-agents",
        "Активные агенты: 0",
        false,
        None::<&str>,
    )?;
    let decisions = MenuItem::with_id(
        app,
        "status-decisions",
        "Ожидают решения: 0",
        false,
        None::<&str>,
    )?;
    let critical = MenuItem::with_id(
        app,
        "status-critical",
        "Критические уведомления: 0",
        false,
        None::<&str>,
    )?;
    let operations = MenuItem::with_id(
        app,
        "status-operations",
        "Активные локальные операции: 0",
        false,
        None::<&str>,
    )?;
    let separator_1 = PredefinedMenuItem::separator(app)?;
    let quick_task = MenuItem::with_id(
        app,
        "quick-task",
        "Быстрый ввод задачи…",
        true,
        None::<&str>,
    )?;
    let supervisor = MenuItem::with_id(app, "nav-supervisor", "Supervisor", true, None::<&str>)?;
    let waiting = MenuItem::with_id(
        app,
        "nav-waiting",
        "Waiting for Me",
        true,
        None::<&str>,
    )?;
    let separator_2 = PredefinedMenuItem::separator(app)?;
    let open = MenuItem::with_id(app, "open-main", "Открыть Temporality", true, None::<&str>)?;
    let refresh_item = MenuItem::with_id(app, "refresh", "Обновить", true, None::<&str>)?;
    let quit = MenuItem::with_id(app, "quit", "Выход", true, None::<&str>)?;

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
}
