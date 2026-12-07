//! Тестовая инфраструктура TLS: самоподписанный сертификат `testdata/` (CN=localhost,
//! SAN localhost/127.0.0.1, CA:TRUE — используется и как identity сервера, и как доверенный
//! корень клиента) и минимальные TLS-серверы (HTTPS и WSS) для интеграционных тестов.
//!
//! Срок действия сертификата ≤398 дней — ограничение macOS SecTrust («validity period
//! exceeds the maximum allowed»); при истечении перегенерировать те же файлы:
//! `openssl req -x509 -newkey rsa:2048 -sha256 -days 390 -nodes -keyout localhost-key.pem
//! -out localhost-cert.pem -subj "/CN=localhost/O=Temporality Test" -addext
//! "subjectAltName=DNS:localhost,IP:127.0.0.1" -addext "basicConstraints=critical,CA:TRUE"
//! -addext "keyUsage=critical,digitalSignature,keyEncipherment,keyCertSign" -addext
//! "extendedKeyUsage=serverAuth"`.

use futures_util::{SinkExt, StreamExt};
use native_tls::Identity;
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWriteExt};
use tokio::task::JoinHandle;
use tokio_native_tls::TlsAcceptor as TokioTlsAcceptor;
use tokio_tungstenite::tungstenite::Message;

use crate::tls::TlsOptions;

pub const CERT_PEM: &str = include_str!("../testdata/localhost-cert.pem");
pub const KEY_PEM: &str = include_str!("../testdata/localhost-key.pem");

pub fn identity() -> Identity {
    Identity::from_pkcs8(CERT_PEM.as_bytes(), KEY_PEM.as_bytes()).expect("test identity")
}

/// Клиентская конфигурация, доверяющая самоподписанному сертификату `testdata/`.
pub fn trusted_options() -> TlsOptions {
    TlsOptions { extra_root_ca: Some(CERT_PEM.as_bytes().to_vec()), accept_invalid_certs: false }
}

fn acceptor() -> TokioTlsAcceptor {
    let acceptor = native_tls::TlsAcceptor::builder(identity()).build().expect("test acceptor");
    TokioTlsAcceptor::from(acceptor)
}

fn request_complete(buf: &[u8]) -> bool {
    let Some(split) = buf.windows(4).position(|w| w == b"\r\n\r\n") else {
        return false;
    };
    let head = String::from_utf8_lossy(&buf[..split]);
    let content_length = head
        .lines()
        .filter_map(|line| {
            let (name, value) = line.split_once(':')?;
            name.eq_ignore_ascii_case("content-length")
                .then(|| value.trim().parse::<usize>().ok())
                .flatten()
        })
        .next()
        .unwrap_or(0);
    buf.len() >= split + 4 + content_length
}

pub async fn read_request<S: AsyncRead + Unpin>(stream: &mut S) -> Vec<u8> {
    let mut buf = Vec::new();
    let mut tmp = [0u8; 1024];
    loop {
        let n = stream.read(&mut tmp).await.expect("read request");
        if n == 0 {
            break;
        }
        buf.extend_from_slice(&tmp[..n]);
        if request_complete(&buf) {
            break;
        }
    }
    buf
}

/// Минимальный HTTPS-сервер: TLS handshake → фиксированный JSON-ответ → закрытие.
pub async fn spawn_https_server() -> (u16, JoinHandle<()>) {
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.expect("bind");
    let port = listener.local_addr().expect("addr").port();
    let handle = tokio::spawn(async move {
        let (socket, _) = listener.accept().await.expect("accept");
        // Отказ клиента от сертификата рвёт handshake — сервер молча выходит.
        let Ok(mut stream) = acceptor().accept(socket).await else {
            return;
        };
        let _ = read_request(&mut stream).await;
        let body = r#"{"ok":true,"value":7}"#;
        let response = format!(
            "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}",
            body.len()
        );
        stream.write_all(response.as_bytes()).await.expect("write response");
        stream.flush().await.expect("flush response");
        let _ = stream.shutdown().await;
    });
    (port, handle)
}

/// Минимальный WSS-сервер: TLS handshake → WS-handshake → pong на первое сообщение.
pub async fn spawn_wss_server() -> (u16, JoinHandle<()>) {
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.expect("bind");
    let port = listener.local_addr().expect("addr").port();
    let handle = tokio::spawn(async move {
        let (socket, _) = listener.accept().await.expect("accept");
        let Ok(tls) = acceptor().accept(socket).await else {
            return;
        };
        let Ok(mut ws) = tokio_tungstenite::accept_async(tls).await else {
            return;
        };
        if let Some(Ok(Message::Text(_))) = ws.next().await {
            let pong = serde_json::to_string(&protocol::ServerMessage::Pong).expect("serialize");
            ws.send(Message::Text(pong.into())).await.expect("send pong");
        }
        let _ = ws.close(None).await;
    });
    (port, handle)
}
