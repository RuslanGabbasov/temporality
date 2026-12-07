//! Транспорт потокового протокола (§16.1 ТЗ): абстракция [`Transport`] над WebSocket,
//! боевая реализация на `tokio-tungstenite` (`ws://` — plain, `wss://` — TLS через
//! [`crate::tls`]) и in-memory duplex для тестов.

use std::pin::Pin;

use futures_util::{SinkExt, StreamExt};
use protocol::{ClientMessage, ServerMessage};
use tokio::net::TcpStream;
use tokio::sync::mpsc;
use tokio_tungstenite::tungstenite::Message;
use tokio_tungstenite::{connect_async_tls_with_config, Connector, MaybeTlsStream, WebSocketStream};

use crate::connection::ConnectionError;
use crate::tls::TlsOptions;

/// Future в trait-методах транспорта (объектно-безопасный API).
pub type BoxFuture<'a, T> = Pin<Box<dyn std::future::Future<Output = T> + Send + 'a>>;

/// Дуплексный канал сообщений потокового протокола.
pub trait Transport: Send + 'static {
    fn send_msg(&mut self, msg: ClientMessage) -> BoxFuture<'_, Result<(), ConnectionError>>;
    fn recv_msg(&mut self) -> BoxFuture<'_, Result<Option<ServerMessage>, ConnectionError>>;
    fn close_msg(&mut self) -> BoxFuture<'_, Result<(), ConnectionError>>;
}

/// Фабрика исходящих соединений (WS-URL события).
pub trait TransportFactory: Send + Sync + 'static {
    fn connect(&self, url: &str) -> BoxFuture<'static, Result<Box<dyn Transport>, ConnectionError>>;
}

// ---------------------------------------------------------------------------
// Боевой транспорт: WebSocket (tokio-tungstenite)
// ---------------------------------------------------------------------------

pub struct WsTransport {
    ws: WebSocketStream<MaybeTlsStream<TcpStream>>,
}

impl Transport for WsTransport {
    fn send_msg(&mut self, msg: ClientMessage) -> BoxFuture<'_, Result<(), ConnectionError>> {
        Box::pin(async move {
            let text = serde_json::to_string(&msg).map_err(|e| ConnectionError::Transport(e.to_string()))?;
            self.ws
                .send(Message::Text(text.into()))
                .await
                .map_err(|e| ConnectionError::Transport(e.to_string()))
        })
    }

    fn recv_msg(&mut self) -> BoxFuture<'_, Result<Option<ServerMessage>, ConnectionError>> {
        Box::pin(async move {
            loop {
                match self.ws.next().await {
                    None => return Ok(None),
                    Some(Err(e)) => return Err(ConnectionError::Transport(e.to_string())),
                    Some(Ok(Message::Text(text))) => {
                        let msg = serde_json::from_str(&text)
                            .map_err(|e| ConnectionError::Transport(format!("invalid server message: {e}")))?;
                        return Ok(Some(msg));
                    }
                    Some(Ok(Message::Close(_))) => return Ok(None),
                    Some(Ok(_)) => continue,
                }
            }
        })
    }

    fn close_msg(&mut self) -> BoxFuture<'_, Result<(), ConnectionError>> {
        Box::pin(async move {
            self.ws.close(None).await.map_err(|e| ConnectionError::Transport(e.to_string()))
        })
    }
}

#[derive(Debug, Default, Clone, Copy)]
pub struct WsTransportFactory;

impl WsTransportFactory {
    /// Подключение с явной TLS-конфигурацией (тесты, dev-режим).
    /// `ws://` — plain, `wss://` — TLS-хендшейк с проверкой сертификата по `tls`.
    pub fn connect_with(
        url: &str,
        tls: TlsOptions,
    ) -> BoxFuture<'static, Result<Box<dyn Transport>, ConnectionError>> {
        let url = url.to_string();
        Box::pin(async move {
            let connector = if url.starts_with("wss://") {
                Some(Connector::NativeTls(tls.connector()?))
            } else {
                None
            };
            let (ws, _response) = connect_async_tls_with_config(&url, None, false, connector)
                .await
                .map_err(|e| ConnectionError::Transport(e.to_string()))?;
            Ok(Box::new(WsTransport { ws }) as Box<dyn Transport>)
        })
    }
}

impl TransportFactory for WsTransportFactory {
    fn connect(&self, url: &str) -> BoxFuture<'static, Result<Box<dyn Transport>, ConnectionError>> {
        WsTransportFactory::connect_with(url, TlsOptions::from_env())
    }
}

// ---------------------------------------------------------------------------
// In-memory duplex: клиентская сторона + «серверный» peer для тестов
// ---------------------------------------------------------------------------

pub struct InMemoryTransport {
    to_server: mpsc::UnboundedSender<ClientMessage>,
    from_server: mpsc::UnboundedReceiver<ServerMessage>,
}

/// Серверная сторона in-memory-канала: принимает сообщения клиента, отправляет серверные.
pub struct InMemoryPeer {
    pub from_client: mpsc::UnboundedReceiver<ClientMessage>,
    pub to_client: mpsc::UnboundedSender<ServerMessage>,
}

impl InMemoryPeer {
    /// Отвечает на следующее сообщение клиента (например, `hello` → `hello_ack`).
    pub async fn reply(&mut self, msg: ServerMessage) {
        self.to_client.send(msg).expect("client transport closed");
    }

    pub async fn next_client_message(&mut self) -> Option<ClientMessage> {
        self.from_client.recv().await
    }
}

pub fn in_memory_pair() -> (InMemoryTransport, InMemoryPeer) {
    let (to_server, from_client) = mpsc::unbounded_channel();
    let (to_client, from_server) = mpsc::unbounded_channel();
    (
        InMemoryTransport { to_server, from_server },
        InMemoryPeer { from_client, to_client },
    )
}

impl Transport for InMemoryTransport {
    fn send_msg(&mut self, msg: ClientMessage) -> BoxFuture<'_, Result<(), ConnectionError>> {
        Box::pin(async move {
            self.to_server
                .send(msg)
                .map_err(|_| ConnectionError::NotConnected)
        })
    }

    fn recv_msg(&mut self) -> BoxFuture<'_, Result<Option<ServerMessage>, ConnectionError>> {
        Box::pin(async move { Ok(self.from_server.recv().await) })
    }

    fn close_msg(&mut self) -> BoxFuture<'_, Result<(), ConnectionError>> {
        Box::pin(async move {
            self.from_server.close();
            Ok(())
        })
    }
}

/// Фабрика с заранее подключёнными транспортами (тесты Connection Manager'а).
pub struct InMemoryTransportFactory {
    queue: std::sync::Mutex<std::collections::VecDeque<InMemoryTransport>>,
    pub peers: std::sync::Mutex<std::collections::VecDeque<InMemoryPeer>>,
}

impl InMemoryTransportFactory {
    pub fn with_pairs(count: usize) -> Self {
        let mut queue = std::collections::VecDeque::new();
        let mut peers = std::collections::VecDeque::new();
        for _ in 0..count {
            let (transport, peer) = in_memory_pair();
            queue.push_back(transport);
            peers.push_back(peer);
        }
        Self {
            queue: std::sync::Mutex::new(queue),
            peers: std::sync::Mutex::new(peers),
        }
    }
}

impl TransportFactory for InMemoryTransportFactory {
    fn connect(&self, _url: &str) -> BoxFuture<'static, Result<Box<dyn Transport>, ConnectionError>> {
        let transport = self.queue.lock().expect("factory lock").pop_front();
        Box::pin(async move {
            transport
                .map(|t| Box::new(t) as Box<dyn Transport>)
                .ok_or_else(|| ConnectionError::Transport("no in-memory transports left".into()))
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::testutil;

    #[tokio::test]
    async fn wss_transport_connects_with_trusted_root() {
        let (port, server) = testutil::spawn_wss_server().await;
        let mut transport = WsTransportFactory::connect_with(
            &format!("wss://localhost:{port}"),
            testutil::trusted_options(),
        )
        .await
        .expect("wss connect");
        transport.send_msg(ClientMessage::Ping).await.expect("send");
        let msg = transport.recv_msg().await.expect("recv");
        assert!(matches!(msg, Some(ServerMessage::Pong)));
        transport.close_msg().await.expect("close");
        server.await.unwrap();
    }

    #[tokio::test]
    async fn wss_transport_rejects_untrusted_certificate() {
        let (port, _server) = testutil::spawn_wss_server().await;
        let result =
            WsTransportFactory::connect_with(&format!("wss://localhost:{port}"), TlsOptions::default()).await;
        assert!(result.is_err(), "strict verification must reject self-signed cert");
    }
}
