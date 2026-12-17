# Web/Desktop Parity Audit — подтверждение фактического состояния (Этап 1)

**Дата:** 2026-12-17
**Commit-база:** `42042b6bb229fe445506f29104f0c2fcb4a57a7f` (2026-12-17 13:50 +0500)
**Исходное ТЗ:** `docs/web-desktop-parity.md` (§4 — матрица, §9 — приоритеты, §10 — Этап 1)
**Сопутствующие документы:** `docs/canonical-interaction-contract.md` (Этап 2),
`docs/web-desktop-parity-acceptance.md` (сценарии T-01..T-10 и матрица окружений).

Метод: для каждой строки матрицы §4 найдены реализации в Web (`debugger/`),
Desktop (`desktop/ui`, `desktop/src-tauri`, `desktop/crates`) и Backend
(`cmd/agent-kernel/`, `workspace/`, `observation/`, `kernel/agent/`); указаны
файл:функция/маршрут и, где есть, существующий тест. Проверка «в работающем
приложении» (п.4 Этапа 1) для строк со статусом VERIFY не выполнялась — это
честно отражено в статусе.

Уровни паритета (§1.1): **1** — Semantic (обязателен), **2** — Platform-specific
Composition (допустим), **3** — Platform-specific Capabilities (не дефект).
Статусы: **P** — реализовано, **PP** — частично, **GAP** — пробел,
**PLATFORM** — платформенное различие, **VERIFY** — требует проверки в приложении.

> **Параллельный паритетный раунд.** Часть P0/P1-строк в момент аудита исправляется
> параллельными агентами: Desktop — C-04, R-04..R-06, R-10, R-11, A-02..A-05,
> P-01..P-04, N-05..N-06; Shared/Web — дедуп событий (S-07), устаревание HITL
> (H-07/H-09), словарь статусов (R-02). Для этих строк статус отражает состояние
> на commit-базе, пометка «**в работе**» — целевое состояние раунда. Самостоятельно
> эти зоны аудитом не изменялись.

---

## 4.1. Conversation и управление диалогом

| ID | Сценарий | Статус | Доказательства (Web / Desktop / Backend) | Тест | Вывод |
|---|---|---|---|---|---|
| C-01 | Создание нового диалога | P | Web `workspaceApi.createConversation` → `POST /v1/conversations` (`debugger/src/workspaceApi.ts:1742`, `cmd/agent-kernel/conversations.go:628`); Desktop `send_message` → `POST /v1/desktop/messages` (`desktop/crates/core/src/serverapi.rs`, `cmd/agent-kernel/desktop_agents.go:178`) создаёт/резолвит conversation через `desktopConversationFor` (`desktop_conversation.go:81`) | `cmd/agent-kernel/conversations_test.go`, `desktop_conversation_test.go` | Уровень 1: одна серверная сущность `workspace.Conversation` (`workspace/conversation.go:19`) |
| C-02 | Открытие существующего диалога | P | Web `GET /v1/conversations/{id}/messages?after_sequence=` (`workspaceApi.ts:1761`, `conversations.go:766`); Desktop `GET /v1/desktop/agents/{id}/dialog` (`desktop_agents.go:146`, `desktop_conversation.go:118 desktopConversationDialog`) | `desktop_dialogs_test.go`, `conversations_test.go` | Уровень 1: единая история с cursor/sequence |
| C-03 | Отправка сообщения | P | Web `postConversationMessage` → `POST /v1/conversations/{id}/messages` (`workspaceApi.ts:1745`, `conversations.go:913`); Desktop `SendMessageCommand` (`desktop/crates/protocol/src/api.rs:143`) → `POST /v1/desktop/messages` → `desktopPostConversationMessage` (`desktop_conversation.go:177`) | `desktop_conversation_test.go`, `conversation_dispatch_test.go` | Уровень 1: единый контракт `ConversationMessage` (`workspace/conversation.go:35`) |
| C-04 | Сообщение во время активного Run | **GAP (Desktop) — в работе** | Web: явно различает — addendum идёт в активный Run через `appendRunNote` → `POST /v1/agent/runs/{runID}/note` (`debugger/src/Workspace.tsx:2504–2516`, `workspaceApi.ts:1791`, `cmd/agent-kernel/main.go:1820`); Desktop: сообщение во время run уходит обычным send (новая нить), семантики инструкции активному Run нет | `kernel/agent/usernote_test.go` (UserNote на границе хода), `cmd/agent-kernel/parity_test.go::TestParityNudgeContinuesWithoutNewRun` | Уровень 1, P0. **Целевое:** обе команды различимы и в UI, и в API: `send_message` ≠ `add_run_instruction` (note/amend) ≠ `start_run` (§5.2 контракта) |
| C-05 | Независимый параллельный Run | P | Web: изоляция direct-turn по `(convId, userMsgId)` (`Workspace.tsx:773–785`); Desktop: per-thread `StreamState` (`desktop/ui/src/features/agents/streaming.ts`, тесты); Backend: изоляция по `context.run` / `operation_id` (`observation/event.go`, `cmd/agent-kernel/desktop_events.go:702 desktopConversationStreamKey`) | `desktop_tokens_test.go`, `streaming.ts`-тесты | Уровень 1 |
| C-06 | Переключение диалогов с активными Run | **VERIFY — в работе** | Desktop: фоновые потоки разведены, но активность при переключении требует runtime-проверки (п.2 Этапа 1); Web: потоки per-conv (`Workspace.tsx`) | — | Уровень 1, P0. **Целевое:** переключение не теряет потоки; фоновые Run обновляются независимо (WS-шина `desktopWorkosBus`, `desktop_events.go:200`) |
| C-07 | Сохранение черновика | Desktop P / Web VERIFY | Desktop: `drafts.ts` (`loadDrafts/saveDrafts`), автосейв 300 мс (`desktop/ui/src/features/agents/DialogWorkspace.tsx:148–195`); Web: черновики в localStorage-слое восстановления (`Workspace.tsx:323–379`), явного контракта черновика нет | — | Уровень 1, P1 |
| C-08 | Упоминания агентов и ресурсов | P (словарь — VERIFY) | Web: `MentionMenu.tsx`, `mentions.ts` (разрешение в агентов/ресурсы); Desktop: `mentionTokenAt`/`insertMention` (`DialogWorkspace.tsx:249–262`) | `mentions.test.ts`, `MentionMenu.cache.test.ts` | Уровень 1/2: семантика разрешения должна совпадать — сверить словарь в acceptance (T-01) |
| C-09 | Ссылки на артефакты | P | Web: `artifactLinks.ts`, `Artifacts.tsx`; Desktop: чипы артефактов → `GET /v1/desktop/artifacts/{id}` (`serverapi.rs:697`, `desktop_artifacts.go:112`); идентичность артефакта/версии — серверная (`workspace/artifacts.go:26`, `ArtifactVersion` `workspace/artifacts.go:706`) | `Artifacts.links.test.tsx` | Уровень 1 |
| C-10 | Удаление/архивация диалога | **GAP семантики** (P2) | Desktop: `delete_dialog` → `DELETE /v1/desktop/agent-dialogs/{id}` (`desktop_agents.go:217`) + per-user hide (`HideDesktopDialog`, `desktop_fakes_test.go`-поверхность `desktopDialogHider`); Web: удаление легаси-чатов `DELETE /v1/workspace/chats/{id}` (`chats.go:225`) — у conversations удаления нет | `desktop_agents_test.go` | Уровень 1, P2: правила жизненного цикла различаются (hard-delete чатов vs скрытие диалогов) — нужен единый статус архивации |

**Критические требования §4.1:** отправка сообщения ≠ продолжение Run (C-04 — GAP в Desktop,
в работе); раздельные операции message/instruction/start_run зафиксированы контрактом §5.2;
связь «сообщение → Run» — серверная (`workspace.ConversationTask`, `workspace/conversation.go:90`
+ `POST /v1/conversations/{id}/tasks`, `conversations.go:818`).

## 4.2. Run Lifecycle

| ID | Сценарий | Статус | Доказательства | Тест | Вывод |
|---|---|---|---|---|---|
| R-01 | Запуск Run | P | Web `startRun` → `POST /v1/workspace/tasks/{id}/runs` (`workspaceApi.ts:1776`, `main.go:3772`) / `POST /v1/agent/runs` (`main.go:1036`); Desktop — через conversation launcher (`desktop_conversation.go:177`); модель `workspace.Run` (`workspace/models.go:573`) | `runprojectkind_test.go`, `conversations_test.go` | Уровень 1 |
| R-02 | Статусы Run | P + **в работе** (shared словарь) | Единый словарь `running\|completed\|failed\|cancelled`: `workflowStatusName` (`main.go:9236`) ↔ desktop-фолд `desktopRunStatuses` (`desktop_agentruns.go:280`, `desktopAgentRun.Status` `:64`) ↔ guard'ы `workspace/store.go:783 SettleRunStatus` (`status IN ('started','running')`) и `:797 SettleRunCancelled` (терминал не откатывается) | `cmd/agent-kernel/parity_test.go::TestContractRunAndOperationStatusVocabulary` | Уровень 1, P0. Вынос словаря в shared — в работе |
| R-03 | Прогресс | P | Web `RunActivity.tsx`, `eventCatalog.ts`; Desktop `AgentActivityPanel.tsx`, `GET /v1/desktop/agent-runs/{id}/activity` (`desktop_agentruns.go:139`); привязка — `observation.Context.Run` | `RunActivity.test.tsx`, `desktop_agentruns_test.go` | Уровень 1 |
| R-04 | Продолжение прерванного Run | **GAP (Desktop) — в работе** | Web: `continueRun` с PriorTail (`Workspace.tsx:2726–2731`, `POST /v1/workspace/tasks/{id}/runs`); Desktop: продолжения нет; Backend: продолжение = follow-up run на том же task (`conversationtasks.go:230 amend`: «a follow-up run on the SAME task … never a new task») | `cmd/agent-kernel/parity_test.go::TestParityNudgeContinuesWithoutNewRun` (continue не создаёт дубликат Run) | Уровень 1, P0. **Целевое:** эквивалентный сценарий в Desktop |
| R-05 | Addendum активному Run | **GAP (Desktop) — в работе** | Web: `appendRunNote` → `POST /v1/agent/runs/{runID}/note` (`main.go:1820`; сигнал `kernel.user_note`, `kernel/agent/workflow.go:46`, `UserNote` `:645` — append на границе хода); Desktop: нет эквивалента | `kernel/agent/usernote_test.go` | Уровень 1, P0. **Целевое:** отдельная операция `add_run_instruction` в Desktop |
| R-06 | Отмена хода ответа | Web P / Desktop PP — **в работе** | Web: `cancelConversationTurn` → `POST /v1/conversations/{id}/messages/{messageID}/cancel` (`workspaceApi.ts:1751`, `conversations.go:894` — `cancelled:false` честно сообщает, что ход не в полёте); Desktop: `cancel_agent_task`/`cancel_tool_request` — отмена операции, не хода | `cmd/agent-kernel/parity_test.go::TestParityCancelTurnIsNotRunStop` | Уровень 1, P0: cancel_turn не терминален для Run (`observation.TerminalRunEventTypes`, `observation/store.go:97`) |
| R-07 | Остановка Run | P | Web: `cancelRun` → `POST /v1/workspace/runs/{id}/cancel` (`main.go:4033`, ответ `cancel_requested`) и `terminateRun` → `POST /v1/agent/runs/{id}/terminate` (`main.go:1719`, ответ `terminated`/`already_gone`, джурналирует `run.cancelled`); Desktop: `POST /v1/desktop/operations/{id}/stop` (`execution_control.go:2319`, контракт `cancel_requested`) | `temporalrpc_test.go` (cancel/terminate wiring), `execution_control_test.go:904–916` | Уровень 1: stop ≠ cancel; форс-стоп — терминален |
| R-08 | Завершённый Run | P | Итоговые статусы из журнала (`run.completed/failed/cancelled`), `desktopRunStatuses` (`desktop_agentruns.go:280`); Web `getRun` → `GET /v1/workspace/runs/{runID}` (`main.go:4007`) | `desktop_agentruns_test.go` | Уровень 1 |
| R-09 | Ошибка Run | P | `run.failed` → `Run.Error` (`workspace/models.go:573`), detail в `desktopAgentRunDetail.Error` (`desktop_agentruns.go:94`) | `desktop_agentruns_test.go` | Уровень 1 |
| R-10 | Восстановление после reconnect | **в работе** (Desktop), Web P | Web: SSE-reconnect с backoff + статус соединения (`journalStream.ts:13–15, 35–95`); Desktop: WS `resume`/`gap` + снимок `GET /v1/desktop/state` (`desktop_events.go:375–409`, `desktop_state.go:15`; клиент `desktop/crates/core/src/connection.rs:159` + `resync`) | `desktop_events_test.go::TestDesktopEventsResumeFromCursor/Gap*`, `parity_test.go::TestParityWSResumeDeliversMissedEventsExactlyOnce` | Уровень 1, P0: серверная семантика восстановления подтверждена, клиентская доводка — в работе |
| R-11 | Восстановление после перезапуска клиента | **в работе** (Desktop), Web PP | Desktop: `persistence.rs` (кэш ядра), серверный снимок `serverapi.rs:404` (state); выбор диалога не переживал перезапуск (`desktop/ui/src/features/agents/index.tsx:153`); Web: 3 слоя восстановления (`Workspace.tsx:323–379, 1037–1059, 1259–1314`) | — | Уровень 1, P0. **Целевое:** клиент получает актуальное состояние сервера без повторного запуска |
| R-12 | Несколько активных Run | P | Независимые состояния: Web per-conv/per-turn; Desktop per-thread StreamState + бейдж «N активных» (`DialogWorkspace.tsx`); сервер изолирует по `run_id` | `streaming.ts`-тесты | Уровень 1 |

**Единая модель жизненного цикла (§4.2):** идентификатор, состояние, терминальность,
причина остановки и связь с Conversation/Task — серверные (`workspace.Run`,
`observation.TerminalRunEventTypes`, `workspace.ConversationTask`); клиенты не
переопределяют их смысл — зафиксировано контрактом (Run Lifecycle) и
`TestContractRunAndOperationStatusVocabulary`.

## 4.3. Streaming и Event Recovery

| ID | Сценарий | Статус | Доказательства | Тест | Вывод |
|---|---|---|---|---|---|
| S-01 | Token delta | P (транспорт — PLATFORM) | Web: SSE `GET /v1/workspace/runs/{id}/tokens` (`tokenStream.ts:174`, `main.go:4195`); Desktop: WS-сообщение `token_stream` (`desktop/crates/protocol/src/events.rs:223 TokenStream`; сервер `desktop_events.go:720 trackTokenStream`/`:812 sendTokenStream`) | `desktop_tokens_test.go`, `protocol/src/events.rs` (сериализация) | Уровень 2 (транспорт), уровень 1 (отображение) |
| S-02 | События Run | P | Web: SSE `GET /v1/workspace/runs/{id}/stream` — named events (`journalStream.ts:1–8`, `main.go:4069`); Desktop: WS-батчи `events` (`desktop_events.go:497 flushPending`) + `GET /v1/desktop/agent-runs/{id}/activity` | `journalStream.test.ts`, `desktop_events_test.go` | Уровень 1: единый словарь `observation.Event` (`observation/event.go`) |
| S-03 | Потеря соединения | P | Web: `JournalStreamStatus` connected/reconnecting/disconnected (`journalStream.ts:13–15`) + `KernelDownOverlay.tsx`; Desktop: reconnect backoff + `resync` (`desktop/crates/core/src/connection.rs`), offline-индикатор `desktop/ui/src/app/connection.ts` | `journalStream.test.ts` | Уровень 1 |
| S-04 | Восстановление пропущенных | P | Web: `?tail=1` + `stream.replayed` + дедуп по event_id (`journalStream.ts:31–41`); Desktop: `resume {from_cursor}` → доставка строго после курсора, `gap` при retention-разрыве (`desktop_events.go:375–409`; курсор `observation/cursor.go:17 EncodeCursor/22 DecodeCursor/37 AfterCursor`) | `desktop_events_test.go::TestDesktopEventsResumeFromCursor/GapInvalidCursor/GapRetention`, `parity_test.go::TestParityEventRecoveryAfterCursorIsLossless/TestParityWSResumeDeliversMissedEventsExactlyOnce` | Уровень 1, P0: нет потерь/дублей |
| S-05 | Переключение активного диалога | PP | Web: один run-стрим на беседу — ограничение композиции (`Workspace.tsx:1057, 1332`); Desktop: WS-сессия живёт независимо от выбранного потока | — | Уровень 2 (композиция) с оговоркой; контроль в T-03 |
| S-06 | Одновременные потоки нескольких Run | P | Ключи потоков: `desktopConversationStreamKey` (`desktop_events.go:702`), подписки per-run `subscribeToken` (`:744`); Web — по `runId` в `tokenStream.ts` | `desktop_tokens_test.go` | Уровень 1 |
| S-07 | Повторная доставка события | Сервер P, клиенты — **в работе** | Журнал: дедуп по `(source_id, event_id)` (`observation/postgres/store.go:200 ON CONFLICT … DO NOTHING`; `observation/memory/store.go:77 AppendObservation`; конфликт фактов — `observation.ErrConflict`); Desktop-WS: `desktopSeenSet` дедуп bus↔журнал по event_id (`desktop_events.go:1009–1030`); клиентский дедуп (shared) — в работе | `parity_test.go::TestParityJournalRedeliveryIsDeduplicated`, `desktop_events_test.go::TestDesktopEventsDedupByID` | Уровень 1, P0 |
| S-08 | История после reconnect | P | Web: `messages?after_sequence=` (`workspaceApi.ts:1761`) + cursor стримов; Desktop: `resume` + снимок state | `parity_test.go::TestParityEventRecoveryAfterCursorIsLossless` | Уровень 1 |
| S-09 | Polling fallback | P | Web: деградация в polling вызывающего (`journalStream.ts:29–34`); Desktop: `pollLoop` — eventWake (PG LISTEN) + тик (`desktop_events.go:273–291`) | `eventwake_test.go` | Уровень 1: polling не создаёт дублей (дедуп S-07) |
| S-10 | Долгая работа без активности | Desktop P / Web VERIFY | Desktop: keepalive-ping сессии (`desktop_events.go:231–241`, `desktopEventKeepalive`); Web: SSE reconnect на обрыве — сценарий долгого простоя требует runtime-проверки | — | Уровень 1, P1 |

**Event Contract (§4.3):** устойчивый event_id (`observation.Event.EventID`), последовательность
через cursor (`EncodeCursor` = (occurred_at, received_at, source_id, event_id)), чтение строго
после позиции, дубли безопасны, пропуск → resume/gap, потоки привязаны к `context.run` —
подтверждено тестами выше и `docs/canonical-interaction-contract.md` → Event Recovery.

## 4.4. HITL и подтверждение действий

| ID | Сценарий | Статус | Доказательства | Тест | Вывод |
|---|---|---|---|---|---|
| H-01 | Запрос подтверждения | P | Источник истины — `workspace.HumanRequest` (`workspace/models.go:108`); Web `HumanForm.tsx`, `GET /v1/workspace/human-requests` (`main.go:7752`); Desktop `GET /v1/desktop/hitl` (`desktop_hitl.go:72`), `protocol/src/hitl.rs:27 HITLRequest` | `desktop_hitl_test.go::TestDesktopHitlListMapsHumanRequests` | Уровень 1 |
| H-02 | Форма | P | Web `HumanForm.tsx` (JSON-Schema subset, `HumanForm.test.tsx`); серверная валидация формы — `POST …/approval` (`main.go:1467–1500`, `docs/interactive-HITL.md §7`) | `HumanForm.test.tsx`, `hitlverdict_test.go` | Уровень 1 |
| H-03 | Подтверждение | P | Web: `POST /v1/agent/runs/{runID}/approval` (`AgentRuns.tsx:1584`, `main.go:1467`); Desktop: `POST /v1/desktop/hitl/{id}/decision` (`desktop_hitl.go:148`, `desktop_hitl.go:174 serveHitlDecision`) | `desktop_hitl_test.go::TestDesktopHitlDecisionApproveSignalsHookAndClosesRow` | Уровень 1 |
| H-04 | Отклонение | P | Тот же контракт (`reject`), `human.approval_rejected` (`desktopHitlEventTypes`, `desktop_hitl.go:52`) | `desktop_hitl_test.go::TestDesktopHitlDecisionRejectSignalsHook` | Уровень 1 |
| H-05 | Ответ свободным текстом | P | `Approval.Response`/`Values` (`kernel/agent/workflow.go:616`), опции + текст (`workspace.HumanRequest.Options/Schema`) | `desktop_hitl_test.go::TestDesktopHitlDecisionAnswerVariants` | Уровень 1 |
| H-06 | Ожидание подтверждения | P | Состояния `pending/delivered` (`workspace/models.go:95–96`), проекция `desktopHitlRequestCtx` (state), deadline в ответе defer (`desktop_hitl.go:218–222`) | `desktop_hitl_test.go::TestDesktopHitlDecisionDeferDoesNotResolve` | Уровень 1 |
| H-07 | Устаревший запрос | Сервер P, клиенты — **в работе** | Закрытый запрос не принимает решений: `desktopHitlOpenStatuses` (`desktop_hitl.go:30`), 409 «already …» (`desktop_hitl.go:190`); отображение устаревания в клиентах — паритетный раунд (shared/web) | `parity_test.go::TestParityHitlStaleDecisionIsTypedException`, `desktop_hitl_test.go::TestDesktopHitlDecisionRepeatIsConflict` | Уровень 1, P0: stale → типизированный отказ |
| H-08 | Параллельные HITL | P | Запросы различаются по `id`/`operation_id`; список не смешивает (`collectHitlRequests`, `desktop_hitl.go:318`); Web — `HumanRequest[]` + матчинг по operation_id (`Workspace.tsx:537–628`) | `desktop_hitl_test.go` (списки) | Уровень 1; контроль смешивания — T-06 |
| H-09 | Подтверждение после reconnect | P + **в работе** (клиенты) | Решение персистентно (`AnswerHumanRequest` + guard `transitioned`, `workspace` и фейк `desktop_fakes_test.go:290`); повтор submit безопасен → 409 | `parity_test.go::TestParityHitlResubmitIsSafe/TestParityHitlCloseRaceRefusesSecondSubmit` | Уровень 1, P0 |
| H-10 | История решений | P | `HumanRequest.AnsweredBy/AnsweredAt/Response`, вердикт-журнал `hitl.verdict.recorded` (`emitHitlVerdict`, `workspace/hitlverdict.go`), аудит `workspace.AuditHumanAnswered` (`desktop_hitl.go:300`) | `hitlverdict_test.go` | Уровень 1 |

**Инварианты §4.4:** устойчивый ID запроса; повторная отправка безопасна; сервер — источник
истины; успех показывается только после серверного ответа; устаревание объясняется и
обновляет состояние — контракт HITL и тесты выше.

## 4.5. Attachments

| ID | Сценарий | Статус | Доказательства | Тест | Вывод |
|---|---|---|---|---|---|
| A-01 | Один файл | P | Web `uploadFile` → `POST /v1/workspace/storage/projects/{id}/files` (`workspaceApi.ts:1519`, `storagefiles.go:142`), вложение в `ConversationMessage.Attachments` (`workspace/conversation.go:44`); Desktop `upload_chat_attachment` → `POST /v1/desktop/artifacts` (`desktop/src-tauri/src/commands/agents.rs:718`, `desktop_artifacts.go:42`), `attachment_ids` в `SendMessageCommand` | `conversation_attachments_test.go` | Уровень 1 |
| A-02 | Несколько файлов | Web P / **Desktop GAP — в работе** | Web: параллельная загрузка `Promise.allSettled(files…)` с частичным успехом (`Workspace.tsx:1157, 1142–1163`); Desktop: один файл за раз (`DialogWorkspace.tsx:482–499`) | — | Уровень 1, P1. **Целевое:** множественный выбор и отправка |
| A-03 | Список до отправки | Web P / Desktop PP — **в работе** | Web: чипы вложений; Desktop: чипы из `draftAttachments` (`DialogWorkspace.tsx:176–193`) | — | Уровень 1, P1 |
| A-04 | Удаление до отправки | Web P / Desktop VERIFY — **в работе** | Web: удаление чипа; Desktop: `draftAttachments` обновляются (`DialogWorkspace.tsx:187`) — runtime-проверка | — | Уровень 1, P1 |
| A-05 | Просмотр в истории | Web P / Desktop PP — **в работе** | Web: вложения в транскрипте (`Workspace.tsx:3014–3018`); Desktop: `desktopDialogMessageFromLocal(…, attachments)` (`desktop_conversation.go:349`) | `conversation_attachments_test.go` | Уровень 1, P1 |
| A-06 | Ошибка загрузки | Web P / Desktop VERIFY | Web: частичный успех `allSettled` + видимые ошибки (`Workspace.tsx:1142–1163`); Desktop — проверить | — | Уровень 1, P1 |
| A-07 | Большой файл | VERIFY | Единые ограничения не зафиксированы явно (лимиты тел: `MaxBytesReader` на сообщениях, storage-загрузка — `storagefiles.go`); нужен единый контракт лимитов | — | Уровень 1, P1: согласовать лимиты (контракт → Attachment Lifecycle) |
| A-08 | Несколько типов | Web P / Desktop VERIFY | Web: `filePreview.ts` (типы), `imageResolution.ts`; Desktop — проверить состав типов | `filePreview.test.ts` | Уровень 1, P1 |
| A-09 | Вложения при продолжении | Web PP / Desktop VERIFY | Web: addendum с вложениями (`Workspace.tsx:3014–3018`); Desktop — продолжения нет (R-04) | — | Уровень 1, P1 |

## 4.6. Plan, Delegation и Run Activity

| ID | Сценарий | Статус | Доказательства | Тест | Вывод |
|---|---|---|---|---|---|
| P-01 | План Run | Web P / Desktop PP — **в работе** | Web `PlanGraph.tsx`, `GET /v1/org/plan-graph` (`orgboards.go:780`); Desktop — базовые блоки | — | Уровень 1, P1 |
| P-02 | Состояния этапов | Web P / Desktop VERIFY — **в работе** | Этапы/статусы плана в `eventCatalog.ts`/`plan.*` событиях | — | Уровень 1, P1 |
| P-03 | Дерево делегирования | Web P / Desktop PP — **в работе** | Web `DelegationTree.tsx`, события `delegation.*` (`kernel/agent/workflow.go`, `eventPresentation.ts`); Desktop: блок `delegation` в таймлайне (`packages/ui-core`-семантика, `desktop/ui/src/features/agents`) | — | Уровень 1, P1 |
| P-04 | Дочерний Run | Web P / Desktop PP — **в работе** | Дети: `run_id`-пути (childRunID `main.go:1486–1492`), `delegation.started/completed/failed` | — | Уровень 1, P1 |
| P-05 | События агента | P | Web `RunActivity.tsx`; Desktop `AgentActivityPanel.tsx` + `GET /v1/desktop/agent-runs/{id}/activity` (`desktop_agentruns.go:139 collectAgentRunActivity`) | `desktop_agentruns_test.go`, `RunActivity.test.tsx` | Уровень 1 |
| P-06 | Вызовы инструментов | P | Общая семантика tool.* (`observation/event.go`), склейка по `operation_id` (ui-core `chat/timeline.ts`), desktop `desktopRunTrace` (`desktop_agentruns.go:446`) | `desktop_agentruns_test.go` | Уровень 1: имена/статусы/аргументы с учётом прав (маскирование — `observation/redact.go`) |
| P-07 | Сворачивание вызовов | P | Раскрываемые записи трассы (`desktopAgentRunTraceEntry`, `desktop_agentruns.go:77`; Web `TraceLayers.tsx`) | `TraceLayers.test.tsx` | Уровень 2, P2 |
| P-08 | Ошибки инструментов | P | `tool.failed` c output/exit_code (`desktopRunTrace`), masked diagnostics | `desktop_agentruns_test.go` | Уровень 1, P1 |
| P-09 | Презентации | Web P / Desktop PP | Web `PresentationView.tsx`, `presentationapi.go` (`GET /v1/workspace/presentations…`); Desktop — Markdown-fallback (`ArtifactBody.tsx`), отдельного presentation-слоя нет | `PresentationView.test.tsx` | Уровень 2, P2 |
| P-10 | Media Viewer | Web P / Desktop PP/VERIFY | Web `MediaViewer.tsx`; Desktop — картинки в `ArtifactBody`, отдельного viewer нет | — | Уровень 2, P2 |
| P-11 | Run Console | Web P / Desktop PP | Web `ConsoleOutput.tsx`, `GET /v1/agent/console/{operationID}/stream` (`consoleapi.go:65`); Desktop: журнал локального исполнения (`features/execution/detail.tsx`, `commands/execution.rs`) | `consoleStream.test.ts`, `execution/detail.test.tsx` | Уровень 2/3, P1: сопоставимая диагностика, не идентичный UI |

## 4.7. Artifacts

| ID | Сценарий | Статус | Доказательства | Тест | Вывод |
|---|---|---|---|---|---|
| AR-01 | Создание | P | Модель `workspace.Artifact` (`workspace/artifacts.go:26`); Web `POST /v1/workspace/artifacts` (`main.go:6780`); Desktop `POST /v1/desktop/artifacts` (`desktop_artifacts.go:42`) | `desktop_artifacts_test.go`, `artifactlifecycle_test.go` | Уровень 1 |
| AR-02 | Просмотр | P | `GetArtifactRange` (`desktopTestStore`-зеркало `desktop_fakes_test.go:334`), `GET …/artifacts/{id}` (`main.go:6852`, `desktop_artifacts.go:112`) | `desktop_artifacts_test.go` | Уровень 1: контент и версия серверные |
| AR-03 | Редактирование | P | Web `ArtifactEditor.tsx`, `PUT /v1/workspace/artifacts/{id}` (`main.go:6877`); Desktop `PATCH /v1/desktop/artifacts/{id}` (`desktop_artifacts.go:147`, `SaveArtifactEdit`) | `artifactupdate_test.go`, `desktop_artifacts_test.go` | Уровень 1 |
| AR-04 | Версионирование | P | `ArtifactVersion` (`workspace/artifacts.go:706`), `GET …/versions` (`artifactlifecycle.go:355`), revision `GET/POST …/revision` (`artifactlifecycle.go:370`, `main.go:7010`); Desktop — approved → новая редакция (`serverapi.rs:742`) | `artifactlifecycle_test.go` | Уровень 1: единая последовательность версий |
| AR-05 | Сравнение версий | P | Web `RichDiff.tsx`; Desktop `shared/RichDiff.tsx` (общая семантика diff) | `RichDiff.test.tsx` (оба клиента) | Уровень 1 |
| AR-06 | Outline | P | Web `DocumentOutline.tsx` (`Artifacts.outline.test.tsx`); Desktop `shared/DocumentOutline.tsx` | `Artifacts.outline.test.tsx`, `desktop/ui/src/shared/document.test.ts` | Уровень 2 (композиция), функция сохранена |
| AR-07 | Комментарии к фрагменту | P | Модель `ArtifactAnnotation` (`workspace/artifactlifecycle.go:63`, привязка к версии + quote/offsets); Web `POST/GET …/annotations` (`workspaceApi.ts:2083–2085`, `artifactlifecycle.go:196/142`); Desktop `FragmentNotes.tsx` + `serverapi.rs:627–665` | `activityannotations_test.go`, `Artifacts.annotationpopup.test.tsx` | Уровень 1 |
| AR-08 | Удаление комментария | P | `DELETE …/annotations/{annotationID}` (`artifactlifecycle.go:216`); Desktop `serverapi.rs:657`; resolve — `desktop_teamos.go:2700` | `activityannotations_test.go` | Уровень 1 |
| AR-09 | Таблицы Markdown | Web P / Desktop P (сложные — VERIFY) | Web `Markdown.test.tsx`; Desktop `design/Markdown.tsx:105–107` (`MarkdownTable`, скролл широких таблиц) | `Markdown.test.tsx` | Уровень 1; сложные таблицы — в T-08 (обязательные документы §4.7) |
| AR-10 | Mermaid | Web P / Desktop P (fallback — VERIFY) | Web `MermaidDiagram.tsx` (+ `repair.test.ts`); Desktop `design/MermaidDiagram.tsx` | `MermaidDiagram.test.ts`, `MermaidTheme.test.ts` | Уровень 1 |
| AR-11 | MDX | Web P / Desktop VERIFY | Web `mdxroundtrip.test.tsx` (сохранение структуры); Desktop — проверить fallback | `mdxroundtrip.test.tsx` | Уровень 1: «не теряется структура» |
| AR-12 | Большие документы | VERIFY | Потолки тела: `GetArtifactRange`, `desktopAgentRunTraceDetailLimit` — общих perf-тестов нет | — | Уровень 1, P1 |
| AR-13 | Ссылки между артефактами | Web P / Desktop VERIFY | Web `artifactLinks.ts`, `Artifacts.links.test.tsx`; Desktop — разрешение ссылок проверить | `Artifacts.links.test.tsx` | Уровень 1, P1 |
| AR-14 | Сохранение после редактирования | P | Серверные версии/редакции (AR-03/AR-04); кросс-клиентное сохранение — acceptance T-08 | `artifactlifecycle_test.go` | Уровень 1, P0 |

**Ключевой acceptance (§4.7):** документ, отредактированный в одном клиенте, открывается и
продолжает редактироваться в другом — серверная модель версий/аннотаций общая (доказательства
AR-03/04/07), сценарий — T-08.

## 4.8. Execution Control Plane

| ID | Сценарий | Статус | Доказательства | Тест | Вывод |
|---|---|---|---|---|---|
| E-01 | Activity Run | P | Web `RunActivity.tsx` / `/v1/observations/runs/activity` (`observationApi.ts:261`); Desktop `collectAgentRunActivity` (`desktop_agentruns.go:175`) | `runactivity_test.go` (observation/httpapi), `desktop_agentruns_test.go` | Уровень 1 |
| E-02 | Run Trace | P | Web `TraceLayers.tsx`, `GET /v1/agent/trace` (`runsearch.go:203`); Desktop `desktopRunTrace` (`desktop_agentruns.go:446`) | `runsearch_tracetoken_test.go` | Уровень 1 |
| E-03 | Операции | Web PP / Desktop P | Модель операции (tool-requests): статусы `authorized\|awaiting_human\|running\|completed\|failed\|denied\|cancelled` (`desktop_execution.go:57–63`); Web `GET /v1/agent/operations` (`main.go:1991`) + `reconcile` (`main.go:2022`); Desktop `GET /v1/desktop/operations/{id}` (`execution_control.go:2342`) | `execution_control_test.go`, `desktop_execution_test.go` | Уровень 1/2 |
| E-04 | Состояние Target | PLATFORM | `GET /v1/desktop/execution-targets` (`desktop_registry.go:361`), `workspace.ExecutionTarget` (`workspace/executiontarget.go:65`) | `desktop_registry_test.go` | Уровень 3 |
| E-05 | Control Room | PLATFORM | `GET /v1/desktop/control-room` (`execution_room.go:123`), UI `desktop/ui/src/features/controlRoom` | `execution_room_test.go` | Уровень 3 |
| E-06 | Target Monitor | PLATFORM | `desktop/ui/src/features/liveView`, `localruntime/src/monitor.rs` (best-effort) | — | Уровень 3 |
| E-07 | Live Execution View | PLATFORM | `desktop/ui/src/features/liveView/LiveExecutionView.test.tsx` | тесты фичи | Уровень 3 |
| E-08 | Локальный PTY | PLATFORM (с оговоркой) | Исполнение shell — pipes + killpg, PTY-эмуляции нет (`desktop/QA-REPORT.md §8.1`, `localruntime/src/executor/shell.rs`) | `cancel_kills_long_running_command` | Уровень 3; честно: PTY не реализован |
| E-09 | Локальные процессы | PLATFORM | `localruntime/src/executor/{shell,docker,compose,files,http}.rs` | `localruntime`-тесты | Уровень 3 |
| E-10 | Docker/Compose | PLATFORM | `executor/compose.rs`, `executor/docker.rs` | `compose.rs`-тесты | Уровень 3 |
| E-11 | Emergency Stop Target | PLATFORM | `POST /v1/desktop/targets/{id}/emergency-stop` (`execution_control.go:2677`) + pause (`:2703`) | `execution_control_test.go` | Уровень 3; runtime enforcement — ECP-тесты |
| E-12 | Изменения файлов | PLATFORM | `desktop/ui/src/features/liveView/ChangesView.tsx` | — | Уровень 3 |
| E-13 | Сетевая активность | PLATFORM (best-effort) | `localruntime/src/monitor.rs` (сеть в пределах телеметрии ОС) | — | Уровень 3 |
| E-14 | Вмешательства в Run | Desktop P / Web PP | Модель `workspace.Intervention` (`workspace/intervention.go:84`, статусы `plan_updated\|applied\|failed\|expired\|cancelled`); API `POST /v1/desktop/interventions` + acknowledge/cancel (`execution_control.go:1989/2089/2178`), идемпотентность по `InterventionID` (`RunControlSignal`, `kernel/agent/workflow.go`); Web — статусы/отмена через операции | `intervention_test.go`, `execution_control_test.go` | Уровень 1 (семантика) + 3 (Control Room) |

## 4.9. Notifications и Background Runs

| ID | Сценарий | Статус | Доказательства | Тест | Вывод |
|---|---|---|---|---|---|
| N-01 | Уведомление о завершении | Desktop P / Web PP (VERIFY) | Desktop: нативные `src-tauri/src/notifications.rs` (`show_native`, do-not-disturb/origin-фильтры) + `desktop_notify.go:183/205/149`; Web: событие видно в ленте/инбоксе, браузерных уведомлений нет | `desktop_notify_test.go` | Уровень 2/3: Web-канал — платформенный |
| N-02 | Уведомление о HITL | Desktop P / Web PP | Desktop: Waiting for Me + tray-сводка (`tray.rs:178`, счётчик `pending_decisions`); Web: список human-requests (`main.go:7752`) | `desktop_notify_test.go` | Уровень 1 (событие) + 3 (доставка) |
| N-03 | Уведомление об ошибке | Desktop P / Web PP | `features/alerts/AlertsScreen.tsx`, `GET /v1/desktop/alerts` (`execution_alerts.go:2105`); переход к Run — N-06 | `execution_alerts_test.go` | Уровень 1/3 |
| N-04 | Активный Run в фоне | P | Run живёт на сервере независимо от клиента (Temporal-workflow); Desktop: фоновые раны `GET /v1/desktop/agent-runs` (`desktop_agentruns.go:109`); Web `AgentRuns.tsx` | `desktop_agentruns_test.go` | Уровень 1 |
| N-05 | Список фоновых Run | Web P / Desktop P — **в работе** (полировка) | Web `AgentRuns.tsx`; Desktop `features/controlRoom/RunRow.tsx`, Background Runs Panel | — | Уровень 1/2, P1 |
| N-06 | Переход из уведомления | Desktop P / Web P (deep-links) — **в работе** | Desktop: действия tray/уведомлений (`tray.rs:297 init`); Web: deep-links `?run=` (`Workspace.tsx:2740–2820`) | — | Уровень 1, P1 |
| N-07 | Работа после закрытия окна | Web PLATFORM / Desktop P | Desktop: `CloseRequested → hide()` — приложение живёт в tray (`desktop/src-tauri/src/lib.rs:23–25`), Quick Panel (`tray.rs`); Web — вкладка браузера | — | Уровень 3: политика жизненного цикла Desktop определена |

---

## Подтверждённые расхождения (сводка)

Функциональные GAP (уровень 1, требуют выравнивания):

1. **C-04/R-05** — Desktop не различает «сообщение» и «инструкцию активному Run»
   (`add_run_instruction`); Web различает (`appendRunNote` → `POST /v1/agent/runs/{id}/note`).
2. **R-04** — продолжение прерванного Run (PriorTail) есть только в Web.
3. **R-06** — семантика cancel_turn в Desktop не эквивалентна Web (`cancelConversationTurn`).
4. **R-10/R-11** — восстановление активного Run после reconnect/перезапуска в Desktop
   требует доводки (серверная семантика resume/gap готова).
5. **A-02..A-05** — множественные вложения и полное управление ими только в Web.
6. **P-01..P-04** — Plan/Delegation UI в Desktop частичный.
7. **C-10** — разные правила жизненного цикла диалогов (hard-delete vs hide).
8. **S-07** — клиентский дедуп событий по event_id вынесен в shared (в работе).
9. **H-07/H-09** — отображение устаревших HITL-запросов в клиентах (в работе).

Платформенные различия (уровень 2/3, не дефекты): транспорт потоков (SSE vs WS-`token_stream`),
E-04..E-13 (Control Room/Target Monitor/Local Runtime/PTY/Docker/emergency-stop/file changes/сеть),
уведомления (браузерные vs нативные + tray), N-07 (жизненный цикл окна).

## Gap Backlog

Приоритеты — §9 ТЗ. Статус «в работе» — паритетный раунд (см. примечание в шапке).

### P0 — критический функциональный паритет

| # | Пробел | Строки | Статус |
|---|---|---|---|
| 1 | Единая семантика Run Lifecycle (словарь статусов в shared) | R-02 | в работе (shared/web); серверный словарь закреплён `TestContractRunAndOperationStatusVocabulary` |
| 2 | Отдельная операция `add_run_instruction` в Desktop | C-04, R-05 | в работе (desktop) |
| 3 | Эквивалентное продолжение прерванного Run в Desktop | R-04 | в работе (desktop) |
| 4 | Единая семантика cancel_turn / stop_run в Desktop | R-06 | в работе (desktop) |
| 5 | Восстановление активного Run после reconnect (Desktop) | R-10 | в работе (desktop) |
| 6 | Восстановление состояния после перезапуска Desktop | R-11 | в работе (desktop) |
| 7 | Согласованная обработка HITL (устаревание в клиентах) | H-07, H-09 | в работе (shared/web); сервер закрыт 409-guard'ом |
| 8 | Единая модель событий и дедупликация (клиентский дедуп) | S-07 | в работе (shared/web); журнал и WS-уровень закрыты |
| 9 | Кроссплатформенное продолжение работы с артефактами | AR-14, AR-07 | подтверждено сервером; сценарий T-08 в acceptance |
| 10 | Кроссплатформенные acceptance-тесты | все | T-01..T-10 оформлены в `docs/web-desktop-parity-acceptance.md`; серверная часть автоматизирована (`parity_test.go`) |

### P1 — полноценный пользовательский паритет

| # | Пробел | Строки | Статус |
|---|---|---|---|
| 1 | Множественные вложения в Desktop | A-02..A-05 | в работе (desktop) |
| 2 | Plan и Delegation UI в Desktop | P-01..P-04 | в работе (desktop) |
| 3 | Полное представление Run Activity (P-05/P-06 — ок) | P-02 | в работе (desktop) |
| 4 | Согласованный просмотр ошибок и диагностики | P-08, R-09 | частично; P-11 (Run Console) — PP |
| 5 | Навигация по Background Runs | N-05, N-06 | в работе (desktop) |
| 6 | Проверка сложных артефактов | AR-09..AR-13 | acceptance T-08 + обязательные документы §4.7 |
| 7 | Уведомления и переходы к Run | N-01..N-03 | Desktop P; Web — платформенный канал |
| 8 | Унификация ошибок и состояний соединения | S-10, A-06..A-08 | VERIFY-строки — runtime-проверка |

### P2 — качество и UX

| # | Пробел | Строки |
|---|---|---|
| 1 | Единые правила жизненного цикла диалогов | C-10 |
| 2 | Media Viewer | P-10 |
| 3 | Презентации в Desktop (или явный fallback) | P-09 |
| 4 | Оптимизация больших документов | AR-12 |
| 5 | Мелкие UI-паттерны (сворачивание трасс и т.п.) | P-07 |

### PLATFORM — вне паритетного backlog

E-04..E-13 (Control Room, Target Monitor, Live Execution View, локальный PTY (pipes-фолбэк),
локальные процессы, Docker/Compose, Emergency Stop, изменения файлов, сеть), нативные
уведомления и tray (N-01..N-03, N-07), браузерные сценарии Web. Каждый пункт имеет
собственные критерии качества (`desktop/QA-REPORT.md`, ECP-тесты `cmd/agent-kernel/execution_*_test.go`).

---

## Что закрыто тестами (Этап 5, серверная семантика)

`cmd/agent-kernel/parity_test.go` (+ `parity_fakes_test.go`) — см.
`docs/web-desktop-parity-acceptance.md` для матрицы «тест ↔ сценарий».
Прогон: `go test ./cmd/agent-kernel/ -run 'TestParity|TestContract' -skip TestRetriedBackgroundActivityAttachesWithoutRerunning`.
