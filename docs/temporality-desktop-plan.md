# Temporality Desktop — декомпозиция и план разработки

**Статус:** рабочий план реализации ТЗ `docs/temporality-desktop.md`
**Принцип:** Этап 0 ТЗ (архитектурная подготовка) выполнен в объёме, необходимом для старта
параллельных потоков; инвентаризация и границы ответственности уточняются по мере интеграции.

---

## 1. Инвентаризация существующих моделей (Этап 0)

Перед реализацией проверено, какие сущности и контракты уже есть в платформе, чтобы не
создавать параллельные модели данных (ограничение §23 ТЗ).

| Сущность ТЗ | Статус в платформе | Решение для Desktop |
|---|---|---|
| Event (единый конверт) | Есть: `temporality.event/1` (HTTP/JSON, `POST /v1/observations/events`) | Desktop использует тот же конверт; события приходят через WS-канал |
| Agent Run / Frame / Saga | Есть: `kernel/agent`, Temporal Workflow | Только представление, модель не дублируется |
| Artifact / Evidence | Есть: artifact registry (`artifact_read`/`artifact_search`) | Только представление + согласование версий |
| Approval / HITL | Есть: approval-события, `/v1/workspace/human-requests` | Desktop добавляет клиентские представления и решения |
| Task / Project / Workspace | Есть: `/v1/workspace/*`, personal-work-os | Только представление и ввод; источник истины — сервер |
| Calendar Event | Есть: `kernel/calendar`, серверные коннекторы Google/M365 | Desktop не подключается к провайдерам напрямую |
| Mandate / Policy | Частично: permission profiles в kernel | Новая доменная модель (Supervision), на сервере — источник истины |
| Tool Request / Execution Node | Нет (Local Runtime — новое направление) | Новая модель; клиент — исполнительный узел |
| Notification / Widget | Нет на сервере | Клиентская модель + серверные уведомления-события |

Вывод: Desktop — тонкий клиент с локальным исполнительным узлом. Все серверные сущности
проецируются, локально хранится только кэш, настройки UI, состояние узла и offline-очередь.

## 2. Границы ответственности (§2.2 ТЗ)

- **Server** — источник истины: задачи, workspace, saga, агенты, evidence, политики, решения
  Supervisor, состояние исполнения, маршрутизация событий.
- **Desktop** — представление, ввод, календарь UI, диалоги, локальные инструменты, локальный
  мониторинг, системные уведомления, виджеты, кэш и offline-очередь.
- Отключение Desktop не останавливает серверные агенты; недоступность узла явно отражается
  в состоянии локальных операций.

## 3. Структура кода

```
desktop/
  Cargo.toml              # cargo workspace
  package.json            # npm workspace + скрипты сборки/тестов
  crates/
    protocol/             # доменные типы, конверт событий, сообщения протокола (serde)
    core/                 # Connection Manager, Auth, Event Router, State Sync, Offline Queue, Diagnostics
    supervision/          # Risk Engine, Policy Engine, Mandate, Reviewers, Result Inspector, HITL, Audit
    localruntime/         # Tool Request lifecycle, Local Policy, executors (Shell/PTY, Docker, Compose, HTTP, Files), Monitor
    ext-runtime/          # Rune-расширения: capability SDK, песочница виджетов (Этап 6)
  src-tauri/              # Tauri 2: команды, события, tray, нативные уведомления, окна
  ui/                     # React + TypeScript + Vite
    src/
      app/                # оболочка, навигация, панели, command palette
      design/             # токены и примитивы
      api/                # typed-клиент: transport (tauri | mock), события, TS-типы
      features/           # myday, inbox, calendar, workspaces, agents, hitl, execution, cockpit, settings
  mock-server/            # dev-сервер протокола (HTTP+WS) для разработки и интеграционных тестов
```

Принципы:

1. `protocol` — единственный источник доменных типов; Rust- и TS-типы зеркальны.
2. `core`, `supervision`, `localruntime` — чистая логика без зависимостей от Tauri (тестируемы).
3. `src-tauri` — только wiring: команды, события, lifecycle ОС.
4. UI не обращается к системным API напрямую — только через API Rust Core (§11.3).
5. Каждый поток владеет своими файлами; общие файлы создаются на этапе каркаса.

## 4. Протокол Desktop ↔ Server (§16)

- **HTTP** — команды и запросы (state, calendar, tasks, workspace, agents, messages, approvals,
  HITL-решения, регистрация узла, Tool Requests, результаты, мандаты).
- **WebSocket** — поток событий: `hello → subscribe → event* → ack`; курсор для восстановления
  пропущенных событий; идемпотентность по `event_id`; версия протокола `temporality.desktop/1`.
- **Отдельный канал** — потоковый вывод исполнения (execution stream), привязан к `tool_request_id`.
- **Offline** (§16.3): чтение кэша, подготовка сообщений, очередь безопасных изменений с
  проверкой конфликтов при восстановлении; операции, требующие серверного разрешения, на
  устаревшей авторизации не выполняются.

Подробные схемы сообщений — в `desktop/crates/protocol` (Rust) и `desktop/ui/src/api/types.ts`.

## 5. Потоки разработки

| Поток | Объём (по ТЗ) | Владение |
|---|---|---|
| **S1 Core & Transport** | §11.2 Connection/Auth/Event Router/State Sync, §16 протокол, offline | `crates/core`, `src-tauri/src/commands/{connection,settings}`, `mock-server/` |
| **S2 UI Shell & Personal OS** | §3 задачи/проекты/inbox/повторы, §19.1 My Day, §18.4 UX | `ui/src/app`, `ui/src/design`, `ui/src/api`, `ui/src/features/{myday,inbox,settings}` |
| **S3 Calendar & Time** | §4 календарь, time blocking, конфликты, планирование | `ui/src/features/calendar`, `src-tauri/src/commands/calendar` |
| **S4 Agents, Team & HITL** | §5 workspace, §6 диалоги/артефакты, §8 HITL, §19.5–19.7 | `ui/src/features/{agents,workspaces,hitl}`, `src-tauri/src/commands/{agents,hitl}` |
| **S5 Local Runtime** | §10 целиком, §19.7 Execution Panel, §17.2–17.3 | `crates/localruntime`, `ui/src/features/execution`, `src-tauri/src/commands/execution` |
| **S6 Supervision & Shell OS** | §7 Supervision, §9 Mandate, §13 уведомления, §19.6 Quick Panel, §12 cockpit | `crates/supervision`, `src-tauri/{notifications,tray}`, `ui/src/features/{cockpit,hitl}` (модели) |
| **S7 Extensions (позже)** | §11.4 Rune, §12 виджеты, §17.4 | `crates/ext-runtime`, `ui/src/features/cockpit` |

Зависимости: все потоки опираются на `protocol` + каркас (`ui/src/api`, routes) — они созданы
до старта потоков. S5 использует `supervision::inspect` (контракт задан в каркасе).

## 6. Критерии приёмки по волнам

**Волна 1 (фундамент):** приложение собирается (`cargo check`, `npm run build`), запускается,
подключается к mock-серверу, получает события, базовая навигация работает.

**Волна 2 (потоки):** экраны My Day/Inbox/Calendar/Agents/Waiting for Me заполнены;
Execution Panel показывает Tool Request lifecycle; Policy Engine и Risk Engine покрыты тестами.

**Волна 3 (интеграция):** offline-очередь, восстановление WS, уведомления + tray + Quick Panel,
сквозной сценарий «задача → делегирование агенту → tool request → согласование → результат».

Критерии §21 ТЗ проверяются по каждому направлению; полная проверка — после интеграции
с реальным сервером (отдельная работа, Go-сторона).

## 7. Сквозные технические решения

- Rust: edition 2024, tokio, serde, thiserror, tracing; tauri 2 + plugins (notification, opener).
- UI: React 19 + TypeScript strict + Vite; состояние — лёгкий store поверх событий Core;
  виртуализация длинных списков; токены дизайна вместо хардкода.
- Тесты: `cargo test` по крейтам логики; vitest для UI-логики и редьюсеров; mock-server —
  для интеграционных сценариев транспорта.
- Безопасность (§17): секреты — Secure Storage (macOS Keychain; dev-fallback файл 0600),
  результаты инструментов — недоверенные данные, маскирование до передачи модели,
  политика локального узла независима от серверной.

## 8. Статус реализации (по итогам параллельной разработки)

Волны потоков выполнены; всё собирается и тестируется:

| Волна | Потоки | Результат |
|---|---|---|
| Каркас | — | protocol (полная доменная модель), Tauri-shell, UI-оболочка, mock-клиент |
| 1 | S1 Core & Transport, S2 UI Shell & Personal OS, S3 Calendar, S4 Agents/Team/HITL, S5 Local Runtime, S6 Supervision & OS Shell | Этапы 1–4 ТЗ закрыты: Desktop Foundation, Personal OS, Agent Supervision, Local Runtime |
| 2 | S7 Cockpit & Extensions, S8 Protocol & Integration, S9 Personal Supervisor | Этапы 5–6 ТЗ: Team OS, Cockpit + Rune-песочница, §14 Supervisor, offline-персистентность |
| 3 | S10 Backend Completion, S11 QA & Acceptance | Сквозные швы (делегирование, inbox, analyze_commitments), QA-сверка §21/§23, фиксы дефектов |

Итоговая валидация: `cargo test --workspace` — 288 тестов, `vitest` — 309 тестов,
`cargo build -p temporality-desktop` — приложение линкуется, mock-server smoke — зелёный.
Приёмка по §21 и открытые ограничения — в `desktop/QA-REPORT.md`.

Следующий шаг за рамками десктопа: реализация серверной стороны протокола
`temporality.desktop/1` (HTTP `/v1/desktop/*` + WS канал событий) в Temporality Server
и подключение к боевым `/v1/workspace/*`, `/v1/agent/*` — сейчас их место занимает
in-memory/mock-транспорт, контракт к этому готов.

## 9. Серверный протокол (волна 4)

Серверная сторона `temporality.desktop/1` реализована в `cmd/agent-kernel/desktop_*.go`
(монтируется рядом с Personal Work OS API: тот же gate, self-scope, модели
`workspace.Store`):

| Поток | Объём | Файлы |
|---|---|---|
| R1 State & Tasks | снапшот, задачи/проекты/workspace/goals, inbox с triage-КА | `desktop_tasks.go`, `desktop_inbox.go` |
| R2 Events WS | `/v1/desktop/events` (hello/subscribe/ack/resume/gap), кортеж-курсоры журнала, watermark-sweep work_task_event | `desktop_events.go`, `desktop_emit.go`, `workspace/desktopevents.go` |
| R3 HITL/Agents/Artifacts | решения HITL → Temporal ApprovalSignal, диалоги/активность из журнала, согласование артефактов | `desktop_hitl.go`, `desktop_agents.go`, `desktop_artifacts.go` |
| R4 Nodes & Execution | реестр узлов, tool requests (payload_hash сверяется с Rust-эталоном), WS `/v1/desktop/execution`, мост agent.Console | `desktop_nodes.go`, `desktop_execution.go` |
| R5 Client Integration | serverapi в desktop-core, server-first команды src-tauri с offline-fallback, Settings login | `desktop/crates/core/serverapi.rs`, `desktop/src-tauri/**` |
| R6 Calendar API | time blocks, конфликты и replan-предложения поверх workday-математики | `desktop_calendar.go` |

Валидация: `go test ./cmd/agent-kernel/ ./workspace/...`, `cargo test --workspace`,
`vitest` — зелёные; smoke клиента против mock-server. Детали стенда и ограничения —
`desktop/INTEGRATION.md`.

## 10. Hardening-волна (закрытие ограничений)

Пятью параллельными потоками закрыты ключевые ограничения первой интеграции:
персистентность Local Runtime (Postgres, переживает рестарт), свободные time-блоки,
optimistic locking задач (`version_conflict`), повторяющиеся обязательства (§3.5),
read-state уведомлений, мандаты автономии (§9 с наследованием и HITL-связкой),
TLS-транспорт клиента (https/wss). Подробности — `desktop/INTEGRATION.md`.
Остаются: реальные LLM-контролёры Supervisor A/B, Browser automation,
Directum RX, сборки Windows/Linux, пересборка GHCR-образа agent-kernel.
