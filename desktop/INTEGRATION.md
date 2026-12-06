# Интеграция Desktop ↔ Server (`temporality.desktop/1`)

Подключение десктоп-клиента (`desktop/`) к **реальному** серверу agent-kernel:
HTTP-команды `/v1/desktop/*`, WS-каналы событий и исполнения, bearer-авторизация,
offline-поведение (§16.3 ТЗ `docs/temporality-desktop.md`).

Клиентская сторона протокола: `desktop/crates/core/src/serverapi.rs` (REST-команды,
типизированные ошибки, retry) + `connection.rs`/`transport.rs` (WS-сессия
hello/subscribe/ack/resume) + `state.rs`/`persistence.rs` (State Sync и offline-очередь).
Серверная сторона реализуется параллельно в `cmd/agent-kernel/desktop_*.go`
(эталон протокола для разработки — `desktop/mock-server/`).

## 1. Стенд

```sh
# 1. Temporality Server (agent-kernel), порт 8090 (KERNEL_HTTP_ADDR в docker-compose.yml)
docker-compose up -d
curl -s http://localhost:8090/livez            # сервер жив

# 2. Desktop (dev-режим: vite + tauri)
cd desktop/ui && npm install
cd ../src-tauri && cargo tauri dev
```

Альтернатива без Go-сервера — JS-эталон протокола:

```sh
cd desktop/mock-server && npm install && npm start   # http://127.0.0.1:8787
```

Mock-server понимает операционный стиль команд (`POST /v1/desktop/tasks.create` и т.п.);
клиент при `404` REST-маршрута автоматически откатывается на этот стиль (см. §5).

## 2. Подключение клиента

Всё в **Settings → Server connection**:

1. **Server URL** — по умолчанию `http://localhost:8090` (agent-kernel из docker-compose);
   сохраняется в `settings.json` вместе с остальными настройками.
2. **Авторизация** — либо логин+пароль (`Sign in` → `POST /v1/auth/login` {login, password}
   → bearer-токен), либо ввод токена вручную (`Save token`, для OIDC-токена, выданного
   внешним способом). Токен хранится только в Secure Storage: macOS Keychain
   (best-effort) или dev-файл `~/.config/temporality-desktop/credentials.json` (0600).
3. **Check protocol** — `GET /v1/desktop/ping`: версия протокола (`temporality.desktop/1`)
   и серверное время. **Sync state** — немедленный снимок `GET /v1/desktop/state`.

Команды Tauri: `ping_server`, `login_server`, `set_server_token`, `get_server_auth`,
`sync_state`; WS-подключение — `connect_server` (та же база и токен, что у REST API).

## 3. Карты API

| Операция | Endpoint | Команда клиента |
|---|---|---|
| Ping | `GET /v1/desktop/ping` | `ping_server` |
| Снимок состояния | `GET /v1/desktop/state` | `sync_state`, `list_tasks`, `list_inbox`, … |
| Задачи | `POST /v1/desktop/tasks`, `PATCH/DELETE /v1/desktop/tasks/{id}`, `POST /v1/desktop/tasks/{id}/delegate` | `create_task`, `update_task`, `delegate_task` |
| Inbox | `POST /v1/desktop/inbox`, `POST /v1/desktop/inbox/{id}/triage` | `create_inbox_item`, `triage_inbox_item` |
| Time blocks | `POST /v1/desktop/time-blocks`, `PATCH/DELETE /v1/desktop/time-blocks/{id}` | `create_time_block`, `move_time_block` |
| Календарь | `GET /v1/desktop/calendar/conflicts?date=`, `GET /v1/desktop/calendar/planning-suggestions?date=` | `list_calendar_conflicts`, `list_planning_suggestions` |
| Агенты | `GET /v1/desktop/agents`, `GET /v1/desktop/agent-tasks`, `GET /v1/desktop/agents/activity`, `POST /v1/desktop/messages`, `GET /v1/desktop/agents/{id}/dialog` | `list_agent_tasks`, `list_agent_activity`, `send_message`, `list_dialog` |
| Артефакты | `GET /v1/desktop/artifacts[/{id}]`, `POST /v1/desktop/artifacts/{id}/review` | `list_artifacts`, `review_artifact` |
| HITL | `GET /v1/desktop/hitl`, `POST /v1/desktop/hitl/{id}/decision` | `list_hitl_requests`, `decide_hitl`, `defer_hitl` (решение `defer`) |
| Узлы | `POST/GET /v1/desktop/nodes`, `DELETE /v1/desktop/nodes/{id}`, `POST /v1/desktop/nodes/{id}/heartbeat` | `list_execution_nodes`, регистрация при `connect_server` |
| Tool Requests | `POST/GET /v1/desktop/tool-requests`, `POST /v1/desktop/tool-requests/{id}/result|cancel|stream` | `execute_tool_request`, `cancel_tool_request` |
| События | WS `GET /v1/desktop/events` | Connection Manager (hello → subscribe → events → ack; resume с курсора) |
| Исполнение | WS `GET /v1/desktop/execution` (hello → hello_ack, затем сырые чанки) | `ServerApiClient::execution_stream` |
| Авторизация | `POST /v1/auth/login` {login, password} → {token, user_id, subject} | `login_server` |

Тела команд — типы `desktop/crates/protocol` (`protocol::api::*`); снимок —
`protocol::UserStateSnapshot` (включая `event_cursor`).

## 4. Синхронизация и offline (§16.3)

- **Начальная загрузка / gap**: `GET /v1/desktop/state` → State Sync (полная замена
  снимка); `EventBatch.gap` (или скачок числового курсора) → тот же перезапрос snapshot,
  затем `ack` нового курсора.
- **WS-сессия**: `hello` (с `last_event_cursor`) → `hello_ack` (контроль версии
  `temporality.desktop/1`) → `subscribe` topics → `events`* → `ack`; после
  переподключения — `resume` с курсора; `ping`/`pong`; backoff с jitter.
- **Недоступный сервер**: команды (чтение и безопасные изменения) уходят в локальный
  фолбэк (in-memory хранилища сессии), индикатор UI получает состояние `offline`;
  безопасные изменения ставятся в **offline-очередь**
  (`~/.config/temporality-desktop/sync-state.json`, 0600) и replay-ятся при
  восстановлении через REST-маршруты с проверкой конфликтов
  (`expected_version` → `409` → `SyncConflict` в `ReconcileOutcome.conflicts`).
- **401 (unauthenticated)**: индикатор показывает `unauthenticated`, UI работает на
  кэше/локальных данных; в очередь ничего не ставится — нужен повторный вход
  (операции, требующие серверного разрешения, на устаревшей авторизации не выполняются).
- **Идемпотентность**: GET-запросы повторяются (до 3 попыток с backoff при
  недоступности/5xx); события дедуплицируются по `(source.id, event_id)`.

## 5. Smoke-тест

- `desktop/crates/core/tests/mock_server_smoke.rs` — клиентский цикл против mock-server;
- `desktop/scripts/e2e-live.js` — сквозной smoke против ЖИВОГО agent-kernel
  (`node scripts/e2e-live.js http://localhost:8091 <token>`): ping → state → задачи →
  inbox/triage → time-block → узлы → WS hello/subscribe + события в реальном времени.
  Прогнан 2026-12-07 на стенде docker compose (postgres+temporal+journal) с ядром
  из текущего кода: **PASS** (события `task.created`, `calendar.time_block_created`,
  `execution.node_registered` дошли через `/v1/desktop/events` с курсором).

```sh
cd desktop
cargo test -p desktop-core --test mock_server_smoke
```

Тест сам поднимает `node server.js` (mock-server) и прогоняет полный цикл клиента:
снимок состояния → WS hello/subscribe → событие → применение к State Sync →
gap → перезапрос snapshot → команда (REST с откатом на операционный стиль) →
типизированный конфликт версий (`409` + `server_version`) → replay offline-очереди →
WS-поток исполнения `/v1/desktop/execution`. Без `node`/зависимостей mock-server
тест пропускается без ошибки. Дополнительно `desktop-core` покрыт unit-тестами
`serverapi` (фейковый HTTP-сервер): маршруты REST, ошибки 401/404/409/422,
retry GET, формы ответов (`{task: …}` и «голая» сущность), `POST /v1/auth/login`.

## 6. Проверено / ограничения

**Проверено** (green: `cargo test --workspace`, `npm run typecheck`, `npx vitest run`,
`npm run build`, smoke против mock-server):

- state → события → команда → offline-очередь → execution stream против mock-server;
- сверка контракта с Go-реализацией (`cmd/agent-kernel/desktop_*.go`): пути,
  формы ответов (`{"task": …}`, `{"item": …}`, `{"requests": …}`, списки), тела команд,
  login {login, password}, bare ToolResult, hello-handshake execution-WS — клиент
  разбирает и обёрнутые, и «голые» формы;
- типизация ошибок сервера (401/403/404/409/422/5xx) и retry идемпотентных GET;
- сервер-first команды задач/inbox/time-blocks/диалогов/артефактов/HITL/узлов с
  локальным фолбэком (UI не падает без сервера);
- вход логином/паролем и ручной токен в Secure Storage; ping-статус протокола в Settings.

**Ограничения / что осталось**:

1. **Только `http://`** — минимальный HTTP-клиент без TLS (ограничение S1 из QA-REPORT);
   `https://`/`wss://` требует TLS-транспорта.
2. **WS `/v1/desktop/events` реализован на сервере** (`cmd/agent-kernel/desktop_events.go`):
   hello/subscribe/ack/resume/gap, кортеж-курсоры журнала, live-доставка через
   eventWake + watermark-sweep work_task_event; клиентская сторона готова и проверена
   против mock-server и Go-тестов канала.
3. **`expected_version`**: сервер валидирует, но пока игнорирует (work_task без
   версионной колонки) — `409 version_conflict` возвращает mock-server; клиент
   готов к обоим вариантам (`SyncConflict` при reconcile).
4. **`GET /v1/desktop/agents/{id}/dialog`** — `{id}` это id агента; команда
   `list_dialog` принимает agent_task_id и резолвит его в агента по снимку
   (неизвестный id передаётся как есть).
5. **Тел команд нет в `protocol`**: `UpdateTimeBlockCommand`, `InboxCommand`,
   `ToolRequestCommand`/`heartbeat` отсутствуют в `crates/protocol` (контракт не тронут) —
   тела собраны ad-hoc в `serverapi` (`{"start","end"}`, `{"text"}`, …).
6. **`resolve_planning_suggestion`** — серверного эндпоинта в v1 нет, предложение
   снимается локально (серверный список — из `planning-suggestions?date=`).

**Серверная реализация** (`cmd/agent-kernel/desktop_*.go`, монтируется в `main.go`
рядом с Personal Work OS API): снапшот `/v1/desktop/state`, команды задач/inbox/
time-blocks/календаря/агентов/артефактов/HITL/узлов, WS-каналы `/v1/desktop/events`
и `/v1/desktop/execution`; self-scope через gate/requestUserID, события мутаций —
в durable outbox журнала; HITL-решения сигналят в Temporal-workflow (ApprovalSignal);
живой вывод инструментов — мостом из agent.Console. Тесты: `go test ./cmd/agent-kernel/`
(включая WS-сценарии и payload_hash против Rust-эталона).
7. **Heartbeat узла** — регистрация выполняется при подключении; периодический
   heartbeat не спланирован (эндпоинт готов; протухание >2 мин сервер помечает
   `unavailable`).
8. **Ошибки сервера** — `writeError` отдаёт `{"error": "…"}` (без code/conflict);
   клиент читает code/server_version, если сервер их пришлёт (mock шлёт).
