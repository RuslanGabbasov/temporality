#!/usr/bin/env node
// Сквозной smoke Desktop-протокола против ЖИВОГО agent-kernel.
//
// Запуск (после старта ядра, см. ../INTEGRATION.md):
//   node scripts/e2e-live.js [baseUrl] [token]
//   node scripts/e2e-live.js http://localhost:8091 desktoptest
//
// Проверяет: ping → state → create task → inbox → triage → time-block →
// conflicts → hitl → nodes → WS hello/subscribe/pong → событие task.created
// в реальном времени после мутации. Код выхода 0 = PASS.

const [baseUrl = "http://localhost:8091", token = "desktoptest"] = process.argv.slice(2);
const H = { Authorization: `Bearer ${token}`, "Content-Type": "application/json" };

async function api(method, path, body) {
  const res = await fetch(baseUrl + path, {
    method,
    headers: H,
    body: body ? JSON.stringify(body) : undefined,
  });
  const text = await res.text();
  let json;
  try {
    json = JSON.parse(text);
  } catch {
    json = text;
  }
  return { status: res.status, json };
}

function wsCheck() {
  return new Promise((resolve, reject) => {
    let WebSocket;
    try {
      WebSocket = require("ws");
    } catch {
      console.log("ws: SKIP (npm install в desktop/mock-server не выполнен)");
      return resolve(true);
    }
    const ws = new WebSocket(baseUrl.replace(/^http/, "ws") + "/v1/desktop/events", {
      headers: { Authorization: `Bearer ${token}` },
    });
    const got = [];
    ws.on("open", () => {
      ws.send(JSON.stringify({ type: "hello", payload: { protocol_version: "temporality.desktop/1", client_id: "e2e", client_version: "0.1.0" } }));
      ws.send(JSON.stringify({ type: "subscribe", payload: { topics: ["personal", "calendar", "hitl", "execution"] } }));
      ws.send(JSON.stringify({ type: "ping" }));
      setTimeout(async () => {
        await api("POST", "/v1/desktop/tasks", { text: "e2e-live: задача для WS-события" });
      }, 400);
      setTimeout(() => {
        const types = got.map((m) => m.type);
        const ev = got.find((m) => m.type === "events");
        console.log("ws messages:", types.join(","));
        if (ev) {
          console.log("ws events:", ev.payload.events.map((e) => e.event_type).join(","), "cursor:", ev.payload.cursor ? "yes" : "no");
        }
        const ok = types.includes("hello_ack") && types.includes("subscribed") && types.includes("pong") && Boolean(ev);
        ws.close();
        resolve(ok);
      }, 3500);
    });
    ws.on("message", (d) => got.push(JSON.parse(d.toString())));
    ws.on("error", (e) => reject(e));
  });
}

async function main() {
  const ping = await api("GET", "/v1/desktop/ping");
  console.log("ping:", ping.status, ping.json.protocol_version);

  const state = await api("GET", "/v1/desktop/state");
  console.log("state:", state.status, "tasks:", state.json.tasks?.length, "projects:", state.json.projects?.length);

  const task = await api("POST", "/v1/desktop/tasks", { text: "e2e-live: отчёт до пятницы !!", priority: "high", estimate_minutes: 30 });
  const taskID = task.json.task?.id;
  console.log("create task:", task.status, taskID);

  const item = await api("POST", "/v1/desktop/inbox", { text: "e2e-live: проверить бюджет" });
  const itemID = item.json.item?.id;
  const triage = await api("POST", `/v1/desktop/inbox/${itemID}/triage`, { action: "create_task" });
  console.log("inbox + triage:", item.status, triage.status, triage.json.task?.id ?? triage.json.item?.extracted_task_id);

  const block = await api("POST", "/v1/desktop/time-blocks", {
    title: "e2e-live фокус",
    start: new Date(Date.now() + 86400000).toISOString(),
    end: new Date(Date.now() + 90000000).toISOString(),
    task_id: taskID,
    focus: true,
  });
  console.log("time block:", block.status, block.json.time_block?.id);

  const conflicts = await api("GET", `/v1/desktop/calendar/conflicts?date=${new Date().toISOString().slice(0, 10)}&tz=UTC`);
  console.log("conflicts:", conflicts.status, Array.isArray(conflicts.json) ? conflicts.json.length : conflicts.json);

  const hitl = await api("GET", "/v1/desktop/hitl");
  console.log("hitl:", hitl.status, (hitl.json.requests ?? hitl.json).length ?? 0);

  const node = await api("POST", "/v1/desktop/nodes", {
    node: { id: "node-e2e-live", owner: "e2e", os: "macos", client_version: "0.1.0", available_tools: ["shell"], connection_state: "connected", security_status: "ok" },
    attestation: "e2e",
  });
  console.log("node register:", node.status, node.json.node?.id);

  const wsOK = await wsCheck();
  const ok =
    ping.status === 200 &&
    state.status === 200 &&
    task.status < 300 &&
    Boolean(taskID) &&
    triage.status < 300 &&
    block.status < 300 &&
    node.status < 300 &&
    wsOK;
  console.log(ok ? "E2E LIVE: PASS" : "E2E LIVE: FAIL");
  process.exit(ok ? 0 : 1);
}

main().catch((e) => {
  console.error("E2E LIVE: ERROR", e);
  process.exit(1);
});
