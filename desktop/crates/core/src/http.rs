//! HTTP API Desktop ↔ Server (§16.1 ТЗ): команды и запросы состояния поверх HTTP/1.1.
//!
//! Минимальный клиент без HTTP-библиотек (hand-rolled HTTP/1.1 поверх tokio):
//! `http://` — plain TCP, `https://` — TLS ([`crate::tls`], native-tls). Транспорт —
//! enum [`HttpStream`] (TcpStream | TlsStream), чтение/запись — generic AsyncRead+AsyncWrite.

use std::io::Result as IoResult;
use std::pin::Pin;
use std::sync::Arc;
use std::task::{Context, Poll};

use serde_json::Value;
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt, ReadBuf};
use tokio::net::TcpStream;

use crate::connection::ConnectionError;
use crate::state::{MutationError, MutationExecutor, QueuedMutation};
use crate::tls::TlsOptions;
use futures_util::future::BoxFuture;

#[derive(Debug, Clone)]
struct HttpBase {
    host: String,
    port: u16,
    prefix: String,
    tls: bool,
}

impl HttpBase {
    fn parse(base_url: &str) -> Result<Self, ConnectionError> {
        let (tls, rest) = if let Some(rest) = base_url.strip_prefix("https://") {
            (true, rest)
        } else if let Some(rest) = base_url.strip_prefix("http://") {
            (false, rest)
        } else {
            return Err(ConnectionError::Transport(format!(
                "unsupported base url (http/https only): {base_url}"
            )));
        };
        let (authority, path) = match rest.split_once('/') {
            Some((authority, path)) => (authority, format!("/{path}")),
            None => (rest, String::new()),
        };
        let (host, port) = match authority.rsplit_once(':') {
            Some((host, port)) => (
                host.to_string(),
                port.parse()
                    .map_err(|_| ConnectionError::Transport(format!("invalid port in {base_url}")))?,
            ),
            None => (authority.to_string(), if tls { 443 } else { 80 }),
        };
        if host.is_empty() {
            return Err(ConnectionError::Transport(format!("invalid base url (empty host): {base_url}")));
        }
        Ok(Self { host, port, prefix: path.trim_end_matches('/').to_string(), tls })
    }
}

/// Поток запроса: plain TCP или TLS-сессия поверх TCP (точка расширения транспорта).
enum HttpStream {
    Plain(TcpStream),
    Tls(tokio_native_tls::TlsStream<TcpStream>),
}

impl AsyncRead for HttpStream {
    fn poll_read(self: Pin<&mut Self>, cx: &mut Context<'_>, buf: &mut ReadBuf<'_>) -> Poll<IoResult<()>> {
        match self.get_mut() {
            Self::Plain(stream) => Pin::new(stream).poll_read(cx, buf),
            Self::Tls(stream) => Pin::new(stream).poll_read(cx, buf),
        }
    }
}

impl AsyncWrite for HttpStream {
    fn poll_write(self: Pin<&mut Self>, cx: &mut Context<'_>, buf: &[u8]) -> Poll<IoResult<usize>> {
        match self.get_mut() {
            Self::Plain(stream) => Pin::new(stream).poll_write(cx, buf),
            Self::Tls(stream) => Pin::new(stream).poll_write(cx, buf),
        }
    }

    fn poll_flush(self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<IoResult<()>> {
        match self.get_mut() {
            Self::Plain(stream) => Pin::new(stream).poll_flush(cx),
            Self::Tls(stream) => Pin::new(stream).poll_flush(cx),
        }
    }

    fn poll_shutdown(self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<IoResult<()>> {
        match self.get_mut() {
            Self::Plain(stream) => Pin::new(stream).poll_shutdown(cx),
            Self::Tls(stream) => Pin::new(stream).poll_shutdown(cx),
        }
    }
}

#[derive(Debug, Clone)]
pub struct HttpClient {
    base: HttpBase,
    token: Option<String>,
    tls_options: TlsOptions,
}

impl HttpClient {
    pub fn new(base_url: &str) -> Result<Self, ConnectionError> {
        Ok(Self {
            base: HttpBase::parse(base_url)?,
            token: None,
            tls_options: TlsOptions::from_env(),
        })
    }

    /// Явная TLS-конфигурация (тесты, dev-режим): корневые сертификаты и т.п.
    pub fn with_tls_options(mut self, tls_options: TlsOptions) -> Self {
        self.tls_options = tls_options;
        self
    }

    pub fn with_token(mut self, token: Option<String>) -> Self {
        self.token = token;
        self
    }

    /// Снимок состояния пользователя (начальная загрузка / восстановление после gap).
    pub async fn get_state(&self) -> Result<protocol::UserStateSnapshot, ConnectionError> {
        let value = self.request("GET", "/v1/desktop/state", None).await?;
        serde_json::from_value(value).map_err(|e| ConnectionError::Transport(format!("invalid state snapshot: {e}")))
    }

    /// Команда offline-очереди / протокола: `POST /v1/desktop/{operation}`.
    pub async fn post_command(&self, operation: &str, body: &Value) -> Result<Value, ConnectionError> {
        self.request("POST", &format!("/v1/desktop/{operation}"), Some(body)).await
    }

    /// Запрос с кодом ответа без нормализации ошибок (для обработки конфликтов).
    pub async fn request_status(
        &self,
        method: &str,
        path: &str,
        body: Option<&Value>,
    ) -> Result<(u16, Value), ConnectionError> {
        let payload = match body {
            Some(value) => serde_json::to_vec(value).map_err(|e| ConnectionError::Transport(e.to_string()))?,
            None => Vec::new(),
        };
        let full_path = format!("{}{}", self.base.prefix, path);

        let mut request = format!(
            "{method} {full_path} HTTP/1.1\r\nHost: {}\r\nUser-Agent: temporality-desktop\r\n\
             Accept: application/json\r\nX-Temporality-Protocol: {}\r\nConnection: close\r\n",
            self.base.host,
            protocol::PROTOCOL_VERSION
        );
        if let Some(token) = &self.token {
            request.push_str(&format!("Authorization: Bearer {token}\r\n"));
        }
        if !payload.is_empty() {
            request.push_str("Content-Type: application/json\r\n");
            request.push_str(&format!("Content-Length: {}\r\n", payload.len()));
        }
        request.push_str("\r\n");

        let mut stream = self.connect().await?;
        let raw = exchange(&mut stream, request.as_bytes(), &payload).await?;
        parse_response(&raw)
    }

    /// Запрос с бинарным ответом и бинарным телом (файлы хранилища песочниц,
    /// архивы): заголовки те же, что у [`HttpClient::request_status`], но тело
    /// не нормализуется в JSON — возвращается как есть, уже без chunked-обёртки.
    pub async fn request_bytes(
        &self,
        method: &str,
        path: &str,
        body: Option<(&[u8], &str)>,
    ) -> Result<(u16, Vec<u8>), ConnectionError> {
        let full_path = format!("{}{}", self.base.prefix, path);
        let mut request = format!(
            "{method} {full_path} HTTP/1.1\r\nHost: {}\r\nUser-Agent: temporality-desktop\r\n\
             Accept: */*\r\nX-Temporality-Protocol: {}\r\nConnection: close\r\n",
            self.base.host,
            protocol::PROTOCOL_VERSION
        );
        if let Some(token) = &self.token {
            request.push_str(&format!("Authorization: Bearer {token}\r\n"));
        }
        if let Some((payload, content_type)) = body {
            if !payload.is_empty() {
                request.push_str(&format!("Content-Type: {content_type}\r\n"));
                request.push_str(&format!("Content-Length: {}\r\n", payload.len()));
            }
        }
        request.push_str("\r\n");

        let mut stream = self.connect().await?;
        let raw = exchange(
            &mut stream,
            request.as_bytes(),
            body.map(|(payload, _)| payload).unwrap_or(&[]),
        )
        .await?;
        parse_bytes_response(&raw)
    }

    /// TCP (+ TLS для `https://`) соединение с сервером.
    async fn connect(&self) -> Result<HttpStream, ConnectionError> {
        let tcp = TcpStream::connect((self.base.host.as_str(), self.base.port))
            .await
            .map_err(|e| ConnectionError::Transport(e.to_string()))?;
        if !self.base.tls {
            return Ok(HttpStream::Plain(tcp));
        }
        let connector = tokio_native_tls::TlsConnector::from(self.tls_options.connector()?);
        let tls = connector.connect(&self.base.host, tcp).await.map_err(|e| {
            ConnectionError::Transport(format!("tls handshake with {}:{port} failed: {e}", self.base.host, port = self.base.port))
        })?;
        Ok(HttpStream::Tls(tls))
    }

    /// SSE-запрос (`text/event-stream`): ответ читается инкрементально —
    /// тело не буферизуется целиком (§9: потоковая передача stdout/stderr).
    pub async fn stream_sse(&self, method: &str, path: &str) -> Result<HttpSseStream, HttpStreamError> {
        let full_path = format!("{}{}", self.base.prefix, path);
        let mut request = format!(
            "{method} {full_path} HTTP/1.1\r\nHost: {}\r\nUser-Agent: temporality-desktop\r\n\
             Accept: text/event-stream\r\nX-Temporality-Protocol: {}\r\nConnection: close\r\n",
            self.base.host,
            protocol::PROTOCOL_VERSION
        );
        if let Some(token) = &self.token {
            request.push_str(&format!("Authorization: Bearer {token}\r\n"));
        }
        request.push_str("\r\n");

        let mut stream = self.connect().await.map_err(|error| HttpStreamError::Transport(error.to_string()))?;
        stream
            .write_all(request.as_bytes())
            .await
            .map_err(|e| HttpStreamError::Transport(e.to_string()))?;
        stream.flush().await.map_err(|e| HttpStreamError::Transport(e.to_string()))?;

        // Заголовки читаются до пустой строки, тело — инкрементально.
        let mut raw: Vec<u8> = Vec::new();
        let head_end = loop {
            if let Some(split) = find_head_end(&raw) {
                break split;
            }
            if read_more(&mut stream, &mut raw).await? {
                return Err(HttpStreamError::Transport("malformed http response".into()));
            }
        };
        let head = String::from_utf8_lossy(&raw[..head_end]).to_string();
        let mut lines = head.lines();
        let status = lines
            .next()
            .and_then(|line| line.split_whitespace().nth(1))
            .and_then(|code| code.parse::<u16>().ok())
            .ok_or_else(|| HttpStreamError::Transport("malformed http status line".into()))?;
        let chunked = lines.any(|line| line.to_ascii_lowercase().starts_with("transfer-encoding: chunked"));

        let mut body_rest = raw[head_end + 4..].to_vec();
        if !(200..300).contains(&status) {
            // Не-SSE ответ: собираем тело целиком и отдаём ошибкой с ним.
            let mut rest = std::mem::take(&mut body_rest);
            while !read_more(&mut stream, &mut rest).await? {}
            let body = if chunked { dechunk(&rest) } else { rest };
            let value = if body.is_empty() {
                Value::Null
            } else {
                serde_json::from_slice(&body).unwrap_or(Value::Null)
            };
            return Err(HttpStreamError::Http { status, body: value });
        }
        Ok(HttpSseStream {
            stream,
            chunked,
            raw: body_rest,
            pending: Vec::new(),
            need: 0,
            phase: if chunked { ChunkPhase::Header } else { ChunkPhase::Data },
            eof: false,
        })
    }

    async fn request(&self, method: &str, path: &str, body: Option<&Value>) -> Result<Value, ConnectionError> {
        let (status, value) = self.request_status(method, path, body).await?;
        if (200..300).contains(&status) {
            return Ok(value);
        }
        match serde_json::from_value::<protocol::api::ApiError>(value.clone()) {
            Ok(api) => Err(ConnectionError::Api(api)),
            Err(_) => Err(ConnectionError::Transport(format!("http status {status}"))),
        }
    }
}

/// Обмен request/response поверх generic-потока (plain и TLS единообразно).
/// Полу-закрытие (shutdown) не используется: на macOS `SSLClose` гасит TLS-сессию
/// раньше, чем уходит буфер запроса; ответ читается до EOF (`Connection: close`).
async fn exchange<S: AsyncRead + AsyncWrite + Unpin>(
    stream: &mut S,
    request: &[u8],
    payload: &[u8],
) -> Result<Vec<u8>, ConnectionError> {
    stream
        .write_all(request)
        .await
        .map_err(|e| ConnectionError::Transport(e.to_string()))?;
    if !payload.is_empty() {
        stream
            .write_all(payload)
            .await
            .map_err(|e| ConnectionError::Transport(e.to_string()))?;
    }
    stream.flush().await.map_err(|e| ConnectionError::Transport(e.to_string()))?;
    let mut raw = Vec::new();
    stream
        .read_to_end(&mut raw)
        .await
        .map_err(|e| ConnectionError::Transport(e.to_string()))?;
    Ok(raw)
}

fn parse_response(raw: &[u8]) -> Result<(u16, Value), ConnectionError> {
    let split = raw
        .windows(4)
        .position(|w| w == b"\r\n\r\n")
        .ok_or_else(|| ConnectionError::Transport("malformed http response".into()))?;
    let head = String::from_utf8_lossy(&raw[..split]);
    let mut lines = head.lines();
    let status = lines
        .next()
        .and_then(|line| line.split_whitespace().nth(1))
        .and_then(|code| code.parse::<u16>().ok())
        .ok_or_else(|| ConnectionError::Transport("malformed http status line".into()))?;

    let chunked = lines.any(|line| line.to_ascii_lowercase().starts_with("transfer-encoding: chunked"));
    let body_bytes = &raw[split + 4..];
    let body = if chunked { dechunk(body_bytes) } else { body_bytes.to_vec() };

    let value = if body.is_empty() {
        Value::Null
    } else {
        match serde_json::from_slice::<Value>(&body) {
            Ok(value) => value,
            Err(error) => {
                // Тело не JSON. Это НЕ обрыв связи: ответ получен, и код
                // ответа известен. Раньше любой такой ответ становился
                // Transport-ошибкой, то есть «сервер недоступен», и человек
                // видел «ответ уйдёт при восстановлении связи» при живой
                // связи.
                let preview = String::from_utf8_lossy(&body[..body.len().min(120)]).trim().to_string();
                if (200..300).contains(&status) {
                    // Успешный ответ, который не разобрать, — нарушение
                    // протокола, а не успешное выполнение.
                    return Err(ConnectionError::Protocol(if preview.starts_with('<') {
                        // HTML вместо JSON — обычно URL указывает на
                        // веб-интерфейс (debugger), а не на API: в
                        // docker-compose API живёт по пути /kernel-api.
                        format!(
                            "сервер вернул HTML вместо JSON: URL указывает на веб-интерфейс, а не на API; для agent-kernel через debugger добавьте путь /kernel-api (иначе — порт 8090). Фрагмент ответа: {preview}"
                        )
                    } else {
                        format!("непонятный ответ сервера ({status}): {preview} ({error})")
                    }));
                }
                // Не-2xx: классификацию делает код ответа, а текст тела
                // уходит в message. «404 page not found» так и остаётся 404,
                // а не превращается в «нет связи».
                let message = if preview.is_empty() {
                    format!("пустой ответ сервера ({status}): {error}")
                } else {
                    preview
                };
                serde_json::json!({ "message": message })
            }
        }
    };
    Ok((status, value))
}

/// Разбор ответа с бинарным телом: только статус и тело без chunked-обёртки.
/// Код ответа не проверяется — ошибку (например, JSON-тело при 4xx) классифицирует
/// вызывающий, которому виден контекст запроса.
fn parse_bytes_response(raw: &[u8]) -> Result<(u16, Vec<u8>), ConnectionError> {
    let split = raw
        .windows(4)
        .position(|w| w == b"\r\n\r\n")
        .ok_or_else(|| ConnectionError::Transport("malformed http response".into()))?;
    let head = String::from_utf8_lossy(&raw[..split]);
    let mut lines = head.lines();
    let status = lines
        .next()
        .and_then(|line| line.split_whitespace().nth(1))
        .and_then(|code| code.parse::<u16>().ok())
        .ok_or_else(|| ConnectionError::Transport("malformed http status line".into()))?;

    let chunked = lines.any(|line| line.to_ascii_lowercase().starts_with("transfer-encoding: chunked"));
    let body_bytes = &raw[split + 4..];
    let body = if chunked { dechunk(body_bytes) } else { body_bytes.to_vec() };
    Ok((status, body))
}

fn dechunk(body: &[u8]) -> Vec<u8> {
    let mut out = Vec::new();
    let mut rest = body;
    loop {
        let Some(line_end) = rest.windows(2).position(|w| w == b"\r\n") else {
            break;
        };
        let size = usize::from_str_radix(String::from_utf8_lossy(&rest[..line_end]).trim(), 16).unwrap_or(0);
        if size == 0 || rest.len() < line_end + 2 + size {
            break;
        }
        out.extend_from_slice(&rest[line_end + 2..line_end + 2 + size]);
        rest = &rest[line_end + 2 + size..];
        if rest.starts_with(b"\r\n") {
            rest = &rest[2..];
        }
    }
    out
}

// ---------------------------------------------------------------------------
// SSE-поток (§9 Terminal Output): инкрементальное чтение text/event-stream
// ---------------------------------------------------------------------------

/// Ошибка открытия SSE-потока: HTTP-статус с телом либо транспорт.
#[derive(Debug, Clone)]
pub enum HttpStreamError {
    Http { status: u16, body: Value },
    Transport(String),
}

impl std::fmt::Display for HttpStreamError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            Self::Http { status, .. } => write!(f, "http status {status}"),
            Self::Transport(message) => write!(f, "{message}"),
        }
    }
}

impl std::error::Error for HttpStreamError {}

/// Один SSE-фрейм: имя события и data-строка (JSON).
#[derive(Debug, Clone, PartialEq)]
pub struct SseEvent {
    pub event: String,
    pub data: String,
}

enum ChunkPhase {
    Header,
    Data,
    Tail,
}

/// Инкрементальный читатель тела HTTP-ответа (chunked или identity до EOF)
/// с разбором SSE-фреймов. Тело не буферизуется целиком — поток живёт столько,
/// сколько живёт подписка.
pub struct HttpSseStream {
    stream: HttpStream,
    chunked: bool,
    raw: Vec<u8>,
    pending: Vec<u8>,
    need: usize,
    phase: ChunkPhase,
    eof: bool,
}

fn find_head_end(raw: &[u8]) -> Option<usize> {
    raw.windows(4).position(|w| w == b"\r\n\r\n")
}

/// Дочитывает порцию из потока в буфер; true — EOF.
async fn read_more<S: AsyncRead + AsyncWrite + Unpin>(stream: &mut S, buf: &mut Vec<u8>) -> Result<bool, HttpStreamError> {
    let mut chunk = [0u8; 8192];
    let read = stream
        .read(&mut chunk)
        .await
        .map_err(|e| HttpStreamError::Transport(e.to_string()))?;
    if read == 0 {
        return Ok(true);
    }
    buf.extend_from_slice(&chunk[..read]);
    Ok(false)
}

impl HttpSseStream {
    /// Следующий SSE-фрейм; None — поток завершён (EOF / терминальный chunk).
    pub async fn next_event(&mut self) -> Result<Option<SseEvent>, HttpStreamError> {
        loop {
            if let Some(event) = self.take_frame() {
                return Ok(Some(event));
            }
            if self.eof {
                return Ok(None);
            }
            self.fill().await?;
        }
    }

    /// Декодирует очередную порцию тела (dechunk) в pending.
    async fn fill(&mut self) -> Result<(), HttpStreamError> {
        if self.chunked {
            loop {
                match self.phase {
                    ChunkPhase::Header => {
                        let Some(line_end) = self.raw.windows(2).position(|w| w == b"\r\n") else {
                            break;
                        };
                        let size = usize::from_str_radix(String::from_utf8_lossy(&self.raw[..line_end]).trim(), 16).unwrap_or(0);
                        self.raw.drain(..line_end + 2);
                        if size == 0 {
                            self.eof = true;
                            return Ok(());
                        }
                        self.need = size;
                        self.phase = ChunkPhase::Data;
                    }
                    ChunkPhase::Data => {
                        if self.raw.is_empty() {
                            break;
                        }
                        let take = self.need.min(self.raw.len());
                        self.pending.extend_from_slice(&self.raw[..take]);
                        self.raw.drain(..take);
                        self.need -= take;
                        if self.need == 0 {
                            self.phase = ChunkPhase::Tail;
                        }
                    }
                    ChunkPhase::Tail => {
                        if self.raw.len() < 2 {
                            break;
                        }
                        self.raw.drain(..2); // "\r\n" после данных чанка
                        self.phase = ChunkPhase::Header;
                    }
                }
            }
            if !self.pending.is_empty() || self.eof {
                return Ok(());
            }
        }
        if read_more(&mut self.stream, &mut self.raw).await? {
            // EOF: identity — всё накопленное уже в pending; chunked без
            // терминального чанка — обрываем честно (соединение закрыто).
            if !self.chunked {
                self.pending.append(&mut self.raw);
            }
            self.eof = true;
        } else if !self.chunked {
            self.pending.append(&mut self.raw);
        }
        Ok(())
    }

    /// Достаёт готовый SSE-фрейм из pending (разделитель — пустая строка).
    fn take_frame(&mut self) -> Option<SseEvent> {
        let Some(split) = self.pending.windows(2).position(|w| w == b"\n\n") else {
            return None;
        };
        let head = self.pending.drain(..split + 2).collect::<Vec<u8>>();
        let mut event = String::new();
        let mut data = String::new();
        for line in String::from_utf8_lossy(&head).lines() {
            if let Some(rest) = line.strip_prefix("event: ") {
                event = rest.to_string();
            } else if let Some(rest) = line.strip_prefix("data: ") {
                data = rest.to_string();
            }
        }
        if event.is_empty() && data.is_empty() {
            return self.take_frame();
        }
        Some(SseEvent { event, data })
    }
}

/// Исполнитель offline-очереди поверх HTTP API сервера.
///
/// Проверку версий выполняет сервер (`expected_version` в payload): конфликт возвращается
/// как `{ ok: false, code: "version_conflict", conflict: true, server_version }`.
pub struct HttpMutationExecutor {
    http: Arc<HttpClient>,
}

impl HttpMutationExecutor {
    pub fn new(http: Arc<HttpClient>) -> Self {
        Self { http }
    }
}

impl MutationExecutor for HttpMutationExecutor {
    fn current_version(&self, _entity_type: &str, _entity_id: &str) -> BoxFuture<'_, Option<u64>> {
        Box::pin(async { None })
    }

    fn apply(&self, mutation: &QueuedMutation) -> BoxFuture<'_, Result<(), MutationError>> {
        let operation = mutation.operation.clone();
        let payload = mutation.payload.clone();
        Box::pin(async move {
            let (status, value) = self
                .http
                .request_status("POST", &format!("/v1/desktop/{operation}"), Some(&payload))
                .await
                .map_err(|e| MutationError {
                    message: e.to_string(),
                    server_version: None,
                    // Транспорт не дошёл — сервер недоступен, изменение ждёт.
                    retryable: true,
                })?;
            let ok = (200..300).contains(&status) && value.get("ok").and_then(Value::as_bool) != Some(false);
            if ok {
                return Ok(());
            }
            Err(MutationError {
                message: value
                    .get("message")
                    .and_then(Value::as_str)
                    .map(str::to_string)
                    .unwrap_or_else(|| format!("http status {status}")),
                server_version: value.get("server_version").and_then(Value::as_u64),
                // 5xx — сервер временно не может принять, повторяем; 4xx и
                // `ok: false` — отказ по существу, повтор ничего не изменит.
                retryable: (500..600).contains(&status),
            })
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::testutil;

    #[tokio::test]
    async fn client_gets_json_over_http() {
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        tokio::spawn(async move {
            let (mut socket, _) = listener.accept().await.unwrap();
            let mut buf = vec![0u8; 4096];
            let _ = socket.read(&mut buf).await.unwrap();
            let body = r#"{"ok":true,"value":7}"#;
            let response = format!(
                "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}",
                body.len()
            );
            socket.write_all(response.as_bytes()).await.unwrap();
            socket.shutdown().await.unwrap();
        });

        let client = HttpClient::new(&format!("http://127.0.0.1:{port}")).unwrap();
        let value = client.request("GET", "/ping", None).await.unwrap();
        assert_eq!(value["value"], 7);
    }

    #[tokio::test]
    async fn client_reads_raw_bytes_and_sends_binary_body() {
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        tokio::spawn(async move {
            let (mut socket, _) = listener.accept().await.unwrap();
            let mut buf = vec![0u8; 4096];
            // Тело запроса может приехать отдельным пакетом — читаем до конца
            // полезной нагрузки, а не первый кусок.
            let mut raw = Vec::new();
            loop {
                let read = socket.read(&mut buf).await.unwrap();
                if read == 0 {
                    break;
                }
                raw.extend_from_slice(&buf[..read]);
                if raw.ends_with(b"\r\n\r\nBINARY\x00\xFF") {
                    break;
                }
            }
            let request = String::from_utf8_lossy(&raw).to_string();
            // Бинарное тело запроса (загрузка файла) ушло целиком и с тем
            // content-type, что назвал вызывающий.
            assert!(request.contains("Content-Type: application/octet-stream"));
            // Ответ — chunked с бинарными (не-UTF8) байтами: собираем байтами,
            // строковые \u{..} ушли бы в сеть как UTF-8 и сломали чанк.
            let mut response = b"HTTP/1.1 200 OK\r\nContent-Type: image/png\r\nTransfer-Encoding: chunked\r\nConnection: close\r\n\r\n4\r\n".to_vec();
            response.extend_from_slice(&[0x89, b'P', b'N', b'G']);
            response.extend_from_slice(b"\r\n3\r\n");
            response.extend_from_slice(&[0xFF, 0x00, 0xF0]);
            response.extend_from_slice(b"\r\n0\r\n\r\n");
            socket.write_all(&response).await.unwrap();
            socket.shutdown().await.unwrap();
        });

        let client = HttpClient::new(&format!("http://127.0.0.1:{port}")).unwrap();
        let (status, bytes) = client
            .request_bytes("POST", "/v1/workspace/storage/projects/p/files?path=x", Some((b"BINARY\x00\xFF".as_slice(), "application/octet-stream")))
            .await
            .unwrap();
        assert_eq!(status, 200);
        assert_eq!(bytes, b"\x89PNG\xFF\x00\xF0");
    }

    #[tokio::test]
    async fn raw_bytes_response_keeps_error_status_and_body() {
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        tokio::spawn(async move {
            let (mut socket, _) = listener.accept().await.unwrap();
            let mut buf = vec![0u8; 4096];
            let _ = socket.read(&mut buf).await.unwrap();
            let body = br#"{"message":"no such file"}"#;
            let response = format!(
                "HTTP/1.1 404 Not Found\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{}",
                body.len(),
                String::from_utf8_lossy(body)
            );
            socket.write_all(response.as_bytes()).await.unwrap();
            socket.shutdown().await.unwrap();
        });

        let client = HttpClient::new(&format!("http://127.0.0.1:{port}")).unwrap();
        let (status, bytes) = client.request_bytes("GET", "/file", None).await.unwrap();
        assert_eq!(status, 404);
        assert_eq!(bytes, br#"{"message":"no such file"}"#);
    }

    #[test]
    fn response_parser_handles_chunked_bodies() {
        let raw = b"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n4\r\n{\"a\"\r\n3\r\n:1}\r\n0\r\n\r\n";
        let (status, value) = parse_response(raw).unwrap();
        assert_eq!(status, 200);
        assert_eq!(value["a"], 1);
    }

    /// «404 page not found» — обычный текст, а не JSON. Раньше клиент показывал
    /// человеку «invalid http body: trailing characters at line 1 column 5»
    /// вместо понятного «сервер не знает эту операцию». Важно и то, чем такой
    /// ответ НЕ является: он не означает обрыв связи. Ответ получен, код
    /// известен — классификацию делает код, а не формат тела.
    #[test]
    fn plain_text_404_is_classified_by_status_not_as_connection_loss() {
        let raw = b"HTTP/1.1 404 Not Found\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: 19\r\n\r\n404 page not found";
        let (status, value) = parse_response(raw).expect("ответ получен — это не ошибка транспорта");
        assert_eq!(status, 404);
        assert_eq!(value["message"], "404 page not found");

        // Дальше классифицирует код ответа: 404 — «не найдено», а не «нет связи».
        let error = crate::serverapi::status_error_for_tests(status, &value);
        assert!(
            matches!(error, crate::serverapi::ServerApiError::NotFound(_)),
            "текстовый 404 должен быть «не найдено», а не обрывом связи: {error:?}",
        );
        assert!(!error.is_offline(), "полученный ответ не означает потерю связи");
    }

    /// Успешный ответ с HTML — это неверный адрес (веб-интерфейс вместо API),
    /// и тем более не обрыв связи.
    #[test]
    fn html_in_successful_response_is_a_protocol_error_not_connection_loss() {
        let raw = b"HTTP/1.1 200 OK\r\nContent-Type: text/html\r\nContent-Length: 22\r\n\r\n<html>debugger</html>";
        let error = parse_response(raw).expect_err("HTML вместо JSON на 200 — ошибка протокола");
        assert!(
            matches!(error, ConnectionError::Protocol(_)),
            "должно быть Protocol, а не Transport: {error:?}",
        );
        let message = error.to_string();
        assert!(message.contains("kernel-api"), "человеку нужен путь до API: {message}");
        assert!(
            !matches!(error, ConnectionError::Transport(_)),
            "и тем более не «связи нет»",
        );
    }

    /// Не-JSON тело ошибки классифицируется по коду ответа и сохраняет свой текст.
    #[test]
    fn non_json_error_body_is_classified_by_status_and_keeps_its_text() {
        let raw = b"HTTP/1.1 502 Bad Gateway\r\nContent-Length: 11\r\n\r\nbad gateway";
        let (status, value) = parse_response(raw).expect("ответ получен");
        assert_eq!(status, 502);
        assert_eq!(value["message"], "bad gateway");

        let error = crate::serverapi::status_error_for_tests(status, &value);
        let message = error.to_string();
        assert!(message.contains("bad gateway"), "{message}");
        assert!(message.contains("502"), "{message}");
        assert!(!error.is_offline(), "502 — это ответ сервера, а не отсутствие связи");
    }

    #[test]
    fn base_url_parsing_accepts_http_and_https() {
        let plain = HttpBase::parse("http://example.com").unwrap();
        assert_eq!((plain.host.as_str(), plain.port, plain.tls), ("example.com", 80, false));
        let tls = HttpBase::parse("https://example.com").unwrap();
        assert_eq!((tls.host.as_str(), tls.port, tls.tls), ("example.com", 443, true));
        let custom = HttpBase::parse("https://example.com:8443/base/").unwrap();
        assert_eq!(custom.port, 8443);
        assert_eq!(custom.prefix, "/base");
    }

    #[test]
    fn base_url_parsing_rejects_bad_urls() {
        assert!(HttpBase::parse("ftp://example.com").is_err());
        assert!(HttpBase::parse("example.com").is_err());
        assert!(HttpBase::parse("https://").is_err());
        assert!(HttpBase::parse("http://example.com:notaport").is_err());
    }

    #[tokio::test]
    async fn client_gets_json_over_https_with_trusted_root() {
        let (port, server) = testutil::spawn_https_server().await;
        let client = HttpClient::new(&format!("https://localhost:{port}"))
            .unwrap()
            .with_tls_options(testutil::trusted_options());
        let value = client.request("GET", "/ping", None).await.unwrap();
        assert_eq!(value["value"], 7);
        server.await.unwrap();
    }

    #[tokio::test]
    async fn https_rejects_untrusted_certificate() {
        let (port, _server) = testutil::spawn_https_server().await;
        let client = HttpClient::new(&format!("https://localhost:{port}"))
            .unwrap()
            .with_tls_options(TlsOptions::default());
        let result = client.request("GET", "/ping", None).await;
        assert!(result.is_err(), "strict verification must reject self-signed cert");
    }

    #[tokio::test]
    async fn https_insecure_dev_flag_skips_verification() {
        let (port, server) = testutil::spawn_https_server().await;
        let options = TlsOptions { extra_root_ca: None, accept_invalid_certs: true };
        let client = HttpClient::new(&format!("https://localhost:{port}"))
            .unwrap()
            .with_tls_options(options);
        let value = client.request("GET", "/ping", None).await.unwrap();
        assert_eq!(value["ok"], true);
        server.await.unwrap();
    }

    #[tokio::test]
    async fn sse_stream_reads_chunked_frames_incrementally() {
        // §9: сервер шлёт SSE чанками chunked-кодировки, фреймы режутся
        // границами чанков — ридер обязан собрать их инкрементально.
        fn chunk(part: &[u8]) -> Vec<u8> {
            let mut out = format!("{:x}\r\n", part.len()).into_bytes();
            out.extend_from_slice(part);
            out.extend_from_slice(b"\r\n");
            out
        }
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        tokio::spawn(async move {
            let (mut socket, _) = listener.accept().await.unwrap();
            let mut buf = vec![0u8; 4096];
            let _ = socket.read(&mut buf).await.unwrap();
            socket
                .write_all(b"HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n")
                .await
                .unwrap();
            // Фрейм stdout разрезан между чанками; затем dropped и done.
            socket.write_all(&chunk(b"event: stdout\ndata: {\"ch")).await.unwrap();
            socket.write_all(&chunk(b"unk\":\"hi\",\"seq\":1}\n\n")).await.unwrap();
            socket.write_all(&chunk(b"event: dropped\ndata: {\"from_seq\":2,\"to_seq\":3}\n\n")).await.unwrap();
            socket.write_all(&chunk(b"event: done\ndata: {\"exit_code\":0,\"last_seq\":4}\n\n")).await.unwrap();
            socket.write_all(b"0\r\n\r\n").await.unwrap();
            socket.shutdown().await.unwrap();
        });

        let client = HttpClient::new(&format!("http://127.0.0.1:{port}")).unwrap();
        let mut stream = client.stream_sse("GET", "/stream").await.unwrap();
        let first = stream.next_event().await.unwrap().unwrap();
        assert_eq!(first.event, "stdout");
        assert_eq!(first.data, "{\"chunk\":\"hi\",\"seq\":1}");
        let second = stream.next_event().await.unwrap().unwrap();
        assert_eq!(second.event, "dropped");
        let third = stream.next_event().await.unwrap().unwrap();
        assert_eq!(third.event, "done");
        assert_eq!(third.data, "{\"exit_code\":0,\"last_seq\":4}");
        assert!(stream.next_event().await.unwrap().is_none(), "поток закрывается терминальным чанком");
    }

    #[tokio::test]
    async fn sse_stream_reports_http_error_with_body() {
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        tokio::spawn(async move {
            let (mut socket, _) = listener.accept().await.unwrap();
            let mut buf = vec![0u8; 4096];
            let _ = socket.read(&mut buf).await.unwrap();
            let body = r#"{"error":"no console"}"#;
            let response = format!(
                "HTTP/1.1 404 Not Found\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}",
                body.len()
            );
            socket.write_all(response.as_bytes()).await.unwrap();
            socket.shutdown().await.unwrap();
        });

        let client = HttpClient::new(&format!("http://127.0.0.1:{port}")).unwrap();
        match client.stream_sse("GET", "/stream").await {
            Err(HttpStreamError::Http { status, body }) => {
                assert_eq!(status, 404);
                assert_eq!(body["error"], "no console");
            }
            other => panic!("ожидалась HTTP-ошибка, got {:?}", other.err()),
        }
    }
}
