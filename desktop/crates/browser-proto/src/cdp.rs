//! Минимальный CDP-клиент технического прототипа (§12.5): управляемый
//! локальный Chromium с выделенным профилем пользователя. Клиент намеренно
//! узкий: команды/ответы по id, события отбрасываются. Cookies и storage к
//! агенту не попадают — клиент не содержит методов их чтения.

use futures_util::{SinkExt, StreamExt};
use serde_json::{json, Value};
use tokio::net::TcpStream;
use tokio_tungstenite::tungstenite::Message;
use tokio_tungstenite::{connect_async, MaybeTlsStream, WebSocketStream};

pub struct CdpClient {
    ws: WebSocketStream<MaybeTlsStream<TcpStream>>,
    next_id: i64,
}

/// Сопоставление кадра с ожидаемым ответом команды: ответ несёт тот же id,
/// события CDP (`method`) — нет.
pub fn response_for(payload: &Value, id: i64) -> Option<Result<Value, String>> {
    if payload.get("id").and_then(Value::as_i64) != Some(id) {
        return None;
    }
    if let Some(error) = payload.get("error") {
        let message = error
            .get("message")
            .and_then(Value::as_str)
            .unwrap_or("unknown cdp error");
        return Some(Err(message.to_string()));
    }
    Some(Ok(payload.get("result").cloned().unwrap_or(Value::Null)))
}

/// Тело команды CDP: `sessionId` присутствует только для команд внутри цели.
pub fn command_frame(id: i64, session: Option<&str>, method: &str, params: Value) -> Value {
    let mut frame = json!({ "id": id, "method": method, "params": params });
    if let Some(session) = session {
        frame["sessionId"] = Value::String(session.to_string());
    }
    frame
}

impl CdpClient {
    pub async fn connect(ws_url: &str) -> Result<Self, String> {
        let (ws, _) = connect_async(ws_url)
            .await
            .map_err(|err| format!("cdp ws connect: {err}"))?;
        Ok(Self { ws, next_id: 0 })
    }

    /// Выполнить команду CDP и дождаться ответа с её id.
    pub async fn command(
        &mut self,
        session: Option<&str>,
        method: &str,
        params: Value,
    ) -> Result<Value, String> {
        self.next_id += 1;
        let id = self.next_id;
        let frame = command_frame(id, session, method, params);
        self.ws
            .send(Message::Text(frame.to_string().into()))
            .await
            .map_err(|err| format!("cdp ws send: {err}"))?;
        loop {
            let message = self
                .ws
                .next()
                .await
                .ok_or_else(|| "cdp ws closed while waiting for a response".to_string())?
                .map_err(|err| format!("cdp ws recv: {err}"))?;
            let Message::Text(text) = message else {
                continue;
            };
            let payload: Value = serde_json::from_str(text.as_str())
                .map_err(|err| format!("bad cdp frame: {err}"))?;
            match response_for(&payload, id) {
                Some(Ok(result)) => return Ok(result),
                Some(Err(message)) => return Err(format!("{method}: {message}")),
                None => continue,
            }
        }
    }
}

/// GET /json/version локального отладочного порта: браузер уже запущен,
/// если отвечает. Тело ответа — JSON с `webSocketDebuggerUrl`.
pub async fn devtools_version(port: u16) -> Result<Value, String> {
    let body = http_get(port, "/json/version").await?;
    serde_json::from_str(&body).map_err(|err| format!("bad /json/version: {err}"))
}

/// Минимальный HTTP GET к локальному DevTools-порту (без внешних HTTP-клиентов).
pub async fn http_get(port: u16, path: &str) -> Result<String, String> {
    use tokio::io::{AsyncReadExt, AsyncWriteExt};

    let mut stream = TcpStream::connect(("127.0.0.1", port))
        .await
        .map_err(|err| format!("devtools port {port}: {err}"))?;
    let request = format!(
        "GET {path} HTTP/1.1\r\nHost: 127.0.0.1:{port}\r\nConnection: close\r\n\r\n"
    );
    stream
        .write_all(request.as_bytes())
        .await
        .map_err(|err| format!("devtools write: {err}"))?;
    let mut raw = Vec::new();
    stream
        .read_to_end(&mut raw)
        .await
        .map_err(|err| format!("devtools read: {err}"))?;
    let raw = String::from_utf8_lossy(&raw);
    let (_, body) = raw
        .split_once("\r\n\r\n")
        .ok_or_else(|| "devtools response has no body".to_string())?;
    Ok(body.to_string())
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn matches_response_by_id_and_rejects_events() {
        let ok = json!({"id": 3, "result": {"targetId": "t1"}});
        assert_eq!(response_for(&ok, 3), Some(Ok(json!({"targetId": "t1"}))));
        assert_eq!(response_for(&ok, 4), None);

        let event = json!({"method": "Page.loadEventFired", "params": {}});
        assert_eq!(response_for(&event, 3), None);

        let failed = json!({"id": 3, "error": {"message": "boom"}});
        assert_eq!(response_for(&failed, 3), Some(Err("boom".to_string())));
    }

    #[test]
    fn builds_frame_with_optional_session() {
        let plain = command_frame(1, None, "Target.createTarget", json!({"url": "about:blank"}));
        assert_eq!(plain["id"], 1);
        assert!(plain.get("sessionId").is_none());

        let nested = command_frame(2, Some("s-1"), "Page.navigate", json!({"url": "https://x"}));
        assert_eq!(nested["sessionId"], "s-1");
        assert_eq!(nested["method"], "Page.navigate");
    }
}
