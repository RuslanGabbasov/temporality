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
        serde_json::from_slice(&body).map_err(|e| {
            // HTML вместо JSON — обычно URL указывает на веб-интерфейс (debugger),
            // а не на API: в docker-compose API живёт по пути /kernel-api.
            let preview = String::from_utf8_lossy(&body[..body.len().min(120)]).trim().to_string();
            if preview.starts_with('<') {
                ConnectionError::Transport(format!(
                    "сервер вернул HTML вместо JSON: URL указывает на веб-интерфейс, а не на API; для agent-kernel через debugger добавьте путь /kernel-api (иначе — порт 8090). Фрагмент ответа: {preview}"
                ))
            } else {
                ConnectionError::Transport(format!("invalid http body: {e}"))
            }
        })?
    };
    Ok((status, value))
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

    #[test]
    fn response_parser_handles_chunked_bodies() {
        let raw = b"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n4\r\n{\"a\"\r\n3\r\n:1}\r\n0\r\n\r\n";
        let (status, value) = parse_response(raw).unwrap();
        assert_eq!(status, 200);
        assert_eq!(value["a"], 1);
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
}
