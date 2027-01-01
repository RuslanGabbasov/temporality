//! Системный tray / menu bar (§13.3 ТЗ; меню — продолжение рейки приложения).
//!
//! Меню повторяет то, чем приложение является на самом деле: две области
//! рейки со счётчиками («Центр внимания», «Работа агентов»), создание
//! сессии, настройки поверх рабочего места и служебные пункты. Счётчики
//! приходят из UI командой [`tray_set_counts`] — рейка и трей всегда
//! показывают одни и те же числа, а не разбавленные нули.
//!
//! Здесь жил Quick Panel (§13.3, §19.6) с разделами «мой день» и «ждут
//! меня» и с четырьмя счётчиками, которые никто не заполнял, и с кнопками
//! навигации, у которых не было слушателя в UI: в трее висели кнопки
//! прошлой версии продукта. Разделов в десктопе больше нет (§10 ТЗ), поэтому
//! меню собрано заново по текущей рейке.

use std::sync::RwLock;

use tauri::menu::{Menu, MenuItem, PredefinedMenuItem};
use tauri::tray::{TrayIcon, TrayIconBuilder, TrayIconEvent};
use tauri::{App, AppHandle, Emitter, Manager, Wry};

/// Счётчики для меню и подсказки трей: те же числа, что на рейке.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub struct TrayCounts {
    /// Сколько ждёт решения человека (рейка → «Центр внимания»).
    pub attention: u32,
    /// Сколько ранов сейчас выполняется (рейка → «Работа агентов»).
    pub running: u32,
}

static COUNTS: RwLock<TrayCounts> = RwLock::new(TrayCounts {
    attention: 0,
    running: 0,
});

/// Элементы меню со счётчиками — для обновления текста без пересоздания меню.
struct StatusItems {
    attention: MenuItem<Wry>,
    running: MenuItem<Wry>,
}

static STATUS: RwLock<Option<StatusItems>> = RwLock::new(None);
static TRAY: RwLock<Option<TrayIcon<Wry>>> = RwLock::new(None);

/// Локаль оболочки (tray): "ru" | "en"; устанавливается из настроек при
/// старте и из UI командой set_ui_locale.
static LOCALE: RwLock<String> = RwLock::new(String::new());

/// Строки tray: та же схема ru/en, что в UI-словарях, и те же формулировки,
/// что на рейке — меню не должно называть разделы иначе, чем сам интерфейс.
fn tr(locale: &str, key: &str) -> &'static str {
    let ru = locale == "ru";
    match key {
        "nav_attention" => {
            if ru {
                "Центр внимания"
            } else {
                "Attention center"
            }
        }
        "nav_runs" => {
            if ru {
                "Работа агентов"
            } else {
                "Agent work"
            }
        }
        "new_session" => {
            if ru {
                "Новая сессия…"
            } else {
                "New session…"
            }
        }
        "nav_settings" => {
            if ru {
                "Настройки"
            } else {
                "Settings"
            }
        }
        "open_main" => {
            if ru {
                "Открыть Temporality"
            } else {
                "Open Temporality"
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

/// Подсказка иконки трея: первая цифра — то, что ждёт человека.
fn tooltip(locale: &str, counts: TrayCounts) -> String {
    format!(
        "Temporality — {}: {}",
        tr(locale, "nav_attention"),
        counts.attention
    )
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
    apply_counts();
}

pub fn counts() -> TrayCounts {
    COUNTS.read().map(|value| *value).unwrap_or_default()
}

fn set_counts(next: TrayCounts) {
    if let Ok(mut current) = COUNTS.write() {
        *current = next;
    }
}

/// Счётчики из UI (рейка): трей показывает ровно те же числа. AppShell зовёт
/// команду при каждом изменении счётчиков — иначе в трее остаются нули.
#[tauri::command(rename_all = "snake_case")]
pub fn tray_set_counts(attention: u32, running: u32) {
    set_counts(TrayCounts { attention, running });
    apply_counts();
}

/// Обновление текстов счётчиков и подсказки по текущей сводке.
fn apply_counts() {
    let counts = counts();
    let locale = locale();
    if let Ok(guard) = STATUS.read() {
        if let Some(items) = guard.as_ref() {
            let _ = items
                .attention
                .set_text(format!("{}: {}", tr(&locale, "nav_attention"), counts.attention));
            let _ = items
                .running
                .set_text(format!("{}: {}", tr(&locale, "nav_runs"), counts.running));
        }
    }
    if let Ok(guard) = TRAY.read() {
        if let Some(tray) = guard.as_ref() {
            let _ = tray.set_tooltip(Some(tooltip(&locale, counts)));
        }
    }
}

/// Меню текущей локали; обновляет STATUS для живых счётчиков.
fn build_menu(app: &AppHandle) -> tauri::Result<Menu<Wry>> {
    let locale = locale();
    let attention = MenuItem::with_id(
        app,
        "nav-attention",
        format!("{}: 0", tr(&locale, "nav_attention")),
        true,
        None::<&str>,
    )?;
    let running = MenuItem::with_id(
        app,
        "nav-runs",
        format!("{}: 0", tr(&locale, "nav_runs")),
        true,
        None::<&str>,
    )?;
    let separator_1 = PredefinedMenuItem::separator(app)?;
    let new_session = MenuItem::with_id(
        app,
        "new-session",
        tr(&locale, "new_session"),
        true,
        None::<&str>,
    )?;
    let settings = MenuItem::with_id(app, "settings", tr(&locale, "nav_settings"), true, None::<&str>)?;
    let separator_2 = PredefinedMenuItem::separator(app)?;
    let open = MenuItem::with_id(app, "open-main", tr(&locale, "open_main"), true, None::<&str>)?;
    let quit = MenuItem::with_id(app, "quit", tr(&locale, "quit"), true, None::<&str>)?;

    let menu = Menu::with_items(
        app,
        &[
            &attention,
            &running,
            &separator_1,
            &new_session,
            &settings,
            &separator_2,
            &open,
            &quit,
        ],
    )?;

    if let Ok(mut status) = STATUS.write() {
        *status = Some(StatusItems { attention, running });
    }
    Ok(menu)
}

/// Инициализация tray: иконка, меню по текущей рейке и обработчики действий.
///
/// Каждый пункт, кроме служебных, открывает окно и шлёт событие в UI:
/// слушает их AppShell (`app/trayNavigation.ts` — контракт закреплён тестом).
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
            "nav-attention" => {
                show_main_window(app);
                let _ = app.emit("shell://navigate", "attention");
            }
            "nav-runs" => {
                show_main_window(app);
                let _ = app.emit("shell://navigate", "runs");
            }
            "settings" => {
                show_main_window(app);
                let _ = app.emit("shell://navigate", "settings");
            }
            "new-session" => {
                show_main_window(app);
                let _ = app.emit("shell://new-session", ());
            }
            "open-main" => show_main_window(app),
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

    apply_counts();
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
    fn counts_are_shared_and_updatable() {
        set_counts(TrayCounts {
            attention: 3,
            running: 2,
        });
        let current = counts();
        assert_eq!(current.attention, 3);
        assert_eq!(current.running, 2);
        set_counts(TrayCounts::default());
        assert_eq!(counts(), TrayCounts::default());
    }

    #[test]
    fn tray_strings_localized_in_both_locales() {
        for key in [
            "nav_attention",
            "nav_runs",
            "new_session",
            "nav_settings",
            "open_main",
            "quit",
        ] {
            assert!(!tr("ru", key).is_empty(), "missing ru: {key}");
            assert!(!tr("en", key).is_empty(), "missing en: {key}");
        }
        // Названия совпадают с рейкой: меню не называет раздел иначе, чем
        // сам интерфейс (словарь rail.* в dict2.ts).
        assert_eq!(tr("ru", "nav_attention"), "Центр внимания");
        assert_eq!(tr("ru", "nav_runs"), "Работа агентов");
        assert_eq!(tr("ru", "nav_settings"), "Настройки");
        // Прежние пункты Quick Panel из меню убраны: разделов «мой день» и
        // «ждут меня» в десктопе больше нет.
        assert_eq!(tr("ru", "nav_supervisor"), "");
        assert_eq!(tr("ru", "quick_task"), "");
        assert!(tooltip("ru", TrayCounts { attention: 2, running: 0 }).contains('2'));
        assert!(tooltip("en", TrayCounts { attention: 2, running: 0 }).contains('2'));
    }
}
