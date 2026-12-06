/**
 * Smoke-тест mock-сервера: запускает сервер, проверяет HTTP API, WS-протокол
 * (hello/subscribe/ack/resume/ping), сценарий gap и execution stream.
 *
 * Запуск: `npm test` (без тестовых фреймворков — только node:assert).
 */

import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";
import path from "node:path";
import WebSocket from "ws";

const PORT = 8791;
const BASE = `http://127.0.0.1:${PORT}`;
const WS_URL = `ws://127.0.0.1:${PORT}`;
const dir = path.dirname(fileURLToPath(import.meta.url));

const server = spawn(process.execPath, [path.join(dir, "server.js")], {
  env: { ...process.env, PORT: String(PORT), EMIT_INTERVAL_MS: "0" },
  stdio: "ignore",
});

async function waitForHealth() {
  for (let i = 0; i < 50; i++) {
    try {
      const res = await fetch(`${BASE}/health`);
      if (res.ok) return;
    } catch {
      /* not up yet */
    }
    await sleep(100);
  }
  throw new Error("mock-server did not start");
}

function openSocket(url) {
  const ws = new WebSocket(url);
  const inbox = [];
  const waiters = [];
  ws.on("message", (raw) => {
    const message = JSON.parse(raw.toString());
    const waiter = waiters.shift();
    if (waiter) waiter(message);
    else inbox.push(message);
  });
  return {
    ws,
    next() {
      if (inbox.length) return Promise.resolve(inbox.shift());
      return new Promise((resolve) => waiters.push(resolve));
    },
    async send(message) {
      if (ws.readyState !== WebSocket.OPEN) {
        await new Promise((resolve, reject) => {
          ws.once("open", resolve);
          ws.once("error", reject);
        });
      }
      ws.send(JSON.stringify(message));
    },
  };
}

async function testHttp() {
  const state = await (await fetch(`${BASE}/v1/desktop/state`)).json();
  assert.ok(state.taken_at, "snapshot has taken_at");
  assert.ok(state.tasks.length >= 2, "snapshot has seeded tasks");
  assert.equal(state.event_cursor, String(Number(state.event_cursor)), "event_cursor is numeric");
  assert.ok(state.person?.display_name, "snapshot has person");

  const created = await (
    await fetch(`${BASE}/v1/desktop/tasks.create`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ text: "Из smoke-теста" }),
    })
  ).json();
  assert.equal(created.ok, true);
  assert.equal(created.task.title, "Из smoke-теста");
  assert.equal(created.server_version, 1);

  const updated = await (
    await fetch(`${BASE}/v1/desktop/tasks.update`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ task_id: created.task.id, status: "completed", expected_version: 1 }),
    })
  ).json();
  assert.equal(updated.ok, true);
  assert.equal(updated.server_version, 2);

  const conflict = await (
    await fetch(`${BASE}/v1/desktop/tasks.update`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ task_id: created.task.id, title: "stale", expected_version: 1 }),
    })
  ).json();
  assert.equal(conflict.ok, false);
  assert.equal(conflict.code, "version_conflict");
  assert.equal(conflict.conflict, true);
  assert.equal(conflict.server_version, 2);

  const mismatch = await fetch(`${BASE}/v1/desktop/state`, {
    headers: { "X-Temporality-Protocol": "temporality.desktop/9" },
  });
  assert.equal(mismatch.status, 400);
  assert.equal((await mismatch.json()).code, "version_mismatch");

  console.log("http ok");
}

async function testDesktopCommands() {
  const created = await (
    await fetch(`${BASE}/v1/desktop/tasks.create`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        text: "Исходный текст",
        title: "Разобранный заголовок",
        priority: "high",
        estimate_minutes: 45,
        source_inbox_item_id: "inbox-77",
      }),
    })
  ).json();
  assert.equal(created.ok, true);
  assert.equal(created.task.title, "Разобранный заголовок");
  assert.equal(created.task.priority, "high");
  assert.equal(created.task.estimate_minutes, 45);
  assert.equal(created.task.source.system, "inbox");
  assert.equal(created.task.source.external_id, "inbox-77");

  const projects = await (
    await fetch(`${BASE}/v1/desktop/projects.list`, { method: "POST" })
  ).json();
  assert.equal(projects.ok, true);
  assert.ok(projects.projects.length >= 1, "projects.list returns seeded projects");

  const agents = await (
    await fetch(`${BASE}/v1/desktop/agents.list`, { method: "POST" })
  ).json();
  assert.equal(agents.ok, true);
  assert.ok(agents.agents.length >= 1, "agents.list returns seeded agents");

  const block = await (
    await fetch(`${BASE}/v1/desktop/timeblocks.create`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        title: "Фокус-сессия",
        start: "2026-12-07T10:00:00Z",
        end: "2026-12-07T11:00:00Z",
        focus: true,
        recurrence: { frequency: "weekly", by_weekday: ["mo"] },
      }),
    })
  ).json();
  assert.equal(block.ok, true);
  assert.equal(block.time_block.focus, true);
  assert.equal(block.time_block.recurrence.frequency, "weekly");
  const blocks = await (
    await fetch(`${BASE}/v1/desktop/timeblocks.list`, { method: "POST" })
  ).json();
  assert.ok(
    blocks.time_blocks.some((b) => b.id === block.time_block.id),
    "timeblocks.list contains created block",
  );

  const dayKept = await (
    await fetch(`${BASE}/v1/desktop/timeblocks.list`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ day: "2026-12-07" }),
    })
  ).json();
  assert.ok(
    dayKept.time_blocks.some((b) => b.id === block.time_block.id),
    "day filter keeps the block of that day",
  );
  const dayDropped = await (
    await fetch(`${BASE}/v1/desktop/timeblocks.list`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ day: "2026-12-08" }),
    })
  ).json();
  assert.ok(
    !dayDropped.time_blocks.some((b) => b.id === block.time_block.id),
    "day filter drops other days",
  );

  const settings = await (
    await fetch(`${BASE}/v1/desktop/notifications.settings.get`, { method: "POST" })
  ).json();
  assert.equal(settings.ok, true);
  assert.equal(settings.settings.do_not_disturb, false);
  const updated = await (
    await fetch(`${BASE}/v1/desktop/notifications.settings.update`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ settings: { do_not_disturb: true } }),
    })
  ).json();
  assert.equal(updated.ok, true);
  assert.equal(updated.settings.do_not_disturb, true);

  const resolve = (body) =>
    fetch(`${BASE}/v1/desktop/planning.resolve`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    }).then((res) => res.json());
  const resolved = await resolve({ id: "suggestion-1", action: "accept" });
  assert.equal(resolved.ok, true);
  const missing = await resolve({ id: "suggestion-1", action: "accept" });
  assert.equal(missing.ok, false);
  assert.equal(missing.code, "not_found");
  const badAction = await resolve({ id: "suggestion-1", action: "archive" });
  assert.equal(badAction.ok, false);
  assert.equal(badAction.code, "bad_request");

  console.log("desktop commands ok");
}

async function testEventsChannel() {
  const socket = openSocket(`${WS_URL}/v1/desktop/events`);

  await socket.send({
    type: "hello",
    payload: { protocol_version: "temporality.desktop/9", client_id: "smoke", client_version: "0.0.0" },
  });
  const rejection = await socket.next();
  assert.equal(rejection.type, "error");
  assert.equal(rejection.payload.code, "version_mismatch");
  socket.ws.close();

  const client = openSocket(`${WS_URL}/v1/desktop/events`);
  await client.send({
    type: "hello",
    payload: {
      protocol_version: "temporality.desktop/1",
      client_id: "smoke",
      client_version: "0.1.0",
      last_event_cursor: "0",
    },
  });
  const helloAck = await client.next();
  assert.equal(helloAck.type, "hello_ack");
  assert.equal(helloAck.payload.resume_supported, true);

  await client.send({ type: "subscribe", payload: { topics: ["personal", "hitl"] } });
  const subscribed = await client.next();
  assert.equal(subscribed.type, "subscribed");

  await fetch(`${BASE}/v1/desktop/dev/emit`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ event_type: "task.created", data: { task: { id: "smoke-1", title: "S", status: "planned", priority: "normal", created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z" } } }),
  });
  const events = await client.next();
  assert.equal(events.type, "events");
  assert.equal(events.payload.events[0].event_type, "task.created");
  assert.equal(events.payload.gap, false);
  const cursor = events.payload.cursor;

  await client.send({ type: "ack", payload: { cursor } });
  await client.send({ type: "ping" });
  const pong = await client.next();
  assert.equal(pong.type, "pong");

  // resume: события после курсора (включая только что добавленные)
  await client.send({ type: "resume", payload: { from_cursor: cursor } });
  const resumed = await client.next();
  assert.equal(resumed.type, "events");
  assert.equal(resumed.payload.events.length, 0, "no events after cursor");

  // gap: следующая пачка несёт gap=true и пропуск курсора
  await fetch(`${BASE}/v1/desktop/dev/gap`, { method: "POST" });
  await fetch(`${BASE}/v1/desktop/dev/emit`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ event_type: "task.created", data: {} }),
  });
  const gapBatch = await client.next();
  assert.equal(gapBatch.payload.gap, true, "gap flag set");
  assert.ok(Number(gapBatch.payload.cursor) > Number(cursor) + 1, "cursor jumped over a hole");
  client.ws.close();

  console.log("events channel ok");
}

async function testExecutionChannel() {
  const client = openSocket(`${WS_URL}/v1/desktop/execution?tool_request_id=smoke-tool`);
  const chunks = [];
  for (;;) {
    const chunk = await client.next();
    chunks.push(chunk);
    if (chunk.stream === "status" && chunk.chunk === "completed") break;
  }
  assert.equal(chunks[0].tool_request_id, "smoke-tool");
  assert.ok(chunks.some((c) => c.stream === "stdout"));
  assert.ok(chunks.every((c) => typeof c.seq === "number"));
  client.ws.close();
  console.log("execution channel ok");
}

try {
  await waitForHealth();
  await testHttp();
  await testDesktopCommands();
  await testEventsChannel();
  await testExecutionChannel();
  console.log("mock-server smoke: all ok");
} finally {
  server.kill();
}
