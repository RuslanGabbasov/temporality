# Temporality Desktop

Кроссплатформенный desktop-клиент Temporality (Tauri 2 + Rust + React/TypeScript).
Реализация ТЗ: `../docs/temporality-desktop.md`, декомпозиция: `../docs/temporality-desktop-plan.md`.
Подключение к Temporality Server (agent-kernel): `INTEGRATION.md`.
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

## Подключение к серверу (agent-kernel)

Клиент ходит в реальный сервер протокола `temporality.desktop/1` (server-first):
REST-команды `/v1/desktop/*` + WS-события, bearer-авторизация, offline-очередь
(§16.3 ТЗ). Настройка — в Settings: Server URL (`http://` или `https://` —
при https команды идут поверх TLS, события — по `wss://`; по умолчанию
`http://localhost:8090` — agent-kernel из docker-compose), вход паролем
(`POST /v1/auth/login`) или ввод токена (Secure Storage), статус протокола
(`GET /v1/desktop/ping`). TLS-стек — native-tls (системные корни, строгая
проверка; самоподписанные сертификаты — через `TEMPORALITY_TLS_CA`, см.
`INTEGRATION.md`). При недоступном сервере команды работают на локальных
данных сессии, безопасные изменения уходят в offline-очередь и сверяются при
восстановлении. Подробности, карта API и smoke-сценарии — в `INTEGRATION.md`.

## Сборка и запуск

### Предварительные требования

| Компонент | Версия | Примечание |
|---|---|---|
| Rust | stable (edition 2024) | `rustup` |
| Node.js | 22+ | зависимости UI |
| tauri-cli | 2.x | `cargo install tauri-cli --locked` |
| Xcode Command Line Tools | — | только macOS (`xcode-select --install`) |

Для Linux дополнительно: `webkit2gtk-4.1`, `libappindicator3-dev`, `libssl-dev`
(пакеты `build-essential`/`curl`/`wget`/`file`); для Windows: Visual Studio
Build Tools + WebView2 (встроен в Windows 11). Архитектурная совместимость
с этими платформами заложена (§11.6 ТЗ), проверенные сборки — macOS.

### Dev-режим (окно приложения)

```sh
cd desktop/ui && npm install     # один раз
cd desktop/src-tauri && cargo tauri dev
```

`tauri dev` сам поднимает vite (devUrl `http://localhost:5173`) и запускает окно
с Rust-ядром в debug-режиме. Без Tauri UI можно гонять отдельно — см. «Быстрый
старт» выше (работает на mock-клиенте).

### Release-сборка (.app / .dmg)

```sh
cd desktop/src-tauri && cargo tauri build
```

Перед сборкой автоматически выполняется `npm --prefix ../ui run build`
(`beforeBuildCommand`), затем Rust собирается в release и бандлер упаковывает
приложение. Артефакты:

- `desktop/target/release/bundle/macos/Temporality Desktop.app`;
- `desktop/target/release/bundle/dmg/Temporality Desktop_0.1.0_aarch64.dmg`;
- дебажный бинарь без бандла: `cargo build -p temporality-desktop` →
  `desktop/target/debug/temporality-desktop`.

Продукт: `Temporality Desktop` (identifier `com.temporality.desktop`), иконки и
capabilities — в `src-tauri/{icons,capabilities}`, параметры окна/бандла —
в `src-tauri/tauri.conf.json`. Подпись и нотаризация macOS (Developer ID) —
через стандартные переменные окружения `APPLE_SIGNING_IDENTITY` и пр.,
см. документацию Tauri 2.

## Проверки

```sh
cd desktop
cargo check --workspace
cargo test --workspace          # 313 тестов + smoke против mock-server (вкл. TLS https/wss)

cd ui
npm run typecheck
npx vitest run                  # 314 тестов
npm run build                   # tsc + vite production-сборка

cd mock-server && npm test      # smoke: HTTP + WS + gap + execution stream

cd ..
cargo test -p desktop-core --test mock_server_smoke   # полный цикл клиента (node + mock-server)
```

## Готовые подсистемы

| Подсистема | Состояние |
|---|---|
| Desktop shell (окно, tray, нативные уведомления, настройки) | готово |
| Connection/Auth (handshake, reconnect с backoff, offline-очередь, diagnostics) | готово (HTTP/HTTPS + WS/WSS через native-tls, см. `INTEGRATION.md`) |
| Server API (serverapi: задачи, inbox, time blocks, агенты, артефакты, HITL, узлы, tool requests, login/ping) | готово (интеграция — `INTEGRATION.md`; серверная сторона — параллельный поток) |
| Personal OS (My Day, Quick Add, Inbox-разбор, календарь, time blocks, конфликты, рекомендации) | готово (server-first + локальный фолбэк/offline-очередь) |
| Agent Workspace (диалоги со стримингом, активность, артефакты, согласование) | готово (server-first; ответы агентов — из событий сервера, локальная заглушка до подключения) |
| Supervision (политики, мандат, риск R0–R4, контролёры, HITL-решения, инспекция результатов) | готово (ядро + тесты; персистентность решений — in-memory) |
| Local Runtime (Tool Request lifecycle, allowlist-политика, исполнители, отмена, маскирование секретов) | готово (PTY — pipes-fallback; результат → `tool-requests/{id}/result`) |
| Cockpit (виджеты, drag/resize, расширения в песочнице, согласие на capabilities) | готово |
| Team OS (Workspaces, Goals) | экраны + фикстуры из снимка сервера |

## Принципы (сокращённо из ТЗ)

1. Server-first: Desktop не создаёт альтернативную серверную модель данных.
2. Human-in-control: надзор выполняет Supervision; человек подключается только к решениям.
3. Evidence-first: значимые действия оставляют проверяемые свидетельства.
4. Локальная политика узла независима от серверных решений; результаты инструментов —
   недоверенные данные.
