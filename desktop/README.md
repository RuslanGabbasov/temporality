# Temporality Desktop

Кроссплатформенный desktop-клиент Temporality (Tauri 2 + Rust + React/TypeScript).
Реализация ТЗ: `../docs/temporality-desktop.md`, декомпозиция: `../docs/temporality-desktop-plan.md`.
Итоги QA-приёмки S11: `QA-REPORT.md`.

## Структура

- `crates/protocol` — доменные типы и протокол Desktop ↔ Server (конверт `temporality.event/1`).
- `crates/core` — Connection Manager, Auth, Event Router, State Sync, Offline Queue, Diagnostics.
- `crates/supervision` — Risk Engine, Policy Engine, Mandate, Reviewers, Result Inspector, HITL, Audit.
- `crates/localruntime` — Local Execution Node: Tool Request lifecycle, локальная политика, исполнители (Shell/PTY-fallback, Docker, Compose, HTTP, Files), Runtime Monitor.
- `crates/ext-runtime` — Rune-расширения и виджеты (песочница capabilities).
- `src-tauri` — Tauri 2 приложение: команды (`src/commands/*`), события, tray, нативные уведомления.
- `ui` — React + TypeScript + Vite: `src/features/*` (My Day, Calendar, Inbox, Workspaces, Agents, Waiting for Me, Execution, Cockpit, Settings), `src/app` (shell, sidebar, quick panel, connection), `src/design` (UI-кит, VirtualList), `src/api` (транспорт invoke + события, mock-клиент).
- `mock-server` — dev-сервер протокола (HTTP + WebSocket) для локальной разработки.

## Быстрый старт: dev-стенд (без Tauri)

Два терминала:

```sh
# 1. Сервер протокола (демо-состояние, HTTP + WS)
cd desktop/mock-server
npm install
npm start                # http://127.0.0.1:8787

# 2. UI
cd desktop/ui
npm install
npm run dev              # http://localhost:5173
```

Вне Tauri UI работает на `MockDesktopClient` (`ui/src/api/client.ts`): команды, которых
нет в моке, деградируют через локальные фолбэки и не блокируют экраны.

## Сборка и запуск на macOS

```sh
cd desktop/ui && npm install

# dev-режим: vite + tauri (окно приложения, devUrl http://localhost:5173)
cargo install tauri-cli --locked   # один раз
cd desktop/src-tauri && cargo tauri dev

# release-сборка .app/.dmg (frontendDist = ../ui/dist)
cd desktop/src-tauri && cargo tauri build
```

Продукт: `Temporality Desktop` (identifier `com.temporality.desktop`), иконки и
capabilities — в `src-tauri/{icons,capabilities}`.

## Проверки

```sh
cd desktop
cargo check --workspace
cargo test --workspace          # 288 тестов

cd ui
npm run typecheck
npx vitest run                  # 309 тестов
npm run build                   # tsc + vite production-сборка

cd mock-server && npm test      # smoke: HTTP + WS + gap + execution stream
```

## Готовые подсистемы

| Подсистема | Состояние |
|---|---|
| Desktop shell (окно, tray, нативные уведомления, настройки) | готово |
| Connection/Auth (handshake, reconnect с backoff, offline-очередь, diagnostics) | готово (транспорт WS + HTTP-клиент без TLS, см. QA-REPORT) |
| Personal OS (My Day, Quick Add, Inbox-разбор, календарь, time blocks, конфликты, рекомендации) | готово (in-memory стабы команд до серверной интеграции) |
| Agent Workspace (диалоги со стримингом, активность, артефакты, согласование) | готово (ответы агентов — локальные заглушки до сервера) |
| Supervision (политики, мандат, риск R0–R4, контролёры, HITL-решения, инспекция результатов) | готово (ядро + тесты; персистентность решений — in-memory) |
| Local Runtime (Tool Request lifecycle, allowlist-политика, исполнители, отмена, маскирование секретов) | готово (PTY — pipes-fallback) |
| Cockpit (виджеты, drag/resize, расширения в песочнице, согласие на capabilities) | готово |
| Team OS (Workspaces, Goals) | экраны + фикстуры; серверные команды `list_workspaces`/`list_goals` не реализованы |

## Принципы (сокращённо из ТЗ)

1. Server-first: Desktop не создаёт альтернативную серверную модель данных.
2. Human-in-control: надзор выполняет Supervision; человек подключается только к решениям.
3. Evidence-first: значимые действия оставляют проверяемые свидетельства.
4. Локальная политика узла независима от серверных решений; результаты инструментов —
   недоверенные данные.
