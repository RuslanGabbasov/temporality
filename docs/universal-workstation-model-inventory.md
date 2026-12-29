# Этап 0: инвентаризация существующего кода для ТЗ «Единая модель исполнения»

Карта компонентов к `docs/universal-workstation-model.md` §2.2. Здесь только
факты кода на commit `16042161`; план изменений — в конце.

## 1. Карта существующих компонентов (§2.2)

| Возможность | Существующий компонент | Что требуется изменить |
|---|---|---|
| **Workstation / Execution Target** | `workspace.ExecutionTarget` (`workspace/executiontarget.go`): типы `native`/`workstation`/`server`/`vm`/`container`, адаптеры `native`/`ssh`/`desktop-connector`/`windows`, `Enabled`/`RevokedAt`, `NodeID`, `HostUser`/`HostHome`. Методы `Usable()`, `SyncExecutionTargetLiveness` (сохраняет enabled/revoked), `ReinstateExecutionTarget` | Ничего новой сущности. Добавить производное **состояние доступности** (см. §3 ниже) в карточку агента |
| **Execution Workspace** | `workspace.ExecutionWorkspace`: `TargetID`, `RootPath`, `Kind`, `Settings`/`Access` (секреты — только ссылки) | Без изменений |
| **Mandate** | `workspace.Mandate` (`desktopmandate.go`): `RunID`/`TargetID`/`WorkspaceID`, статусный автомат, `CheckMandate`, `MandateEgressAllowed`, narrow | Без изменений. Контур `authorizeExecutionOperation` уже разрешает implicit-мандат для `native` и `workstation`, для `server`/`vm`/`container` требует явного (`execRequireNativeTarget`) |
| **WorkSession** | `workspace/sessions.go` + API `/v1/desktop/work-sessions`; в UI `desktop/ui/src/features/workspace/` | Без изменений. В промпт агента не входит — уже соответствует §3.1 |
| **Desktop Node (реестр узлов)** | `cmd/agent-kernel/desktop_nodes.go`: `desktop_execution_node` (persist), `POST /v1/desktop/nodes` (регистрация), `POST …/heartbeat`, `DELETE …/{id}` (отзыв), `POST …/{id}/reinstate`. Liveness: `desktopNodeStaleAfter = 2m`, читается при выдаче (`desktopNodeLiveness`) | Дополнить: событие перехода «недоступен» и «восстановлен» (сейчас только `registered`/`revoked`/`reinstated`); хранить `LastSeenAt` как источник истины доступности |
| **Состояния узла** | `connected`/`disconnected`/`revoked`/`unavailable` (узел) и `online`/`unavailable`/`disabled`/`revoked` (цель, `desktopTargetConnectionState`) | Привести к единому набору §15.4: `online`/`connecting`/`offline`/`degraded`/`disabled`/`revoked`. Wire-имена цели уже `online|offline|unavailable|disabled|revoked` в TS (`TargetConnectionState`) — «unavailable» → считать синонимом «offline», добавить `degraded` из `SecurityStatus != ok` |
| **Состояния цели (карточка агента)** | `executionTargetCard` (`execution_remote.go`): `id,name,type,adapter,trust_level,enabled,usable,node_id,capabilities,registered_at,host_user,host_home` | Добавить `availability` (то же множество, что в реестре Desktop) — §5.3 ТЗ |
| **Регистрация машины → цель** | `syncWorkstationTarget` (`desktop_registry.go`): `ws-<nodeID>`, adapter `desktop-connector`, дедупликация `supersedeDuplicateWorkstations`; `emitTargetEvent` (`registered`/`online`/`degraded`/`offline`/`revoked`) в поток execstream | Без изменений. Это и есть «Workstation Registry» — второго не нужно |
| **Tool Request мост** | `cmd/agent-kernel/desktop_execution.go`: `POST /v1/desktop/tool-requests` (+`/result`, `/cancel`, `/stream`), `GET /v1/desktop/execution` (WS). `workspace.DesktopToolRequest`, fenced-вставка `CreateToolRequestUnderMandate` | Без изменений протокола. Результат `workspace.DesktopToolResult` уже имеет `Status`/`Output`/`ResultData` — сюда кладётся структурированный `executor_unavailable` |
| **Мост локального исполнения (ядро)** | `cmd/agent-kernel/desktop_localexec.go`: `desktopLocalExec.runLocal` → `pickNode(ownerID)` (самый свежий узел владельца) → authorize → insert → `await` (poll 1s, pickup-timeout 30s) | **Главная правка.** (а) `pickNode` игнорирует `target.NodeID` — операция, адресованная цели `ws-A`, может исполниться на узле `B` (§6.3/§6.4); (б) отказ «not picked up» — текст, а не `executor_unavailable` (§7.3); (в) до создания запроса нет проверки доступности узла — запрос висит 30 с (§7.2) |
| **Единая поверхность execution.\*** | `kernel/agent/executiontools.go` (15 инструментов, `ExecutionCall`, `ParseExecutionToolCall`), `cmd/agent-kernel/execution_remote.go` (`RunRemoteTool` → `resolveTarget` → `authorizeTargetOperation` → `runOperation` → `runOnWorkstation`/`runOnSSH`/`execWindowsRun`) | `runOnWorkstation` передаёт в мост `OwnerID` вместо `target.NodeID` — исправить вместе с `pickNode`. `resolveTarget` уже отказывает для `disabled`/`revoked` — текст отказа привести к единой форме |
| **Локальные инструменты local_\*** | `kernel/agent/localexec.go` (`local_shell` + legacy `local_files`/…), `buildLocalExecTools` в ядре, `activities.go` → `LocalExec.RunLocalTool` | **Вторая главная правка.** Это параллельная группа инструментов для той же машины (запрещено §5.1/§15.2). План: `local_shell` остаётся как **алиас** одной и той же диспетчеризации через `execution.exec` с явным `target_id = ws-<node>`; директива `executionSurfaceDirective` («never use execution.exec for ws-…») удаляется, т.к. противоречит §5.1 |
| **Словарь операций** | `cmd/agent-kernel/executionops.go` (`execOpForTool`, `executionOperationForTool`), `agent.ExecutionToolOperation` | Без изменений |
| **Session Manager / SSH / Windows** | `execution_remote.go` (сессии, reconnect с backoff, `markDisconnected`), `execution_windowsadapter.go`, `execadapter` | Без изменений. `executionReconnectPolicy` — существующий механизм повторного подключения (переиспользуется для §8) |
| **Execution Control Plane / Interventions / Audit** | `execution_control.go`, `workspace/intervention.go`, `RecordAccessAudit` | Без изменений; использовать для аудита `executor_unavailable` |
| **События исполнения** | `observation/execstream`: `OperationRequested/Authorized/Denied/Failed/Timeout/Cancelled`, `TargetEvent(registered|online|offline|degraded|disabled|revoked)`, `emitExecutionEvent` | Добавить терминальное событие операции с `reason="executor_unavailable"` (тип уже есть: `OperationFailed`/`OperationTimeout` — используем `OperationFailed` с reason, без нового типа) |
| **Desktop Rust: регистрация/heartbeat** | `desktop/src-tauri/src/commands/connection.rs`: `bootstrap_after_connect` → `register_node`, `spawn_node_heartbeat` (45 s, прерывается при `status != Connected`), reconnect loop (`post_auth_connect`) | Регистрация уже идёт при каждом (пере)подключении → ядро видит `node_registered`/`online`. Дополнить: при `CoreEvent::Status(Connected)` после разрыва — повторная `register_node` (сейчас только после `connect_server`) |
| **Desktop Rust: автоисполнитель** | `desktop/src-tauri/src/commands/execution.rs`: `spawn_auto_executor` (опрос 5 s + wake по WS), `submit_result` (offline-очередь `QueuedMutation "tool_result"`) | Offline-очередь результата уже существует (§16.3 — «операция завершилась, подтверждение не дошло»). Результат после переподключения доедет — ядро принимает `/result` пока запрос не терминален |
| **Desktop UI: список сред** | `desktop/ui/src/features/environment/targetsApi.ts`, `surfaces.ts` (`baseSurfaces`: local + sandbox; `targetSurfaces` из реестра), `TerminalsView.tsx` (`connectionLabel`), `SettingsPanel.tsx` | Точечно: `baseSurfaces().local.online` сейчас всегда `true` — брать из состояния узла; компактное сообщение о блокировке (§14.3) |
| **Debugger (web)** | `debugger/src/ExecutionTargets.tsx` | Только если меняется wire-набор состояний |
| **Уведомления** | `kernel/agent/notify.go`, Telegram/Matrix драйверы; Desktop notifications (`crate::notifications`) | Без новой инфраструктуры. Агент уведомляет через существующий `notify` |
| **Метрики** | `execution_analytics.go`, `execution_alerts.go` | Дополнить счётчиками server/local операций и `executor_unavailable` |

## 2. Ключевые находки (что сейчас не соответствует ТЗ)

1. **Два интерфейса для одной машины.** `local_shell` (через `LocalExec`) и `execution.exec` с `target_id=ws-…` (через `RemoteExec`) — два разных пути к одному узлу. Директива в `conversations.go:71` и `mentions.go:244/250` закрепляет разделение. Нарушает §5.1 «единый интерфейс, без групп local.\*/remote.\*».
2. **Неявная маршрутизация.** `pickNode` выбирает «самый свежий узел владельца», а не узел цели. При двух машинах операция для `ws-A` может уйти на `B`. Нарушает §6.3/§6.4 (нет скрытого failover).
3. **Недоступность — не событие, а таймаут.** Узел offline → запрос создаётся, ждёт 30 s, возвращается текст «the desktop app did not pick up…». Нарушает §7.2/§7.3 (явный `executor_unavailable` сразу, структурированно).
4. **Нет событий offline/online узла.** `emitTargetEvent(offline)` есть только при отзыве/вытеснении; протухание heartbeat никого не уведомляет, `online` эмитится только при регистрации.
5. **Карточка цели без состояния доступности.** Агент не видит `availability` в `execution.targets.list/inspect`.
6. **`local_shell` исчезает из тира без узла** (`buildLocalExecTools` → nil). §5.4: инструменты не должны «молча пропадать».

## 3. План изменений по этапам §18

**Этап 1 (разделение + единый интерфейс).**
- `execution_remote.go`: `runOnWorkstation` передаёт `NodeID: target.NodeID`; `executionTargetCard` получает `availability`; `resolveTarget` — отказ недоступной цели до авторизации с кодом.
- `desktop_localexec.go`: `runLocal` принимает явный `nodeID`; проверка liveness узла **до** авторизации → структурный отказ `executor_unavailable` (JSON в тексте ошибки + `ResultData`), событие `OperationFailed(reason=executor_unavailable)`.
- `activities.go`: для `local_shell` — маршрутизация через тот же мост с `target_id` машины по умолчанию (алиас), а не отдельный исполнитель. Инструмент остаётся в тире всегда, при offline возвращает `executor_unavailable`.
- Удалить `executionSurfaceDirective`; обновить `renderExecutionSurfaceBlock` (`@env:local` → «use execution.exec with target_id from execution.targets.list where type=workstation»).

**Этап 2 (корректная потеря).** Пункт 3 выше + `OperationFailed` + аудит; `recoverDesktopExecRequests` — `running`-запросы узла, пропавшего > stale, закрывать `failed(reason=executor_unavailable)` вместо бесконечного ожидания. Неопределённый результат: статус `failed` с `output="outcome unknown: …"` — агент не повторяет автоматически (§16.3).

**Этап 3 (восстановление).** В `POST /nodes` (перерегистрация) и `heartbeat`: если предыдущее состояние было `unavailable` — эмитить `TargetEvent(online)` + `desktop event execution.node_restored`. Регистрация уже идемпотентна (`SyncExecutionTargetLiveness` сохраняет enabled/revoked). `handleToolRequestResult` уже принимает поздний результат. Desktop: повторная `register_node` при `Connected` после разрыва.

**Этап 4 (уведомления).** В тексте `executor_unavailable` агенту явно сказано уведомить пользователя через `notify`, если операция блокирует работу. Без нового канала.

**Этап 5 (Desktop UX).** `surfaces.ts`: `local.online` из `list_execution_nodes`; `TerminalsView` — компактное сообщение.

**Этап 6 (нагрузка).** Только измерения, без переноса.

## 4. Что НЕ создаётся (проверка §15.2)

Нет: `LocalExecutor`/`RemoteExecutor` как новых сущностей (существующие интерфейсы — лишь мосты), второго реестра workstation, новой регистрации, отдельного протокола локальных инструментов, нового планировщика, второй системы мандатов/уведомлений/трасс, синхронизации ФС.
