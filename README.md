# Temporality

**Русский** · [English](README.en.md) · [Документация](https://ruslangabbasov.github.io/temporality/docs/) · [Эксплуатация харнеса](https://ruslangabbasov.github.io/temporality/docs/operations.html)

Temporality — среда исполнения и контур управления для ИИ-агентов: долговременные
задачи на Temporal, полная трасса работы, права, подтверждения и согласование
документов людьми — и накопление опыта (знания, навыки, артефакты), который
возвращается в следующие запуски.

<p align="center">
  <a href="https://ruslangabbasov.github.io/temporality/assets/knowledge-expansions.mp4">
    <video src="pages/assets/knowledge-expansions.mp4" autoplay muted loop playsinline width="100%"></video>
  </a>
  <em>Карта знаний: база знаний выкладывается на карту по смысловому сходству — грузится на глазах, кластеры собираются сами.</em>
</p>

```text
Agent Kernel ──events──▶ Journal ──projection──▶ Knowledge / Hints
     ▲                      │                         │
     └──────── hints ◀──────┴──── Experience Timeline ┘
```

## Быстрый стенд

Нужен Docker с Compose v2.23.3+. Никаких .env и ключей на старте — модель,
первый агент и песочница настраиваются в мастере онбординга при первом
открытии интерфейса.

```sh
curl -fsSL https://raw.githubusercontent.com/RuslanGabbasov/temporality/main/install.sh | sh
```

Скрипт скачает compose-файл (конфиги встроены в него), поднимет стек и
дождётся готовности. Или вручную:

```sh
mkdir temporality && cd temporality
curl -O https://raw.githubusercontent.com/RuslanGabbasov/temporality/main/docker-compose.yml
docker compose up -d --wait
```

Без установки вообще: [открыть в GitHub Codespaces](https://codespaces.new/RuslanGabbasov/temporality)
— полный стек в браузере, бесплатная квота вашего GitHub-аккаунта
(120 core-часов/мес).

Откройте `http://localhost:3000` — мастер проведёт через: первый проект →
администратор → провайдер моделей (ключ + автоподгрузка каталога) → профиль
песочницы (Node / Python / Browser E2E, сборка в один клик) → первый агент
из шаблона → модель-супервайзер. Дальше — задача в чат.

Полный гайд (включая прод-заметки вроде `KERNEL_SECRET_MASTER_KEY`):
[Быстрый старт](https://ruslangabbasov.github.io/temporality/docs/quickstart.html).

## Стенд для разработки

```sh
git clone https://github.com/RuslanGabbasov/temporality.git && cd temporality
docker compose -f docker-compose.yml -f docker-compose.dev.yml up --build -d
```

Dev-overlay собирает образы из исходников; миграции применяются ядром на
старте. Dev-сервер debugger с живой перезагрузкой:

```sh
npm --prefix debugger install
npm --prefix debugger run dev     # проксирует /api → :8080 и /kernel-api → :8090
```

Полезные цели:

```sh
make fmt            # gofmt
make test           # go test ./...
make race           # go test -race ./...
make build          # bin/temporality-journal + bin/agent-kernel
make debugger-test  # витесты фронтенда
make debugger-build # сборка статики UI
```

## Состав

| Компонент | Путь | Назначение |
|---|---|---|
| Journal | `observation/`, `cmd/temporality-journal` | append-only события, проекция знаний, подбор подсказок |
| Agent Kernel | `kernel/`, `cmd/agent-kernel` | harness агента на Temporal: модельный шлюз, MCP, песочница, подтверждения, делегирование, навыки и артефакты с согласованием |
| Workspace UI | `debugger/` | чат с агентом, трассы, карта знаний, настройки |
| Desktop | `desktop/` | нативный клиент Temporality Desktop (Tauri 2 + Rust + React): задачи, календарь, агенты, HITL, Local Runtime |

Подробная карта интерфейсов и внутренностей — в
[документации](https://ruslangabbasov.github.io/temporality/docs/) и
[`docs/architecture.md`](docs/architecture.md); схемы событий и контрактов —
в [`schemas/`](schemas/).

## Temporality Desktop

Нативный desktop-клиент (Tauri 2, Rust-ядро, React/TypeScript UI) — каталог
[`desktop/`](desktop/). Требования: Rust (stable), Node 22+, `tauri-cli`:

```sh
cargo install tauri-cli --locked     # один раз

# dev-режим: окно приложения + vite с горячей перезагрузкой
cd desktop/ui && npm install && cd ..
cd src-tauri && cargo tauri dev

# release-сборка: .app и .dmg в target/release/bundle/ (workspace desktop/)
cd desktop/src-tauri && cargo tauri build
```

Приложение подключается к agent-kernel (протокол `temporality.desktop/1`, серверная
сторона — в `cmd/agent-kernel/desktop_*.go`); без сервера работает на локальных
данных с офлайн-очередью. Подробности сборки, dev-стенд без Tauri, тесты, TLS —
в [`desktop/README.md`](desktop/README.md) и [`desktop/INTEGRATION.md`](desktop/INTEGRATION.md).

## Лицензия

[Apache License 2.0](LICENSE).
