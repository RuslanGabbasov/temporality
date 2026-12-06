/**
 * Dev-сервер протокола Desktop ↔ Server (HTTP + WebSocket).
 *
 * - HTTP: `GET /v1/desktop/state` (снимок UserStateSnapshot), `POST /v1/desktop/*` (команды protocol::api);
 * - WS `/v1/desktop/events`: hello → subscribe → events* → ack, resume с курсора, ping/pong;
 * - WS `/v1/desktop/execution`: отдельный канал потокового вывода исполнения;
 * - сценарии dev: `POST /v1/desktop/dev/gap` (разрыв истории), `POST /v1/desktop/dev/emit`.
 *
 * Запуск: `npm install && npm start` (см. README.md).
 */

import http from "node:http";
import { randomUUID } from "node:crypto";
import { WebSocketServer } from "ws";
import { MockServerModel, PROTOCOL_VERSION } from "./model.js";

const PORT = Number(process.env.PORT ?? 8787);
const EMIT_INTERVAL_MS = Number(process.env.EMIT_INTERVAL_MS ?? 15_000);

const model = new MockServerModel();

// ---------------------------------------------------------------------------
// HTTP API
// ---------------------------------------------------------------------------

function readJson(req) {
  return new Promise((resolve) => {
    const chunks = [];
    req.on("data", (chunk) => chunks.push(chunk));
    req.on("end", () => {
      const raw = Buffer.concat(chunks).toString("utf8");
      if (!raw) return resolve({});
      try {
        resolve(JSON.parse(raw));
      } catch {
        resolve(null);
      }
    });
  });
}

function sendJson(res, status, value) {
  const body = JSON.stringify(value);
  res.writeHead(status, {
    "Content-Type": "application/json",
    "Content-Length": Buffer.byteLength(body),
  });
  res.end(body);
}

const server = http.createServer(async (req, res) => {
  const url = new URL(req.url ?? "/", `http://${req.headers.host ?? "localhost"}`);
  const protocolHeader = req.headers["x-temporality-protocol"];
  if (protocolHeader && protocolHeader !== PROTOCOL_VERSION) {
    return sendJson(res, 400, {
      ok: false,
      code: "version_mismatch",
      message: `server=${PROTOCOL_VERSION}, client=${protocolHeader}`,
      conflict: false,
    });
  }

  if (req.method === "GET" && url.pathname === "/health") {
    return sendJson(res, 200, { ok: true, protocol_version: PROTOCOL_VERSION, cursor: model.seq });
  }

  if (req.method === "GET" && url.pathname === "/v1/desktop/state") {
    return sendJson(res, 200, model.snapshot());
  }

  if (req.method === "POST" && url.pathname === "/v1/desktop/dev/gap") {
    const cursor = model.armGap();
    console.log(`[dev] gap armed after cursor ${cursor}`);
    return sendJson(res, 200, { ok: true, armed_after_cursor: String(cursor) });
  }

  if (req.method === "POST" && url.pathname === "/v1/desktop/dev/emit") {
    const body = (await readJson(req)) ?? {};
    if (!body.event_type) {
      return sendJson(res, 400, { ok: false, code: "bad_request", message: "event_type is required" });
    }
    const entry = model.appendEvent(body.event_type, body.data ?? {});
    console.log(`[dev] emitted ${body.event_type} @ ${entry.cursor}`);
    return sendJson(res, 200, { ok: true, cursor: entry.cursor });
  }

  const commandMatch = req.method === "POST" && url.pathname.match(/^\/v1\/desktop\/([\w.]+)$/);
  if (commandMatch) {
    const body = await readJson(req);
    if (body === null) {
      return sendJson(res, 400, { ok: false, code: "bad_request", message: "invalid json" });
    }
    const { status, value } = model.handleCommand(commandMatch[1], body);
    if (status !== 200) console.log(`[http] ${commandMatch[1]} -> ${status} ${value.code}`);
    return sendJson(res, status, value);
  }

  return sendJson(res, 404, { ok: false, code: "not_found", message: `${req.method} ${url.pathname}` });
});

// ---------------------------------------------------------------------------
// WS /v1/desktop/events — поток событий
// ---------------------------------------------------------------------------

const wss = new WebSocketServer({ noServer: true });
const sessions = new Set();

server.on("upgrade", (req, socket, head) => {
  wss.handleUpgrade(req, socket, head, (ws) => wss.emit("connection", ws, req));
});

function send(ws, message) {
  if (ws.readyState === ws.OPEN) ws.send(JSON.stringify(message));
}

wss.on("connection", (ws, req) => {
  const url = new URL(req.url ?? "/", `http://${req.headers.host ?? "localhost"}`);

  if (url.pathname === "/v1/desktop/execution") {
    return startExecutionStream(ws, url.searchParams.get("tool_request_id"));
  }

  if (url.pathname !== "/v1/desktop/events") {
    ws.close(1008, "unknown channel");
    return;
  }

  const session = { ws, topics: [], lastAck: null, sessionId: randomUUID() };
  sessions.add(session);
  console.log(`[ws] client connected (${sessions.size} active)`);

  ws.on("message", (raw) => {
    let message;
    try {
      message = JSON.parse(raw.toString());
    } catch {
      return send(ws, { type: "error", payload: { code: "bad_request", message: "invalid json" } });
    }

    switch (message.type) {
      case "hello": {
        const hello = message.payload ?? {};
        if (hello.protocol_version !== PROTOCOL_VERSION) {
          send(ws, {
            type: "error",
            payload: {
              code: "version_mismatch",
              message: `server=${PROTOCOL_VERSION}, client=${hello.protocol_version}`,
              retryable: false,
            },
          });
          return ws.close(1002, "protocol version mismatch");
        }
        session.clientId = hello.client_id;
        session.lastAck = hello.last_event_cursor ?? null;
        send(ws, {
          type: "hello_ack",
          payload: { protocol_version: PROTOCOL_VERSION, session_id: session.sessionId, resume_supported: true },
        });
        console.log(`[ws] hello from ${hello.client_id} (cursor ${session.lastAck ?? "none"})`);
        return;
      }

      case "subscribe": {
        session.topics = message.payload?.topics ?? [];
        send(ws, { type: "subscribed", payload: { topics: session.topics } });
        return;
      }

      case "ack": {
        session.lastAck = message.payload?.cursor ?? session.lastAck;
        return;
      }

      case "resume": {
        const fromCursor = message.payload?.from_cursor ?? "0";
        const batch = model.batchAfter(fromCursor, session.topics.length ? session.topics : ["personal"]);
        send(ws, { type: "events", payload: batch });
        console.log(`[ws] resume from ${fromCursor}: ${batch.events.length} events`);
        return;
      }

      case "ping":
        return send(ws, { type: "pong" });

      default:
        return send(ws, {
          type: "error",
          payload: { code: "unknown_message", message: `unknown message type: ${message.type}` },
        });
    }
  });

  ws.on("close", () => {
    sessions.delete(session);
    console.log(`[ws] client disconnected (${sessions.size} active)`);
  });
});

model.onEvent((entry) => {
  for (const session of sessions) {
    if (session.topics.length && !entry.topics.some((t) => session.topics.includes(t))) continue;
    send(session.ws, {
      type: "events",
      payload: { cursor: entry.cursor, events: [entry.event], gap: entry.gap },
    });
  }
});

// ---------------------------------------------------------------------------
// WS /v1/desktop/execution — потоковый вывод исполнения (отдельный канал)
// ---------------------------------------------------------------------------

function startExecutionStream(ws, requestedId) {
  const toolRequestId = requestedId ?? `tool-${randomUUID().slice(0, 8)}`;
  const sessionId = `session-${randomUUID().slice(0, 8)}`;
  const lines = ["$ echo hello", "hello", "process finished with code 0"];
  let seq = 0;
  let index = 0;

  const timer = setInterval(() => {
    if (ws.readyState !== ws.OPEN) return clearInterval(timer);
    const done = index >= lines.length;
    const chunk = done
      ? { tool_request_id: toolRequestId, session_id: sessionId, stream: "status", chunk: "completed", seq: seq++ }
      : { tool_request_id: toolRequestId, session_id: sessionId, stream: "stdout", chunk: lines[index++], seq: seq++ };
    ws.send(JSON.stringify(chunk));
    if (done) {
      clearInterval(timer);
      ws.close(1000, "completed");
    }
  }, 300);

  ws.on("close", () => clearInterval(timer));
  console.log(`[ws] execution stream started for ${toolRequestId}`);
}

// ---------------------------------------------------------------------------
// Периодическая генерация демо-событий (EMIT_INTERVAL_MS=0 — выключить)
// ---------------------------------------------------------------------------

if (EMIT_INTERVAL_MS > 0) {
  setInterval(() => {
    const entry = model.appendEvent("task.updated", {
      task: model.snapshot().tasks[0] ?? null,
      version: Date.now(),
    });
    console.log(`[tick] task.updated @ ${entry.cursor}`);
  }, EMIT_INTERVAL_MS);
}

server.listen(PORT, () => {
  console.log(`Temporality mock-server: http://127.0.0.1:${PORT}`);
  console.log(`  HTTP  GET  /v1/desktop/state`);
  console.log(`  HTTP  POST /v1/desktop/{tasks.create|tasks.update|...}`);
  console.log(`  WS    /v1/desktop/events`);
  console.log(`  WS    /v1/desktop/execution`);
  console.log(`  dev   POST /v1/desktop/dev/gap | /v1/desktop/dev/emit`);
});
