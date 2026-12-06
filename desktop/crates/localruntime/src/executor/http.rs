//! Иполнитель `http` (§10.4): запросы с ограничениями методов, адресов, портов,
//! редиректов, таймаута и размера тела.
//!
//! Реализация — минимальный HTTP/1.1 клиент поверх `tokio::net::TcpStream`.
//! HTTPS (TLS) не поддерживается: в workspace нет TLS-зависимостей, добавление новых
//! запрещено; запросы к https:// явно отклоняются. Тела с `Transfer-Encoding: chunked`
//! возвращаются без декодирования (с ограничением размера) — best-effort диагностика.

use std::collections::BTreeMap;
use std::time::Duration;

use thiserror::Error;
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::TcpStream;

use super::CancelToken;

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct HttpRequestSpec {
    pub method: String,
    pub url: String,
    pub headers: BTreeMap<String, String>,
    pub body: Option<String>,
    pub max_redirects: u32,
}

impl HttpRequestSpec {
    pub fn get(url: &str) -> Self {
        Self {
            method: "GET".to_string(),
            url: url.to_string(),
            headers: BTreeMap::new(),
            body: None,
            max_redirects: 3,
        }
    }
}

/// Ограничения HTTP-исполнителя; продублированы из локальной политики (§17.2).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct HttpLimits {
    pub allowed_methods: Vec<String>,
    pub allowed_hosts: Vec<String>,
    pub allowed_ports: Vec<u16>,
    pub timeout: Duration,
    pub max_body_bytes: usize,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct HttpResponseData {
    pub status: u16,
    pub headers: BTreeMap<String, String>,
    pub body: String,
    pub body_truncated: bool,
    pub redirects_followed: u32,
    pub final_url: String,
}

#[derive(Debug, Error, PartialEq, Eq)]
pub enum HttpError {
    #[error("некорректный URL: {0}")]
    InvalidUrl(String),
    #[error("схема не поддерживается (TLS недоступен): {0}")]
    UnsupportedScheme(String),
    #[error("HTTP-метод не разрешён: {0}")]
    MethodNotAllowed(String),
    #[error("хост не разрешён: {0}")]
    HostNotAllowed(String),
    #[error("порт не разрешён: {0}")]
    PortNotAllowed(u16),
    #[error("слишком много редиректов (>{0})")]
    TooManyRedirects(u32),
    #[error("таймаут запроса")]
    Timeout,
    #[error("сетевая ошибка: {0}")]
    Io(String),
    #[error("отменено")]
    Cancelled,
}

#[derive(Debug, Clone, PartialEq, Eq)]
struct Target {
    scheme: String,
    host: String,
    port: u16,
    path: String,
}

fn parse_url(url: &str) -> Result<Target, HttpError> {
    let (scheme, rest) = url
        .split_once("://")
        .ok_or_else(|| HttpError::InvalidUrl(url.to_string()))?;
    let scheme = scheme.to_ascii_lowercase();
    if scheme != "http" && scheme != "https" {
        return Err(HttpError::UnsupportedScheme(scheme));
    }
    let (authority, path) = match rest.find('/') {
        Some(idx) => (&rest[..idx], &rest[idx..]),
        None => (rest, "/"),
    };
    if authority.contains('@') {
        return Err(HttpError::InvalidUrl(url.to_string()));
    }
    let (host, port) = match authority.rsplit_once(':') {
        Some((host, port)) => {
            let port: u16 = port
                .parse()
                .map_err(|_| HttpError::InvalidUrl(url.to_string()))?;
            (host.to_string(), port)
        }
        None => {
            let default = if scheme == "https" { 443 } else { 80 };
            (authority.to_string(), default)
        }
    };
    if host.is_empty() {
        return Err(HttpError::InvalidUrl(url.to_string()));
    }
    Ok(Target {
        scheme,
        host,
        port,
        path: path.to_string(),
    })
}

fn host_allowed(host: &str, allowed: &[String]) -> bool {
    let host = host.to_ascii_lowercase();
    allowed.iter().any(|pattern| {
        let pattern = pattern.to_ascii_lowercase();
        match pattern.strip_prefix("*.") {
            Some(suffix) => host.ends_with(suffix) && host.len() > suffix.len(),
            None => pattern == "*" || pattern == host,
        }
    })
}

fn check_target(target: &Target, limits: &HttpLimits) -> Result<(), HttpError> {
    if !host_allowed(&target.host, &limits.allowed_hosts) {
        return Err(HttpError::HostNotAllowed(target.host.clone()));
    }
    if !limits.allowed_ports.contains(&target.port) {
        return Err(HttpError::PortNotAllowed(target.port));
    }
    Ok(())
}

fn method_allowed(method: &str, limits: &HttpLimits) -> Result<(), HttpError> {
    let method = method.to_ascii_uppercase();
    if limits.allowed_methods.iter().any(|m| m.eq_ignore_ascii_case(&method)) {
        Ok(())
    } else {
        Err(HttpError::MethodNotAllowed(method))
    }
}

/// Запрос с редиректами: каждый новый адрес повторно проверяется по allowlist.
pub async fn request(
    spec: &HttpRequestSpec,
    limits: &HttpLimits,
    cancel: &CancelToken,
) -> Result<HttpResponseData, HttpError> {
    method_allowed(&spec.method, limits)?;
    let mut url = spec.url.clone();
    let mut redirects = 0u32;
    loop {
        let target = parse_url(&url)?;
        if target.scheme == "https" {
            return Err(HttpError::UnsupportedScheme(url));
        }
        check_target(&target, limits)?;
        let mut response = send_once(&target, spec, limits, cancel).await?;
        let is_redirect = matches!(response.status, 301 | 302 | 303 | 307 | 308);
        let location = response
            .headers
            .get("location")
            .cloned()
            .filter(|l| !l.is_empty());
        if is_redirect && location.is_some() {
            if redirects >= spec.max_redirects {
                return Err(HttpError::TooManyRedirects(spec.max_redirects));
            }
            redirects += 1;
            url = resolve_location(&url, &location.expect("checked"));
            continue;
        }
        response.redirects_followed = redirects;
        response.final_url = url;
        return Ok(response);
    }
}

fn resolve_location(current: &str, location: &str) -> String {
    if location.contains("://") {
        return location.to_string();
    }
    let target = match parse_url(current) {
        Ok(target) => target,
        Err(_) => return location.to_string(),
    };
    if location.starts_with('/') {
        format!("{}://{}:{}{}", target.scheme, target.host, target.port, location)
    } else {
        let base = match target.path.rfind('/') {
            Some(idx) => &target.path[..idx + 1],
            None => "/",
        };
        format!("{}://{}:{}{}{}", target.scheme, target.host, target.port, base, location)
    }
}

async fn send_once(
    target: &Target,
    spec: &HttpRequestSpec,
    limits: &HttpLimits,
    cancel: &CancelToken,
) -> Result<HttpResponseData, HttpError> {
    let work = async {
        let mut stream = TcpStream::connect((target.host.as_str(), target.port))
            .await
            .map_err(|e| HttpError::Io(e.to_string()))?;
        let mut request = format!(
            "{} {} HTTP/1.1\r\nHost: {}\r\nConnection: close\r\nAccept: */*\r\n",
            spec.method.to_ascii_uppercase(),
            target.path,
            target.host
        );
        for (key, value) in &spec.headers {
            request.push_str(&format!("{key}: {value}\r\n"));
        }
        if let Some(body) = &spec.body {
            request.push_str(&format!("Content-Length: {}\r\n", body.len()));
        }
        request.push_str("\r\n");
        if let Some(body) = &spec.body {
            request.push_str(body);
        }
        stream
            .write_all(request.as_bytes())
            .await
            .map_err(|e| HttpError::Io(e.to_string()))?;
        stream.flush().await.map_err(|e| HttpError::Io(e.to_string()))?;

        let mut raw: Vec<u8> = Vec::new();
        let hard_cap = limits.max_body_bytes.saturating_add(64 * 1024);
        let mut buf = [0u8; 8192];
        let mut truncated = false;
        loop {
            let n = stream
                .read(&mut buf)
                .await
                .map_err(|e| HttpError::Io(e.to_string()))?;
            if n == 0 {
                break;
            }
            if raw.len() + n > hard_cap {
                let allowed = hard_cap.saturating_sub(raw.len());
                raw.extend_from_slice(&buf[..allowed]);
                truncated = true;
                break;
            }
            raw.extend_from_slice(&buf[..n]);
        }
        parse_response(&raw, truncated, limits.max_body_bytes)
    };

    tokio::select! {
        res = tokio::time::timeout(limits.timeout, work) => match res {
            Ok(result) => result,
            Err(_) => Err(HttpError::Timeout),
        },
        _ = cancel.cancelled() => Err(HttpError::Cancelled),
    }
}

fn parse_response(
    raw: &[u8],
    hard_truncated: bool,
    max_body_bytes: usize,
) -> Result<HttpResponseData, HttpError> {
    let split = find_headers_end(raw).ok_or_else(|| HttpError::Io("неполный ответ".into()))?;
    let head = String::from_utf8_lossy(&raw[..split.0]).to_string();
    let mut lines = head.split("\r\n");
    let status_line = lines
        .next()
        .ok_or_else(|| HttpError::Io("пустой ответ".into()))?;
    let status: u16 = status_line
        .split_whitespace()
        .nth(1)
        .and_then(|code| code.parse().ok())
        .ok_or_else(|| HttpError::Io(format!("некорректная строка статуса: {status_line}")))?;

    let mut headers = BTreeMap::new();
    for line in lines {
        if let Some((key, value)) = line.split_once(':') {
            headers.insert(key.trim().to_ascii_lowercase(), value.trim().to_string());
        }
    }

    let mut body = raw[split.1..].to_vec();
    if let Some(len) = headers.get("content-length").and_then(|v| v.parse::<usize>().ok()) {
        body.truncate(len);
    }
    let mut body_truncated = hard_truncated;
    if body.len() > max_body_bytes {
        body.truncate(max_body_bytes);
        body_truncated = true;
    }
    Ok(HttpResponseData {
        status,
        headers,
        body: String::from_utf8_lossy(&body).to_string(),
        body_truncated,
        redirects_followed: 0,
        final_url: String::new(),
    })
}

fn find_headers_end(raw: &[u8]) -> Option<(usize, usize)> {
    raw.windows(4)
        .position(|w| w == b"\r\n\r\n")
        .map(|idx| (idx, idx + 4))
}

#[cfg(test)]
mod tests {
    use super::*;
    use tokio::net::TcpListener;

    fn limits() -> HttpLimits {
        HttpLimits {
            allowed_methods: vec!["GET".into(), "POST".into()],
            allowed_hosts: vec!["127.0.0.1".into(), "localhost".into()],
            allowed_ports: vec![80, 8080],
            timeout: Duration::from_secs(5),
            max_body_bytes: 1024,
        }
    }

    async fn spawn_server(responses: Vec<String>) -> (u16, tokio::task::JoinHandle<()>) {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        let handle = tokio::spawn(async move {
            for response in responses {
                let (mut socket, _) = listener.accept().await.unwrap();
                let mut buf = [0u8; 4096];
                let _ = socket.read(&mut buf).await;
                let _ = socket.write_all(response.as_bytes()).await;
                let _ = socket.shutdown().await;
            }
        });
        (port, handle)
    }

    fn ok_response(body: &str) -> String {
        format!(
            "HTTP/1.1 200 OK\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{}",
            body.len(),
            body
        )
    }

    #[tokio::test]
    async fn performs_get_request() {
        let (port, handle) = spawn_server(vec![ok_response("pong")]).await;
        let mut lim = limits();
        lim.allowed_ports = vec![port];
        let resp = request(&HttpRequestSpec::get(&format!("http://127.0.0.1:{port}/ping")), &lim, &CancelToken::new())
            .await
            .unwrap();
        assert_eq!(resp.status, 200);
        assert_eq!(resp.body, "pong");
        handle.await.unwrap();
    }

    #[tokio::test]
    async fn denies_method_host_port() {
        let lim = limits();
        let mut post = HttpRequestSpec::get("http://127.0.0.1:8080/x");
        post.method = "DELETE".into();
        assert!(matches!(
            request(&post, &lim, &CancelToken::new()).await,
            Err(HttpError::MethodNotAllowed(_))
        ));
        assert!(matches!(
            request(&HttpRequestSpec::get("http://evil.example.com/"), &lim, &CancelToken::new()).await,
            Err(HttpError::HostNotAllowed(_))
        ));
        assert!(matches!(
            request(&HttpRequestSpec::get("http://127.0.0.1:22/"), &lim, &CancelToken::new()).await,
            Err(HttpError::PortNotAllowed(22))
        ));
    }

    #[tokio::test]
    async fn follows_redirects_within_limit() {
        let (port, handle) = spawn_server(vec![
            "HTTP/1.1 302 Found\r\nLocation: /next\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
                .to_string(),
            ok_response("done"),
        ])
        .await;
        let mut lim = limits();
        lim.allowed_ports = vec![port];
        let resp = request(
            &HttpRequestSpec::get(&format!("http://127.0.0.1:{port}/start")),
            &lim,
            &CancelToken::new(),
        )
        .await
        .unwrap();
        assert_eq!(resp.body, "done");
        assert_eq!(resp.redirects_followed, 1);
        handle.await.unwrap();
    }

    #[tokio::test]
    async fn rejects_redirects_over_limit() {
        let (port, handle) = spawn_server(vec![
            "HTTP/1.1 302 Found\r\nLocation: /again\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
                .to_string(),
        ])
        .await;
        let mut lim = limits();
        lim.allowed_ports = vec![port];
        let mut spec = HttpRequestSpec::get(&format!("http://127.0.0.1:{port}/start"));
        spec.max_redirects = 0;
        assert!(matches!(
            request(&spec, &lim, &CancelToken::new()).await,
            Err(HttpError::TooManyRedirects(0))
        ));
        handle.await.unwrap();
    }

    #[tokio::test]
    async fn truncates_oversized_body() {
        let (port, handle) = spawn_server(vec![ok_response(&"x".repeat(4096))]).await;
        let mut lim = limits();
        lim.allowed_ports = vec![port];
        let resp = request(
            &HttpRequestSpec::get(&format!("http://127.0.0.1:{port}/big")),
            &lim,
            &CancelToken::new(),
        )
        .await
        .unwrap();
        assert!(resp.body_truncated);
        assert_eq!(resp.body.len(), 1024);
        handle.await.unwrap();
    }

    #[tokio::test]
    async fn rejects_https_without_tls() {
        assert!(matches!(
            request(&HttpRequestSpec::get("https://example.com/"), &limits(), &CancelToken::new()).await,
            Err(HttpError::UnsupportedScheme(_))
        ));
    }
}
