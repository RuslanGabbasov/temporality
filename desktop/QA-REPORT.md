# QA-приёмка Temporality Desktop (S11)

Дата: 2026-12-07. Зона: `desktop/` (Tauri 2 + Rust + React/TS).
ТЗ: `../docs/temporality-desktop.md` (§21 — критерии, §22 — метрики, §23 — ограничения, §18 — производительность).
План: `../docs/temporality-desktop-plan.md`.

Метод: сверка каждого пункта §21 с кодом/тестами/сборкой; ревью §23 на нарушения;
интеграционная сверка UI `invoke(...)` ↔ `#[tauri::command]`; проход ключевых сценариев как код
(state flows); аудит производительности (§18.1–18.2); точечные фиксы + регрессионные тесты.

Параллельно работал поток S10 (команды `tasks/inbox/calendar`, `lib.rs`, `crates/protocol`,
`crates/ext-runtime`, `ui/src/api/{types,mock}.ts`, `ui/src/features/myday/personal.ts`,
`mock-server/**`). Эти файлы не изменялись; найденные в них замечания вынесены в раздел 6.
Числа тестов в зоне S10 могли меняться во время QA — приведены на момент финального прогона.

Статусы: ✅ — обеспечен, ⚠️ — частично / с оговоркой, ❌ — не обеспечен.

---

## 1. Сверка с §21 (критерии приёмки)

### 21.1. Desktop

| Пункт | Статус | Где в коде | Что осталось |
|---|---|---|---|
| Работает на macOS | ✅ | `src-tauri/tauri.conf.json` (product `Temporality Desktop`, icons), сборка/тесты зелёные на macOS, `localruntime/node.rs::detect()` определяет `macos` | GUI-запуск .app в QA-сессии не выполнялся — рекомендуется smoke-запуск `cargo tauri dev`/`build` на целевой машине |
| Архитектура для Windows/Linux | ✅ | Tauri 2 (кроссплатформенный), `node.rs` детект ОС macos/windows/linux, tray/уведомления — через tauri API/плагины, без платформенных `#[cfg]`-разрывов | — |
| Запуск независимо от браузера | ✅ | Tauri webview: `tauri.conf.json` (`frontendDist: ../ui/dist`), `src-tauri/src/main.rs` | — |
| Авторизация и восстановление соединения | ✅ | `crates/core/src/auth.rs` (Credentials, Secure Storage vault), `crates/core/src/connection.rs` (handshake `perform_handshake`, reconnect backoff `delay(attempt, jitter)`, `resync`), `commands/connection.rs` (`connect_server`/`disconnect_server`), UI `ui/src/app/connection.ts` (offline-индикатор) | — |
| Получает события сервера | ✅ | `crates/core/src/transport.rs` (WebSocket `tokio-tungstenite`, outbound), EventRouter; `commands/connection.rs::ensure_forwarder` → событие `desktop://server-message`; UI `ui/src/api/client.ts::subscribe` | — |
| Показывает активность агентов | ✅ | `commands/agents.rs::list_agent_activity`, UI `features/agents/AgentActivityPanel.tsx` + `activityFilter.ts` | Данные — демо-стаб до серверной интеграции |
| Нативные уведомления | ✅ | `src-tauri/src/notifications.rs` (`init`, `show_native`, `native_allowed`, do-not-disturb/origin-фильтры), `tauri-plugin-notification` | — |
| Системный трей | ✅ | `src-tauri/src/tray.rs` (`init`, `set_summary`, `refresh`), подключён в `lib.rs` setup | — |

### 21.2. Personal OS

| Пункт | Статус | Где в коде | Что осталось |
|---|---|---|---|
| Создание и организация задач | ✅ | UI `features/myday/QuickAdd.tsx`, `quickInput.ts` (парсер дат/#проект/приоритета/оценки), `dayReducer.ts`; команды `commands/tasks.rs` (`create_task`/`update_task`) | — |
| Связь задач с проектами | ✅ | `CreateTaskCommand.project_id`, тег `#project` → `buildCreateTaskCmd`, `list_projects`, бейджи проектов (My Day/Inbox) | — |
| Просмотр календаря | ✅ | `features/calendar/`: Month/Week/Day/Agenda, `useCalendarData.ts`, `recurrence.ts` | — |
| Планирование временных блоков | ✅ | `features/calendar/store.ts` (`createTimeBlock`/`moveTimeBlock`, оптимистично + команда), `DayView.tsx` (drag & resize), `commands/calendar.rs` (`create_time_block`/`move_time_block`) | — |
| Видно конфликты | ✅ | `features/calendar/conflicts.ts` (`detectConflicts`, `mergeConflicts` — локальные + API `list_calendar_conflicts`), бейджи/список в `DayView.tsx` | — |
| Делегирование задач агентам | ⚠️ | UI полностью: `features/myday/index.tsx` (Delegation candidates, `delegate_task`), `features/inbox/index.tsx` (режим delegate); тип `DelegateTaskCommand` | `commands/tasks.rs::delegate_task` возвращает `Err("not implemented")` (заглушка, файл S10) — UI показывает ошибку и не ломается; нужна реализация при серверной интеграции |
| Рекомендации Supervisor | ✅ | `features/myday/suggestions.ts` (`deriveSupervisorCards`, fingerprint для suppress), `Recommendations.tsx` (apply/snooze/suppress), `resolve_planning_suggestion`; автономность — `AutonomyToggle`/`autonomy.ts` | — |
| Нет дублирования внешних задач | ⚠️ | Подсказки Supervisor `duplicate` (`features/inbox/triage.ts`, предупреждение в `InboxItemDetail.tsx`), связь задачи с источником `source_inbox_item_id` | Полноценная дедупликация — серверная (вне десктопа); в демо-стабах проверка только подсказками |

### 21.3. Agent Workspace

| Пункт | Статус | Где в коде | Что осталось |
|---|---|---|---|
| Быстрый диалог | ✅ | `features/agents/DialogWorkspace.tsx` (composer, потоки, автоскролл), `commands/agents.rs::send_message` | Ответы агентов — локальная заглушка до сервера (см. §7) |
| Независимые параллельные операции | ✅ | Per-thread `StreamState` (`features/agents/streaming.ts`, тесты), счётчик «N активных», независимое раскрытие потоков | — |
| Видно состояние агентов | ✅ | `features/agents/AgentActivityPanel.tsx`, `list_agent_tasks`, `list_agent_activity` | Данные — демо-стаб |
| Результаты связаны с задачами | ✅ | `Artifact.task_id`/`agent_task_id` (`crates/protocol/src/entities`), `DialogMessage.linked_task_ids`, карточки артефактов в `ArtifactsPanel.tsx` | В демо-стабах связи проставлены статически |
| Артефакты можно согласовывать | ✅ | `commands/agents.rs::review_artifact` (approve/reject/request_changes + активность), `ArtifactsPanel.tsx`, `artifactDiff.ts`, quick-действия Waiting for Me (`features/hitl/api.ts::reviewArtifactQuick`) | — |
| HITL в едином интерфейсе | ✅ | `features/hitl/` (Waiting for Me): `HitlRequestCard.tsx` — все 7 решений, `store.ts`, `aggregate.ts` | — |

### 21.4. Supervision

| Пункт | Статус | Где в коде | Что осталось |
|---|---|---|---|
| Каждая операция проверяется по мандату | ✅ | `crates/supervision/src/mandate.rs` (MandateCheck: активность, соответствие операции, scope), `decision.rs` — шаг 1 | — |
| Детерминированные запреты не обходятся LLM | ✅ | `decision.rs` (строгий порядок: политика безусловно первая; инвариант в заголовке модуля), `policy.rs::evaluate` (RuleEffect), `localruntime/policy.rs` (deny-by-default, повторная проверка ДО исполнения) | — |
| Независимые контролёры | ✅ | `reviewers.rs` (ReviewerReport, `analyze_disagreement`), `decision.rs` — шаг 2 | — |
| Классификация риска | ✅ | `risk.rs` (R0–R4), `protocol::supervision::RiskLevel`, UI-бейджи риска в HITL-карточках | — |
| Расхождения → доп. проверка/эскалация | ✅ | `decision.rs`: `REQUIRE_ADDITIONAL_REVIEW` при расхождении, `REQUIRE_HUMAN_APPROVAL` при неопределённости | — |
| Отсутствие ответа ≠ разрешение | ✅ | Инвариант `ReviewVerdict::NoResponse` (`decision.rs`), `hitl.rs::on_expiry`/`is_expired` (истечение не разрешает), тест `expired_request_is_not_approved`; зеркало в UI `features/hitl/logic.ts::resolveState` | — |
| Все решения сохраняются | ⚠️ | `audit.rs` (append-only журнал с проверкой целостности), `hitl.rs` (decisions + `policy_decision` в запросах), `localruntime/tool_request.rs` (payload hash) | Персистентность — in-memory до серверной интеграции (см. §7) |
| Проверяется фактическое исполнение | ✅ | `localruntime/src/monitor.rs` (процессы, файлы, сеть, ресурсы — best-effort), статусы жизненного цикла и `timeout_marks_failed_with_violation` (`session.rs`), Execution Panel | Мониторинг — best-effort на macOS (ограничение ОС) |
| Результаты проходят инспекцию до передачи агенту | ✅ | `supervision/src/inspect.rs` (маскирование секретов, prompt-injection, provenance, отделение данных от инструкций), `localruntime/src/inspect.rs`, тест `masks_secrets_before_handoff` | — |

### 21.5. Local Runtime

| Пункт | Статус | Где в коде | Что осталось |
|---|---|---|---|
| Узел регистрируется на сервере | ⚠️ | `localruntime/node.rs::detect()` (ОС, версия, доступные инструменты), `list_execution_nodes`, handshake `Hello` (`protocol/events.rs`); в mock-server есть `POST /v1/desktop/nodes.register` | Полный цикл регистрации — при серверной интеграции (в десктоп-стабах узел локальный) |
| Использует исходящее соединение | ✅ | `crates/core/src/transport.rs` (`connect_async`, WS-URL из `base_url`), входящих портов нет | — |
| Сервер не получает произвольный shell | ✅ | `localruntime/src/policy.rs` (deny-by-default, `shell_command_allowlist`, `shell_allow_arbitrary=false`, allowlist каталогов `executor/compose.rs::dir_allowed`), `RunLimits` | — |
| Tool Request — неизменяемые параметры | ✅ | `localruntime/src/tool_request.rs` (`compute_payload_hash`, state machine), тесты `validates_matching_hash`, `rejects_tampered_arguments` | — |
| Исполнение видно в Desktop | ✅ | `commands/execution.rs` (ExecutionStream-чанки → `desktop://server-message`), `features/execution/model.ts` (`applyStreamChunk`), `detail.tsx` (журнал stdout/stderr/status) | — |
| Поддерживается остановка | ✅ | `commands/execution.rs::cancel_tool_request`, `executor/shell.rs` (killpg-семантика), тест `cancel_kills_long_running_command` | — |
| Результат проходит проверку | ✅ | Повторная проверка политики ДО запуска (`session.rs`), инспекция результата (§17.3), статусы completed/failed/timeout с violation | — |
| Секреты маскируются | ✅ | Тест `masks_secrets_before_handoff` (`session.rs`), `inspect.rs` (RedactionReport), UI показывает `***redacted***` (`execution/detail.test.tsx`) | — |
| Операции связаны с исходной задачей | ✅ | `ToolRequest.task_id`/`saga_id`/`node_id`/`supervisor_context_id`, `ExecutionSession`, карточки в Execution Panel | — |
| Узел можно отключить и отозвать | ⚠️ | `disconnect_server`, `NodeConnectionState`/`NodeSecurityStatus` в модели узла, отзыв мандатов — `mock-server` `mandates.change` | Отзыв узла на сервере — операция серверной интеграции; в десктопе — отключение профиля |

### 21.6. Cockpit

| Пункт | Статус | Где в коде | Что осталось |
|---|---|---|---|
| Пользователь настраивает виджеты | ✅ | `features/cockpit/AddWidgetDialog.tsx` (каталог, интервалы, своё представление), `WidgetGrid.tsx` (drag/resize), `commands/cockpit.rs` (`save_widget`/`remove_widget`) | — |
| Виджеты работают независимо | ✅ | `widgetsReducer.ts` (изолированное состояние), `widgetData.ts` (обновление по интервалу виджета), `extensionEngine.ts` (изолированное вычисление выражений) | — |
| Ограниченная среда Rune | ✅ | `crates/ext-runtime/src/{lib,registry}.rs` (ExecEnv, resource_limits), UI `extensionEngine.ts` (`validateProgram`) + тесты | — |
| Расширения без неограниченного доступа | ✅ | `registry.rs`: capabilities = `approved ∩ requested_permissions`; `cockpit.rs::save_with_consent` — запрет self-grant (§11.4); согласие — только в диалоге установки (`AddWidgetDialog.tsx`, тест `AddWidgetDialog.test.ts`) | — |
| Пользователь может отзывать разрешения | ⚠️ | Модель отзыва готова: `cockpit.rs` (`revoke_capability`, revocations при удалении/сужении набора), `widgetsReducer.ts::revoke_capability` | Отдельный UI-контроль отзыва capability и команда `revoke_capability` не подключены (нужна регистрация в `lib.rs` — зона S10); рабочие пути: удаление виджета, повторное сохранение с урезанным набором |

Итог §21: ❌ — нет; ⚠️ — 6 пунктов (21.2.6, 21.2.8, 21.4.7, 21.5.1, 21.5.10, 21.6.5 — все связаны с незавершённой серверной интеграцией, не с дефектами UI); остальные ✅.

---

## 2. §23 — принципиальные архитектурные ограничения

| № | Ограничение | Статус | Доказательство |
|---|---|---|---|
| 1 | Desktop не источник истины для серверных задач/Saga/артефактов | ✅ | State Sync snapshot (`crates/core/src/state.rs`), серверные команды — единственный путь изменения; исключение — настройки интерфейса, разрешено §15.2 (`src-tauri/src/settings.rs`) |
| 2 | Personal OS не создаёт параллельную систему задач | ✅ | Задачи создаются/меняются только через `create_task`/`update_task` (контракт `crates/protocol/src/api.rs`); оптимистичный UI откатывается при отказе (`dayReducer.ts`) |
| 3 | Calendar не владелец обязательств | ✅ | `TimeBlock.task_id` ссылается на задачу (`CreateTimeBlockCommand`), блоки — проекция времени |
| 4 | Supervisor без неограниченных полномочий | ✅ | Рекомендации — только предложения: apply/snooze/suppress явным действием (`myday/index.tsx`), автономность ограничена тумблером (`autonomy.ts`) |
| 5 | LLM не механизм окончательной авторизации | ✅ | Авторизация — политика + человек: `decision.rs` (детерминированный порядок), `policy.rs`, HITL |
| 6 | Модели не заменяют детерминированные политики | ✅ | `policy.rs`/`mandate.rs` детерминированы и идут до оценок контролёров (`decision.rs`) |
| 7 | Локальная машина не удалённая песочница без ограничений | ✅ | `localruntime/policy.rs` (deny-by-default, allowlists), `RunLimits` (timeout, max_output_bytes), `tool_request.rs` (payload hash) |
| 8 | Нет подтверждения каждой низкорисковой операции | ✅ | Порог риска: R0–R2 авто в пределах мандата, R3+ → HITL (`risk.rs`, `hitl/logic.ts::isCritical`); человек видит только эскалации (Waiting for Me) |
| 9 | Rune без прямого доступа к ОС | ✅ | `ext-runtime` ExecEnv с capabilities и ресурсными лимитами; UI-расширения — выражения без доступа к ОС (`extensionEngine.ts`) |
| 10 | Серверные агенты не зависят от Desktop | ✅ | Десктоп — клиент протокола (Hello/Ack/Resume/Ping, `protocol/events.rs`); локальные стабы не влияют на серверную модель |
| 11 | Результаты инструментов — недоверенные данные | ✅ | `supervision/src/inspect.rs` (§17.3: маскирование, prompt-injection, provenance), `localruntime/src/inspect.rs` |
| 12 | Автономия ограничена конкретным мандатом | ✅ | `mandate.rs`: scope (agent/task/saga/workspace/node), лимиты, наследование «дочерний ≤ родителя» |

Нарушений §23 в коде не найдено. Все ⚠️ §21 объясняются незавершённой серверной интеграцией, а не архитектурными отклонениями.

---

## 3. Интеграционная сверка invoke ↔ tauri-команды

Конвенция имён аргументов Tauri 2: по умолчанию JS передаёт **camelCase**
(`agent_task_id` в Rust ↔ `agentTaskId` в JS); `#[tauri::command(rename_all = "snake_case")]`
требует **snake_case**. В таблице — фактические аргументы UI после сверки.

| Команда | Rust-сигнатура (арг.) | Конвенция | UI передаёт | Итог |
|---|---|---|---|---|
| `get_connection_status` | — | snake_case | — | ✅ |
| `get_server_profile`, `connect_server(profile)`, `disconnect_server`, `send_protocol_message(msg)` | `profile`, `msg` | snake_case | `profile`, `msg` | ✅ (connect/disconnect UI не вызывает — ручной профиль) |
| `get_settings`, `update_settings(settings)` | `settings` | snake_case | `settings` | ✅ |
| `get_notification_settings`, `update_notification_settings(settings)`, `mark_notification_read(notification_id)` | `settings`, `notification_id` | snake_case | `settings`, `notification_id` | ✅ |
| `list_tasks`, `create_task(cmd)`, `update_task(cmd)`, `delegate_task(cmd)` | `cmd` (структуры `api.rs` — snake_case поля) | snake_case | `cmd` с полями `task_id`, `project_id`, `due_at`, `estimate_minutes`, `source_inbox_item_id`… | ✅ |
| `list_projects`, `list_agents` | — | snake_case | — | ✅ |
| `list_inbox`, `create_inbox_item(text)`, `triage_inbox_item(item_id, action, task_id?)` | плоские аргументы | snake_case | `{item_id, action, task_id}` | ✅ |
| `list_calendar_events(from, to)`, `list_calendar_conflicts(day)`, `list_planning_suggestions(day)`, `resolve_planning_suggestion(id, action)` | плоские | snake_case | `{from,to}`, `{day}`, `{id,action}` | ✅ |
| `list_time_blocks(day?)`, `create_time_block(cmd)`, `move_time_block(block_id, start, end)` | плоские/`cmd` | snake_case | `{day}`, `{cmd}`, `{block_id, blockId, start, end}` (дубль ключа — лишний, но безвредный) | ✅ |
| `list_agent_tasks`, `list_agent_activity` | — | camelCase (дефолт) | — | ✅ |
| `list_dialog(agent_task_id)` | `agent_task_id` | camelCase | `{agentTaskId, agent_task_id}` — нужный ключ присутствует | ✅ |
| `send_message(cmd)`, `review_artifact(cmd)` | `cmd` (snake_case поля) | camelCase | `cmd` (`agent_task_id`, `attachment_ids`, `artifact_id`, `version_id`) | ✅ |
| `list_hitl_requests`, `decide_hitl(cmd)` | `cmd` (`HITLDecisionCommand.decision`) | camelCase | `{cmd: {decision}}`; `HITLDecision` — snake_case поля (`request_id`, `decided_by`, `decided_at`, `granted_mandate_id`, `requested_changes`) | ✅ |
| `defer_hitl(request_id)` | `request_id` | camelCase | `{requestId, request_id}` | ✅ |
| `list_execution_nodes`, `list_execution_sessions` | — | camelCase | — | ✅ |
| `execute_tool_request(request, human_decision)`, `cancel_tool_request(request_id)` | `request`, `human_decision`, `request_id` | camelCase | `{request, humanDecision}`, `{requestId}` | ✅ |
| `list_widgets`, `list_widget_suggestions` | — | camelCase | — | ✅ |
| `save_widget(spec, approved_capabilities)` | `spec` (serde `protocol/entities/widget.rs` совпадает с `ui/src/api/types.ts`), `approved_capabilities` | camelCase | `{spec, approvedCapabilities, approved_capabilities}` | ✅ |
| `remove_widget(widget_id)` | `widget_id` | camelCase | `{widgetId, widget_id}` | ✅ |
| `list_artifacts` | **команда отсутствует** | — | `agents/api.ts`, `hitl/api.ts` | ⚠️ фолбэк на демо-фикстуры (`agents/fixtures.ts`); см. §6 |
| `list_workspaces`, `list_goals` | **команды отсутствуют** | — | `cockpit/widgetData.ts` | ⚠️ фолбэк на пустые списки; см. §6 |

Выводы: несоответствий имён/типов аргументов нет; все вызовы корректны для своей конвенции.
Дубли camelCase+snake_case в ряде вызовов — избыточны, но безвредны (лишние ключи игнорируются).
`ui/src/api/mock.ts` реализует подмножество команд; отсутствующие (`save_widget`,
`remove_widget`, `send_message`, `review_artifact`, `create_time_block`, `move_time_block`,
`cancel_tool_request`, `execute_tool_request`, `list_widget_suggestions`, `list_artifacts`,
`list_workspaces`, `list_goals`, `get_server_profile`) — в UI везде обёрнуты try/catch с
локальным фолбэком: экраны деградируют мягко (проверено по всем call-site).

---

## 4. Сценарии как код (state flows)

| Сценарий | Итог | Комментарий |
|---|---|---|
| Quick-add → My Day | ✅ после фикса D2 | Оптимистичная вставка (`add_optimistic` → `confirm_add`/`fail_add`), парсер токенов, задача сразу в списках дня |
| Inbox-разбор → задача | ✅ после фикса D2/D5 | `createTaskFromTriage` (triage.ts): одна команда создания, частичные сбои шагов не отменяют задачу |
| Диалог с агентом → стриминг | ✅ после фикса D3 | Пользовательское сообщение оптимистично, ответ раскрывается потоком (`startReveal`/`revealStep`), независимые потоки по тредам |
| HITL-карточка → 7 решений → Waiting for Me | ✅ | Все 7 видов (`approve`, `reject`, `request_changes`, `ask_agent`, `grant_scoped_permission`, `revoke_permission`, `defer`) → `waitingStore.decide/defer` → `refresh()`; истечение срока не разрешает запрос (§8.5) — логика в `hitl/logic.ts`, зеркало Rust |
| Time block drag → конфликт | ✅ | `DayView.tsx` (move/resize) → `moveOccurrence` → `store.moveTimeBlock`; конфликты считаются локально + API (`conflicts.ts`), бейджи на блоках/событиях |
| Execution Panel → стоп/журнал | ✅ | `cancel_tool_request` (killpg), журнал stdout/stderr/status через `applyStreamChunk`, маскирование секретов в выводе |
| Cockpit → добавление виджета | ✅ после фикса D6 | Каталог → согласие на permissions → `save_widget` с фактически выданными capabilities; drag/resize, независимое обновление |

---

## 5. Производительность (§18.1–18.2)

- **Виртуализация списков** (§18.1): Inbox — `VirtualList` (`features/inbox/index.tsx`);
  My Day — после фикса D4 все три списка задач (Obligations, Later, Completed) переведены на
  `VirtualList` с адаптивной высотой `min(420, n × 64px)` и CSS-фиксацией высоты строки.
  Waiting for Me — ⚠️: сгруппированные карточки переменной высоты (HITL-карточки с модалками)
  несовместимы с фиксированной высотой строки `VirtualList` без редизайна; объёмы ограничены
  фильтром `needsAttention` (срок ≤24 ч или без движения). Оставлено как есть, зафиксировано здесь.
- **Тяжёлые операции не блокируют UI**: все команды Rust — async/снимки in-memory; исполнение —
  через mpsc-каналы и `tauri::async_runtime::spawn`; загрузки экранов — `Promise.all` с отменой
  по unmount. Синхронные команды — быстрые снимки памяти.
- **Busy-polling**: опрос подключения — 15 с + обновление по событиям (`app/connection.ts`);
  автообновление виджетов — не чаще 15 с (`cockpit/index.tsx`); часы — 60 с;
  тик стриминга — 60 мс **только при активных потоках** (после фикса D3 до фикса таймер
  работал постоянно, включая простой — нарушение «нагрузка CPU в простое» §18.2).
- Целевые показатели §18.1 (холодный старт 3 с, интерфейс 1 с, отклик 100 мс) — проектные
  цели, в QA не измерялись (требуют целевых конфигураций).

---

## 6. Дефекты и фиксы (S11)

| ID | Дефект | Файлы | Фикс | Тесты |
|---|---|---|---|---|
| D1 | Flaky cargo-тесты: `temp_dir()`/`temp_root()` строили каталоги по nanos-метке без счётчика — при параллельных тестах одного процесса имена совпадали, `fails_without_compose_file` находил `compose.yaml` соседнего теста и падал | `crates/localruntime/src/executor/compose.rs`, `executor/files.rs`, `session.rs` (тестовые хелперы) | Уникальные каталоги через атомарный счётчик (`{stamp}-{seq}`) | Существующие (68 localruntime теперь стабильны) |
| D2 | Quick-add и Inbox создавали задачу двумя вызовами (`create_task` + `update_task` для приоритета); при отказе второго вызова задача уже была создана, но UI удалял её из списка («Failed to create task») — задача-призрак | `ui/src/features/myday/quickInput.ts`, `QuickAdd.tsx`, `inbox/index.tsx` | Приоритет передаётся в `create_task` (поле есть в контракте) одним вызовом | `quickInput.test.ts` (+1) |
| D3 | Busy-polling: таймер визуального стриминга (60 мс) работал всегда, даже без активных потоков (§18.2) | `ui/src/features/agents/DialogWorkspace.tsx` | Тик запускается только при наличии потоков в фазе `streaming` | — (логика внутри компонента; контракт `streaming.ts` покрыт тестами) |
| D4 | Длинные списки My Day (весь бэклог unscheduled + история completed) не виртуализированы (§18.1); в `VirtualList` viewport не обновлялся при меняющейся числовой высоте | `ui/src/features/myday/index.tsx`, `myday.css`, `ui/src/design/VirtualList.tsx` | Списки переведены на `VirtualList` (строка 64 px, высота адаптивная); в `VirtualList` числовой `height` используется как viewport; строки фиксированной высоты (ellipsis заголовка) | — (математика окна покрыта `virtual.ts`-тестами) |
| D5 | Inbox: сбой шагов после создания задачи (delegate/triage) откатывал элемент и показывал «Failed to create task», хотя задача создана — потеря связи с задачей | `ui/src/features/inbox/triage.ts`, `inbox/index.tsx` | `createTaskFromTriage`: создание — фатальный шаг; сбои последующих шагов возвращаются как предупреждения, элемент помечается processed с `taskId` | `triage.test.ts` (+4) |
| D6 | Cockpit: согласованные в диалоге permissions не попадали в `spec.granted_capabilities` — расширение устанавливалось без одобренных возможностей, тумблеры согласия не действовали (§12.4) | `ui/src/features/cockpit/AddWidgetDialog.tsx` | Одобренные permissions включаются в `granted_capabilities` (registry выдаёт `approved ∩ requested`) | `AddWidgetDialog.test.ts` (новый, 3) |

Все фиксы точечные; рефакторинг и новые зависимости не вводились.

## 7. Дефекты/замечания в зоне S10 (не правились)

1. **Заглушка `delegate_task`** — `src-tauri/src/commands/tasks.rs:132-136` возвращает
   `Err("not implemented")`; аналогично `triage_inbox_item` и `create_inbox_item`
   (`commands/inbox.rs:10-24`). Следствие: разбор Inbox на боевом Tauri-бэке завершается
   ошибкой последнего шага (после D5 деградирует мягко — warning «not confirmed: triage sync»).
   Ожидаемо до серверной интеграции, но стоит зафиксировать в планах S10.
2. **`list_artifacts` не зарегистрирована** — UI вызывает её (`ui/src/features/agents/api.ts:37`,
   `ui/src/features/hitl/api.ts:33`), но команды нет ни в `commands/*`, ни в
   `invoke_handler` (`src-tauri/src/lib.rs:19-64`). Хранилище артефактов в
   `commands/agents.rs` есть (используется `review_artifact`) — достаточно добавить команду
   и одну строку регистрации. Сейчас UI использует демо-фикстуры (осознанно, см. комментарий
   `agents/fixtures.ts`), деградация мягкая. Аналогично не определены `list_workspaces` и
   `list_goals` (UI `cockpit/widgetData.ts:93-94` → пустые списки).
3. **`list_time_blocks` игнорирует `day`** — `commands/calendar.rs:55-63`
   (`let _ = day;`) возвращает все блоки; UI фильтрует по дню локально, функционально не
   ломается, но контракт команды вводит в заблуждение.
4. **`ui/src/api/mock.ts`** — реализует подмножество команд (см. §3); отсутствующие
   обрабатываются фолбэками UI, но для dev-стенда полезно расширить мок (например,
   `save_widget`/`send_message`) — решение за S10.

---

## 8. Открытые ограничения (из кода, до серверной интеграции)

1. **PTY-fallback**: `crates/localruntime/src/executor/shell.rs` — PTY-крейт не добавлялся
   (запрет новых зависимостей), исполнение shell идёт через pipes (stdout/stderr раздельно),
   без эмуляции терминала. Отмена — killpg-семантика.
2. **HTTP-only для HTTP-исполнителя и REST**: `crates/core/src/http.rs` — `HttpClient`
   принимает только `http://`; `https://` требует TLS-транспорта (ограничение S1).
   WS-события идут через `tokio-tungstenite` (`MaybeTlsStream`).
3. **In-memory stores**: задачи/инбокс/календарь/HITL/агенты/виджеты/уведомления в
   `src-tauri/src/commands/*` и `src-tauri/src/notifications.rs` живут в памяти процесса
   (сбрасываются при перезапуске). Настройки — на диске (`settings.rs`), секреты — в
   Secure Storage (`crates/core/src/auth.rs`). Источник истины — сервер (§2.2), стабы
   заменяются при интеграции.
4. **Заглушки команд**: `delegate_task`, `triage_inbox_item`, `create_inbox_item` →
   `Err("not implemented")` (см. §7.1).
5. **Ответы агентов — локальная заглушка**: `commands/agents.rs::send_message` фиксирует
   приём и возвращает заглушку; настоящий ответ придёт потоком событий сервера.
6. **Незарегистрированные команды**: `list_artifacts`/`list_workspaces`/`list_goals`
   (см. §7.2) — UI работает на фикстурах/пустых списках.
7. **Отзыв capabilities**: модель готова (`cockpit.rs`), но нет UI-контрола отзыва отдельной
   capability и команды `revoke_capability` (не зарегистрирована). Рабочие пути — удаление
   виджета и повторное сохранение с урезанным набором.
8. **Мониторинг исполнения — best-effort** (`localruntime/src/monitor.rs`): ограничения ОС.
9. **Метрики §22 и целевые показатели §18.1** не измерялись — продуктовые цели, требуют
   телеметрии и целевых конфигураций.

---

## 9. Результаты финальных проверок

Выполнено в `desktop/` и `desktop/ui/` после всех фиксов (см. README, раздел «Проверки»):

| Проверка | Результат |
|---|---|
| `cargo check --workspace` | ✅ |
| `cargo test --workspace` | ✅ 288 тестов (desktop-core 36, ext-runtime 55, localruntime 68, supervision 87, src-tauri 41 + 1 scenario); из них S10 параллельно добавил тесты в src-tauri |
| `npm run typecheck` | ✅ |
| `npx vitest run` | ✅ 309 тестов (294 до S11 + 8 регрессионных S11: triage 4, quickInput 1, AddWidgetDialog 3; +7 тестов из параллельного потока S10) |
| `npm run build` | ✅ (tsc + vite production) |
| `mock-server` `npm test` | ✅ (не менялся; прогнан для регрессии dev-стенда) |

---

## 10. Актуализация (2026-12-17)

**Дата:** 2026-12-17 · **Commit:** `42042b6bb229fe445506f29104f0c2fcb4a57a7f`.
История разделов 1–9 сохранена (состояние QA-сессии 2026-12-07). Ниже — сверка
зафиксированных тогда проблем с текущим кодом (`desktop/` + серверная интеграция
`cmd/agent-kernel/desktop_*`). Связанные документы: `docs/web-desktop-parity-audit.md`,
`docs/canonical-interaction-contract.md`.

### 10.1. Устранено в коде после отчёта

| № отчёта | Проблема (2026-12-07) | Фактическое состояние (commit-база) | Доказательство |
|---|---|---|---|
| §7.1 | Заглушки `delegate_task`/`triage_inbox_item`/`create_inbox_item` → `Err("not implemented")` | Устранено: команды серверные, с offline-очередью (`server::enqueue`) и локальным фолбэком | `src-tauri/src/commands/tasks.rs:259 delegate_task_via`, `commands/inbox.rs:41 create_inbox_item_via`; в `commands/*` заглушек «not implemented» нет |
| §7.2 | `list_artifacts`/`list_workspaces`/`list_goals` не зарегистрированы (UI на фикстурах) | Устранено: команды реализованы и зарегистрированы | `src-tauri/src/lib.rs:52–63`; `ui/src/api/mock.ts` (кейсы `list_artifacts`/`list_workspaces`/`list_goals`/`save_widget`) |
| §7.3 | `list_time_blocks` игнорирует `day` | Устранено: фильтрация по дню реализована | `src-tauri/src/commands/calendar.rs:106–117` (`list_time_blocks_via(state, day)`) |
| §8.2 | HTTP-only (`https://` не поддерживался) | Устранено: TLS/WSS реализованы (native-tls, строгая проверка; `TEMPORALITY_TLS_CA`/`TEMPORALITY_TLS_INSECURE`) | `crates/core/src/tls.rs`, `crates/core/src/http.rs:31–37` (тест `base_url_parsing_accepts_http_and_https`) |
| §8.3 | In-memory stores для задач/инбокса/календаря/HITL/агентов как источник данных | Устранено как источник истины: State Sync + REST `/v1/desktop/*` (`serverapi.rs`), снимки `state.rs`; локальные фолбэки — только офлайн-режим | `crates/core/src/serverapi.rs`, `src-tauri/src/commands/*` (`*_via` → api) |
| §8.5 | `send_message` — локальная заглушка, ответы агентов фиктивные | Устранено: `send_message_via` → `POST /v1/desktop/messages` (conversations + launcher); локальный фолбэк сохранён | `src-tauri/src/commands/agents.rs:304–321`, `cmd/agent-kernel/desktop_agents.go:178`, `desktop_conversation.go:177` |
| §8.6 | Незарегистрированные команды | Устранено (см. §7.2) | `lib.rs` |
| §21.1 «Показывает активность агентов», §21.3 «Видно состояние агентов» | Данные — демо-стаб | Устранено: данные серверные (`GET /v1/desktop/agent-runs[/{id}[/activity]]`, `desktop_agentruns.go:108`) | `crates/core/src/serverapi.rs:582–599` |
| §21.2.6 «Делегирование задач» | ⚠️ заглушка delegate_task | Устранено (см. §7.1) | `tasks.rs:259` |
| §3/§8.4 | Отсутствующие кейсы mock.ts | Частично устранено: mock.ts покрывает `save_widget`, `list_workspaces`, `list_goals`, `list_artifacts` | `ui/src/api/mock.ts:781, 848, 932` |

### 10.2. Остаётся открытым (подтверждено по коду)

| № отчёта | Проблема | Состояние |
|---|---|---|
| §8.1 | PTY-fallback: shell — pipes + killpg, PTY-эмуляции нет | Открыто (в `crates/localruntime` PTY-зависимости нет) |
| §8.7 | Отзыв отдельной capability: нет UI-контроля и команды `revoke_capability` | Открыто: команда не зарегистрирована в `lib.rs` |
| §8.8 | Мониторинг исполнения — best-effort (ограничения ОС) | Открыто (см. также строку E-13 паритет-аудита) |
| §8.9 | Метрики §22 и целевые показатели §18.1 не измерялись | Открыто |
| §5 (Waiting for Me, VirtualList) | Сгруппированные HITL-карточки не виртуализированы | Открыто (объёмы ограничены фильтром `needsAttention`) |

### 10.3. Примечания

1. Отчёт 2026-12-07 описывал desktop до полной серверной интеграции; фразы «демо-стаб»,
   «локальная заглушка», «in-memory» для серверных сущностей устарели и не должны
   использоваться как спецификация поведения без сверки с этим разделом.
2. Статусы S11-дефектов D1–D6 (§6) остаются в силе: фиксы не откатывались.
3. Параллельно идёт паритетный раунд (C-04/R-04..R-06/R-10/R-11/A-02..A-05/P-01..P-04/
   N-05..N-06) — его результаты меняют §21.3/§7.4-состояния диалогов и вложений;
   актуальные статусы — в `docs/web-desktop-parity-audit.md`.
