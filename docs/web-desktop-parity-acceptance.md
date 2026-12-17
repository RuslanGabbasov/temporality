# Web/Desktop Parity — Acceptance Test Suite (T-01..T-10)

**Дата:** 2026-12-17 · **Commit-база:** `42042b6bb229fe445506f29104f0c2fcb4a57a7f`
**Основание:** `docs/web-desktop-parity.md` §7 (Этап 5 частично). Контракт:
`docs/canonical-interaction-contract.md`; подтверждённые статусы: `docs/web-desktop-parity-audit.md`.

Легенда колонки «Автоматизация»:
- **auto** — закрыто автоматическим тестом (ссылка);
- **manual** — требует ручного прогона в приложении/стенде;
- **hybrid** — серверная семантика автоматизирована, UI-часть ручная.

Статусы сценариев на commit-базе: большинство **не прогонялись end-to-end** (нет стендов
Web+Desktop+Temporal в этой сессии) — это честно отражено и не выдаётся за зелёный прогон.

---

## T-01. Начало работы в Web, продолжение в Desktop

**Шаги:** 1) в Web создать Conversation; 2) запустить Run; 3) дождаться событий и ответа
агента; 4) открыть тот же Conversation в Desktop; 5) проверить историю, состояние Run и
доступные действия; 6) продолжить работу; 7) вернуться в Web.

**Ожидаемый результат:** одинаковая история и состояние Run, возможность продолжения; нет
дублирования и потери сообщений; упоминания/ссылки на артефакты разрешаются одинаково (C-08/C-09).

| Проверка | Автоматизация | Ссылка |
|---|---|---|
| Единая серверная сущность Conversation/Run, история с cursor | auto | `cmd/agent-kernel/conversations_test.go`, `desktop_conversation_test.go` |
| Догон истории после переключения (без потерь/дублей) | auto | `parity_test.go::TestParityEventRecoveryAfterCursorIsLossless` |
| Порядок и состав сообщений одинаков в обоих клиентах | manual | — |
| Упоминания/ссылки: единый словарь разрешения | manual | — |

## T-02. Начало работы в Desktop, продолжение в Web

**Шаги:** зеркально T-01 (создать диалог и Run в Desktop, продолжить в Web).

**Ожидаемый результат:** локальные возможности Desktop (Local Runtime, Control Room) не
показываются в Web как доступные действия (§8.4), но общие результаты и артефакты доступны.

| Проверка | Автоматизация | Ссылка |
|---|---|---|
| Артефакты/версии, созданные в Desktop, открываются в Web | hybrid | сервер: `desktop_artifacts_test.go`, `artifactlifecycle_test.go`; UI — manual |
| Desktop-команды не прокидываются в Web | manual | платформенный уровень (§1.1 ур. 3) |

## T-03. Параллельные Run

**Шаги:** 1) запустить два независимых Run (один или разные диалоги); 2) получать события
одновременно; 3) переключаться между диалогами; 4) отправить отдельную инструкцию каждому
Run; 5) остановить один Run.

**Ожидаемый результат:** события/сообщения/статусы не смешиваются; второй Run продолжает
работу; инструкция адресна конкретному Run.

| Проверка | Автоматизация | Ссылка |
|---|---|---|
| Изоляция потоков событий и токенов по run_id | auto | `cmd/agent-kernel/desktop_tokens_test.go`, `desktop_events_test.go` (topic/visibility) |
| Остановка одного Run не трогает второй | auto | `parity_test.go::TestParityCancelTurnIsNotRunStop` (run-1/run-2) |
| Продолжение/инструкция не создают дубликат Run | auto | `parity_test.go::TestParityNudgeContinuesWithoutNewRun` |
| UI: адресность инструкции, независимые статусы | manual | C-05/R-12 |

## T-04. Reconnect во время активного Run

**Шаги:** 1) запустить длительную задачу; 2) прервать соединение клиента; 3) дождаться новых
событий на сервере; 4) восстановить соединение; 5) проверить историю.

**Ожидаемый результат:** клиент восстанавливает пропущенные события и актуальный статус без
повторного запуска Run.

| Проверка | Автоматизация | Ссылка |
|---|---|---|
| Resume после cursor: без потерь и дублей | auto | `parity_test.go::TestParityWSResumeDeliversMissedEventsExactlyOnce`, `desktop_events_test.go::TestDesktopEventsResumeFromCursor` |
| Retention-разрыв → gap + снимок состояния | auto | `desktop_events_test.go::TestDesktopEventsGapInvalidCursor/GapRetention` |
| Дедупликация повторной доставки | auto | `parity_test.go::TestParityJournalRedeliveryIsDeduplicated`, `desktop_events_test.go::TestDesktopEventsDedupByID` |
| Нет повторного запуска Run при reconnect | auto (сервер) | `parity_test.go::TestParityNudgeContinuesWithoutNewRun` (continue ≠ start); UI-часть — manual |
| Web: SSE reconnect + статус бейджа | hybrid | `debugger/src/journalStream.test.ts`; runtime — manual |

## T-05. Перезапуск Desktop

**Шаги:** 1) запустить длительный Run; 2) закрыть и повторно открыть Desktop; 3) открыть
исходный Conversation.

**Ожидаемый результат:** серверное состояние восстановлено, Run не дублируется, видны
актуальные результаты и ожидающие действия (HITL).

| Проверка | Автоматизация | Ссылка |
|---|---|---|
| Снимок состояния с сервера (не локальный кэш) | hybrid | `desktop/crates/core/src/serverapi.rs:404` (state), `persistence.rs`; runtime — manual |
| HITL-запросы переживают перезапуск | auto (сервер) | `parity_test.go::TestParityHitlStaleDecisionIsTypedException` (персистентность закрытых), `desktop_hitl_test.go` |
| Выбор диалога/позиция восстанавливаются | manual | R-11 — в работе (паритетный раунд) |

## T-06. HITL между клиентами

**Шаги:** 1) запустить задачу, требующую подтверждения; 2) получить запрос в Web; 3) открыть
тот же Run в Desktop; 4) подтвердить в Desktop; 5) вернуться в Web.

**Ожидаемый результат:** решение отражено в обоих клиентах; повторное подтверждение не
приводит к повторному исполнению; устаревший запрос отклоняется типизированно.

| Проверка | Автоматизация | Ссылка |
|---|---|---|
| Повторный submit безопасен (эффекты ровно один раз) | auto | `parity_test.go::TestParityHitlResubmitIsSafe` |
| Stale-решение → 409, состояние не перетирается | auto | `parity_test.go::TestParityHitlStaleDecisionIsTypedException` |
| Гонка закрытия → 409 без применения | auto | `parity_test.go::TestParityHitlCloseRaceRefusesSecondSubmit` |
| defer не решает; сбой не закрывает запрос | auto | `desktop_hitl_test.go::TestDesktopHitlDecisionDeferDoesNotResolve/HookFailure*` |
| Отражение решения в обоих клиентах (WS-событие + refresh) | manual | H-07/H-09 клиентская часть — в работе |

## T-07. Отмена между клиентами

**Шаги:** 1) запустить длительную задачу в Web; 2) открыть её в Desktop; 3) остановить Run в
Desktop; 4) проверить Web.

**Ожидаемый результат:** Web получает актуальный статус остановки; нет состояния, когда один
клиент показывает завершение, а другой — активный Run.

| Проверка | Автоматизация | Ссылка |
|---|---|---|
| stop ≠ cancel: статусы и терминальность | auto | `parity_test.go::TestParityCancelTurnIsNotRunStop`, `parity_test.go::TestContractRunAndOperationStatusVocabulary`, `temporalrpc_test.go` (cancel_requested/terminated) |
| Единый словарь статусов Run в клиентах | auto (сервер) | `TestContractRunAndOperationStatusVocabulary`; shared-словарь — в работе |
| Синхронизация статуса в Web после stop в Desktop | manual | T-07 runtime |

## T-08. Артефакт между клиентами

**Шаги:** 1) создать артефакт в Web; 2) отредактировать в Desktop; 3) добавить комментарий к
выделенному фрагменту; 4) создать новую версию; 5) открыть артефакт в Web.

**Ожидаемый результат:** совпадают содержимое, версия и аннотации. Обязательные тестовые
документы §4.7 (большой Markdown, сложные таблицы, Mermaid, MDX, кодовые блоки, ссылки,
аннотации, несколько версий) — прогоняются на этом сценарии.

| Проверка | Автоматизация | Ссылка |
|---|---|---|
| Единые версии/ревизии, неизменяемость approved | auto | `cmd/agent-kernel/artifactlifecycle_test.go`, `artifactupdate_test.go`, `desktop_artifacts_test.go` |
| Аннотации привязаны к версии, CRUD серверный | auto | `activityannotations_test.go` |
| Diff-семантика одинакова | auto (компоненты) | `debugger/src/RichDiff.test.tsx`, `desktop/ui/src/shared/richDiff.test.tsx` |
| Таблицы/Mermaid/MDX: корректный рендер или fallback | hybrid | `Markdown.test.tsx`, `MermaidDiagram.test.ts`, `mdxroundtrip.test.tsx` (Web); Desktop — manual (AR-09..AR-11) |
| Кросс-клиентное сохранение без потерь | manual | T-08 runtime |

## T-09. Вложения между клиентами

**Шаги:** 1) добавить несколько вложений в Web; 2) запустить Run; 3) открыть Conversation в
Desktop; 4) проверить вложения и возможность продолжения работы с ними.

**Ожидаемый результат:** вложения доступны в общей истории, не теряют метаданные и связь с
исходным сообщением.

| Проверка | Автоматизация | Ссылка |
|---|---|---|
| Вложения персистентны в ConversationMessage | auto | `cmd/agent-kernel/conversation_attachments_test.go` |
| Метаданные и привязка к сообщению | manual | T-09 runtime (A-02..A-05 Desktop — в работе) |
| Ошибки загрузки локальны для файла | hybrid | Web `Workspace.tsx` (allSettled); Desktop — manual |

## T-10. Ошибка инструмента

**Шаги:** 1) запустить задачу с неуспешным вызовом инструмента; 2) просмотреть событие в Web;
3) открыть тот же Run в Desktop.

**Ожидаемый результат:** причина ошибки, статус операции и диагностическая информация
согласованы (с учётом прав: маскирование секретов).

| Проверка | Автоматизация | Ссылка |
|---|---|---|
| Статусы операций едины (`failed` и др.) | auto | `parity_test.go::TestContractRunAndOperationStatusVocabulary` (tool.* не терминальны для Run), `desktop_execution_test.go` |
| Диагностика (output/exit_code) согласована | hybrid | `desktop_agentruns_test.go`, `debugger/src/RunActivity.test.tsx`; визуально — manual |
| Маскирование секретов | auto | `observation/redact.go`-тесты, `desktop/QA-REPORT.md` §21.5 |

---

## Матрица окружений (§7.2)

| Клиент | Окружение | Обязательные проверки | Статус стенда |
|---|---|---|---|
| Web | Chromium | Все общие сценарии (T-01..T-10) | требует стенда (browser + kernel + journal + Temporal) |
| Web | Firefox | Streaming, reconnect, attachments, artifacts | требует стенда; Safari/Firefox — отдельные прогоны SSE/EventSource |
| Web | Safari | Streaming, reconnect, attachments, artifacts | требует стенда (WebKit); macOS-хост |
| Desktop | macOS | Общие сценарии, Local Runtime, уведомления | сборка/тесты кода — зелёные; GUI-прогон — требует стенда |
| Desktop | Windows | Общие сценарии, PowerShell, локальное исполнение | **требуется Windows-стенд** (в этой сессии недоступен); execution_windowsadapter_test.go — кодовая проверка |
| Desktop | Linux | Общие сценарии, shell, Docker/Compose | **требуется Linux-стенд** (в этой сессии недоступен) |

Честные оговорки:

1. Все runtime-прогоны сценариев T-01..T-10 требуют работающего стенда (kernel + journal +
   Temporal + клиенты); в этой сессии они **не выполнялись**. Автоматизация закрывает серверную
   семантику (контурные тесты ниже) и компонентные тесты клиентов.
2. Windows/Linux: кроссплатформенность подтверждена только кодом/тестами
   (`desktop/crates/localruntime` детект ОС, `execution_windowsadapter_test.go`) —
   физические прогоны требуют соответствующих стендов.
3. Функции, зависящие от браузерной/системной возможности (браузерные уведомления Web,
   нативные уведомления Desktop, трей, PTY, Docker), зафиксированы как PLATFORM в
   `docs/web-desktop-parity-audit.md` §4.8–4.9.

## Контурные автотесты серверной семантики (прогон в этой сессии)

```
go test ./cmd/agent-kernel/ -run 'TestParity|TestContract' \
    -skip TestRetriedBackgroundActivityAttachesWithoutRerunning
```

| Тест | Инвариант контракта | Сценарии |
|---|---|---|
| `TestContractRunAndOperationStatusVocabulary` | RL-1/RL-2, HL-7/HL-8 | T-03, T-07, T-10 |
| `TestParityHitlResubmitIsSafe` | HL-2 | T-06 |
| `TestParityHitlStaleDecisionIsTypedException` | HL-3 | T-05, T-06 |
| `TestParityHitlCloseRaceRefusesSecondSubmit` | HL-4 | T-06 |
| `TestParityNudgeContinuesWithoutNewRun` | RL-3 | T-03, T-04 |
| `TestParityContinueHealIsIdempotent` | RL-4 | T-04, T-07 |
| `TestParityCancelTurnIsNotRunStop` | RL-5/RL-6 | T-03, T-07 |
| `TestParityJournalRedeliveryIsDeduplicated` | ER-1 | T-04 |
| `TestParityEventRecoveryAfterCursorIsLossless` | ER-2 | T-01, T-04 |
| `TestParityWSResumeDeliversMissedEventsExactlyOnce` | ER-3 | T-04 |

Дополнительно существующие тесты пакета: `desktop_hitl_test.go` (HL-5/HL-6, EM-3),
`nudge_test.go` (EM-1, RL-4), `desktop_events_test.go` (ER-4/ER-6, CS-5), `temporalrpc_test.go`
(RL-5), `desktop_tokens_test.go` (S-06), `artifactlifecycle_test.go`/`artifactupdate_test.go`/
`activityannotations_test.go` (AR-*), `conversation_attachments_test.go` (AL-1).

## Ручная часть (что осталось)

1. End-to-end прогоны T-01..T-10 на стенде Web+Desktop (все — manual/hybrid выше).
2. Матрица окружений: Chromium/Firefox/Safari + macOS GUI; Windows/Linux — по мере появления стендов.
3. Обязательные тестовые документы §4.7 в T-08 (визуальный контроль сложных таблиц, Mermaid, MDX).
4. Проверки UX-части строк «в работе» (C-04, R-04..R-06, R-10/R-11, A-02..A-05, P-01..P-04,
   N-05/N-06) после завершения паритетного раунда.
