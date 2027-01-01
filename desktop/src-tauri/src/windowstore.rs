//! Сохранение и восстановление конфигурации окон (многооконность рабочего
//! места, §9–§10 ТЗ multi-window.md).
//!
//! Состав открытых окон (label → payload) и их геометрия живут в
//! `windows.json` рядом с settings.json (app_config_dir). Геометрия
//! перезаписывается при перемещении и изменении размера с дебаунсом, запись —
//! best-effort: потеря файла означает лишь окна по умолчанию, а не поломку.
//!
//! Восстановление устойчиво к смене мониторов (§9): сохранённое положение
//! клампится в доступные мониторы — окно, «висевшее» на отключённом экране,
//! возвращается на оставшийся, и не может оказаться вне видимой области.

use std::collections::HashMap;
use std::path::PathBuf;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Mutex;
use std::time::Duration;

use serde::{Deserialize, Serialize};
use serde_json::Value;
use tauri::{AppHandle, Manager};

/// Пауза между последним событием окна и записью файла (дебаунс перетаскивания).
pub const PERSIST_DEBOUNCE: Duration = Duration::from_millis(600);

/// Отступ восстановленного окна от угла монитора, когда прежнее место пропало.
const FALLBACK_MARGIN: i32 = 40;

/// Прямоугольник монитора в физических пикселях. Отдельный тип — чтобы кламп
/// можно было проверить юнит-тестами без настоящих мониторов.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct MonitorRect {
    pub x: i32,
    pub y: i32,
    pub width: i32,
    pub height: i32,
}

impl MonitorRect {
    fn intersects(&self, other: &MonitorRect) -> bool {
        self.x < other.x + other.width
            && other.x < self.x + self.width
            && self.y < other.y + other.height
            && other.y < self.y + self.height
    }

    /// Расстояние от точки до прямоугольника (0 внутри) — для выбора ближайшего
    /// монитора к «потерянному» окну.
    fn distance_to(&self, x: i32, y: i32) -> i64 {
        let dx = (x - (self.x + self.width / 2)).abs();
        let dy = (y - (self.y + self.height / 2)).abs();
        (dx as i64).saturating_mul(dx as i64) + (dy as i64).saturating_mul(dy as i64)
    }
}

/// Геометрия окна в физических пикселях: то, что достаточно вернуть окну
/// после перезапуска (§10.3–§10.5).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub struct WindowGeometry {
    pub x: i32,
    pub y: i32,
    pub width: i32,
    pub height: i32,
    #[serde(default)]
    pub maximized: bool,
}

/// Что известно об окне: payload роли (читается фронтендом через
/// `get_window_payload`) и последняя геометрия.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SavedWindow {
    #[serde(default)]
    pub payload: Value,
    #[serde(default)]
    pub geometry: Option<WindowGeometry>,
}

/// Хранилище конфигурации окон: управляемое состояние Tauri + файл.
#[derive(Default)]
pub struct WindowStore {
    inner: Mutex<HashMap<String, SavedWindow>>,
    /// Дебаунс записи: достаточно одного отложенного сохранения на всплеск
    /// событий перетаскивания, остальные всплески игнорируются.
    persist_scheduled: AtomicBool,
}

impl WindowStore {
    /// Полная запись геометрии окна (позиция+размер читаются вместе).
    pub fn set_geometry(&self, label: &str, geometry: WindowGeometry) {
        if let Ok(mut map) = self.inner.lock() {
            let entry = map.entry(label.to_string()).or_insert_with(|| SavedWindow {
                payload: Value::Null,
                geometry: None,
            });
            entry.geometry = Some(geometry);
        }
    }

    /// Payload роли окна: то же значение получает и `WindowPayloads`, но эта
    /// копия переживёт перезапуск и нужна восстановлению (§10).
    pub fn set_payload(&self, label: &str, payload: Value) {
        if let Ok(mut map) = self.inner.lock() {
            let entry = map.entry(label.to_string()).or_insert_with(|| SavedWindow {
                payload: Value::Null,
                geometry: None,
            });
            entry.payload = payload;
        }
    }

    /// Окно закрыто — из конфигурации оно уходит, чтобы после перезапуска не
    /// возвращалось (§10.8 «не допускать множества одинаковых окон»).
    pub fn forget(&self, label: &str) {
        if let Ok(mut map) = self.inner.lock() {
            map.remove(label);
        }
    }

    /// Что сохранено об окне (payload роли и геометрия).
    pub fn get(&self, label: &str) -> Option<SavedWindow> {
        self.inner.lock().ok()?.get(label).cloned()
    }

    fn replace_all(&self, saved: HashMap<String, SavedWindow>) {
        if let Ok(mut map) = self.inner.lock() {
            *map = saved;
        }
    }

    fn snapshot(&self) -> HashMap<String, SavedWindow> {
        self.inner.lock().map(|map| map.clone()).unwrap_or_default()
    }
}

/// Файл конфигурации окон (рядом с settings.json, app_config_dir).
pub fn windows_path(app: &AppHandle) -> Result<PathBuf, String> {
    app.path()
        .app_config_dir()
        .map(|dir| dir.join("windows.json"))
        .map_err(|e| e.to_string())
}

/// Записать текущую конфигурацию на диск. Ошибки не всплывают: конфигурация
/// окон — удобство, а не условие работы.
pub fn persist(app: &AppHandle) {
    let store = app.state::<WindowStore>();
    let snapshot = store.snapshot();
    let Ok(path) = windows_path(app) else {
        return;
    };
    if let Some(parent) = path.parent() {
        let _ = std::fs::create_dir_all(parent);
    }
    if let Ok(bytes) = serde_json::to_vec_pretty(&snapshot) {
        let _ = std::fs::write(&path, bytes);
    }
}

/// Отложенная запись: события Moved/Resized идут пачками (перетаскивание), в
/// файл достаточно попасть один раз после их затихания.
pub fn schedule_persist(app: &AppHandle) {
    let store = app.state::<WindowStore>();
    if store.persist_scheduled.swap(true, Ordering::SeqCst) {
        return;
    }
    let handle = app.clone();
    std::thread::spawn(move || {
        std::thread::sleep(PERSIST_DEBOUNCE);
        let store = handle.state::<WindowStore>();
        store.persist_scheduled.store(false, Ordering::SeqCst);
        persist(&handle);
    });
}

/// Прочитать файл в состояние. Возвращает сохранённую конфигурацию — на момент
/// старта это полный состав окон прошлого запуска (§10.2).
pub fn load(app: &AppHandle) -> HashMap<String, SavedWindow> {
    let saved: HashMap<String, SavedWindow> = windows_path(app)
        .ok()
        .and_then(|path| std::fs::read(path).ok())
        .and_then(|bytes| serde_json::from_slice(&bytes).ok())
        .unwrap_or_default();
    app.state::<WindowStore>().replace_all(saved.clone());
    saved
}

/// Кламп геометрии в доступные мониторы (§9): окно, целиком уехавшее со всех
/// экранов (отключённый монитор, сменённое разрешение), возвращается на
/// ближайший; размер не превышает размер монитора-хозяина.
pub fn clamp_geometry(geometry: WindowGeometry, monitors: &[MonitorRect]) -> WindowGeometry {
    if monitors.is_empty() {
        return geometry;
    }
    let window = MonitorRect {
        x: geometry.x,
        y: geometry.y,
        width: geometry.width,
        height: geometry.height,
    };
    let host = monitors
        .iter()
        .find(|monitor| monitor.intersects(&window))
        .copied()
        .or_else(|| {
            // Ни один монитор не пересекается — ближайший по центру окна.
            let center_x = geometry.x + geometry.width / 2;
            let center_y = geometry.y + geometry.height / 2;
            monitors
                .iter()
                .min_by_key(|monitor| monitor.distance_to(center_x, center_y))
                .copied()
        })
        .expect("monitors is not empty");
    let mut clamped = geometry;
    clamped.width = clamped.width.clamp(1, host.width);
    clamped.height = clamped.height.clamp(1, host.height);
    if !host.intersects(&MonitorRect {
        x: clamped.x,
        y: clamped.y,
        width: clamped.width,
        height: clamped.height,
    }) {
        clamped.x = host.x + FALLBACK_MARGIN;
        clamped.y = host.y + FALLBACK_MARGIN;
    }
    clamped
}

#[cfg(test)]
mod tests {
    use super::*;

    fn geom(x: i32, y: i32, width: i32, height: i32) -> WindowGeometry {
        WindowGeometry {
            x,
            y,
            width,
            height,
            maximized: false,
        }
    }

    fn rect(x: i32, y: i32, width: i32, height: i32) -> MonitorRect {
        MonitorRect {
            x,
            y,
            width,
            height,
        }
    }

    #[test]
    fn geometry_kept_when_monitor_still_there() {
        let monitors = [rect(0, 0, 2560, 1440)];
        let geometry = geom(100, 100, 1080, 840);
        assert_eq!(clamp_geometry(geometry, &monitors), geometry);
    }

    #[test]
    fn window_from_disconnected_monitor_returns_to_remaining_one() {
        // Второй монитор (отключённый) правее основного: окно жило на нём.
        let monitors = [rect(0, 0, 2560, 1440)];
        let restored = clamp_geometry(geom(3000, 200, 1080, 840), &monitors);
        assert!(
            restored.x >= 0 && restored.x + restored.width <= 2560,
            "окно вернулось на доступный монитор: {restored:?}"
        );
        assert!(
            restored.y >= 0 && restored.y + restored.height <= 1440,
            "окно в пределах экрана по вертикали: {restored:?}"
        );
    }

    #[test]
    fn oversized_window_is_capped_to_host_monitor() {
        let monitors = [rect(0, 0, 1280, 800)];
        let restored = clamp_geometry(geom(0, 0, 4000, 2000), &monitors);
        assert_eq!((restored.width, restored.height), (1280, 800));
    }

    #[test]
    fn negative_secondary_display_is_handled() {
        // MacBook с монитором выше основного: у него отрицательный y.
        let monitors = [rect(0, 0, 1440, 900), rect(0, -1440, 2560, 1440)];
        let geometry = geom(200, -1200, 1080, 840);
        assert_eq!(clamp_geometry(geometry, &monitors), geometry);
        // А окно с ещё более отрицательным y (монитор сменили) — клампится.
        let restored = clamp_geometry(geom(200, -4000, 1080, 840), &monitors);
        assert!(restored.y + restored.height > -1440, "окно не выше верхнего экрана");
    }

    #[test]
    fn store_roundtrip_keeps_payload_and_geometry() {
        let store = WindowStore::default();
        store.set_payload("run-1", serde_json::json!({ "kind": "run", "entityId": "1" }));
        store.set_geometry("run-1", geom(10, 20, 980, 720));
        store.set_payload("review-2", serde_json::json!({ "kind": "review", "artifactId": "2" }));
        assert_eq!(store.get("run-1").unwrap().geometry, Some(geom(10, 20, 980, 720)));
        assert_eq!(store.get("review-2").unwrap().geometry, None);
        store.forget("run-1");
        assert!(store.get("run-1").is_none(), "закрытое окно не возвращается");
    }

    #[test]
    fn saved_file_roundtrips_through_serde() {
        let mut saved: HashMap<String, SavedWindow> = HashMap::new();
        saved.insert(
            "storage".to_string(),
            SavedWindow {
                payload: serde_json::json!({ "kind": "storage" }),
                geometry: Some(geom(1, 2, 1120, 800)),
            },
        );
        let bytes = serde_json::to_vec(&saved).unwrap();
        let parsed: HashMap<String, SavedWindow> = serde_json::from_slice(&bytes).unwrap();
        assert_eq!(parsed["storage"].geometry, Some(geom(1, 2, 1120, 800)));
    }
}
