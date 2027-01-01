//! Отдельные окна рабочего места (многооконность десктопа, ТЗ multi-window.md):
//! согласование артефакта, трасса Agent Run, рабочее место сессии, окно
//! наблюдения и браузер хранилища живут в собственных окнах без навигационных
//! панелей главного окна.
//!
//! Роль окна фронтенд узнает по payload (`get_window_payload`), а не по URL:
//! label окна ограничен по символам и не может нести путь файла или id с
//! «неожиданными» знаками. Повторное открытие той же сущности фокусирует
//! существующее окно, а не плодит дубликаты (§4.5); намеренный дубль —
//! `force_new` (§4.6, сценарий 4). Состав окон и их геометрия сохраняются
//! (`windowstore`) и восстанавливаются после перезапуска (§10).

use std::collections::HashMap;
use std::sync::Mutex;

use serde_json::{json, Value};
use tauri::{AppHandle, Emitter, Manager, PhysicalPosition, PhysicalSize, WebviewUrl, WebviewWindowBuilder};

use crate::windowstore::{self, MonitorRect, WindowGeometry, WindowStore};

/// Параметры ролей окон: label → payload (id артефакта, место в хранилище).
/// Перезаписывается при каждом открытии — окно всегда читает актуальное место.
#[derive(Default)]
pub struct WindowPayloads {
    inner: Mutex<HashMap<String, Value>>,
}

impl WindowPayloads {
    fn set(&self, label: &str, payload: Value) {
        if let Ok(mut map) = self.inner.lock() {
            map.insert(label.to_string(), payload);
        }
    }

    /// То же, что `set`, но доступно восстановлению окон (§10): payload
    /// прошлого запуска снова становится читаемым для фронтенда.
    pub fn insert(&self, label: &str, payload: Value) {
        self.set(label, payload);
    }

    fn get(&self, label: &str) -> Option<Value> {
        self.inner.lock().ok()?.get(label).cloned()
    }
}

/// Payload роли окна: фронтенд разбирает его в `app/windowRoute.ts`.
#[tauri::command(rename_all = "snake_case")]
pub async fn get_window_payload(
    state: tauri::State<'_, WindowPayloads>,
    label: String,
) -> Result<Option<Value>, String> {
    Ok(state.get(&label))
}

/// Роли окон сущностей (§3.2): согласование артефакта, трасса Agent Run,
/// рабочее место сессии; плюс единственное окно наблюдения (§3.3).
const KINDS: [&str; 4] = ["review", "run", "session", "monitor"];

fn parse_kind(raw: &str) -> Option<&'static str> {
    KINDS.iter().copied().find(|kind| *kind == raw)
}

/// Разумные размеры по умолчанию: документы — широкие и высокие, окно
/// наблюдения — компактная колонка на край экрана (§3.3).
fn default_size(kind: &str) -> (f64, f64) {
    match kind {
        "review" => (1080.0, 840.0),
        "run" => (980.0, 760.0),
        "session" => (1240.0, 820.0),
        "monitor" => (460.0, 780.0),
        "storage" => (1120.0, 800.0),
        _ => (1080.0, 840.0),
    }
}

/// Label окна по роли и сущности. Окно наблюдения одно на приложение — без
/// суффикса (§3.3: это сводка, а не конкретная сущность).
fn window_label(kind: &str, entity_id: &str) -> String {
    if kind == "monitor" {
        return "monitor".to_string();
    }
    format!("{kind}-{}", sanitize_label(entity_id))
}

/// Роль по метке сохранённого окна (обратная `window_label`).
fn label_kind(label: &str) -> &'static str {
    if label == "storage" || label == "monitor" {
        return if label == "storage" { "storage" } else { "monitor" };
    }
    match label.split('-').next() {
        Some("run") => "run",
        Some("session") => "session",
        _ => "review",
    }
}

/// Payload роли: существующие окна согласования читают `artifactId`, новым
/// окнам достаточно `entityId` и параметров маршрута (таб, диалог).
fn entity_payload(
    kind: &str,
    entity_id: &str,
    title: Option<&str>,
    tab: Option<&str>,
    dialog_id: Option<&str>,
) -> Value {
    match kind {
        "monitor" => json!({ "kind": "monitor" }),
        "review" => json!({ "kind": "review", "artifactId": entity_id, "title": title }),
        _ => json!({
            "kind": kind,
            "entityId": entity_id,
            "title": title,
            "tab": tab,
            "dialogId": dialog_id,
        }),
    }
}

/// Свободная метка: базовая занята живым окном — добавляем `-2`, `-3`…
/// Намеренный дубль сущности в двух окнах (§4.6) не должен молча фокусировать
/// первое: человек просил именно ещё одно окно.
fn free_label(app: &AppHandle, base: &str) -> String {
    if app.get_webview_window(base).is_none() {
        return base.to_string();
    }
    for index in 2.. {
        let candidate = format!("{base}-{index}");
        if app.get_webview_window(&candidate).is_none() {
            return candidate;
        }
    }
    unreachable!("free label found among finite windows")
}

/// Единый вход открытия окна сущности (§4.1): контекстные действия «Открыть
/// в новом окне» из панелей идут сюда. Повторное открытие той же сущности
/// переиспользует окно (фокус); окно сессии при этом переоткрывается на
/// новом маршруте (таб/диалог) событием `desktop://window-route`.
#[tauri::command(rename_all = "snake_case")]
pub async fn open_entity_window(
    app: AppHandle,
    payloads: tauri::State<'_, WindowPayloads>,
    store: tauri::State<'_, WindowStore>,
    kind: String,
    entity_id: String,
    title: Option<String>,
    tab: Option<String>,
    dialog_id: Option<String>,
    force_new: Option<bool>,
) -> Result<(), String> {
    let kind = parse_kind(&kind).ok_or_else(|| format!("unknown entity window kind: {kind}"))?;
    open_entity(
        &app,
        &payloads,
        &store,
        kind,
        &entity_id,
        title.as_deref(),
        tab.as_deref(),
        dialog_id.as_deref(),
        force_new.unwrap_or(false),
    )
}

fn open_entity(
    app: &AppHandle,
    payloads: &WindowPayloads,
    store: &WindowStore,
    kind: &str,
    entity_id: &str,
    title: Option<&str>,
    tab: Option<&str>,
    dialog_id: Option<&str>,
    force_new: bool,
) -> Result<(), String> {
    let base = window_label(kind, entity_id);
    let label = if force_new { free_label(app, &base) } else { base };
    let payload = entity_payload(kind, entity_id, title, tab, dialog_id);
    payloads.insert(&label, payload.clone());
    store.set_payload(&label, payload.clone());
    if let Some(existing) = app.get_webview_window(&label) {
        if kind == "session" {
            let _ = existing.emit("desktop://window-route", payload);
        }
        let _ = existing.set_focus();
        return Ok(());
    }
    let (width, height) = default_size(kind);
    let window = build_window(app, &label, title.unwrap_or("Temporality"), width, height)?;
    // Первичная геометрия — сразу в конфигурацию: у только что созданного
    // окна она уже корректна, ждать первого перемещения не нужно.
    record_window_geometry(app, &window);
    windowstore::schedule_persist(app);
    Ok(())
}

/// Отдельное окно согласования артефакта: документ на всю высоту, тулбар
/// «прочитать — расставить примечания — согласовать — закрыть».
#[tauri::command(rename_all = "snake_case")]
pub async fn open_artifact_review(
    app: AppHandle,
    payloads: tauri::State<'_, WindowPayloads>,
    store: tauri::State<'_, WindowStore>,
    artifact_id: String,
    title: Option<String>,
) -> Result<(), String> {
    open_entity(
        &app,
        &payloads,
        &store,
        "review",
        &artifact_id,
        title.as_deref(),
        None,
        None,
        false,
    )
}

/// Окно браузера хранилища: одно на приложение; повторное открытие переносит
/// его на новое место (проект/область/папка) событием, а не создаёт второе.
#[tauri::command(rename_all = "snake_case")]
pub async fn open_storage_window(
    app: AppHandle,
    payloads: tauri::State<'_, WindowPayloads>,
    store: tauri::State<'_, WindowStore>,
    project_id: Option<String>,
    area: Option<String>,
    path: Option<String>,
) -> Result<(), String> {
    let label = "storage".to_string();
    let payload = json!({
        "kind": "storage",
        "project": project_id,
        "area": area,
        "path": path,
    });
    payloads.insert(&label, payload.clone());
    store.set_payload(&label, payload.clone());
    if let Some(existing) = app.get_webview_window(&label) {
        let _ = existing.emit("desktop://window-route", payload);
        let _ = existing.set_focus();
        return Ok(());
    }
    let (width, height) = default_size("storage");
    let window = build_window(&app, &label, "Temporality", width, height)?;
    record_window_geometry(&app, &window);
    windowstore::schedule_persist(&app);
    Ok(())
}

/// Закрытие служебного окна самим окном. Главное окно не закрывается:
/// крестик у него означает «спрятать в трей» — здесь тот же запрет.
#[tauri::command(rename_all = "snake_case")]
pub async fn close_window(app: AppHandle, label: String) -> Result<(), String> {
    if label == "main" {
        return Err("main window hides to tray instead of closing".into());
    }
    let window = app
        .get_webview_window(&label)
        .ok_or_else(|| format!("window {label} not found"))?;
    window.close().map_err(|error| error.to_string())
}

/// Label окна принимает узкий набор знаков: всё прочее — на подчёркивания.
/// Payload при этом хранит исходный id, поэтому подмена знаков не искажает
/// данные — метка отвечает только за уникальность окна.
fn sanitize_label(raw: &str) -> String {
    raw.chars()
        .map(|c| {
            if c.is_ascii_alphanumeric() || matches!(c, '-' | '_' | ':' | '/') {
                c
            } else {
                '_'
            }
        })
        .collect()
}

/// Сборка окна приложения: общий вид для всех дочерних окон — свой заголовок,
/// размер по роли, общий минимум (§13: естественная часть приложения).
fn build_window(
    app: &AppHandle,
    label: &str,
    title: &str,
    width: f64,
    height: f64,
) -> Result<tauri::WebviewWindow, String> {
    WebviewWindowBuilder::new(app, label, WebviewUrl::App("index.html".into()))
        .title(title)
        .inner_size(width, height)
        .min_inner_size(700.0, 520.0)
        .resizable(true)
        .build()
        .map_err(|error| error.to_string())
}

/// Общие оконные операции учёта геометрии. У Tauri два типа окон — `Window`
/// (приходит в `on_window_event`) и `WebviewWindow` (создаётся билдером) — с
/// одинаковыми методами, но без общего трейта; связываем их локально.
/// Общие оконные операции учёта геометрии. У Tauri два типа окон — `Window`
/// (приходит в `on_window_event`) и `WebviewWindow` (создаётся билдером) — с
/// одинаковыми методами, но без общего трейта; связываем их локально.
pub(crate) trait WindowLike {
    fn outer_position_px(&self) -> tauri::Result<PhysicalPosition<i32>>;
    fn inner_size_px(&self) -> tauri::Result<PhysicalSize<u32>>;
    fn maximized(&self) -> tauri::Result<bool>;
    fn set_size_px(&self, size: PhysicalSize<u32>) -> tauri::Result<()>;
    fn set_position_px(&self, position: PhysicalPosition<i32>) -> tauri::Result<()>;
    fn maximize(&self) -> tauri::Result<()>;
    fn label(&self) -> &str;
}

macro_rules! impl_window_like {
    ($($ty:ty),+ $(,)?) => {
        $(
            impl WindowLike for $ty {
                fn outer_position_px(&self) -> tauri::Result<PhysicalPosition<i32>> {
                    self.outer_position()
                }
                fn inner_size_px(&self) -> tauri::Result<PhysicalSize<u32>> {
                    self.inner_size()
                }
                fn maximized(&self) -> tauri::Result<bool> {
                    self.is_maximized()
                }
                fn set_size_px(&self, size: PhysicalSize<u32>) -> tauri::Result<()> {
                    self.set_size(size)
                }
                fn set_position_px(&self, position: PhysicalPosition<i32>) -> tauri::Result<()> {
                    self.set_position(position)
                }
                // Приоритет присущих методов над трейтовыми: вызов уходит в
                // метод самого окна, а не в этот же трейт (рекурсии нет).
                fn maximize(&self) -> tauri::Result<()> {
                    self.maximize()
                }
                fn label(&self) -> &str {
                    self.label()
                }
            }
        )+
    };
}
impl_window_like!(tauri::Window, tauri::WebviewWindow);

/// Текущая геометрия окна — в конфигурацию: вызывается при создании окна и
/// на Moved/Resized (см. `on_window_event` в lib.rs).
pub(crate) fn record_window_geometry(app: &AppHandle, window: &impl WindowLike) {
    let Ok(position) = window.outer_position_px() else {
        return;
    };
    let Ok(size) = window.inner_size_px() else {
        return;
    };
    let store = app.state::<WindowStore>();
    store.set_geometry(
        window.label(),
        WindowGeometry {
            x: position.x,
            y: position.y,
            width: size.width as i32,
            height: size.height as i32,
            maximized: window.maximized().unwrap_or(false),
        },
    );
}

/// Восстановление окон прошлого запуска (§10.2): состав и payload — из
/// `windows.json`, геометрия клампится в доступные мониторы (§9.7). Метки
/// без известных ролей игнорируются: файл писали разные версии приложения.
pub fn restore_windows(app: &AppHandle) {
    let saved: HashMap<String, windowstore::SavedWindow> = windowstore::load(app);
    let monitors: Vec<MonitorRect> = app
        .available_monitors()
        .map(|list| {
            list.iter()
                .map(|monitor| MonitorRect {
                    x: monitor.position().x,
                    y: monitor.position().y,
                    width: monitor.size().width as i32,
                    height: monitor.size().height as i32,
                })
                .collect()
        })
        .unwrap_or_default();
    // Главное окно создаётся из конфигурации до setup: ему достаточно вернуть
    // сохранённые размер и положение (§9.6 «независимое расположение окон»).
    if let Some(main) = app.get_webview_window("main") {
        let geometry = app.state::<WindowStore>().get("main").and_then(|entry| entry.geometry);
        apply_geometry(&main, geometry.map(|g| clamp(g, &monitors)));
    }
    let payloads = app.state::<WindowPayloads>();
    for (label, entry) in saved {
        if label == "main" || !is_restorable_label(&label) || entry.payload.is_null() {
            continue;
        }
        if app.get_webview_window(&label).is_some() {
            continue;
        }
        payloads.insert(&label, entry.payload.clone());
        let (width, height) = default_size(label_kind(&label));
        let built = build_window(app, &label, "Temporality", width, height);
        match built {
            Ok(window) => {
                record_window_geometry(app, &window);
                apply_geometry(&window, entry.geometry.map(|g| clamp(g, &monitors)));
            }
            // Окно не собралось — не срываем запуск приложения: остальное
            // восстановится, эта запись будет перезаписана при закрытии.
            Err(_) => continue,
        }
    }
}

/// Оконам с известными ролями можно возвращаться после перезапуска.
fn is_restorable_label(label: &str) -> bool {
    label == "storage"
        || label == "monitor"
        || ["review-", "run-", "session-"].iter().any(|prefix| label.starts_with(prefix))
}

fn clamp(geometry: WindowGeometry, monitors: &[MonitorRect]) -> WindowGeometry {
    windowstore::clamp_geometry(geometry, monitors)
}

/// Применить геометрию к окну (физические пиксели — то, что сохранили).
fn apply_geometry(window: &impl WindowLike, geometry: Option<WindowGeometry>) {
    let Some(geometry) = geometry else {
        return;
    };
    let _ = window.set_size_px(PhysicalSize::new(
        geometry.width.max(1) as u32,
        geometry.height.max(1) as u32,
    ));
    let _ = window.set_position_px(PhysicalPosition::new(geometry.x, geometry.y));
    if geometry.maximized {
        let _ = window.maximize();
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn sanitize_label_keeps_window_safe_characters() {
        assert_eq!(sanitize_label("art-01_x"), "art-01_x");
        assert_eq!(sanitize_label("a b/c.d"), "a_b/c_d");
        // Кириллица и знаки id, недопустимые в label, заменяются, но исходный
        // id остаётся в payload — метка не обязана его воспроизводить.
        assert_eq!(sanitize_label("артефакт-1"), "________-1");
    }

    #[test]
    fn review_label_is_stable_per_artifact() {
        assert_eq!(format!("review-{}", sanitize_label("a1")), "review-a1");
    }

    #[test]
    fn entity_labels_are_kind_prefixed_and_monitor_is_single() {
        assert_eq!(window_label("run", "run-42"), "run-run-42");
        assert_eq!(window_label("session", "ws:1"), "session-ws:1");
        assert_eq!(window_label("monitor", "ignored"), "monitor");
        assert_eq!(label_kind("run-run-42"), "run");
        assert_eq!(label_kind("session-ws:1"), "session");
        assert_eq!(label_kind("storage"), "storage");
        assert_eq!(label_kind("monitor"), "monitor");
    }

    #[test]
    fn unknown_kind_is_rejected() {
        assert!(parse_kind("run").is_some());
        assert!(parse_kind("review").is_some());
        assert!(parse_kind("session").is_some());
        assert!(parse_kind("monitor").is_some());
        assert!(parse_kind("browser").is_none(), "незнакомая роль не открывается");
    }

    #[test]
    fn session_payload_carries_route_and_review_keeps_artifact_id() {
        let session = entity_payload("session", "ws1", Some("Заголовок"), Some("dialog"), Some("dlg9"));
        assert_eq!(session["kind"], "session");
        assert_eq!(session["entityId"], "ws1");
        assert_eq!(session["tab"], "dialog");
        assert_eq!(session["dialogId"], "dlg9");
        let review = entity_payload("review", "art1", None, None, None);
        assert_eq!(review["artifactId"], "art1", "окна согласования читают artifactId");
        assert!(review.get("entityId").is_none(), "старый маршрут не ломаем");
        let monitor = entity_payload("monitor", "", None, None, None);
        assert_eq!(monitor["kind"], "monitor");
    }

    #[test]
    fn restorable_labels_are_known_roles_only() {
        assert!(is_restorable_label("storage"));
        assert!(is_restorable_label("monitor"));
        assert!(is_restorable_label("run-r1"));
        assert!(is_restorable_label("session-ws1"));
        assert!(is_restorable_label("review-art1"));
        assert!(!is_restorable_label("random-window"));
        assert!(!is_restorable_label("main"));
    }

    #[test]
    fn default_sizes_keep_monitor_window_compact() {
        let (_, monitor_height) = default_size("monitor");
        let (_, session_height) = default_size("session");
        assert!(
            monitor_height < session_height,
            "окно наблюдения компактнее рабочего места (§3.3)"
        );
    }

    #[tokio::test]
    async fn window_payload_is_overwritten_per_open() {
        let payloads = WindowPayloads::default();
        payloads.insert(
            "storage",
            json!({ "kind": "storage", "project": "omni", "path": "reports" }),
        );
        payloads.insert(
            "storage",
            json!({ "kind": "storage", "project": "omni", "path": "docs" }),
        );
        let stored = payloads.get("storage").expect("payload stored");
        assert_eq!(stored["path"], "docs");
        assert!(payloads.get("review-x").is_none());
    }
}
