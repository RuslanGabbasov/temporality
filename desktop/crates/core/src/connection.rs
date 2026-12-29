//! Connection Manager (§11.2, §16 ТЗ): исходящее WebSocket-соединение + HTTP API.
//!
//! Рукопожатие `hello` → `hello_ack`, подписки topics, подтверждения `ack` курсором,
//! `resume` с курсора, ping/pong, переподключение с экспоненциальным backoff и jitter,
//! контроль версии протокола.

use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex, PoisonError, RwLock};
use std::time::Duration;

use chrono::Utc;
use protocol::{
    AckRequest, ClientMessage, EventBatch, HelloAck, HelloRequest, ResumeRequest,
    ServerMessage, Subscription, UserStateSnapshot, PROTOCOL_VERSION,
};
use thiserror::Error;
use tokio::sync::{broadcast, mpsc};
use tokio::task::JoinHandle;

use crate::diagnostics::DiagnosticsCollector;
use crate::events::{Cursor, EventRouter};
use crate::http::HttpClient;
use crate::state::StateSync;
use crate::transport::{Transport, TransportFactory};

#[derive(Debug, Error, Clone, PartialEq, Eq)]
pub enum ConnectionError {
    #[error("not connected")]
    NotConnected,
    #[error("protocol version mismatch: server={server}, client={client}")]
    VersionMismatch { server: String, client: String },
    #[error("authentication failed: {0}")]
    Auth(String),
    #[error("transport: {0}")]
    Transport(String),
    /// Ответ получен, но разобрать его не удалось: нарушение протокола, а не
    /// отсутствие связи. Раньше такие ответы шли в Transport и означали
    /// «сервер недоступен», хотя связь была.
    #[error("protocol: {0}")]
    Protocol(String),
    #[error("api: {code}: {message}", code = .0.code, message = .0.message)]
    Api(protocol::api::ApiError),
}

/// Экспоненциальный backoff с jitter для переподключений.
#[derive(Debug, Clone, Copy, PartialEq)]
pub struct BackoffConfig {
    pub base: Duration,
    pub max: Duration,
    pub factor: f64,
    /// Доля джиттера 0.0..=1.0: итоговая задержка `delay * (1 ± jitter)`.
    pub jitter: f64,
}

impl Default for BackoffConfig {
    fn default() -> Self {
        Self {
            base: Duration::from_millis(500),
            max: Duration::from_secs(30),
            factor: 2.0,
            jitter: 0.2,
        }
    }
}

impl BackoffConfig {
    /// Задержка перед попыткой `attempt` (0-based); `jitter_sample` — 0.0..=1.0.
    pub fn delay(&self, attempt: u32, jitter_sample: f64) -> Duration {
        let raw = self.base.as_secs_f64() * self.factor.powi(attempt as i32);
        let capped = raw.min(self.max.as_secs_f64());
        let spread = self.jitter.clamp(0.0, 1.0);
        let factor = 1.0 + spread * (jitter_sample.clamp(0.0, 1.0) * 2.0 - 1.0);
        Duration::from_secs_f64((capped * factor).max(0.0))
    }

    pub fn delay_random(&self, attempt: u32) -> Duration {
        self.delay(attempt, random_unit())
    }
}

fn random_unit() -> f64 {
    use std::sync::atomic::AtomicU64;
    use std::time::{SystemTime, UNIX_EPOCH};

    static STATE: AtomicU64 = AtomicU64::new(0);
    let mut x = STATE.load(Ordering::Relaxed);
    if x == 0 {
        x = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .map(|d| d.as_nanos() as u64)
            .unwrap_or(0x2545F4914F6CDD1D)
            | 1;
    }
    x ^= x << 13;
    x ^= x >> 7;
    x ^= x << 17;
    STATE.store(x, Ordering::Relaxed);
    (x % 10_000) as f64 / 10_000.0
}

/// Состояние соединения (отражается в Diagnostics).
#[derive(Debug, Clone, Copy, PartialEq, Eq, serde::Serialize, serde::Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ConnectionStatus {
    Disconnected,
    Connecting,
    Connected,
    Reconnecting,
    Failed,
}

impl ConnectionStatus {
    pub fn as_str(&self) -> &'static str {
        match self {
            Self::Disconnected => "disconnected",
            Self::Connecting => "connecting",
            Self::Connected => "connected",
            Self::Reconnecting => "reconnecting",
            Self::Failed => "failed",
        }
    }
}

/// Конфигурация соединения с Temporality Server.
#[derive(Debug, Clone)]
pub struct ConnectionConfig {
    pub base_url: String,
    /// Стабильный идентификатор клиента (installation id).
    pub client_id: String,
    pub client_version: String,
    pub topics: Vec<String>,
    pub ping_interval: Duration,
    pub handshake_timeout: Duration,
    pub backoff: BackoffConfig,
    pub access_token: Option<String>,
}

pub const DEFAULT_TOPICS: [&str; 6] = ["personal", "calendar", "workspaces", "agents", "hitl", "execution"];

impl ConnectionConfig {
    pub fn new(base_url: impl Into<String>, client_id: impl Into<String>) -> Self {
        Self {
            base_url: base_url.into(),
            client_id: client_id.into(),
            client_version: env!("CARGO_PKG_VERSION").to_string(),
            topics: DEFAULT_TOPICS.iter().map(|t| t.to_string()).collect(),
            ping_interval: Duration::from_secs(30),
            handshake_timeout: Duration::from_secs(10),
            backoff: BackoffConfig::default(),
            access_token: None,
        }
    }

    pub fn ws_events_url(&self) -> String {
        ws_events_url(&self.base_url)
    }
}

fn ws_events_url(base_url: &str) -> String {
    let (scheme, rest) = match base_url.strip_prefix("https://") {
        Some(rest) => ("wss", rest),
        None => ("ws", base_url.strip_prefix("http://").unwrap_or(base_url)),
    };
    format!("{scheme}://{}/v1/desktop/events", rest.trim_end_matches('/'))
}

/// События Core для UI и верхних слоёв (пробрасываются в Tauri).
#[derive(Debug, Clone)]
pub enum CoreEvent {
    Status(ConnectionStatus),
    Message(ServerMessage),
    Snapshot(UserStateSnapshot),
    Gap {
        from_cursor: Option<Cursor>,
        to_cursor: Cursor,
    },
    Error(ConnectionError),
}

/// Рукопожатие `hello` → `hello_ack` с контролем версии протокола.
pub async fn perform_handshake(
    transport: &mut dyn Transport,
    config: &ConnectionConfig,
    last_event_cursor: Option<Cursor>,
) -> Result<HelloAck, ConnectionError> {
    transport
        .send_msg(ClientMessage::Hello(HelloRequest {
            protocol_version: PROTOCOL_VERSION.to_string(),
            client_id: config.client_id.clone(),
            client_version: config.client_version.clone(),
            last_event_cursor,
        }))
        .await?;

    let reply = tokio::time::timeout(config.handshake_timeout, transport.recv_msg())
        .await
        .map_err(|_| ConnectionError::Transport("handshake timed out".into()))??
        .ok_or_else(|| ConnectionError::Transport("connection closed during handshake".into()))?;

    match reply {
        ServerMessage::HelloAck(ack) if ack.protocol_version == PROTOCOL_VERSION => Ok(ack),
        ServerMessage::HelloAck(ack) => Err(ConnectionError::VersionMismatch {
            server: ack.protocol_version,
            client: PROTOCOL_VERSION.to_string(),
        }),
        ServerMessage::Error(error) if error.code == "version_mismatch" => Err(ConnectionError::VersionMismatch {
            server: error.message,
            client: PROTOCOL_VERSION.to_string(),
        }),
        ServerMessage::Error(error) => Err(if error.retryable == Some(true) {
            ConnectionError::Transport(error.message)
        } else {
            ConnectionError::Auth(error.message)
        }),
        other => Err(ConnectionError::Transport(format!("unexpected handshake reply: {other:?}"))),
    }
}

/// Connection Manager: держит WS-сессию, обрабатывает события, ack/resume,
/// переподключается с backoff и обновляет диагностику.
pub struct ConnectionManager {
    factory: Arc<dyn TransportFactory>,
    router: Arc<EventRouter>,
    sync: Arc<StateSync>,
    diagnostics: Arc<DiagnosticsCollector>,
    config: RwLock<ConnectionConfig>,
    http: RwLock<Option<Arc<HttpClient>>>,
    status: Mutex<ConnectionStatus>,
    outbound: Mutex<Option<mpsc::UnboundedSender<ClientMessage>>>,
    session: Mutex<Option<JoinHandle<()>>>,
    stopped: AtomicBool,
    events_tx: broadcast::Sender<CoreEvent>,
}

impl ConnectionManager {
    pub fn new(
        factory: Arc<dyn TransportFactory>,
        router: Arc<EventRouter>,
        sync: Arc<StateSync>,
        diagnostics: Arc<DiagnosticsCollector>,
    ) -> Self {
        let (events_tx, _) = broadcast::channel(256);
        Self {
            factory,
            router,
            sync,
            diagnostics,
            config: RwLock::new(ConnectionConfig::new("http://127.0.0.1:8787", "desktop")),
            http: RwLock::new(None),
            status: Mutex::new(ConnectionStatus::Disconnected),
            outbound: Mutex::new(None),
            session: Mutex::new(None),
            stopped: AtomicBool::new(true),
            events_tx,
        }
    }

    pub fn subscribe(&self) -> broadcast::Receiver<CoreEvent> {
        self.events_tx.subscribe()
    }

    pub fn status(&self) -> ConnectionStatus {
        *self.status.lock().unwrap_or_else(PoisonError::into_inner)
    }

    pub fn router(&self) -> &Arc<EventRouter> {
        &self.router
    }

    pub fn state_sync(&self) -> &Arc<StateSync> {
        &self.sync
    }

    pub fn diagnostics(&self) -> &Arc<DiagnosticsCollector> {
        &self.diagnostics
    }

    /// Устанавливает соединение: рукопожатие выполняется до возврата, поэтому
    /// несовпадение версии протокола сразу возвращается как [`ConnectionError::VersionMismatch`].
    pub async fn connect(self: &Arc<Self>, config: ConnectionConfig) -> Result<(), ConnectionError> {
        self.stopped.store(false, Ordering::SeqCst);
        let http = HttpClient::new(&config.base_url)?.with_token(config.access_token.clone());
        *self.http.write().unwrap_or_else(PoisonError::into_inner) = Some(Arc::new(http));
        *self.config.write().unwrap_or_else(PoisonError::into_inner) = config.clone();

        self.set_status(ConnectionStatus::Connecting);
        match self.establish(&config).await {
            Ok(transport) => {
                self.diagnostics.reset_reconnect_attempts();
                self.set_status(ConnectionStatus::Connected);
                self.spawn_session(transport);
                Ok(())
            }
            Err(error) => {
                self.set_status(ConnectionStatus::Failed);
                self.emit(CoreEvent::Error(error.clone()));
                Err(error)
            }
        }
    }

    pub async fn disconnect(&self) {
        self.stopped.store(true, Ordering::SeqCst);
        if let Some(handle) = self.session.lock().unwrap_or_else(PoisonError::into_inner).take() {
            handle.abort();
        }
        *self.outbound.lock().unwrap_or_else(PoisonError::into_inner) = None;
        self.set_status(ConnectionStatus::Disconnected);
    }

    /// Отправка сообщения потокового протокола (ack, resume, ping) в активную сессию.
    pub fn send(&self, msg: ClientMessage) -> Result<(), ConnectionError> {
        let guard = self.outbound.lock().unwrap_or_else(PoisonError::into_inner);
        let tx = guard.as_ref().ok_or(ConnectionError::NotConnected)?;
        tx.send(msg).map_err(|_| ConnectionError::NotConnected)
    }

    /// Снимок состояния через HTTP API (начальная загрузка / восстановление после gap).
    pub async fn fetch_snapshot(&self) -> Result<UserStateSnapshot, ConnectionError> {
        let http = self
            .http
            .read()
            .unwrap_or_else(PoisonError::into_inner)
            .clone()
            .ok_or(ConnectionError::NotConnected)?;
        http.get_state().await
    }

    /// Запрос snapshot и полная замена локального состояния.
    pub async fn resync(self: &Arc<Self>) -> Result<UserStateSnapshot, ConnectionError> {
        let snapshot = self.fetch_snapshot().await?;
        if let Some(cursor) = &snapshot.event_cursor {
            self.router.set_cursor(cursor.clone());
        }
        self.sync.replace_snapshot(snapshot.clone());
        self.emit(CoreEvent::Snapshot(snapshot.clone()));
        Ok(snapshot)
    }

    async fn establish(&self, config: &ConnectionConfig) -> Result<Box<dyn Transport>, ConnectionError> {
        // Таймаут на установку WS: без него зависший upgrade держал бы статус
        // «connecting» вечно (никакой ретрай не стартует).
        let mut transport = tokio::time::timeout(
            Duration::from_secs(15),
            self.factory.connect(&config.ws_events_url()),
        )
        .await
        .map_err(|_| ConnectionError::Transport("websocket connect timed out".into()))??;
        let cursor = self.router.cursor();
        let ack = match perform_handshake(&mut *transport, config, cursor.clone()).await {
            Ok(ack) => ack,
            Err(error) => {
                let _ = transport.close_msg().await;
                return Err(error);
            }
        };
        transport
            .send_msg(ClientMessage::Subscribe(Subscription {
                topics: config.topics.clone(),
            }))
            .await?;
        if let Some(from_cursor) = cursor.filter(|_| ack.resume_supported) {
            transport.send_msg(ClientMessage::Resume(ResumeRequest { from_cursor })).await?;
        }
        Ok(transport)
    }

    fn spawn_session(self: &Arc<Self>, transport: Box<dyn Transport>) {
        let (tx, rx) = mpsc::unbounded_channel();
        *self.outbound.lock().unwrap_or_else(PoisonError::into_inner) = Some(tx);
        let mgr = Arc::clone(self);
        let handle = tokio::spawn(async move { Self::run_session(mgr, transport, rx).await });
        *self.session.lock().unwrap_or_else(PoisonError::into_inner) = Some(handle);
    }

    async fn run_session(
        mgr: Arc<Self>,
        mut transport: Box<dyn Transport>,
        mut outbound: mpsc::UnboundedReceiver<ClientMessage>,
    ) {
        let ping_interval = mgr
            .config
            .read()
            .unwrap_or_else(PoisonError::into_inner)
            .ping_interval;
        let mut ping = tokio::time::interval_at(tokio::time::Instant::now() + ping_interval, ping_interval);
        ping.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Delay);
        let mut reconnect = true;

        loop {
            tokio::select! {
                msg = outbound.recv() => match msg {
                    Some(msg) => {
                        if let Err(error) = transport.send_msg(msg).await {
                            mgr.emit(CoreEvent::Error(error));
                            break;
                        }
                    }
                    None => {
                        reconnect = false;
                        break;
                    }
                },
                _ = ping.tick() => {
                    if let Err(error) = transport.send_msg(ClientMessage::Ping).await {
                        mgr.emit(CoreEvent::Error(error));
                        break;
                    }
                }
                incoming = transport.recv_msg() => match incoming {
                    Ok(Some(message)) => mgr.handle_message(&mut transport, message).await,
                    Ok(None) => break,
                    Err(error) => {
                        mgr.emit(CoreEvent::Error(error));
                        break;
                    }
                },
            }
        }

        let _ = transport.close_msg().await;
        *mgr.outbound.lock().unwrap_or_else(PoisonError::into_inner) = None;
        *mgr.session.lock().unwrap_or_else(PoisonError::into_inner) = None;

        if reconnect && !mgr.stopped.load(Ordering::SeqCst) {
            mgr.set_status(ConnectionStatus::Reconnecting);
            let mgr = Arc::clone(&mgr);
            tokio::spawn(async move { mgr.reconnect_loop().await });
        }
    }

    async fn reconnect_loop(self: &Arc<Self>) {
        let mut attempt = 0u32;
        loop {
            if self.stopped.load(Ordering::SeqCst) || self.status() == ConnectionStatus::Connected {
                return;
            }
            let backoff = self
                .config
                .read()
                .unwrap_or_else(PoisonError::into_inner)
                .backoff;
            tokio::time::sleep(backoff.delay_random(attempt)).await;
            if self.stopped.load(Ordering::SeqCst) {
                return;
            }

            self.diagnostics.record_reconnect_attempt();
            let config = self.config.read().unwrap_or_else(PoisonError::into_inner).clone();
            match self.establish(&config).await {
                Ok(transport) => {
                    self.diagnostics.reset_reconnect_attempts();
                    self.set_status(ConnectionStatus::Connected);
                    self.spawn_session(transport);
                    return;
                }
                Err(ConnectionError::VersionMismatch { server, client }) => {
                    self.set_status(ConnectionStatus::Failed);
                    self.emit(CoreEvent::Error(ConnectionError::VersionMismatch { server, client }));
                    return;
                }
                Err(error) => {
                    self.emit(CoreEvent::Error(error));
                    attempt = attempt.saturating_add(1);
                }
            }
        }
    }

    async fn handle_message(&self, transport: &mut Box<dyn Transport>, message: ServerMessage) {
        if let ServerMessage::Events(batch) = &message {
            self.handle_batch(transport, batch).await;
        }
        self.emit(CoreEvent::Message(message));
    }

    async fn handle_batch(&self, transport: &mut Box<dyn Transport>, batch: &EventBatch) {
        let previous_cursor = self.router.cursor();
        let outcome = self.router.process_batch(batch);
        self.diagnostics.record_event_at(Utc::now());

        let mut ack_cursor = batch.cursor.clone();
        if outcome.needs_snapshot {
            self.emit(CoreEvent::Gap {
                from_cursor: previous_cursor,
                to_cursor: batch.cursor.clone(),
            });
            match self.fetch_snapshot().await {
                Ok(snapshot) => {
                    if let Some(cursor) = &snapshot.event_cursor {
                        self.router.set_cursor(cursor.clone());
                        ack_cursor = cursor.clone();
                    }
                    self.sync.replace_snapshot(snapshot.clone());
                    self.emit(CoreEvent::Snapshot(snapshot));
                }
                Err(error) => self.emit(CoreEvent::Error(error)),
            }
        } else {
            self.sync.apply_batch(&outcome.accepted);
        }

        let ack = ClientMessage::Ack(AckRequest { cursor: ack_cursor });
        if let Err(error) = transport.send_msg(ack).await {
            self.emit(CoreEvent::Error(error));
        }
    }

    fn set_status(&self, status: ConnectionStatus) {
        *self.status.lock().unwrap_or_else(PoisonError::into_inner) = status;
        self.diagnostics.set_connection_state(status.as_str());
        self.emit(CoreEvent::Status(status));
    }

    fn emit(&self, event: CoreEvent) {
        let _ = self.events_tx.send(event);
    }
}

#[cfg(test)]
mod tests {
    use protocol::api::ApiError;
    use protocol::{
        AckRequest, ClientMessage, EventBatch, EventContext, EventEnvelope, EventSource, HelloAck,
        ProtocolError, ServerMessage, TokenStream, PROTOCOL_VERSION,
    };
    use serde_json::json;

    use super::*;
    use crate::transport::{in_memory_pair, InMemoryTransportFactory};

    #[test]
    fn backoff_schedule_grows_exponentially_and_caps() {
        let config = BackoffConfig {
            base: Duration::from_millis(500),
            max: Duration::from_secs(30),
            factor: 2.0,
            jitter: 0.0,
        };
        assert_eq!(config.delay(0, 0.5), Duration::from_millis(500));
        assert_eq!(config.delay(1, 0.5), Duration::from_secs(1));
        assert_eq!(config.delay(2, 0.5), Duration::from_secs(2));
        assert_eq!(config.delay(100, 0.5), Duration::from_secs(30));
    }

    #[test]
    fn backoff_jitter_stays_within_bounds() {
        let config = BackoffConfig::default();
        let expected = config.base * 4;
        let low = config.delay(2, 0.0);
        let high = config.delay(2, 1.0);
        assert!(low < expected && high > expected);
        assert!(low >= Duration::from_millis(1599) && high <= Duration::from_millis(2401));
        for sample in [0.0, 0.25, 0.5, 0.75, 1.0] {
            let delay = config.delay(3, sample);
            assert!(delay >= Duration::from_millis(3199) && delay <= Duration::from_millis(4801));
        }
    }

    fn event(id: &str) -> EventEnvelope {
        EventEnvelope {
            event_id: id.into(),
            ..EventEnvelope::new(
                "task.created",
                EventSource {
                    id: "mock-server".into(),
                    kind: None,
                    version: None,
                },
                EventContext::default(),
                json!({"task": {"id": "t1", "title": "T", "status": "planned", "priority": "normal",
                    "created_at": "2026-01-01T00:00:00Z", "updated_at": "2026-01-01T00:00:00Z"}}),
            )
        }
    }

    #[tokio::test]
    async fn handshake_rejects_protocol_version_mismatch() {
        let (mut client, mut peer) = in_memory_pair();
        let server = tokio::spawn(async move {
            match peer.next_client_message().await {
                Some(ClientMessage::Hello(hello)) => {
                    assert_eq!(hello.protocol_version, PROTOCOL_VERSION);
                    assert_eq!(hello.client_id, "client-1");
                }
                other => panic!("expected hello, got {other:?}"),
            }
            peer.reply(ServerMessage::HelloAck(HelloAck {
                protocol_version: "temporality.desktop/2".into(),
                session_id: "s1".into(),
                resume_supported: true,
            }))
            .await;
        });

        let config = ConnectionConfig::new("http://127.0.0.1:8787", "client-1");
        let result = perform_handshake(&mut client, &config, None).await;
        assert_eq!(
            result.unwrap_err(),
            ConnectionError::VersionMismatch {
                server: "temporality.desktop/2".into(),
                client: PROTOCOL_VERSION.to_string(),
            }
        );
        server.await.unwrap();
    }

    #[tokio::test]
    async fn handshake_succeeds_and_passes_last_cursor() {
        let (mut client, mut peer) = in_memory_pair();
        let server = tokio::spawn(async move {
            match peer.next_client_message().await {
                Some(ClientMessage::Hello(hello)) => {
                    assert_eq!(hello.last_event_cursor.as_deref(), Some("42"));
                }
                other => panic!("expected hello, got {other:?}"),
            }
            peer.reply(ServerMessage::HelloAck(HelloAck {
                protocol_version: PROTOCOL_VERSION.into(),
                session_id: "s1".into(),
                resume_supported: true,
            }))
            .await;
        });

        let config = ConnectionConfig::new("http://127.0.0.1:8787", "client-1");
        let ack = perform_handshake(&mut client, &config, Some("42".into())).await.unwrap();
        assert_eq!(ack.session_id, "s1");
        server.await.unwrap();
    }

    #[tokio::test]
    async fn handshake_maps_server_error() {
        let (mut client, mut peer) = in_memory_pair();
        tokio::spawn(async move {
            let _ = peer.next_client_message().await;
            peer.reply(ServerMessage::Error(ProtocolError {
                code: "auth_failed".into(),
                message: "bad token".into(),
                retryable: Some(false),
            }))
            .await;
        });

        let config = ConnectionConfig::new("http://127.0.0.1:8787", "client-1");
        assert_eq!(
            perform_handshake(&mut client, &config, None).await.unwrap_err(),
            ConnectionError::Auth("bad token".into())
        );
    }

    #[tokio::test]
    async fn manager_handshakes_subscribes_and_acknowledges_events() {
        let factory = Arc::new(InMemoryTransportFactory::with_pairs(1));
        let diagnostics = Arc::new(DiagnosticsCollector::new());
        let router = Arc::new(EventRouter::new());
        let sync = Arc::new(StateSync::new(Arc::clone(&diagnostics)));
        let manager = Arc::new(ConnectionManager::new(
            Arc::clone(&factory) as Arc<dyn TransportFactory>,
            router,
            sync,
            Arc::clone(&diagnostics),
        ));

        let mut peer = factory.peers.lock().unwrap().pop_front().unwrap();
        let server = tokio::spawn(async move {
            match peer.next_client_message().await {
                Some(ClientMessage::Hello(_)) => {}
                other => panic!("expected hello, got {other:?}"),
            }
            peer.reply(ServerMessage::HelloAck(HelloAck {
                protocol_version: PROTOCOL_VERSION.into(),
                session_id: "s1".into(),
                resume_supported: true,
            }))
            .await;

            match peer.next_client_message().await {
                Some(ClientMessage::Subscribe(subscription)) => {
                    assert_eq!(
                        subscription.topics,
                        DEFAULT_TOPICS.iter().map(|t| t.to_string()).collect::<Vec<_>>()
                    );
                }
                other => panic!("expected subscribe, got {other:?}"),
            }

            peer.reply(ServerMessage::Events(EventBatch {
                cursor: "1".into(),
                events: vec![event("e1")],
                gap: false,
            }))
            .await;

            match peer.next_client_message().await {
                Some(ClientMessage::Ack(ack)) => assert_eq!(ack.cursor, "1"),
                other => panic!("expected ack, got {other:?}"),
            }
        });

        let mut events = manager.subscribe();
        manager
            .connect(ConnectionConfig::new("http://127.0.0.1:8787", "client-1"))
            .await
            .unwrap();
        assert_eq!(manager.status(), ConnectionStatus::Connected);

        let received = tokio::time::timeout(Duration::from_secs(2), async {
            loop {
                if let CoreEvent::Message(ServerMessage::Events(_)) = events.recv().await.unwrap() {
                    break;
                }
            }
        })
        .await;
        assert!(received.is_ok(), "expected events batch");
        server.await.unwrap();

        assert_eq!(manager.router().cursor().as_deref(), Some("1"));
        assert_eq!(manager.state_sync().snapshot().tasks.len(), 1);
        manager.disconnect().await;
        assert_eq!(manager.status(), ConnectionStatus::Disconnected);
    }

    /// Эфемерный поток токенов ретранслируется в UI без ack/курсоров.
    #[tokio::test]
    async fn manager_relays_token_stream_without_ack() {
        let factory = Arc::new(InMemoryTransportFactory::with_pairs(1));
        let diagnostics = Arc::new(DiagnosticsCollector::new());
        let router = Arc::new(EventRouter::new());
        let sync = Arc::new(StateSync::new(Arc::clone(&diagnostics)));
        let manager = Arc::new(ConnectionManager::new(
            Arc::clone(&factory) as Arc<dyn TransportFactory>,
            router,
            sync,
            Arc::clone(&diagnostics),
        ));

        let mut peer = factory.peers.lock().unwrap().pop_front().unwrap();
        let server = tokio::spawn(async move {
            match peer.next_client_message().await {
                Some(ClientMessage::Hello(_)) => {}
                other => panic!("expected hello, got {other:?}"),
            }
            peer.reply(ServerMessage::HelloAck(HelloAck {
                protocol_version: PROTOCOL_VERSION.into(),
                session_id: "s1".into(),
                resume_supported: true,
            }))
            .await;

            match peer.next_client_message().await {
                Some(ClientMessage::Subscribe(_)) => {}
                other => panic!("expected subscribe, got {other:?}"),
            }

            peer.reply(ServerMessage::TokenStream(TokenStream {
                run_id: "run-1".into(),
                task_id: "task-1".into(),
                turn: 1,
                kind: "delta".into(),
                text: "Привет".into(),
                reasoning: String::new(),
                tool: String::new(),
                args: String::new(),
            }))
            .await;

            // У потока нет курсоров — ack он не порождает.
            let ack = tokio::time::timeout(Duration::from_millis(150), peer.next_client_message()).await;
            assert!(ack.is_err(), "token_stream не должен подтверждаться ack: {ack:?}");
        });

        let mut events = manager.subscribe();
        manager
            .connect(ConnectionConfig::new("http://127.0.0.1:8787", "client-1"))
            .await
            .unwrap();

        let received = tokio::time::timeout(Duration::from_secs(2), async {
            loop {
                if let CoreEvent::Message(ServerMessage::TokenStream(stream)) = events.recv().await.unwrap() {
                    break stream;
                }
            }
        })
        .await;
        let stream = received.expect("ожидался token_stream");
        assert_eq!(stream.run_id, "run-1");
        assert_eq!(stream.task_id, "task-1");
        assert_eq!(stream.kind, "delta");
        assert_eq!(stream.text, "Привет");
        server.await.unwrap();
        manager.disconnect().await;
    }

    #[tokio::test]
    async fn send_without_connection_is_not_connected() {
        let factory = Arc::new(InMemoryTransportFactory::with_pairs(0));
        let diagnostics = Arc::new(DiagnosticsCollector::new());
        let manager = ConnectionManager::new(
            Arc::clone(&factory) as Arc<dyn TransportFactory>,
            Arc::new(EventRouter::new()),
            Arc::new(StateSync::new(Arc::clone(&diagnostics))),
            diagnostics,
        );
        assert_eq!(manager.send(ClientMessage::Ping).unwrap_err(), ConnectionError::NotConnected);
    }

    #[test]
    fn api_error_variant_keeps_code() {
        let error = ConnectionError::Api(ApiError {
            code: "conflict".into(),
            message: "version".into(),
            conflict: true,
        });
        assert!(error.to_string().contains("conflict"));
    }

    #[test]
    fn ws_events_url_maps_http_to_ws_and_https_to_wss() {
        assert_eq!(ws_events_url("http://localhost:8090"), "ws://localhost:8090/v1/desktop/events");
        assert_eq!(
            ws_events_url("https://server.example.com/"),
            "wss://server.example.com/v1/desktop/events"
        );
        assert_eq!(
            ws_events_url("https://server.example.com:8443/base/"),
            "wss://server.example.com:8443/base/v1/desktop/events"
        );
    }
}
