# Этап 1. Исследование: Web vs Desktop, транспорт, контракты

Источник требований: `docs/desktop-ux-redesing.md`. Отчёт фиксирует фактическое состояние
обеих реализаций и интеграционные решения, необходимые для Этапов 2–4.

## 1. Сравнительная таблица функциональности

| Возможность | Web (`debugger/src`) | Desktop (`desktop/ui/src`) | Что необходимо сделать |
|---|---|---|---|
| Потоковая передача ответа | Настоящий SSE: токены `/v1/workspace/runs/{id}/tokens` (`Workspace.tsx:1630–1758`), журнал `/v1/workspace/runs/{id}/stream` (`journalStream.ts:35–95`), direct-turn `/v1/conversations/{cid}/messages/{mid}/stream` (`Workspace.tsx:864–998`); догон `?tail=1` + `stream.replayed`; backoff 1→30 с | **Опрос `list_dialog` раз в 5 с** (`DialogWorkspace.tsx:206–235`) + визуальный reveal по 3 символа/60 мс (`streaming.ts:33–48`); `appendDelta` — мёртвый код; ни SSE, ни WS в UI нет | Подключить живой поток событий (решение по транспорту — §4), убрать `startReveal` и опрос как основной механизм |
| Вызовы инструментов | Склейка `tool.started/completed/failed/blocked/requested/cancelled/denied` по `operation_id` (`ui-core/chat/timeline.ts:173–235`); аргументы, output, exit_code, статусы | Рендерит тот же `ChatToolRow` через `TimelineBlocks.tsx`, но события приходят опросом и смешаны с перепиской в одном `DialogMessage[]` (`api/types.ts:291–305`) | Раскрываемые tool-блоки по §5.2, поток событий, никаких JSON в ленте |
| Делегирование | `DelegationTree.tsx` (дерево дочерних ранов, вердикты), события `delegation.*` | В `buildTimeline` есть блок `delegation` (`timeline.ts:105–171`) — группировка по собеседнику | Оформить как блок истории работы со ссылками на дочерние операции |
| HITL | Полные карточки: варианты + свободный ввод, формы `HumanForm.tsx` (JSON-Schema subset), approvals, история решений, `operation_id`-матчинг (`Workspace.tsx:537–628, 1983–2065`) | Только Согласовать/Отклонить/Отложить + комментарий (`TimelineBlocks.tsx:50–108` → `decide_hitl`/`defer_hitl`); форм и запросов разрешений в ленте нет; полный набор — в разделе Waiting for Me | Привести карточки к §10: варианты, формы, разрешения, отложенное решение; решение остаётся в истории |
| Параллельные операции | Direct turns изолированы по `(convId, userMsgId)` (`Workspace.tsx:773–785`); раны per-conv; ограничение: один run-стрим на беседу (`Workspace.tsx:1057, 1332`) | Потоки per-задача, reveal независим, но **опрашивается только выбранный поток** (`DialogWorkspace.tsx:206–235`) | Независимые операции с собственной идентичностью (§7.1), живое обновление фоновых, остановка каждой отдельно |
| Вложения | `uploadFile` multipart, несколько файлов параллельно, чипы, частичный успех (`Workspace.tsx:1142–1163`) | Один файл за раз (`upload_chat_attachment`, `DialogWorkspace.tsx:332–345`), чипы | Несколько файлов, предпросмотр до отправки, удаление (§8.2) |
| Восстановление диалога | 3 слоя: localStorage + серверные chats + `messages?after_sequence=` + heal потерянных ранов (`Workspace.tsx:323–379, 1037–1059, 1259–1314`) | Кэш сообщений в памяти компонента (`DialogWorkspace.tsx:189–202`); переживают перезапуск только черновики (`drafts.ts`) | Серверная история с курсором, восстановление после перезапуска, позиция скролла |
| Отмена и продолжение | `cancelRun`, `cancelConversationTurn`, `continueRun` (PriorTail, `Workspace.tsx:2709–2731`), addendum в идущий ран (`appendRunNote`) | `cancel_agent_task`, остановка tool-запроса (`cancel_tool_request`); продолжения нет; сообщение во время run уходит обычным send | Остановка конкретной операции (§7.2), продолжение после ошибки, addendum — только по явному действию (§7) |
| Работа с артефактами | События `artifact.*` в ленте, preview в пузыре, страница `Artifacts.tsx`, версии, diff, согласование, замечания через `ui-core/document` | Полноценный `ArtifactsPanel.tsx` **вынесен в отдельный экран** (`features/artifacts/index.tsx`); в диалоге — чипы и модалка `ArtifactPreview` | Открытие из диалога без потери контекста (§11), рабочая поверхность вместо маленькой модалки, возврат на место |
| Навигация по диалогам | New chat с выбором агента, фильтр, сортировка по активности, удаление, scope по проекту, deep-links `?run=` на трассу (`Workspace.tsx:2740–2820`) | Список потоков: фильтры типов, окно 3 дня, бейджи статусов; без удаления/переименования; выбранный диалог не переживает перезапуск (`index.tsx:153`) | §3.2: поиск, контекстное меню, индикаторы работы/ожидания, восстановление выбора |

Дополнительно: Markdown в обеих реализациях общий (`ui-core/document`), но в Desktop
`design/Markdown.tsx` уже есть — вопрос только композиции и типографики (§4.4).

## 2. Подтверждённые проблемы из документа

1. **Не-стриминг** — подтверждено: `setInterval(loadDialog, 5000)` + `startReveal`
   (`DialogWorkspace.tsx:206–261`). Событийный протокол Tauri (`client.ts:15–66`) уже умеет
   батчи `events`/`execution_stream`, но в диалог не подключён.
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
