# Этап 1. Исследование: Web vs Desktop, транспорт, контракты

Источник требований: `docs/desktop-ux-redesing.md`. Отчёт фиксирует фактическое состояние
обеих реализаций и интеграционные решения, необходимые для Этапов 2–4.

> **Актуализация 2026-12-17**, commit `42042b6bb229fe445506f29104f0c2fcb4a57a7f`.
> Разделы 1–2 ниже описывают состояние на момент первичного исследования; устаревшие
> описания streaming и артефактов обновлены в разделе «Актуализация 2026-12-17»
> (§7) и помечены ⚳ в таблицах. Связанные документы: `docs/web-desktop-parity-audit.md`,
> `docs/canonical-interaction-contract.md`, `docs/web-desktop-parity-acceptance.md`.

## 1. Сравнительная таблица функциональности

| Возможность | Web (`debugger/src`) | Desktop (`desktop/ui/src`) | Что необходимо сделать |
|---|---|---|---|
| Потоковая передача ответа | Настоящий SSE: токены `/v1/workspace/runs/{id}/tokens` (`Workspace.tsx:1630–1758`), журнал `/v1/workspace/runs/{id}/stream` (`journalStream.ts:35–95`), direct-turn `/v1/conversations/{cid}/messages/{mid}/stream` (`Workspace.tsx:864–998`); догон `?tail=1` + `stream.replayed`; backoff 1→30 с | ⚳ **Актуализировано (см. §7):** живой поток через WS-протокол `token_stream` + батчи `events` (`streaming.ts`, подписка `getDesktopClient().subscribe` в `DialogWorkspace.tsx:345–357`); опрос `refreshThread` раз в 20 с — только fallback-догон | ~~Подключить живой поток~~ — сделано; остаётся догон истории как истина (§7) |
| Вызовы инструментов | Склейка `tool.started/completed/failed/blocked/requested/cancelled/denied` по `operation_id` (`ui-core/chat/timeline.ts:173–235`); аргументы, output, exit_code, статусы | Рендерит тот же `ChatToolRow` через `TimelineBlocks.tsx`, но события приходят опросом и смешаны с перепиской в одном `DialogMessage[]` (`api/types.ts:291–305`) | Раскрываемые tool-блоки по §5.2, поток событий, никаких JSON в ленте |
| Делегирование | `DelegationTree.tsx` (дерево дочерних ранов, вердикты), события `delegation.*` | В `buildTimeline` есть блок `delegation` (`timeline.ts:105–171`) — группировка по собеседнику | Оформить как блок истории работы со ссылками на дочерние операции |
| HITL | Полные карточки: варианты + свободный ввод, формы `HumanForm.tsx` (JSON-Schema subset), approvals, история решений, `operation_id`-матчинг (`Workspace.tsx:537–628, 1983–2065`) | Только Согласовать/Отклонить/Отложить + комментарий (`TimelineBlocks.tsx:50–108` → `decide_hitl`/`defer_hitl`); форм и запросов разрешений в ленте нет; полный набор — в разделе Waiting for Me | Привести карточки к §10: варианты, формы, разрешения, отложенное решение; решение остаётся в истории |
| Параллельные операции | Direct turns изолированы по `(convId, userMsgId)` (`Workspace.tsx:773–785`); раны per-conv; ограничение: один run-стрим на беседу (`Workspace.tsx:1057, 1332`) | Потоки per-задача, reveal независим, но **опрашивается только выбранный поток** (`DialogWorkspace.tsx:206–235`) | Независимые операции с собственной идентичностью (§7.1), живое обновление фоновых, остановка каждой отдельно |
| Вложения | `uploadFile` multipart, несколько файлов параллельно, чипы, частичный успех (`Workspace.tsx:1142–1163`) | Один файл за раз (`upload_chat_attachment`, `DialogWorkspace.tsx:332–345`), чипы | Несколько файлов, предпросмотр до отправки, удаление (§8.2) |
| Восстановление диалога | 3 слоя: localStorage + серверные chats + `messages?after_sequence=` + heal потерянных ранов (`Workspace.tsx:323–379, 1037–1059, 1259–1314`) | Кэш сообщений в памяти компонента (`DialogWorkspace.tsx:189–202`); переживают перезапуск только черновики (`drafts.ts`) | Серверная история с курсором, восстановление после перезапуска, позиция скролла |
| Отмена и продолжение | `cancelRun`, `cancelConversationTurn`, `continueRun` (PriorTail, `Workspace.tsx:2709–2731`), addendum в идущий ран (`appendRunNote`) | `cancel_agent_task`, остановка tool-запроса (`cancel_tool_request`); продолжения нет; сообщение во время run уходит обычным send | Остановка конкретной операции (§7.2), продолжение после ошибки, addendum — только по явному действию (§7) |
| Работа с артефактами | События `artifact.*` в ленте, preview в пузыре, страница `Artifacts.tsx`, версии, diff, согласование, замечания через `ui-core/document` | ⚳ **Актуализировано (см. §7):** Artifact Workspace (`features/artifacts/index.tsx`) — версии/редакции, diff (`shared/RichDiff.tsx`), аннотации к фрагментам (`shared/FragmentNotes.tsx`), Outline (`shared/DocumentOutline.tsx`), Markdown/Mermaid (`design/`) | Открытие из диалога без потери контекста (§11), рабочая поверхность вместо маленькой модалки, возврат на место |
| Навигация по диалогам | New chat с выбором агента, фильтр, сортировка по активности, удаление, scope по проекту, deep-links `?run=` на трассу (`Workspace.tsx:2740–2820`) | Список потоков: фильтры типов, окно 3 дня, бейджи статусов; без удаления/переименования; выбранный диалог не переживает перезапуск (`index.tsx:153`) | §3.2: поиск, контекстное меню, индикаторы работы/ожидания, восстановление выбора |

Дополнительно: Markdown в обеих реализациях общий (`ui-core/document`), но в Desktop
`design/Markdown.tsx` уже есть — вопрос только композиции и типографики (§4.4).

## 2. Подтверждённые проблемы из документа

1. **Не-стриминг** — подтверждено на момент исследования (§7: устранено — живой поток
   `token_stream` + `events` подключён; `setInterval(loadDialog, 5000)` заменён fallback-опросом):
2. **`max-height: 50vh`** у `.dialog-messages` — подтверждено (`agents.css:347–357`).
   `.thread-list` дополнительно ограничен `70vh` (`agents.css:73–83`).
3. **Две колонки, контекстной панели нет** — подтверждено: grid `260px 1fr` (`agents.css:17–19`).
4. **Повторяющиеся бейджи ролей** — подтверждено: `.message` с ролью-бейджем на каждом блоке.
5. **Богатая модель в Web** — подтверждено: `ChatMessage.runId/streamLines/question/addenda`,
   `Conversation`, проекция `GET /conversations/{id}/tasks` (`Workspace.tsx:198–278`).
6. **EmptyState вместо рабочего пространства** — подтверждено:
   `index.tsx:141–145` рендерит `EmptyState` при `tasks.length === 0`, `handleNewDialog`
   достижим только из шапки `DialogWorkspace`, который в этом случае не монтируется.
   Создать первый диалог невозможно.

## 3. Серверные контракты (краткая сводка)

Диалоги (нормализованные, Web): `POST/GET /v1/conversations[...]`
(`cmd/agent-kernel/conversations.go:518–896`) — `Conversation` не зависит от задач/проектов,
`messages?after_sequence=` — курсорная история, `.../messages/{id}/cancel` — отмена хода,
`.../tasks` — линковка «сообщение → задача/ран».
Легаси «chats» (`/v1/workspace/chats`) — opaque-транскрипт с dual-write в conversations
(`chats.go:110–117`); кандидат на консолидацию.

Операции: `POST /v1/workspace/tasks/{id}/runs` (PriorTail для продолжения),
`POST /v1/agent/runs/{id}/cancel|terminate|note|nudge`, `GET /v1/agent/runs/{id}`,
`GET /v1/agent/operations` + `reconcile` (uncertain-эффекты).

HITL: `ask_human`/`request_approval` → `human_request` + сигнал `kernel.approval`;
ответ — `POST /v1/agent/runs/{id}/approval` (`main.go:1439–1569`) с валидацией формы;
desktop-вариант — `POST /v1/desktop/hitl/{id}/decision` (approve/reject/defer +
`grant_scoped_permission`).

События: `observation.Event` (`observation/event.go:40–49`) — единый словарь типов
(`run.*`, `model.*`, `tool.*`, `human.*`, `approval.*`, `delegation.*`, `plan.*`, `artifact.*`,
`turn.*`). Изоляция параллельных операций: между ранами — `context.run`, внутри —
`operation_id`.

Desktop-транспорт: Rust Core ↔ kernel по HTTP `/v1/desktop/*` и WebSocket
`/v1/desktop/events` (`desktop_events.go:70–103`): `hello/subscribe/ack/resume/ping`,
батчи `events` с курсором и флагом `gap`; темы `personal/calendar/workspaces/agents/hitl/execution`
(`desktop_events.go:596–624`).

## 4. Решение по транспорту streaming (к Этапу 3)

Web отдаёт SSE (`/runs/{id}/stream`, `/runs/{id}/tokens`, `/conversations/{cid}/messages/{mid}/stream`),
Desktop получает события через WS `/v1/desktop/events` с resume-курсором. Варианты:

- **A (рекомендуется).** Расширить desktop WS: темы потоков ранов и токен-дельт поверх
  существующего протокола `events`-батчей (протокол UI уже поддерживает `events` и
  `execution_stream` — `api/types.ts:794–810`). Долговременная история — `/v1/desktop/agents/{id}/dialog`
  как авторитетный догон (аналог `?tail=1` + `stream.replayed`), resume — по `from_cursor`/`gap`.
  Плюсы: единый канал, курсорная семантика уже есть, не нужен доступ UI к kernel-URL.
- **B.** Проксировать kernel SSE через Rust Core отдельными подписками. Минус: второй
  механизм доставки рядом с WS.
- **C.** Открывать SSE из UI напрямую в `/kernel-api`. Минус: токен в UI, дублирование
  транспорта, обход слоя Rust Core.

Семантика событий — эталон из Web (`streamRun`, `journalStream.ts`): журнальные события как
источник истины, токен-дельты — эфемерное превью, мерж монотонный (более новый ход
выигрывает), догон финала из durable-истории.

## 5. Ключевые выводы для композиции (Этапы 2–5)

1. Единый источник визуальной семантики — `packages/ui-core` (`chat/timeline.ts`,
   `chat/streamEvents.ts`, `chat/questionCard.tsx`, `document/*`). Десктоп строит свою
   композицию поверх этих моделей, не копируя CSS Web.
2. Протокол диалога в Desktop смешивает переписку и события в одном `DialogMessage[]` —
   для разделения «сообщение / история работы» достаточно проекции, сервер менять не нужно.
3. Основные серверные контракты (conversations/messages, runs, approval, artifacts)
   покрывают требования §6–11; нового бэкенда для чата не требуется, кроме потоковой
   доставки (§4) и `upload` нескольких файлов (проверить `/v1/desktop/*` аналог `uploadFile`).
4. «Первый диалог»: серверная модель позволяет `Conversation` без задачи — убрать гейт
   `tasks.length === 0` и монтировать `DialogWorkspace` всегда.
5. Параллельные операции: сервер изолирует по `run_id`/`operation_id`; на клиенте нужны
   независимые подписки на каждый ран (в Web пока один run-стрим на беседу — на десктопе
   этого ограничения повторять не следует).

## 6. Следующие шаги

- Согласовать композицию и визуальную модель по прототипу
  `docs/desktop-ux-redesign/prototype.html` (8 обязательных состояний из §15, Этап 1).
- После согласования — Этап 2: каркас Agent Workspace (три области, полная высота окна,
  левая панель, контекстная панель, заголовок, пустое состояние, адаптивность).

---

## 7. Актуализация 2026-12-17

**Дата проверки:** 2026-12-17 · **Commit:** `42042b6bb229fe445506f29104f0c2fcb4a57a7f`.
Ниже — фактическое состояние streaming, восстановления событий и Artifact Workspace
по коду commit-базы (устаревшие описания разделов 1–2 помечены ⚳ и приведены в
соответствие). Контракт: `docs/canonical-interaction-contract.md`.

### 7.1. Streaming и восстановление событий (фактическое состояние)

**Транспорт Desktop — вариант A из §4 реализован.**

- WebSocket `/v1/desktop/events` через Rust Core (`desktop/crates/core/src/connection.rs:159`,
  `transport.rs`); серверная сторона — `cmd/agent-kernel/desktop_events.go`.
- Протокол сессии: `hello {protocol_version, last_event_cursor}` → `hello_ack`,
  `subscribe {topics}`, батчи `events` с курсором и флагом `gap`, `ack {cursor}`,
  `resume {from_cursor}`, `ping`/`pong` (`desktop_events.go:295–370`).
- **Живой текст модели — WS-сообщение `token_stream`** (`desktop/crates/protocol/src/events.rs:223
  TokenStream`): эфемерные дельты с `kind: snapshot|delta|done`, `turn`, `reasoning`, live-вызов
  инструмента; сервер накапливает по ключу потока (`desktopTokenAccum`,
  `desktop_events.go:666`, `conversationTokenStreamKey` `:702`) и ретранслирует
  (`:720 trackTokenStream`, `:812 sendTokenStream`). Клиентское состояние —
  `desktop/ui/src/features/agents/streaming.ts` (StreamState/TokenChunk).
- **Долговременная история — истина:** догон через `GET /v1/desktop/agents/{id}/dialog`
  и события журнала; поток — только оперативное представление до догрузки.
- **Восстановление:** resume строго после курсора `(occurred_at, received_at, source_id,
  event_id)` (`observation/cursor.go`), retention-разрыв/невалидный курсор → `gap`-пачка +
  снимок `GET /v1/desktop/state`; дубли безопасны (дедуп по event_id на WS-уровне —
  `desktopSeenSet`, в журнале — `(source_id, event_id)`). Тесты:
  `desktop_events_test.go` (resume/gap/dedup/ack), `cmd/agent-kernel/parity_test.go`.
- Web — SSE (без изменений): `journalStream.ts` (reconnect + статус соединения),
  `tokenStream.ts` (EventSource `/tokens`), `?tail=1` + `stream.replayed`.
- Fallback-опрос `refreshThread` раз в 20 с в `DialogWorkspace.tsx:377` — только догон,
  не основной механизм (прежние 5 с + reveal — устарели).

### 7.2. Artifact Workspace (фактическое состояние)

Единая серверная модель: `workspace.Artifact` / `ArtifactVersion` / `ArtifactAnnotation`
(`workspace/artifacts.go:26, 706`, `workspace/artifactlifecycle.go:63`); версии/редакции —
`GET/POST …/revision`, `GET …/versions` (`artifactlifecycle.go:355/370`, `main.go:7010`);
аннотации привязаны к версии и фрагменту (quote/offsets), CRUD —
`artifactlifecycle.go:142/196/216`, resolve — `desktop_teamos.go:2700`.

Desktop (`desktop/ui/src`): экран `features/artifacts/index.tsx`; правка →
`PATCH /v1/desktop/artifacts/{id}` (approved → новая редакция, `serverapi.rs:742`); diff —
`shared/RichDiff.tsx`; комментарии к выделенному фрагменту — `shared/FragmentNotes.tsx`
(+ `serverapi.rs:627–665` annotations API); Outline — `shared/DocumentOutline.tsx`;
Markdown/таблицы/Mermaid — `design/Markdown.tsx`, `design/MermaidDiagram.tsx`.
В диалоге — чипы и preview; открытие артефакта из диалога без потери контекста — задача UX
(§5 «Открытие из диалога» остаётся).

Web: `Artifacts.tsx`, `ArtifactEditor.tsx`, версии/аннотации — `workspaceApi.ts:2063–2087`,
Outline/ссылки/Mermaid/MDX — `DocumentOutline.tsx`, `artifactLinks.ts`, `MermaidDiagram.tsx`,
`mdxroundtrip.test.tsx`.

### 7.3. Архитектура Desktop Core и WebSocket (актуальная)

- `desktop/crates/core`: `connection.rs` (handshake/reconnect backoff/resync), `transport.rs`
  (WS tokio-tungstenite), `serverapi.rs` (REST `/v1/desktop/*` + `/v1/workspace/artifacts/*`),
  `events.rs` (роутинг сообщений), `state.rs` (State Sync снимок), `persistence.rs` (кэш),
  `tls.rs` (**HTTPS/WSS реализованы** — ограничение «HTTP-only» из старого QA снято),
  `http.rs`, `auth.rs`.
- `desktop/crates/protocol`: контракты сущностей и команд (`api.rs`, `events.rs`, `hitl.rs`,
  `entities/*`); `token_stream` и `HITLDecisionCommand` — часть протокола.
- `desktop/src-tauri`: команды UI ↔ Core (`commands/*`), `notifications.rs`, `tray.rs`
  (Quick Panel), `lib.rs` (CloseRequested → hide: приложение живёт в tray).
- Серверная сторона: `cmd/agent-kernel/desktop_events.go` (WS-сессии), `desktop_conversation.go`,
  `desktop_agentruns.go`, `desktop_hitl.go`, `desktop_artifacts.go`, `desktop_execution.go`.

### 7.4. Реализовано / незавершено

**Реализовано (по коду commit-базы):** живой поток `token_stream` + `events` в диалоге;
resume/gap-восстановление WS; Artifact Workspace с версиями/редакциями, diff, аннотациями,
Outline; Markdown/таблицы/Mermaid в Desktop; HTTPS/WSS; серверная интеграция диалогов
(`POST /v1/desktop/messages` → conversations); HITL-карточки (7 решений) + Waiting for Me;
драфты (`drafts.ts`); нативные уведомления и tray.

**Незавершённое (см. Gap Backlog в `docs/web-desktop-parity-audit.md`):** семантика
инструкции активному Run и продолжения прерваного Run в Desktop (C-04/R-04/R-05);
эквивалент cancel_turn (R-06); восстановление после reconnect/перезапуска клиента (R-10/R-11 —
в работе паритетного раунда); множественные вложения (A-02..A-05); Plan/Delegation UI
(P-01..P-04); Background Runs полировка (N-05/N-06); клиентский дедуп событий и словарь
статусов (shared — в работе); MDX/сложные таблицы/ссылки между артефактами — runtime-проверка
(AR-09..AR-13); единые лимиты вложений (A-07).

Исторические разделы 1–6 сохранены как есть (состояние на момент Этапа 1 UX-редизайна);
актуальные описания — этот раздел.
