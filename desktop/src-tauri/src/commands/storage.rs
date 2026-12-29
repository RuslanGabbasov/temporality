//! Хранилище песочниц проекта (docs/sandbox-storage.md §7): файловый браузер
//! рабочего места. Десктоп ходит теми же маршрутами `/v1/workspace/storage/...`,
//! что и веб-дебаггер, через [`ServerApiClient`]: base-адрес уже включает
//! хвост `/kernel-api`, если он нужен (`resolve_base_url`), поэтому пути
//! повторяют ядерные без пересчёта.
//!
//! Права и аудит — на ядре: чтение требует reader-роли, всё мутирующее
//! (удаление) — writer-роль и аудит на стороне ядра. Десктоп только
//! пересказывает ответ человеку.

use base64::Engine as _;
use serde_json::{json, Value};
use tauri::{AppHandle, Manager, State};

use desktop_core::serverapi::{ServerApiClient, ServerApiError};

use crate::commands::agents::guess_mime;
use crate::commands::server;
use crate::state::AppState;

/// Предел одного чтения файла: превью/скачивание больше этого размера
/// отказывается с внятной ошибкой вместо молчаливого съедения памяти
/// (гигабайтные логи в песочнице — норма, а не исключение).
const MAX_FILE_BYTES: usize = 64 << 20;
/// Предел одного архива папки. Прототипы и отчёты помещаются с запасом;
/// гигабайтные деревья — работа для git/rsync, а не для ответа команды.
const MAX_ARCHIVE_BYTES: usize = 256 << 20;
/// Предел одного превью трассы: скриншоты и кадры — мегабайты, а не
/// гигабайты. Жёстче лимита файла: превью не бывают большими, а base64
/// раздувает ответ в полтора раза — отсекаем до кодирования.
const MAX_PREVIEW_BYTES: usize = 16 << 20;

// -- команды -----------------------------------------------------------------

/// Сводка хранилища: проекты с размерами областей — для выбора проекта.
#[tauri::command(rename_all = "snake_case")]
pub async fn storage_overview(state: State<'_, AppState>) -> Result<Value, String> {
    let api = server::api(&state).ok_or("server connection is required for storage")?;
    api.call("GET", "/v1/workspace/storage", None)
        .await
        .map_err(|error| api_failure(&state, error))
}

/// Ленивая выгрузка каталога области: `{entries: [{name, path, dir, bytes, mod_at, entries}]}`.
#[tauri::command(rename_all = "snake_case")]
pub async fn storage_list_dir(
    state: State<'_, AppState>,
    project_id: String,
    area: String,
    path: String,
) -> Result<Value, String> {
    let api = server::api(&state).ok_or("server connection is required for storage")?;
    let path = format!(
        "/v1/workspace/storage/projects/{}/dir?area={}&path={}",
        encode(&project_id),
        encode(&area),
        encode(&path),
    );
    api.call("GET", &path, None)
        .await
        .map_err(|error| api_failure(&state, error))
}

/// Поиск по именам файлов проекта: `{results: [{path, area, bytes, mod_at, dir}], truncated}`.
#[tauri::command(rename_all = "snake_case")]
pub async fn storage_search(
    state: State<'_, AppState>,
    project_id: String,
    query: String,
    area: Option<String>,
    limit: Option<u32>,
) -> Result<Value, String> {
    let api = server::api(&state).ok_or("server connection is required for storage")?;
    let mut path = format!(
        "/v1/workspace/storage/projects/{}/search?q={}",
        encode(&project_id),
        encode(&query),
    );
    if let Some(area) = &area {
        path.push_str(&format!("&area={}", encode(area)));
    }
    if let Some(limit) = limit {
        path.push_str(&format!("&limit={limit}"));
    }
    api.call("GET", &path, None)
        .await
        .map_err(|error| api_failure(&state, error))
}

/// Содержимое файла: base64 + mime, чтобы UI показал превью или предложил
/// скачать. Текст отдаётся как есть, бинарные файлы — как есть в base64.
#[tauri::command(rename_all = "snake_case")]
pub async fn storage_read_file(
    state: State<'_, AppState>,
    project_id: String,
    area: String,
    path: String,
) -> Result<Value, String> {
    let api = server::api(&state).ok_or("server connection is required for storage")?;
    let bytes = storage_get(&state, &api, &project_id, &area, &path, MAX_FILE_BYTES).await?;
    let name = file_name(&path);
    Ok(json!({
        "path": path,
        "mime_type": guess_mime(&name),
        "size": bytes.len(),
        "base64": base64::engine::general_purpose::STANDARD.encode(&bytes),
    }))
}

/// Превью трассы: сохранённая картинка рана — `GET /v1/agent/runs/{run}/trace-images/{name}?project=`.
/// Тот же маршрут, что открывает веб-дебаггер (debugger/kernelApi::runTraceImage);
/// права и аудит — на ядре, здесь только пересказ ответа человеку, как у
/// storage_read_file.
#[tauri::command(rename_all = "snake_case")]
pub async fn trace_image(
    state: State<'_, AppState>,
    project_id: String,
    run_id: String,
    name: String,
) -> Result<Value, String> {
    let api = server::api(&state).ok_or("trace image previews require a server connection")?;
    let route = trace_image_route(&run_id, &name, &project_id);
    let (status, bytes) = api
        .call_bytes("GET", &route, None)
        .await
        .map_err(|error| api_failure(&state, error))?;
    if !(200..300).contains(&status) {
        return Err(http_failure(status, &bytes));
    }
    if bytes.len() > MAX_PREVIEW_BYTES {
        return Err(format!("preview is too large (limit is {MAX_PREVIEW_BYTES} bytes)"));
    }
    Ok(json!({
        "mime_type": guess_mime(&name),
        "base64": base64::engine::general_purpose::STANDARD.encode(&bytes),
    }))
}

/// Скачивание файла в «Загрузки»: имя не заменяет существующее — к нему
/// добавляется свободный суффикс. Возвращает путь сохранённого файла.
#[tauri::command(rename_all = "snake_case")]
pub async fn storage_save_file(
    app: AppHandle,
    state: State<'_, AppState>,
    project_id: String,
    area: String,
    path: String,
) -> Result<String, String> {
    let api = server::api(&state).ok_or("server connection is required for storage")?;
    let bytes = storage_get(&state, &api, &project_id, &area, &path, MAX_FILE_BYTES).await?;
    write_download_unique(&app, &file_name(&path), &bytes)
}

/// Скачивание папки (или всей области при пустом пути) архивом .tar.gz —
/// тот же построенный ядром архив, что скачивает веб-дебаггер (§7.3).
#[tauri::command(rename_all = "snake_case")]
pub async fn storage_download_archive(
    app: AppHandle,
    state: State<'_, AppState>,
    project_id: String,
    area: String,
    path: String,
) -> Result<String, String> {
    let api = server::api(&state).ok_or("server connection is required for storage")?;
    let query = format!(
        "area={}&path={}",
        encode(&area),
        encode(&path),
    );
    let route = format!(
        "/v1/workspace/storage/projects/{}/files/archive?{query}",
        encode(&project_id),
    );
    let (status, bytes) = api
        .call_bytes("GET", &route, None)
        .await
        .map_err(|error| api_failure(&state, error))?;
    if !(200..300).contains(&status) {
        return Err(http_failure(status, &bytes));
    }
    if bytes.len() > MAX_ARCHIVE_BYTES {
        return Err(format!(
            "archive is too large for one download ({} bytes limit)",
            MAX_ARCHIVE_BYTES
        ));
    }
    // Имя архива: по папке, а при пустом пути — по области проекта.
    let base = match path.trim_matches('/') {
        "" => format!("{project_id}-{area}"),
        trimmed => file_name(trimmed),
    };
    write_download_unique(&app, &format!("{base}.tar.gz"), &bytes)
}

/// Удаление файла или папки (кроме корня области) — writer-маршрут ядра.
#[tauri::command(rename_all = "snake_case")]
pub async fn storage_delete_file(
    state: State<'_, AppState>,
    project_id: String,
    area: String,
    path: String,
) -> Result<Value, String> {
    let api = server::api(&state).ok_or("server connection is required for storage")?;
    if path.trim() == "" {
        return Err("path is required".into());
    }
    let route = format!(
        "/v1/workspace/storage/projects/{}/file?area={}&path={}",
        encode(&project_id),
        encode(&area),
        encode(&path),
    );
    api.call("DELETE", &route, None)
        .await
        .map_err(|error| api_failure(&state, error))
}

/// Загрузка файла в хранилище: тело приходит из UI как base64 (выбор файла
/// через <input type="file">), ядро само создаёт недостающие родительские
/// папки. Существующий файл без overwrite даёт 409 — UI переспрашивает
/// и повторяет с флагом.
#[tauri::command(rename_all = "snake_case")]
pub async fn storage_upload_file(
    state: State<'_, AppState>,
    project_id: String,
    area: String,
    path: String,
    base64_body: String,
    overwrite: Option<bool>,
) -> Result<Value, String> {
    let api = server::api(&state).ok_or("server connection is required for storage")?;
    if path.trim() == "" {
        return Err("path is required".into());
    }
    let bytes = decode_upload(&base64_body, MAX_FILE_BYTES)?;
    let route = upload_route(&project_id, &area, &path, overwrite.unwrap_or(false));
    let (status, body) = api
        .call_bytes(
            "POST",
            &route,
            Some((&bytes, "application/octet-stream")),
        )
        .await
        .map_err(|error| api_failure(&state, error))?;
    if !(200..300).contains(&status) {
        return Err(http_failure(status, &body));
    }
    serde_json::from_slice::<Value>(&body).map_err(|error| error.to_string())
}

// -- команды окон ------------------------------------------------------------

/// Читает бинарное тело файлового маршрута, проверяя предел размера.
/// Отличать «слишком большой» от прочих ошибок важно: человек должен
/// понять, что файл есть, но превью для него не будет.
async fn storage_get(
    state: &AppState,
    api: &ServerApiClient,
    project_id: &str,
    area: &str,
    path: &str,
    limit: usize,
) -> Result<Vec<u8>, String> {
    let route = format!(
        "/v1/workspace/storage/projects/{}/file?area={}&path={}",
        encode(project_id),
        encode(area),
        encode(path),
    );
    let (status, bytes) = api
        .call_bytes("GET", &route, None)
        .await
        .map_err(|error| api_failure(state, error))?;
    if !(200..300).contains(&status) {
        return Err(http_failure(status, &bytes));
    }
    if bytes.len() > limit {
        return Err(format!(
            "file is too large (limit is {} bytes)",
            limit
        ));
    }
    Ok(bytes)
}

/// Маршрут загрузки файла: ядро создаёт родительские папки; overwrite=1
/// разрешает перезапись существующего (иначе ядро отвечает 409).
fn upload_route(project_id: &str, area: &str, path: &str, overwrite: bool) -> String {
    format!(
        "/v1/workspace/storage/projects/{}/files?area={}&path={}&overwrite={}",
        encode(project_id),
        encode(area),
        encode(path),
        if overwrite { 1 } else { 0 },
    )
}

/// Маршрут превью трассы: все три части кодируются — ядро ждёт
/// percent-encoding и там, и в пути, и в query (веб-дебаггер делает то же
/// самое через encodeURIComponent).
fn trace_image_route(run_id: &str, name: &str, project_id: &str) -> String {
    format!(
        "/v1/agent/runs/{}/trace-images/{}?project={}",
        encode(run_id),
        encode(name),
        encode(project_id),
    )
}

/// Декодирование base64-тела из UI с проверкой предела размера: гигантский
/// выбор файла отсекаем до похода в сеть и до чтения самого файла в UI.
fn decode_upload(base64_body: &str, limit: usize) -> Result<Vec<u8>, String> {
    let bytes = base64::engine::general_purpose::STANDARD
        .decode(base64_body.trim())
        .map_err(|error| format!("invalid base64 body: {error}"))?;
    if bytes.len() > limit {
        return Err(format!("file is too large (limit is {limit} bytes)"));
    }
    Ok(bytes)
}

/// Ошибка API: восстанавливаемая помечает соединение, текст уходит в UI.
fn api_failure(state: &AppState, error: ServerApiError) -> String {
    if error.is_recoverable() {
        server::mark_unavailable(state, &error);
    }
    error.to_string()
}

/// Ошибка не-2xx бинарного ответа: тело может быть JSON ядра с message —
/// достав его, показываем причину, а не голый «HTTP 400».
fn http_failure(status: u16, body: &[u8]) -> String {
    let detail = serde_json::from_slice::<Value>(body)
        .ok()
        .and_then(|value| value.get("message").and_then(Value::as_str).map(str::to_string))
        .unwrap_or_else(|| String::from_utf8_lossy(body).trim().to_string());
    if detail.is_empty() {
        return format!("HTTP {status}");
    }
    format!("HTTP {status}: {detail}")
}

/// Последний сегмент пути файла (разделители — как unix, так и windows).
fn file_name(path: &str) -> String {
    path.rsplit(['/', '\\'])
        .next()
        .unwrap_or("")
        .trim()
        .to_string()
}

/// Percent-encoding значения query-параметра (RFC 3986): незарезервированные
/// байты остаются, слеш кодируется — ядро и веб-дебаггер ждут именно этого
/// (encodeURIComponent на той стороне).
fn encode(value: &str) -> String {
    let mut out = String::with_capacity(value.len());
    for byte in value.bytes() {
        match byte {
            b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'-' | b'.' | b'_' | b'~' => {
                out.push(byte as char);
            }
            other => out.push_str(&format!("%{other:02X}")),
        }
    }
    out
}

/// Запись файла в «Загрузки» без замены существующего: к занятому имени
/// добавляется следующий свободный суффикс. Возвращает путь сохранённого
/// файла — человек должен увидеть, куда он попал.
pub(crate) fn write_download_unique(
    app: &AppHandle,
    name: &str,
    bytes: &[u8],
) -> Result<String, String> {
    let safe_name = file_name(name);
    if safe_name.is_empty() || safe_name == "." || safe_name == ".." {
        return Err("invalid file name".into());
    }
    let dir = app
        .path()
        .download_dir()
        .map_err(|error| error.to_string())?;
    std::fs::create_dir_all(&dir).map_err(|error| error.to_string())?;
    let (stem, ext) = match safe_name.rsplit_once('.') {
        Some((stem, ext)) if stem != "" => (stem, Some(ext)),
        _ => (safe_name.as_str(), None),
    };
    let mut path = dir.join(&safe_name);
    let mut counter = 1;
    while path.exists() {
        path = match ext {
            Some(ext) => dir.join(format!("{stem}-{counter}.{ext}")),
            None => dir.join(format!("{stem}-{counter}")),
        };
        counter += 1;
    }
    std::fs::write(&path, bytes).map_err(|error| error.to_string())?;
    Ok(path.to_string_lossy().into_owned())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn encode_keeps_unreserved_and_escapes_the_rest() {
        assert_eq!(encode("report.md"), "report.md");
        assert_eq!(encode("a/b c"), "a%2Fb%20c");
        assert_eq!(encode("отчёт.md"), "%D0%BE%D1%82%D1%87%D1%91%D1%82.md");
        assert_eq!(encode("x&y=z"), "x%26y%3Dz");
    }

    #[test]
    fn file_name_takes_last_segment() {
        assert_eq!(file_name("a/b/c.md"), "c.md");
        assert_eq!(file_name("a\\b\\c.md"), "c.md");
        assert_eq!(file_name("c.md"), "c.md");
        assert_eq!(file_name("a/b/"), "");
    }

    #[test]
    fn http_failure_prefers_kernel_message_over_raw_body() {
        let body = br#"{"message":"no such file"}"#;
        assert_eq!(http_failure(404, body), "HTTP 404: no such file");
        assert_eq!(http_failure(500, b"boom"), "HTTP 500: boom");
        assert_eq!(http_failure(503, b""), "HTTP 503");
    }

    #[test]
    fn upload_route_encodes_query_and_sets_overwrite() {
        assert_eq!(
            upload_route("hh", "workspace", "a/b c.md", false),
            "/v1/workspace/storage/projects/hh/files?area=workspace&path=a%2Fb%20c.md&overwrite=0"
        );
        assert_eq!(
            upload_route("p1", "workspace", "x/y.md", true),
            "/v1/workspace/storage/projects/p1/files?area=workspace&path=x%2Fy.md&overwrite=1"
        );
    }

    #[test]
    fn decode_upload_checks_format_and_limit() {
        assert_eq!(decode_upload("aGk=", 8).unwrap(), b"hi");
        assert_eq!(decode_upload(" aGk= ", 8).unwrap(), b"hi");
        assert!(decode_upload("not-base64!!", 8).is_err());
        assert!(decode_upload("aGk=", 1).is_err());
    }

    #[test]
    fn trace_image_route_encodes_all_parts_and_keeps_shape() {
        // Спецсимволы в имени (пробел и кириллица) и в project_id должны
        // уйти в query/путь закодированными — иначе ядро не найдёт файл.
        assert_eq!(
            trace_image_route("run 42", "кадр 1.png", "проект"),
            "/v1/agent/runs/run%2042/trace-images/%D0%BA%D0%B0%D0%B4%D1%80%201.png?project=%D0%BF%D1%80%D0%BE%D0%B5%D0%BA%D1%82"
        );
        let plain = trace_image_route("run-42", "frame.png", "proj-a");
        assert!(plain.starts_with("/v1/agent/runs/"));
        assert!(plain.contains("/trace-images/"));
        assert_eq!(
            plain,
            "/v1/agent/runs/run-42/trace-images/frame.png?project=proj-a"
        );
    }
}
