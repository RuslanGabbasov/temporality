# Temporality Desktop — mock-server

Dev-сервер протокола Desktop ↔ Server (HTTP + WebSocket) для разработки и интеграционных
тестов транспорта (§16 ТЗ). Единственная зависимость — `ws`; состояние in-memory.

Это инструмент разработки/интеграции: **модель данных серверной платформы не дублируется** —
сервер отдаёт демо-состояние, валидно с точки зрения контрактов `crates/protocol` и
`ui/src/api/types.ts` (конверт `temporality.event/1`, сообщения `hello`/`subscribe`/`ack`/`resume`).

## Запуск

```sh
cd desktop/mock-server
npm install
npm test                  # smoke-тест протокола (HTTP + WS + gap + execution stream)
npm start                 # http://127.0.0.1:8787
PORT=9000 npm start        # другой порт
EMIT_INTERVAL_MS=0 npm start  # без периодических демо-событий
```

Подключение Desktop: профиль сервера с `base_url` = `http://127.0.0.1:8787`
(WS события автоматически подключаются к `ws://127.0.0.1:8787/v1/desktop/events`).

## HTTP API

| Метод | Путь | Описание |
|---|---|---|
| GET | `/v1/desktop/state` | Снимок `UserStateSnapshot` (включая `event_cursor`) |
| POST | `/v1/desktop/tasks.create` | `CreateTaskCommand` → событие `task.created` |
| POST | `/v1/desktop/tasks.update` | `UpdateTaskCommand` (оптимистическая блокировка по `expected_version`) |
| POST | `/v1/desktop/tasks.delegate` | `DelegateTaskCommand` |
| POST | `/v1/desktop/timeblocks.create` | `CreateTimeBlockCommand` |
| POST | `/v1/desktop/messages.send` | `SendMessageCommand` |
| POST | `/v1/desktop/artifacts.review` | `ArtifactReviewCommand` |
| POST | `/v1/desktop/hitl.decide` | `HITLDecisionCommand` → `human.approval_granted` / `human.approval_rejected` |
| POST | `/v1/desktop/nodes.register` | `RegisterNodeCommand` |
| POST | `/v1/desktop/results.submit` | `SubmitToolResultCommand` |
| POST | `/v1/desktop/mandates.change` | `MandateCommand` → `mandate.changed` |
| POST | `/v1/desktop/auth.login` | Демо-токены для проверки Secure Storage |
| GET | `/health` | Проверка доступности |

Ответы: `{ ok: true, ... }` или `{ ok: false, code, message, conflict?, server_version? }`.
Конфликт версий (`tasks.update` с устаревшим `expected_version`) → HTTP 409,
`code: "version_conflict"`, `conflict: true`, `server_version` — обрабатывается offline-очередью
(`desktop_core::http::HttpMutationExecutor`).

Заголовок `X-Temporality-Protocol: temporality.desktop/1` проверяется: несовпадение → 400
`version_mismatch`.

## WS `/v1/desktop/events`

Сообщения клиента (`ClientMessage`): `hello` → `subscribe` → `ack` / `resume` / `ping`.
Сообщения сервера (`ServerMessage`): `hello_ack`, `subscribed`, `events` (пачки с растущим
курсором), `pong`, `error`.

- `hello` проверяет `protocol_version`; несовпадение → `error(version_mismatch)` + закрытие.
- `hello_ack` отвечает `resume_supported: true`; `resume` переигрывает журнал с курсора.
- `ack` фиксирует последний обработанный курсор.
- Курсор растёт монотонно (`"1"`, `"2"`, ...); клиент обнаруживает разрыв и перезапрашивает snapshot.

## WS `/v1/desktop/execution`

Отдельный канал потокового вывода исполнения: `ws://127.0.0.1:8787/v1/desktop/execution?tool_request_id=...`.
Стримит `ExecutionStreamChunk` (JSON-объекты: `tool_request_id`, `session_id`, `stream`,
`chunk`, `seq`), завершается статусом `completed` и закрытием.

## Dev-сценарии

| Запрос | Эффект |
|---|---|
| `POST /v1/desktop/dev/gap` | Следующая пачка событий несёт `gap: true` и пропускает курсор — клиент обязан перезапросить `GET /v1/desktop/state` |
| `POST /v1/desktop/dev/emit` | `{"event_type": "task.created", "data": {...}}` — произвольное событие в поток (для проверки редьюсера) |
