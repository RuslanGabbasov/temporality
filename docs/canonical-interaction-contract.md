# Canonical Interaction Contract

**Дата:** 2026-12-17 · **Commit-база:** `42042b6bb229fe445506f29104f0c2fcb4a57a7f`
**Основание:** `docs/web-desktop-parity.md` §5 (Этап 2). Контракт фиксирует фактические
серверные маршруты и модели commit-базы; каждый раздел содержит инварианты, проверяемые
тестами (`cmd/agent-kernel/parity_test.go`, существующие тесты пакета).

**Стороны:** Web (`debugger/`), Desktop (`desktop/ui` + `desktop/crates` + `desktop/src-tauri`),
Backend (`cmd/agent-kernel/` + `workspace/` + `observation/` + `kernel/agent/`).
**Принцип (§1.2):** сервер определяет жизненный цикл и состояние; клиенты — отображение и
платформенную композицию; ни один клиент не переопределяет смысл серверного состояния.

---

## 1. Общие сущности (§5.1)

Клиенты не создают конкурирующих моделей этих сущностей — они зеркалят серверные JSON-схемы.

| Сущность | Серверная модель | Идентичность / ключевые поля |
|---|---|---|
| `Conversation` | `workspace.Conversation` (`workspace/conversation.go:19`) | `id`; `last_message_sequence` — позиция истории; `status`, `owner_id`, `agent_id` |
| `ConversationMessage` | `workspace.ConversationMessage` (`workspace/conversation.go:35`) | `(conversation_id, sequence)` — упорядоченная история; `content`/`attachments` — JSON; `status` |
| `Run` | `workspace.Run` (`workspace/models.go:573`) | `id` (run_id); `status`; `task_id`/`project_id`; `answer`, `turns`, `error`; связь с Conversation — `workspace.ConversationTask` (`workspace/conversation.go:90`) |
| `RunEvent` | `observation.Event` (`observation/event.go`) | `event_id` (устойчивый), `source_id`; позиция — cursor `(occurred_at, received_at, source_id, event_id)` (`observation/cursor.go:10`); `context.run`/`context.operation_id` |
| `RunInstruction` | сигнал `kernel.user_note` → `agent.UserNote` (`kernel/agent/workflow.go:46, 645`) | `message_id`, `text`, `actor_id`; серверная поверхность — `POST /v1/agent/runs/{runID}/note` и `POST /v1/conversations/{id}/tasks/{taskID}/amend` (`conversationtasks.go:230`) |
| `ToolOperation` | события `tool.*`/`execution.*` + desktop tool-request (`cmd/agent-kernel/desktop_execution.go:104 desktopToolRequestView`) | `operation_id`; статусы: `authorized \| awaiting_human \| running \| completed \| failed \| denied \| cancelled` (`desktop_execution.go:57–63`) |
| `HITLRequest` | `workspace.HumanRequest` (`workspace/models.go:108`) | `id` (устойчивый); `status`: `pending \| delivered \| answered \| expired \| cancelled \| rejected` (`workspace/models.go:95–100`); `options`, `schema` (JSON-Schema формы), `deadline` (`expires_at`) |
| `Attachment` | `ConversationMessage.Attachments` (`workspace/conversation.go:44`) + загруженные файлы (`POST /v1/workspace/storage/projects/{id}/files`, `storagefiles.go:142`; desktop — `POST /v1/desktop/artifacts`, `desktop_artifacts.go:42`) | идентификатор файла/артефакта; состояние local → uploading → accepted (см. §6) |
| `Artifact` | `workspace.Artifact` (`workspace/artifacts.go:26`) | `id`; `status`: `draft \| in_review \| approved \| rejected`; `kind`: `reference \| work`; `version` (1-based); `content_hash` |
| `ArtifactVersion` | `workspace.ArtifactVersion` (`workspace/artifacts.go:706`) | `(artifact_id, version)`; approved-тела неизменяемы по версии |
| `ArtifactAnnotation` | `workspace.ArtifactAnnotation` (`workspace/artifactlifecycle.go:63`) | `id`; привязка `(artifact_id, version)` + `quote`/`start_offset`/`end_offset`; `kind`: `comment \| change \| approve \| reject`; `resolved` |
| `ExecutionTarget` | `workspace.ExecutionTarget` (`workspace/executiontarget.go:65`) | `id`, `type`/`adapter`, `trust_level`, `enabled`/`revoked_at`; `Usable()` — зарегистрирована и не отозвана |
| `Intervention` | `workspace.Intervention` (`workspace/intervention.go:84`) | `id`; `status`: `plan_updated \| applied \| failed \| expired \| cancelled`; `client_request_id` — идемпотентность; `applied_evidence`: `confirmed \| inferred` |

Словари событий: `observation/event.go` (типы `run.*`, `model.*`, `tool.*`, `human.*`,
`approval.*`, `delegation.*`, `plan.*`, `artifact.*`, `turn.*`, `execution.*`); терминальные
для Run — `observation.TerminalRunEventTypes` (`observation/store.go:97`).

## 2. Команды пользователя (§5.2)

Фактические API-маршруты commit-базы. Смысл операций различим и одинаков в двух клиентах.

| Команда | Назначение | Backend-маршрут(ы) | Сигнал/эффект |
|---|---|---|---|
| `send_message` | Сообщение в Conversation | `POST /v1/conversations/{id}/messages` (`conversations.go:913`); desktop-обёртка `POST /v1/desktop/messages` (`desktop_agents.go:178`) | создаёт `ConversationMessage`; запуск/инструкция решаются отдельно |
| `start_run` | Запуск нового Run | `POST /v1/workspace/tasks/{taskID}/runs` (`main.go:3772`); `POST /v1/agent/runs` (`main.go:1036`); desktop — через conversation launcher (`desktop_conversation.go:177`) | `run.started`; новая строка `workspace.Run` |
| `add_run_instruction` | Инструкция активному Run | `POST /v1/agent/runs/{runID}/note` (`main.go:1820`, тело `agent.UserNote`); conversation-вариант `POST /v1/conversations/{id}/tasks/{taskID}/amend` (`conversationtasks.go:230`) | сигнал `kernel.user_note`: append на ближайшей границе хода; **не создаёт новый Run**; терминальному Run — 409 |
| `continue_run` | Продолжение прерванного Run | `POST /v1/agent/runs/{runID}/nudge` (`nudge.go:67`, тело `agent.Nudge`); продолжение задачи — `POST /v1/conversations/{id}/tasks/{taskID}/amend`/`POST /v1/workspace/tasks/{taskID}/runs` (PriorTail) | сигнал `kernel.nudge` существующему workflow (retry зависшего хода); исчезнувший workflow лечится в `run.cancelled`; **дубликат Run не создаётся** |
| `cancel_turn` | Отмена текущего хода | `POST /v1/conversations/{id}/messages/{messageID}/cancel` (`conversations.go:894`) | прерывает ход; ответ `{cancelled: bool}` честен (false — ход уже не в полёте); **не терминален для Run** |
| `stop_run` | Остановка всего Run | `POST /v1/workspace/runs/{runID}/cancel` (`main.go:4033`) → `cancel_requested`; форс-стоп `POST /v1/agent/runs/{runID}/terminate` (`main.go:1719`) → `terminated`/`already_gone` + `run.cancelled`; desktop-операции `POST /v1/desktop/operations/{id}/stop` (`execution_control.go:2319`) | cancel — запрос отмены (workflow завершается сам); terminate — принудительно и терминально |
| `respond_to_hitl` | Ответ на HITL-запрос | Web: `POST /v1/agent/runs/{runID}/approval` (`main.go:1467`, тело `agent.Approval`); Desktop: `POST /v1/desktop/hitl/{id}/decision` (`desktop_hitl.go:148`, `desktopHitlDecision`) | решения: `approve \| reject \| narrow \| request_changes \| ask_agent \| grant_scoped_permission \| revoke_permission \| defer` (`desktop_hitl.go:38`); закрытие строки `human_request` + сигнал workflow (approve/reject) |
| `open_artifact` | Открыть артефакт и версию | `GET /v1/workspace/artifacts/{artifactID}` (`main.go:6852`), `GET …/versions` (`artifactlifecycle.go:355`), `GET …/revision` (`artifactlifecycle.go:370`); desktop `GET /v1/desktop/artifacts/{id}` (`desktop_artifacts.go:112`) | чтение; версия фиксируется в запросе |
| `update_artifact` | Сохранить изменения | Web `PUT /v1/workspace/artifacts/{artifactID}` (`main.go:6877`), `POST …/revision` (`main.go:7010`); Desktop `PATCH /v1/desktop/artifacts/{id}` (`desktop_artifacts.go:147`) | `SaveArtifactEdit` (правка) или новая редакция (`SaveArtifactNewVersion`); аннотации — `POST …/annotations` (`artifactlifecycle.go:196`) |

Опционально-эквивалентные маршруты существуют в обоих клиентах; расхождение имен не является
дефектом, если смысл операций совпадает (§5.2 ТЗ).

## 3. Run Lifecycle

Состояния Run: `started → running → (completed | failed | cancelled)`; в workspace-строке
встречаются `started`/`running` как живые (`workspace/store.go:783 SettleRunStatus`,
guard `status IN ('started','running')`), терминалы — `completed|failed|cancelled`
(`workspace/store.go:797 SettleRunCancelled`, терминал не откатывается).

Инварианты:

- **RL-1.** Терминальность Run определяется только `observation.TerminalRunEventTypes` =
  `run.completed | run.failed | run.cancelled` (`observation/store.go:97`). События хода,
  операции, модели и HITL не закрывают Run.
  Тест: `parity_test.go::TestContractRunAndOperationStatusVocabulary`, `TestParityCancelTurnIsNotRunStop`.
- **RL-2.** Словарь статусов един для всех клиентов: `running|completed|failed|cancelled`.
  Temporal-состояния сводятся к нему `workflowStatusName` (`main.go:9236`), desktop-фолд —
  `desktopRunStatuses` (`desktop_agentruns.go:280`).
  Тест: `TestContractRunAndOperationStatusVocabulary`.
- **RL-3.** `continue_run`/`add_run_instruction` никогда не создают новый Run: nudge —
  сигнал существующему workflow (`nudge.go:103–125`), note — сигнал `kernel.user_note`.
  Новый Run — только `start_run`.
  Тест: `TestParityNudgeContinuesWithoutNewRun`.
- **RL-4.** Продолжение исчезнувшего workflow идемпотентно: детерминированный
  `event_id = run-nudge/{runID}/gone`, один терминальный `run.cancelled`, статус settle-ится
  один раз, повтор — тот же структурированный ответ `already_gone`.
  Тест: `TestParityContinueHealIsIdempotent` (`nudge_test.go::TestNudgeHealIsIdempotent`).
- **RL-5.** `cancel_turn` ≠ `stop_run`: cancel не пишет терминальных `run.*`; stop пишет
  `run.cancelled` (terminate) либо приводит к нему через workflow (cancel).
  Тест: `TestParityCancelTurnIsNotRunStop`; ответы `cancel_requested` vs `terminated` —
  `temporalrpc_test.go`.
- **RL-6.** Остановленный Run не влияет на соседние Run (изоляция по `run_id`).
  Тест: `TestParityCancelTurnIsNotRunStop` (run-2 жив после stop run-1).

## 4. Conversation Interaction

Инварианты:

- **CI-1.** История — упорядоченный поток `ConversationMessage` с монотонным `sequence`;
  догон — `GET /v1/conversations/{id}/messages?after_sequence=` (`conversations.go:766`).
- **CI-2.** Три операции различимы на уровне API: сообщение (`send_message`), инструкция
  активному Run (`add_run_instruction`), запуск (`start_run`). Отправка сообщения в диалог
  с активным Run не означает его продолжение (критическое требование §4.1).
- **CI-3.** Связь «сообщение → задача/Run» серверная: `ConversationTask`
  (`workspace/conversation.go:90`, `POST /v1/conversations/{id}/tasks`, `conversations.go:818`).
- **CI-4.** Продолжение/амендмент выполняется на СУЩЕСТВУЮЩЕЙ задаче: «a follow-up run on
  the SAME task … never a new task and never a hijack of an unrelated one»
  (`conversationtasks.go:227–230`).
- **CI-5.** Отмена хода честна: `{cancelled: false}`, если ход уже не в полёте
  (`workspaceApi.ts:1750`, `conversations.go:894`).

## 5. Event Recovery

Модель: `observation.Event` + cursor `(occurred_at, received_at, source_id, event_id)`
(`observation/cursor.go:17–48`). Транспорты: Web — SSE (`/v1/workspace/runs/{id}/stream`,
`tail=1`), Desktop — WS `/v1/desktop/events` (`hello/subscribe/ack/resume/ping`).

Инварианты:

- **ER-1.** У события устойчивый `event_id`; повторная доставка того же события в журнал —
  идемпотентный no-op (дедуп по `(source_id, event_id)`: `observation/postgres/store.go:200`,
  `observation/memory/store.go:77`); другое содержимое под тем же ключом — типизированный
  `observation.ErrConflict`, не перезапись.
  Тест: `TestParityJournalRedeliveryIsDeduplicated`.
- **ER-2.** Чтение строго после курсора: `AfterCursor` детерминированно разрешает tie
  по `(source_id, event_id)`; догон по цепочке `next_cursor` не теряет и не дублирует
  события.
  Тест: `TestParityEventRecoveryAfterCursorIsLossless`.
- **ER-3.** Resume после известной позиции доставляет пропущенные события ровно один раз за
  resume, по порядку; повторный resume детерминирован и неизменяем (дубли безопасны —
  клиент дедуплицирует по `event_id`).
  Тест: `TestParityWSResumeDeliversMissedEventsExactlyOnce`,
  `desktop_events_test.go::TestDesktopEventsResumeFromCursor`.
- **ER-4.** Retention-разрыв (курсор раньше живого начала журнала) или невалидный курсор —
  `gap`-пачка с новым курсором; клиент обязан перезапросить снимок состояния
  (`desktop_events.go:375–409`, `GET /v1/desktop/state`). Никаких «догадок» о потерянном.
  Тест: `desktop_events_test.go::TestDesktopEventsGap*`.
- **ER-5.** События разных Run не смешиваются: фильтрация по `context.run`, изоляция
  token-потоков по `run_id` (`desktop_events.go:702–768`).
- **ER-6.** Доставка дедуплицируется на WS-уровне между журналом и шиной по `event_id`
  (`desktopSeenSet`, `desktop_events.go:1009`); журнал — истина для журнальных событий.
  Тест: `desktop_events_test.go::TestDesktopEventsDedupByID`.
- **ER-7.** Клиентский дедуп по `event_id` обязателен (повторная доставка не должна
  повторять UI-эффекты) — реализуется в shared-ядре (паритетный раунд).

## 6. HITL

Инварианты:

- **HL-1.** У запроса устойчивый ID (`HumanRequest.ID`); источник истины — строка
  `human_request` на сервере.
- **HL-2.** Повторная отправка решения безопасна: закрытый запрос принимает только
  типизированный отказ 409 (`{"error": "the request is already …"}`), эффекты (approval-сигнал,
  `hitl.verdict.recorded`, аудит) применяются ровно один раз.
  Тест: `TestParityHitlResubmitIsSafe`, `desktop_hitl_test.go::TestDesktopHitlDecisionRepeatIsConflict`.
- **HL-3.** Устаревший запрос (answered/expired/cancelled/rejected) не принимает ни одного
  решения, включая `defer`; состояние не перетирается.
  Тест: `TestParityHitlStaleDecisionIsTypedException`.
- **HL-4.** Гонка закрытия (строка закрылась между проверкой и записью) возвращает 409 и не
  применяет проигравшее решение (guard `transitioned` в `workspace.AnswerHumanRequest`,
  `desktop_hitl.go:276–280`).
  Тест: `TestParityHitlCloseRaceRefusesSecondSubmit`.
- **HL-5.** `defer` ничего не разрешает: строка остаётся открытой, вердикт не журналируется,
  ответ несёт `deadline` (`desktop_hitl.go:200–223`).
  Тест: `desktop_hitl_test.go::TestDesktopHitlDecisionDeferDoesNotResolve`.
- **HL-6.** Сбой доставки решения в workflow не закрывает запрос (409, запрос открыт — повтор
  безопасен) (`desktop_hitl.go:231–239`).
  Тест: `desktop_hitl_test.go::TestDesktopHitlDecisionHookFailureKeepsRequestOpen`.
- **HL-7.** Статусы запроса едины: `pending|delivered` — открыт, остальное — закрыт;
  маппинг в UI-состояния (`desktopHitlState`, `desktop_hitl.go:382`) тотален.
  Тест: `TestContractRunAndOperationStatusVocabulary`.
- **HL-8.** Решения о полномочиях (`grant_scoped_permission|revoke_permission|narrow`)
  управляют Mandate и требуют `PermManageMandate`; остальные — `PermSendInstruction`
  (`desktopHitlDecisionPermission`, `desktop_hitl.go:167`).
  Тест: `TestContractRunAndOperationStatusVocabulary`.
- **HL-9.** История решений персистентна: `response`, `answered_by`, `answered_at`,
  вердикт-событие и аудит (`workspace.AuditHumanAnswered`).

## 7. Attachment Lifecycle

Состояния: **local → uploading → accepted (сервер подтвердил) → удалено/привязано к сообщению**.

Инварианты:

- **AL-1.** Вложение не считается отправленным до серверного подтверждения; привязка —
  `ConversationMessage.Attachments` (`workspace/conversation.go:44`) или `attachment_ids`
  (`SendMessageCommand`, `desktop/crates/protocol/src/api.rs:143`).
- **AL-2.** Ошибка загрузки локальна для конкретного файла (частичный успех не отменяет
  остальные): Web `Promise.allSettled` (`Workspace.tsx:1157`).
- **AL-3.** Множественный выбор — общий сценарий (Web реализован; Desktop — Gap Backlog P1,
  строка A-02).
- **AL-4.** Метаданные вложения (имя, тип, размер) переживают перенос между клиентами —
  серверное хранение, не локальный кэш.
- **AL-5.** Ограничения (размер/тип/количество) должны быть едиными — на commit-базе явно не
  зафиксированы; фиксируются этим контрактом как открытый пункт (Gap Backlog P1, A-07).

## 8. Artifact Lifecycle

Состояния версии: `draft → in_review → approved | rejected` (+ `deprecated`,
`return-to-draft`); approved-тела неизменяемы на версию.

Инварианты:

- **AR-1.** Идентичность артефакта и версии серверная: ссылка между клиентами ведёт на один
  `artifact_id` и одну версию (`workspace/artifacts.go:706`).
- **AR-2.** Сохранение создаёт либо правку редакции (`SaveArtifactEdit`/`POST …/revision`), либо
  новую версию (`SaveArtifactNewVersion`); последовательность версий едина
  (`GET …/versions`, `artifactlifecycle.go:355`).
- **AR-3.** Аннотации привязаны к версии и фрагменту (`quote`/offsets, лимит 8192 байт,
  `workspace/artifactlifecycle.go:89`); создание/удаление/resolve — серверные маршруты
  (`artifactlifecycle.go:196/216`, `desktop_teamos.go:2700`).
- **AR-4.** Документ, созданный/отредактированный в одном клиенте, открывается и продолжает
  редактироваться в другом без потери содержимого, структуры, версий и аннотаций
  (acceptance T-08).
- **AR-5.** Удаление артефакта защищено ссылками (guard `ArtifactReferencedBy`).

## 9. Error Model

Формы отказов сервера (commit-база):

| Форма | Когда | Пример |
|---|---|---|
| `{"error": "<message>"}` + статус | общие отказы (`writeError`, `main.go:9385`) | 409 `the request is already decided` (HL-2) |
| `{"run_id": …, "error": …}` 409 | nudge не дошёл до workflow, run жив (`nudge.go:111`) | «the nudge could not reach the run's workflow…» |
| `{"run_id": …, "status": "already_gone"}` 200 | heal исчезнувшего workflow (`nudge.go:147`, `main.go:1791`) | идемпотентный исход |
| `{"cancelled": false}` 200 | cancel_turn, ход уже не в полёте (`conversations.go:909`) | честный отказ, не ошибка |
| 503 `temporal rpc timeout: …` | дедлайн RPC (`temporalRPC`, R1) | не путать с 409 |

Инварианты:

- **EM-1.** Клиент не получает сырых transport/RPC-текстов: стабильные человекочитаемые
  сообщения (`nudge.go:108–114`; тест `nudge_test.go::TestNudgeSignalFailureIsStructured`).
- **EM-2.** Устаревшие/повторные команды безопасны и отвечают типизированно (409/404/422),
  не изменяя состояние.
- **EM-3.** Ошибка формы (422, напр. `narrow` без полей) не закрывает запрос и не меняет
  состояние (`desktop_hitl.go:254–259`; тест `desktop_hitl_test.go::TestDesktopHitlDecisionValidationAndAccess`).
- **EM-4.** Ошибки аутентификации/прав: 401 (нет пользователя), 403 (чужой запрос/недостаточно
  прав) — `allowPermission`, `desktopHitlAddressedTo` (`desktop_hitl.go:185–188`).

## 10. Connection State

Состояния соединения клиента (уровень 1 — семантика, уровень 2 — транспорт):

- **CS-1.** Состояние соединения отделено от состояния Run: потеря соединения не останавливает
  Run (§5.3). Web показывает `connected | reconnecting | disconnected`
  (`journalStream.ts:13–15`); Desktop — reconnect backoff + `resync`
  (`desktop/crates/core/src/connection.rs`).
- **CS-2.** Переустановка соединения не запускает Run повторно: восстановление — только чтение
  (resume/tail/snapshot) (RL-3, ER-3).
- **CS-3.** Протокол версионируется: `hello {protocol_version}` → `hello_ack`/`version_mismatch`
  (`desktop_events.go:295–317`); несовместимость — явное закрытие, не деградация.
- **CS-4.** Keepalive обязателен для долгоживущих соединений (WS-ping,
  `desktop_events.go:231–241`); простоявший клиент не теряет подписку незаметно (S-10).
- **CS-5.** `ack` двигает позицию чтения только вперёд (`desktop_events.go:338–348`) —
  подтверждение не может откатить догон.

## 11. Разделение состояний (§5.3) и «сервер — источник истины» (§5.4)

Не смешиваются (каждый — отдельный жизненный цикл): Conversation, Run, ход ответа,
Tool Operation, соединение клиента, загрузка вложения, HITL-запрос.

Запрещено клиентам (**INV**):

- **INV-1.** самостоятельно переводить Run в завершённое состояние — терминал даёт только
  серверное событие (RL-1);
- **INV-2.** считать операцию отменённой после отправки команды — только по серверному
  ответу/событию (`cancel_requested` ≠ `cancelled`);
- **INV-3.** считать HITL подтверждённым до серверного ответа (HL-2; оптимистичный UI обязан
  откатываться по 409);
- **INV-4.** восстанавливать активность по локальному кэшу без сверки с сервером (CS-2,
  ER-4: gap → снимок состояния);
- **INV-5.** трактовать отсутствие события как доказательство отсутствия операции —
  единственный источник — журнал/снимок сервера.

## 12. Сводная таблица «инвариант → тест»

| Инвариант | Тест |
|---|---|
| RL-1, RL-2, HL-7, HL-8 | `parity_test.go::TestContractRunAndOperationStatusVocabulary` |
| RL-3 | `parity_test.go::TestParityNudgeContinuesWithoutNewRun` |
| RL-4 | `parity_test.go::TestParityContinueHealIsIdempotent`, `nudge_test.go::TestNudgeHealIsIdempotent` |
| RL-5, RL-6 | `parity_test.go::TestParityCancelTurnIsNotRunStop`, `temporalrpc_test.go` |
| HL-2 | `parity_test.go::TestParityHitlResubmitIsSafe` |
| HL-3 | `parity_test.go::TestParityHitlStaleDecisionIsTypedException` |
| HL-4 | `parity_test.go::TestParityHitlCloseRaceRefusesSecondSubmit` |
| HL-5, HL-6, EM-3 | `desktop_hitl_test.go` (defer / hook failure / validation) |
| ER-1 | `parity_test.go::TestParityJournalRedeliveryIsDeduplicated` |
| ER-2 | `parity_test.go::TestParityEventRecoveryAfterCursorIsLossless` |
| ER-3, CS-5 | `parity_test.go::TestParityWSResumeDeliversMissedEventsExactlyOnce` |
| ER-4 | `desktop_events_test.go::TestDesktopEventsGap*` |
| ER-6 | `desktop_events_test.go::TestDesktopEventsDedupByID` |
| EM-1 | `nudge_test.go::TestNudgeSignalFailureIsStructured` |

Прогон контурных тестов: `go test ./cmd/agent-kernel/ -run 'TestParity|TestContract'
-skip TestRetriedBackgroundActivityAttachesWithoutRerunning`.
