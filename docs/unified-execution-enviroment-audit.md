# Аудит механизмов исполнения под Unified Execution Environment

Основание: `docs/unified-execution-enviroment.md` — Этап 1 («провести аудит существующего
localruntime») и §14.9 (интеграция с существующими компонентами). Проведён до реализации,
чтобы новый слой строился поверх существующих механизмов, а не параллельно им (§20.13).

## 1. Карта компонентов

| Компонент | Файлы | Что делает | Соответствие документу |
|---|---|---|---|
| localruntime (Rust) | `desktop/crates/localruntime/src/`: policy.rs, session.rs, tool_request.rs, node.rs, monitor.rs, inspect.rs, executor/*.rs | Исполнение Tool Request на машине пользователя: локальная политика (deny-by-default), исполнители, отмена/таймауты, Result Inspection | Adapter + локальный Policy Engine + низовой слой Session |
| protocol (Rust) | `desktop/crates/protocol/src/{execution,mandate,hitl,supervision,api}.rs` | Контрактные типы: ToolRequest/ToolResult, ExecutionNode/ExecutionSession, Mandate/MandateScope/MandateLimits | Контракты модели §2/§6, частично совпадают |
| Desktop Connector (Tauri) | `desktop/src-tauri/src/{state,commands/execution}.rs`, `desktop/crates/core/src/serverapi.rs` | Регистрация узла, опрос очереди tool requests, автоисполнение, отправка результатов | Desktop Connector (§14.7) — есть |
| Desktop Gateway (Go) | `cmd/agent-kernel/desktop_{execution,nodes,mandate,hitl,localexec}.go` | HTTP-поверхность `/v1/desktop/*`; мост «инструмент → Tool Request» | Registry (узлы) + Mandate Service (CRUD) + часть Dispatcher |
| Хранилище | `workspace/desktopruntime.go`, `workspace/desktopmandate.go`, `workspace/models.go`, `workspace/audit.go`, `workspace/secrets.go` | Таблицы `desktop_execution_node`, `desktop_tool_request`, `desktop_mandate`, `human_request`, `access_audit_log`, секреты | Персистентность Registry/Mandate/Session/audit |
| Agent kernel | `kernel/agent/activities.go` (`RunTool` L1601), `workflow.go` (approval-цикл), `localexec.go`, `secrets.go` | Вызов инструмента → allowlist → исполнение (sandbox или local) → событие; HITL-циклы | Прообраз Unified Dispatcher — без Mandate |
| Sandbox runtime (встроенная среда) | `kernel/sandbox/*.go`, `cmd/agent-kernel/sandboxprofiles.go` | Docker-песочница `/workspace`, `/scratch`, `run_command`/файловые тулы, профили | Runtime Native Target |
| HITL | `desktop_hitl.go`, `main.go` (POST approval), `workflow.go` (`awaitApproval`), `notify.go` | `human_request`, решения пользователя, возобновление workflow | Каркас Mandate Request через Conversation (§7) |
| Секреты | `workspace/secrets.go` (AES-256-GCM), `kernel/agent/secrets.go` (SecretBroker), `main.go` (мастер-ключ) | Хранение, резолв в `SECRET_<NAME>` env на границе исполнения | Прообраз Credential Broker (§14.6) |
| События/аудит | `observation/*`, `desktop_emit.go`, `desktop_events.go`, `workspace/audit.go` | Журнал `temporality.event/1`, desktop-конверты, evidence-ссылки | Evidence Timeline (§12) — журналирование есть, Evidence Package нет |

## 2. Что уже реализовано

- §1/§5 — нет единой абстракции Target: `local_shell` и sandbox-`run_command` — разные инструменты.
- §2 — Target/Workspace как сущности отсутствуют (есть `ExecutionNode` и путь `RunInput.WorkspacePath`); Mandate есть (`desktop_mandate`) без привязки к Run/Target/Workspace; Session есть (`ExecutionSession`) — сессия Tool Request, не привязана к Mandate.
- §3 — Registry частично: `desktop_execution_node` (регистрация, heartbeat, revoke); нет Workspace/Disabled/Degraded/карточки.
- §4 — Desktop Connector есть; SSH/Windows-адаптеров и capability negotiation нет (кроме `available_tools`).
- §6 — частично: limits-карта, «дочерний не шире родителя», revoke, expiry; **enforcement отсутствует — исполнители мандаты не проверяют**.
- §7 — каркас полный (ask_human/request_approval → human_request → сигнал `kernel.approval`), нет структурированной карточки Mandate-запроса.
- §8 — серверная точка приёма с payload_hash/идемпотентностью/отменой есть; sandbox-инструменты идут в обход tool-request-механизма; `runLocal` пишет в хранилище мимо HTTP-валидации.
- §9 — SecretBroker резолвит секреты только в `run_command`; `local_shell` принимает `env` от модели (риск).
- §12 — события журналируются; Evidence Package (§12.4) не реализован.

## 3. Модель данных (существующая)

- `desktop_execution_node` (0052): id, owner_id, os, client_version, available_tools, security_status, registered_at, last_seen_at, revoked_at.
- `desktop_tool_request` (0052 + run_id в 0059): payload (request_id, user_id, node_id, tool_id/arguments/working_directory, project, operation_id, run_id, payload_hash, timeout...), lifecycle (status: authorized|awaiting_human|running|completed|failed|denied|cancelled), результат (output, result_data, redactions, provenance).
- `desktop_mandate` (0055 + поля 0061): id, user_id, scope_kind, scope_id, limits JSONB, issued_by, parent_id, **run_id/target_id/workspace_id/subject/status (0061)**, expires_at, revoked_at.
- `human_request` (0009+): источник истины HITL.
- Релевантные миграции: 0009, 0052, 0054, 0055, 0059, 0061 (execution targets + mandate binding).

## 4. Точки интеграции (путь «инструмент → проверка → исполнение → событие»)

1. Гейт согласования: `kernel/agent/workflow.go` — approvalRequired/autoApproved/policySafeTools, цикл `approval.requested` → сигнал `kernel.approval`.
2. Единая точка диспетчеризации: `kernel/agent/activities.go` `RunTool` L1601 — allowlist → `local_*` (L1629) или `run_command`/sandbox (L1651).
3. Мост локального исполнения: `cmd/agent-kernel/desktop_localexec.go` `runLocal` L124 — pickNode, payload_hash, **прямая вставка `runtime.InsertToolRequest`** в статусе authorized.
4. Серверный приём: `cmd/agent-kernel/desktop_execution.go` `handleToolRequestCreate` L1001 — сверка hash, проверка узла/владения/отзыва, идемпотентная вставка, события `tool.requested/authorized`, аудит.
5. Узел: `desktop/src-tauri/src/commands/execution.rs` — policy.evaluate, human-ветка, dispatch, Result Inspection, CancelToken.
6. Sandbox: `kernel/sandbox/docker.go`, профили `sandboxprofiles.go`.

**Место Unified Dispatcher**: обёртка обоих входов в `desktop_tool_request`
(`runLocal` L124 и `handleToolRequestCreate` L1001) единой функцией
«authorize & insert» с обязательной Mandate-проверкой + проведение
sandbox-операций через тот же контур как Native-адаптер.

## 5. Пробелы для Этапа 1

1. Execution Target / Workspace — **сделано** (модель `workspace/executiontarget.go`, миграция 0061).
2. Mandate Service поверх `desktop_mandate` — **сделано частично**: привязка Run/Target/Workspace + статус жизненного цикла + `CheckMandate` (Allow/AllowConstrained/RequireApproval/Deny) + `TransitionMandate`; осталось подключить к Dispatcher.
3. Unified Dispatcher — единая авторизация/вставка tool request + проверка мандата (следующий шаг).
4. Инструменты `execution.*` (§5.2) поверх того же моста; `local_shell`/`run_command` — deprecated-обёртки.
5. Привязка Session к Mandate/Target; отзыв мандата завершает сессии (сегодня revoke ничего не останавливает).
6. События mandate-жизненного цикла в тот же observation-журнал; Evidence Package — позже.

## 6. Риски

1. Auto-approve sandbox-инструментов — «постоянные полномочия без мандата» (§20.4): нужен implicit-мандат Native-таргета на Run либо явная фиксация политики.
2. Секреты vs `local_shell`: аргумент `env` модели проходит в процесс как есть — нужен Credential Broker (значения только на границе адаптера).
3. Два policy-контура (LocalPolicy на узле + approval-политика workflow): правило «Mandate ⊆ LocalPolicy», мандат не ослабляет локальную политику.
4. Двойной intake с разной валидацией (`runLocal` vs HTTP) — унифицировать.
5. `pickNode` — неявный «текущий компьютер» (§20.9): в новой модели — явный target_handle.
6. Отзыв мандата ≠ остановка операций (§6.4 п.6) — нужно завершение сессий/запросов.
7. Семантика HITL-мандата (options → allowed_resources) — перейти к структурированной карточке (§7.2).
8. `payload_hash` не покрывает mandate/target — продление мандата не должно ломать идемпотентность.
9. Два семейства событий HITL (`human.*` и `approval.*`) — унифицировать в Evidence Timeline.
10. Таймауты/лимиты (5 мин диалог-бюджет vs 600 с политики) — согласовать единые.
