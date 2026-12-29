//! Отдельные окна рабочего места (многооконность десктопа): согласование
//! артефакта и браузер хранилища живут в собственных окнах без навигационных
//! панелей главного окна.
//!
//! Роль окна фронтенд узнаёт по payload (`get_window_payload`), а не по URL:
//! label окна ограничен по символам и не может нести путь файла или id с
//! «неожиданными» знаками. Повторное открытие той же роли фокусирует
//! существующее окно, а не плодит дубликаты; браузер хранилища при этом
//! переоткрывается на новом месте (событие `desktop://window-route`).

use std::collections::HashMap;
use std::sync::Mutex;

use serde_json::{json, Value};
use tauri::{AppHandle, Emitter, Manager, WebviewUrl, WebviewWindowBuilder};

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

/// Отдельное окно согласования артефакта: документ на всю высоту, тулбар
/// «прочитать — расставить примечания — согласовать — закрыть».
#[tauri::command(rename_all = "snake_case")]
pub async fn open_artifact_review(
    app: AppHandle,
    payloads: tauri::State<'_, WindowPayloads>,
    artifact_id: String,
    title: Option<String>,
) -> Result<(), String> {
    let label = format!("review-{}", sanitize_label(&artifact_id));
    payloads.set(
        &label,
        json!({ "kind": "review", "artifactId": artifact_id }),
    );
    open_app_window(
        &app,
        &label,
        title.as_deref().unwrap_or("Temporality"),
        1080.0,
        840.0,
    )
}

/// Окно браузера хранилища: одно на приложение; повторное открытие переносит
/// его на новое место (проект/область/папка) событием, а не создаёт второе.
#[tauri::command(rename_all = "snake_case")]
pub async fn open_storage_window(
    app: AppHandle,
    payloads: tauri::State<'_, WindowPayloads>,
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
    payloads.set(&label, payload.clone());
    if let Some(existing) = app.get_webview_window(&label) {
        let _ = existing.emit("desktop://window-route", payload);
        let _ = existing.set_focus();
        return Ok(());
    }
    open_app_window(&app, &label, "Temporality", 1120.0, 800.0)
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

/// Окно, если его label уже занят, просто получает фокус: два окна одного
/// артефакта — рассинхрон решений и мусор на экране, а не «удобство».
fn open_app_window(
    app: &AppHandle,
    label: &str,
    title: &str,
    width: f64,
    height: f64,
) -> Result<(), String> {
    if let Some(existing) = app.get_webview_window(label) {
        let _ = existing.set_focus();
        return Ok(());
    }
    WebviewWindowBuilder::new(app, label, WebviewUrl::App("index.html".into()))
        .title(title)
        .inner_size(width, height)
        .min_inner_size(700.0, 520.0)
        .resizable(true)
        .build()
        .map_err(|error| error.to_string())?;
    Ok(())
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

    #[tokio::test]
    async fn window_payload_is_overwritten_per_open() {
        let payloads = WindowPayloads::default();
        payloads.set(
            "storage",
            json!({ "kind": "storage", "project": "omni", "path": "reports" }),
        );
        payloads.set(
            "storage",
            json!({ "kind": "storage", "project": "omni", "path": "docs" }),
        );
        let stored = payloads.get("storage").expect("payload stored");
        assert_eq!(stored["path"], "docs");
        assert!(payloads.get("review-x").is_none());
    }
}
