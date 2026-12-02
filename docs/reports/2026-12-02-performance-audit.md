# Технический аудит производительности

Дата: 2026-12-02.
Охват: статический анализ кода (Journal, Agent Kernel, Workspace UI) плюс замеры на
working-стенде через HTTP API (раздел 7: латентность эндпоинтов, объём журнала, темп
событий). `EXPLAIN ANALYZE` и `pg_stat_statements` не снимались — нет прямого доступа
к PostgreSQL; количественные оценки, не подтверждённые разделом 7, остаются inference.
Связанные документы: `architecture.md`, `context-compaction.md`, `knowledge-evolution.md`,
`supervisor-model.md`, `resilience-and-scale.md`.

## 1. Характеристика системы

Temporality — control plane для AI-агентов: Agent Kernel на Temporal (Go, ~117K строк
non-test), Journal на PostgreSQL (append-only `observation_events`, ~8.8K строк) и
Workspace UI на React 19 / Vite (~88K строк TS).

| Слои | Объём | Примечание |
|---|---|---|
| `cmd/agent-kernel` | 50.8K строк, 88 файлов | `main.go` — 11.7K строк |
| `kernel/` | 57K строк, 129 файлов | `agent/workflow.go` — 6.8K строк |
| `observation/` | 8.8K строк, 20 файлов | `httpapi/server.go` — 2.5K строк |
| `debugger/src` | 88K строк | `Workspace.tsx` — 3.2K строк |

Кодовая база зрелая: несколько фаз perf-аудита уже проведены (комментарии
«perf audit, phase 3.7» в `observation/postgres/migrations/observation_events_indexes.up.sql`,
«perf audit 2026-10» в `cmd/agent-kernel/main.go`), осознанные компромиссы
задокументированы. Это baseline с известным техдолгом, а не система с провалами.

```mermaid
flowchart TD
    A[Agent turn] --> B[emit → Local Activity]
    B --> C[(kernel_event_outbox)]
    C --> D[Publisher, poll 1s] --> E[Journal HTTP ingest]
    E --> F[(observation_events)]
    E --> G{тип события}
    G -- hint.offered/used/ignored --> M[mark dirty, debounce 30 s]
    G -- knowledge.*, hint.outcome --> N[invalidateKnowledgeNow]
    A --> H[ActivityKnowledgeHints]
    H --> I[cachedKnowledge]
    N -. cold .-> I
    M -. stale ≤ 30 s, затем 1 recompute .-> I
    I --> J[ProjectionEvents: один запрос на фильтр, без LIMIT]
    I --> K[ListKnowledgeEmbeddings: JSONB → Go]
    K --> L[cosine brute-force]
```

## 2. Сводка находок

| # | Приоритет | Слой | Проблема | Где |
|---|---|---|---|---|
| 1 | P0 | Journal | Эмбеддинги: JSONB-хранение + brute-force cosine в Go на каждый запрос | `observation/postgres/store.go:481-585`, `observation/httpapi/knowledge_embeddings.go:395-428` |
| 2 | **P0** | Journal | Проекция знаний = full replay истории; кеш инвалидируется телеметрией самого агента — **1 857 раз/сутки на стенде** | `observation/httpapi/server.go:585-666, 767-829` |
| 3 | P2 | Journal | Листинг событий: ~600 мс/страница вне PostgreSQL (`json.Unmarshal` в `map[string]any`); SQL-план здоров (0.4–4 мс) | `observation/postgres/store.go:322-343, 415-469` |
| 3b | P1 | Journal | Projection scan: Index Scan `cursor_idx` с 20× overscan (10 204 строк на 501) — нет индекса `(project_id, type, occurred_at)` | `observation/postgres/migrations/*.up.sql` |
| 4 | P1 | Kernel + Journal | Четыре пула `pgxpool` с дефолтами к одной БД, без `statement_timeout` | `kernel/outbox/store.go:26`, `kernel/quota/quota.go:32`, `observation/postgres/store.go:52`, `workspace/store.go:30` |
| 5 | P1 | Workspace UI | Bundle 3.8 MB JS + 1.1 MB CSS, нет route-level code splitting | `debugger/vite.config.ts`, `debugger/dist/assets/` |
| 6 | P2 | Kernel | Дефолтный `http.Transport` (`MaxIdleConnsPerHost = 2`) для всех исходящих HTTP | все `http.Client{Timeout: ...}` |
| 7 | P2 | Kernel | `worker.Options{}`: до 1000 конкурентных activity при пуле БД ≈ CPU | `cmd/agent-kernel/main.go:755` |
| 8 | P2 | Journal | `AppendObservation`: INSERT + отдельный `pg_notify`; дубликат → дополнительный SELECT | `observation/postgres/store.go:183-212` |
| 9 | P3 | Kernel | Каждый `emit` = Local Activity → три записи в history + payload в input | `kernel/agent/workflow.go:6223-6261` |
| 10 | **P0** | Kernel / Workspace | `ListAllProjects` делает `SELECT DISTINCT project_id` — seq scan 1.4 GB heap на каждый вызов; 83% всего времени БД на стенде | `workspace/store.go:1332`, callers: `ListProjectsForUser`, `VisibleProjectIDs`, `matrixVisibleProjects` |
| 11 | P1 | Kernel | Conversation/channel-поллинг: четыре запроса по ~16 млн вызовов/мес каждый (≈ 6/с на каждый) — давление на пул соединений | `conversation_interaction`, `conversation_transport`, `workspace_conversation`, `artifact review` SELECT-ы (см. раздел 8.2) |

## 3. Детали

### 3.1. Эмбеддинги (P0)

Хранение векторов как JSON-массивов float — осознанное решение, зафиксированное в
`observation_events.up.sql:50-63`: «dimension-agnostic, cosine is computed in-process
during hint matching (per-project volumes are bounded; a pgvector column + index is the
scale-up path once needed)». Расширений PostgreSQL в проекте нет (ни `pgvector`, ни
`pg_trgm`, ни `tsvector`).

Где «once needed» становится реальностью:

- **Хранение.** JSONB-массив float для 1536-d ≈ 30–40 КБ на вектор против 6 КБ binary.
  Чтение — `json.Unmarshal` в `[]float32` (`store.go:569-585`): текстовый парсинг тысяч
  чисел на каждый вектор на каждый запрос.
- **`ListKnowledgeEmbeddings`** (`store.go:538`) загружает все векторы проекта в память на
  каждый hint-запрос с semantic tier. Фильтр `knowledge_id = ANY($2)` чанками по 5000 —
  до N/5000 round trips.
- **`getKnowledgeEmbeddingNeighbors`** (`knowledge_embeddings.go:395`) — `ListKnowledgeEmbeddings(model, nil)`
  загружает все векторы всех проектов и моделей на каждый запрос, затем O(N) cosine и
  insertion sort O(N²) (строки 421–425) вместо top-K heap.
- **Semantic tier в hints** (`server.go:2314-2333`, `observation/hints.go:117`) — тот же
  brute-force, вызывается из `ActivityKnowledgeHints` на каждый hint-trigger каждого рана.

Рекомендация (скорректирована после разбора в 9.5 — почему pgvector не первый шаг):
сначала `bytea` (little-endian float32) — **сделано, шаг 4** — снимает те самые 1.8 s JSON-decode
и 5× объём без расширений и без loss of recall; векторный кеш в памяти по `(model, project)`
с инвалидацией по `max(updated_at)`; top-K через `container.Heap`. `pgvector` (`halfvec` +
HNSW, `<=>`) с fallback на brute-force — следующий этап, когда brute-force станет заметным
(ориентировочно 100–500 K векторов): на текущих 15 K сам Seq Scan стоит 5 мс, а ANN даёт
приближённый результат и требует rebuild при смене модели.

### 3.2. Проекция знаний (P0)

- `loadEvents` (`server.go:585`) пагинирует по 500 строк с JSONB `data` — N round trips на
  одну проекцию. Expression-индексы по JSONB-полям (`type_time_idx`, `knowledge_id_idx`,
  `scope_kind_idx`) уже есть в baseline — seq scan здесь нет, проблема только в объёме и
  round trips.
- **Инвалидация.** `affectsKnowledgeProjection` (`server.go:881`) возвращает `true` для
  `hint.used` / `hint.ignored` / `hint.outcome`, а `runKnowledgeExtraction`
  (`workflow.go:6457-6491`) эмитит именно эти события через outbox → ingest →
  `invalidateKnowledge` (`server.go:324-326`). Итог: каждый run с extraction сбрасывает
  кеш проекции, и следующий hint-запрос любого агента проекта платит полный re-scan. При
  параллельных командах агентов кеш фактически не бывает тёплым. Телеметрия
  `hint.offered`, которую пишет сам hints-эндпоинт (`recordHintTelemetry` → прямой
  `AppendObservationBatch`, минуя ingest), кеш не инвалидирует — цикл не замкнут напрямую.
- Кеш in-memory, single-process, drop всей map при 64 проектах (`server.go:823`) — churn
  при росте числа проектов. Горизонтальное масштабирование journal потребует внешней
  инвалидации (`pg_notify` уже есть для SSE — можно переиспользовать).
- TTL 2 минуты, `knowledgeComputeTimeout` 5 минут — на проект с длинной историей.

Рекомендация: разделить lifecycle projection (редко меняется, дорогая) от hint stats
overlay (`HintOffers` / `ReuseCount` / `LastUsedAt` — меняются на каждый hint). Телеметрию
`hint.*` применять инкрементально поверх закешированной проекции, не сбрасывая её.
Долгосрочно — materialized projection table с чекпоинтом по event cursor
(`occurred_at, received_at, source_id, event_id`) и инкрементальным apply на ingest.

### 3.3. Листинг событий (P2, понижен после замеров)

`ListObservationPage` (`store.go:322-343`): один SQL с 22 параметрами и паттерном
`($1='' OR project_id=$1)` по каждому фильтру — в статике выглядел как проблема
generic plan. **Замеры её опровергли** (раздел 8.1): план здоровый, `Index Scan run_time_idx`,
0.4–4 мс в БД, 1.5 млн вызовов с mean 5.3 мс. Коррелированный `EXISTS (... workspace_run ...)`
по JSONB на практике не доминирует.

Реальная стоимость ~600 мс/страница — **вне PostgreSQL**: `scanObservation` →
`decodeJSONObject` → `json.Unmarshal` в `map[string]any` (`store.go:415-469`), затем
повторная сериализация в HTTP. Средний `data` — 802 байта, т.е. 500 строк ≈ 400 KB; это
не объём, а **двойной decode/encode** каждого события.

Рекомендация: `json.RawMessage` для `data`/`evidence` на листинге (decode только там, где
нужен доступ к полям), и лёгкая проекция списка (id/type/occurred_at) для UI-списков
ранов.

### 3.4. Пулы соединений (P1)

Все четыре `pgxpool.New(ctx, url)` — без конфигурации: `MaxConns = max(4, NumCPU)`,
`MinConns = 0`, без lifetime/idle timeout, без `statement_timeout`. Kernel держит три
отдельных пула (outbox, quota, workspace) к одной БД, journal — четвёртый. На 8-ядерной
машине до 32 соединений с независимыми лимитами — ни один пул не видит нагрузки другого.
`MinConns = 0` даёт холодный старт соединений на всплеске.

Рекомендация: единый `pool.Open(cfg)` с явными `MinConns` / `MaxConns` / `MaxConnLifetime` /
`MaxConnIdleTime`; в kernel — один пул на БД; `statement_timeout` на роль.

### 3.5. Workspace UI bundle (P1)

`debugger/dist/assets/`: main `index-*.js` 3.8 MB + `index-*.css` 1.1 MB (полный
`@carbon/styles`). Mermaid, cytoscape и katex вынесены в lazy-chunks, highlight.js —
core build с явными языками (`debugger/src/syntax.ts`). Но ни одного `React.lazy` в
проекте: `Workspace.tsx`, `Artifacts.tsx`, `Agents`, `Teams`, `Skills`,
`PresentationView` с `@mdxeditor` — всё в одном chunk. Цифры по `dist/` индикативны:
сборка могла устареть относительно текущего кода.

Рекомендация: `React.lazy` на уровне страниц, `build.rollupOptions.output.manualChunks`
для vendor (react, carbon, mdxeditor), Carbon через per-component sass imports,
`rollup-plugin-visualizer` для контроля.

### 3.6. Остальное (P2–P3)

- **Transport.** Ни одного кастомного `http.Transport` в non-test коде — все используют
  `http.DefaultTransport` с `MaxIdleConnsPerHost = 2`. Для kernel → journal и supervisor →
  journal (`journalReadClient`, timeout 60 s) при параллельных run-ах это connection churn
  (TCP + TLS на запрос). Один настроенный `Transport{MaxIdleConnsPerHost: 32}` решает.
- **Worker.** `worker.Options{}` оставляет `MaxConcurrentActivityExecutionSize` по
  умолчанию (1000). `ModelGate` ограничивает run-ы, но только когда включён — иначе
  activity contention-ят пул из ~CPU соединений.
- **AppendObservation.** INSERT и `pg_notify` — два round trip на событие в single-append
  пути. At-least-once из outbox → дубликаты нормальны, но `ON CONFLICT DO NOTHING` →
  `GetObservation` → третий round trip на каждый redelivery.
- **emit.** Каждое событие — Local Activity → `ActivityTaskScheduled/Started/Completed` в
  history Temporal, payload события дублируется в input. `ContinueAsNew` по `historyBytes`
  (`workflow.go:2002-2040`) смягчает, но `historyBytes` учитывает только `call_model`
  input, а не объём emit-ов. Батчинг emits на turn (один local activity на список) меняет
  латентность трейса — trade-off требует взвешивания.
- **Outbox.** `noteFailure` + `quarantineIfHopeless` — два round trip на каждый failed
  event. Minor.

## 4. Что уже сделано хорошо

- Outbox: `FOR UPDATE SKIP LOCKED`, батч 50 → 100, poison isolation после инцидента
  «19k events за одним битым» (`kernel/outbox/store.go:257-272`).
- Sandbox: keep-alive контейнеры + `docker exec`, memoized `ensureNetwork`, reaper
  (`kernel/sandbox/docker.go`).
- LLM client: стриминг с idle / first-token / no-progress watchdogs, `Scanner.Buffer` до
  1 MiB (`kernel/llm/client.go`).
- Frontend polling: visibility-aware, 30–60 s на списках, 5 s только для активного чата.
- Temporal: heartbeat 90 s на model call, `MaximumAttempts: 1` для side-effect tools,
  `ContinueAsNew`, context compaction.
- HTTP: `ReadHeaderTimeout` на всех серверах; cursor-пагинация; `redact_repair` защищён
  marker-таблицей (повторные boot-ы — metadata check).

## 5. Порядок работ

Пересмотрен после замеров (разделы 7–8).

1. **P0, сразу (часы).** `ListAllProjects`: заменить seq scan 1.4 GB на чтение из
   `workspace_project` + кеш journal-проектов (или `DISTINCT` по индексу
   `project_time_idx` с `LIMIT`, либо materialized view). Одно изменение снимает
   ~83% времени БД на стенде, 0.5 s с каждого поллинга списка проектов и с каждого
   auth-gate-вызова (`VisibleProjectIDs`).
2. **Быстрые победы (дни).** Единый pool config + `statement_timeout`; кастомный
   `http.Transport`; `React.lazy` + `manualChunks`; heap вместо insertion sort в neighbors;
   outbox cleanup — проверить backlog и участить запуск.
3. **Средний срок (1–2 недели).** Debounce инвалидации кеша проекции для hint-телеметрии
   (реализовано — 9.1; исходный план «hint-stats overlay» отвергнут, ломает корректность);
   непагинированный replay проекции (реализовано — 9.4; main-фактор cold = 8.8 s);
   `bytea` для векторов (снимает JSON-unmarshal 1.8 s);
   lightweight-декодирование листинга (`json.RawMessage` вместо `map[string]any`, ~0.4 s на replay);
   backoff для 16-миллионных поллингов.
4. **По мере роста корпуса.** `pgvector` + HNSW; materialized projection синкрементальным
   apply.

## 6. Что нужно проверить на стенде

Практически всё снято — раздел 7 (HTTP-замеры), раздел 8 (EXPLAIN, pg_stat_statements,
доснятые замеры 8.4). Осталось вне БД:

- Актуальный размер bundle (`npm --prefix debugger run build`) и доля main chunk.
- Настройки Temporal: `limit.historySize.error`, `historySize.warn` относительно длинных ранов.
- Причина `retries = 68` на 67 model calls (7.4) — по логам kernel.

## 7. Замеры на стенде (2026-12-02)

Метод: read-only HTTP-запросы к working-стенду (24 ядра, load1 ≈ 8, 13 sandbox-контейнеров,
2 run-а выполнялись во время замера; журнал с 2026-10-14). Один проект (`omni`) — основной
по нагрузке; `rd` и `intake` — для сравнения масштаба. Цифры — время `curl`/`urllib` от
клиента до ответа, включают сеть (~140 мс базовая латентность до стенда).

### 7.1. Масштаб данных

| Проект | Knowledge-элементов | Событий (оценка) |
|---|---|---|
| `omni` | 13 383 | > 300K за 26 дней (проход обрезан на 600 страницах); темп ≈ 12.6K событий/день |
| `intake` | 1 291 | — |
| `rd` | 92 | — |

Распределение событий `omni` по типам (300K строк): `tool.started/completed` 28%,
`approval.auto_granted` 9%, `model.*` + `turn.*` 36%, `hint.offered` 2.3%,
`knowledge.proposed` 1.3%, `hint.used` 1.2%. Всего `knowledge.* + hint.*` — 6.7% журнала;
из них **5 904 события `hint.used/ignored/outcome`**, каждое из которых через ingest
инвалидирует кеш проекции (п. 3.2).

### 7.2. Латентность эндпоинтов Journal

| Эндпоинт | Проект | Холодный | Тёплый | Payload |
|---|---|---|---|---|
| `GET /knowledge?limit=500` | `omni` | **8.8 s** | 1.66 s | **11.2 MB** |
| | `intake` | 1.59 s | 0.81 s | 2.5 MB |
| | `rd` (92 эл.) | 1.49 s | 0.44 s | 220 KB |
| `GET /knowledge/embeddings/map` | `omni` | 4.0 s | — | **10.8 MB** (2 000 items из 13 383) |
| `GET /knowledge/embeddings/neighbors` | `omni` | 2.4 s | — | — |
| `POST /hints` (lexical, без semantic) | `omni` | 1.47 s | 1.41–1.42 s | 2.8 KB |
| `GET /events?limit=500` (глобальный, asc/desc) | `omni` | 618–706 ms | — | — |
| `GET /events?run_id=…&limit=500` (один run) | `omni` | 565 ms | — | — |
| `GET /events?types=knowledge.*&limit=500` | `omni` | 644 ms | — | — |
| `GET /workspace/projects` (kernel) | — | 0.55 s | — | — |

### 7.3. Что замеры подтверждают и что меняют

- **П. 3.2 подтверждён.** Холодная проекция `omni` — 8.8 s, тёплая — всё равно 1.66 s
  (сериализация 11 MB), и на живом стенде кеш сбрасывается тысячами `hint.*`-событий —
  «тёплым» он бывает лишь между run-ами. Даже у проекта из 92 элементов cold = 1.5 s:
  это цена round trips `loadEvents` и globalShared-запроса, не зависящая от размера проекта.
- **П. 3.1 подтверждён, с уточнением причины.** Эмбеддинг-карта отдаёт 10.8 MB JSON за 4 s,
  соседи по одному вектору — 2.4 s. Но `EXPLAIN` (раздел 8.1) показывает: сам `Seq Scan`
  14 763 векторов в PostgreSQL стоит **5 мс**; 1.8 s mean в `pg_stat_statements` — это
  **`json.Unmarshal` 41 MB JSON-массивов в `[]float32` в Go**, не диск. Узкое место —
  декодирование, и `bytea`/pgvector снимают именно его.
- **П. 3.3 — приоритет понижен обратно, причина уточнена.** Страница событий стоит
  ~600 мс **независимо от селективности**, но `EXPLAIN ANALYZE` (раздел  8.1) отдаёт
  таймлайн run-а из БД за **0.4–4 мс** (Index Scan `run_time_idx`), а средний `data` —
  всего 802 байта (500 строк ≈ 400 KB). Значит ни план, ни объём JSONB не при чём:
  ~600 мс тратятся **вне PostgreSQL** — `scanObservation` → `decodeJSONObject` →
  `json.Unmarshal` в `map[string]any`, HTTP-сериализация и сеть. Catch-all запрос
  работает (1.5 млн вызовов, mean 5.3 мс); оптимизация — lightweight-декодирование
  (сырой `json.RawMessage` вместо `map[string]any` на листинге), а не переписывание SQL.
- **Hints — 1.4 s warm, без semantic tier.** Это не cosine (semantic не включался), а
  `cachedKnowledge` + `priorTaskIssued` + telemetry на каждый hint. Каждый priming агента
  платит 1.4 s до первого токена — прямой вклад в TTFT.
- `GET /workspace/projects` 0.55 s на kernel для трёх проектов — подозрительно много;
  требует `EXPLAIN` по `workspace`-таблицам (нет доступа к БД).

### 7.4. Наблюдения со стенда вне Journal

- `/kernel-api/v1/system/health` за час: 79 model calls, **`retries` = 68 на 67 вызовов**
  `glm-5.3-flash` и 13 на 12 `mimo-v2.6-flash` — каждый вызов ретраится в среднем один раз.
  p95 latency 134 s при p50 16 s. Ретраи умножают нагрузку на провайдера; причина не
  установлена — кандидат: stream watchdog (`StreamFirstTokenTimeout` 2 min,
  `StreamIdleTimeout` 90 s) или fallback `StreamComplete → Complete`. Стоит проверить
  по логам kernel (`model.attempt` = 17 988 событий, 6% журнала).
- `approval.auto_granted` — 9% журнала (26 861 за 26 дней): каждый auto-approval пишет
  событие. Кандидат на sampled/batched запись, если аналитика не требует поштучно.

## 8. EXPLAIN и pg_stat_statements (2026-12-02, postgres-контейнер стенда)

Сняты на том же стенде через `docker compose exec postgres psql`. Параметры — реальные
bind-значения со стенда (`omni`, run `trigger-azure-pr-update-20261021-120934-5d2900798433`).

### 8.1. Масштаб хранения

| Таблица | Total | Heap | Indexes | Rows |
|---|---|---|---|---|
| `observation_events` | **3 272 MB** | 1 383 MB | **1 760 MB** | ~1.1–1.2 M (только `omni` — 1 159 897) |
| `kernel_event_outbox` | **718 MB** | 581 MB | 98 MB | 307 767 |
| `observation_knowledge_embedding` | 49 MB | 2.3 MB | 2.2 MB | 14 763 × 384-d, `intfloat/multilingual-e5-small` |
| `workspace_run` | 7 MB | 2.2 MB | 0.6 MB | 2 117 |

Средний `data` — 802 байта (max 12 KB), `evidence` — 12 байт. Индексы `observation_events`
больше heap: 11 индексов на таблицу, из них три JSONB-expression и два составных
`(project_id, occurred_at, received_at, source_id, event_id)`-формы частично дублируют
друг друга — кандидат на консолидацию.

Планы:

| Запрос | План | Время в БД | Время через API |
|---|---|---|---|
| Таймлайн run-а (3a, `run_time_idx`) | Index Scan, 38 buffers | **0.4–4.0 ms** | 565 ms |
| Все векторы, `model <> ''` (5b) | Seq Scan, 284 buffers | **5 ms** | 1 832 ms (mean) |
| Векторы по id (5a) | Index Scan PK | 0.1 ms | — |

Вывод: по этим путям PostgreSQL не является узким местом — время уходит в Go-декодирование
и транспорт. Следующие ниже исключения — это другие запросы.

### 8.2. pg_stat_statements — где БД реально тратит время

Top-1, **83% всего времени БД** (41 330 s из ~49 700 s top-25):

```
calls 88 175 | total 41 330 s | mean 468.7 ms | read 110 GB
SELECT DISTINCT project_id FROM observation_events WHERE project_id != $1 ORDER BY project_id
```

Это `workspace/store.go:1332` (`ListAllProjects`), literal `project_id != ''` —
`pg_stat_statements` нормализует literal в `$1`. **Полный seq scan 1.4 GB heap на каждый
вызов**, 110 ГБ прочитано. Caller-ы: `ListProjectsForUser` → `GET /workspace/projects`
(на стенде 0.55 s; UI поллит его из `Layout.tsx` каждые 30 s с каждого таба, 5 s при
ошибке), `VisibleProjectIDs` (auth-gate token scopes), `matrixVisibleProjects`
(каждая Matrix-интеракция), `overviewVisibleProjects`, intake-роут, diagnostics.
88 тыс. вызовов ≈ раз в 30 секунд за месяц. В статике запрос выглядит невинно
(«DISTINCT по трём проектам»), поэтому в разделах 3–5 он отсутствует — находка
исключительно из `pg_stat_statements`.

Остальное top-25:

| Запрос | Calls | Mean | Комментарий |
|---|---|---|---|
| Catch-all листинг событий | 1 544 536 | 5.3 ms | план здоровый (3a: Index Scan) |
| `INSERT conversation_interaction` | **16 135 864** | 0.1 ms | поллинг, ≈ 6/с |
| `SELECT … artifact reviews` | **16 185 213** | 0.0 ms | поллинг |
| `SELECT … workspace conversation` | **16 187 141** | 0.0 ms | поллинг |
| `SELECT conversation_id FROM conversation_transport` | **16 206 118** | 0.0 ms | поллинг |
| `ListKnowledgeEmbeddings`, `model = $1` (все векторы) | 205 | **1 832 ms** | 6.7 GB read → JSON-unmarshal в Go |
| `ListKnowledgeEmbeddings`, `model = $1 AND knowledge_id = ANY` | 671 | **582 ms** | hints с semantic tier, 9.8 GB read |
| `ListKnowledgeEmbeddingGaps` (DISTINCT ON JSONB + NOT EXISTS) | 237 | 200 ms | 15.7 MB read |
| outbox `DELETE … delivered` (cleanup) | 53 | 442 ms | всего 53 запуска — при 307 K строк и 718 MB не успевает |
| `DO $redact_repair$` на старте journal | 3 | **4 584 ms** | 4.6 s на каждый boot, даже с marker-таблицей |
| `ListKnowledgeProjects` (`type LIKE 'knowledge.%'`) | 239 | 155 ms | 9.2 MB read |

Четыре поллинг-запроса по ~16 млн вызовов/мес каждый (≈ 6/с на каждый, всего ~64 млн
round trips) — БД по времени не страдает (0.0–0.1 ms), но они постоянно занимают
соединение из пула и конфликтуют с `MinConns = 0` (п. 3.4). Кандидат на NOTIFY/LISTEN или
экспоненциальный backoff.

### 8.3. Скорректированные выводы

- **Новая P0 (п. 10).** `ListAllProjects` — единственный подтверждённый bottleneck БД
  на стенде: 83% времени, 469 ms на вызов, вызывается из auth-gate и поллинга UI.
- **П. 3.3 понижен до P2.** Catch-all работает; стоимость листинга — вне PostgreSQL.
  Оптимизация — `json.RawMessage` вместо `map[string]any` на листинге, не SQL.
- **П. 3.1 уточнён.** Хранение JSONB не бьёт по диску (Seq Scan 14 K векторов = 5 ms);
  1.8 s — это JSON-decode в Go. `bytea` снимает именно это.
- **П. 3.2 подтверждён числами из 8.2:** `hint.used` 23 276 + `hint.ignored` 8 089 +
  `hint.outcome` (в type-распределении п. 7.1) — тысячи инвалидаций кеша 13K-элементной
  проекции.
- **Outbox (раздел 3.6):** backlog доставки чист (`undelivered = 0`), но 718 MB — это
  delivered-хвост, который cleanup удаляет медленнее накопления. 16 строк с `attempts > 5`
  — poison-события на retry-цикле (8.4).
- **`redact_repair` 4.6 s на boot** — мелочь, но заметна на рестартах journal.
- **Projection scan (8.4):** Index Scan `cursor_idx` с 20× overscan (10 204 строк
  отфильтровано на 501). Исходный вывод «нужен индекс `(project_id, type, occurred_at)`»
  **опровергнут** проверкой на стенде — см. 9.3: составной индекс не даёт Index Cond
  при `type = ANY(16)` + `ORDER BY`, а полный replay через bitmap уходит в disk sort.
- **Суточные инвалидации (8.4):** 1 857/сутки — каждые ~47 s; кеш проекции на активном
  проекте фактически всегда холодный. П. 3.2 → P0 по измеримому эффекту.

### 8.4. Доснятые замеры (тот же день)

**Projection scan (3b), `omni`, `Types`-фильтр:**

```
Limit  (actual time=0.556..17.362 rows=501)
  -> Index Scan using observation_events_cursor_idx
       Filter: (project_id = 'omni' AND type = ANY('{knowledge.*, hint.*}'))
       Rows Removed by Filter: 10204      ← прочитано 10 704, отдано 501 (1:20)
       Buffers: shared hit=1464 read=1592
Execution Time: 17.4 ms
```

Планировщик выбрал `cursor_idx (occurred_at, …)` вместо `project_time_idx` — **loose scan
по времени с post-filter**: на страницу 501 нужных читает ~10 К строк. 17 мс в БД
терпимо, но `loadEvents` повторяет это N раз, и глубже по истории доля `knowledge.*`
ниже — overscan растёт. Это объясняет cold = 1.5 s у `rd` (92 элемента): платится за
overscan, не за объём результата.

Первый план фикса — индекс `(project_id, type, occurred_at)` — **не сработал** (9.3):
при `type = ANY(16)` + `ORDER BY` он не даёт Index Cond по двум колонкам, а после
`ANALYZE` переводит planner на bitmap, который для полного replay сортирует 95 К строк
на диске (488 ms, 100 MB temp). Выделенный запрос с литералами тоже не меняет план (11c).
Реальный фикс — убрать сам пейджинг: один непагинированный запрос на фильтр (9.4), а
диск-сортировку снять `work_mem` (2a).

**Суточные инвалидации кеша проекции (`omni`, 24 ч):**

| Тип | Событий/сутки |
|---|---|
| `hint.used` | **981** |
| `knowledge.proposed` | 575 |
| `hint.ignored` | 251 |
| `hint.outcome` | 50 |
| **Всего инвалидаций** | **1 857** (каждые ~47 s) |

При cold recompute `omni` 8.8 s и TTL 2 мин кеш **практически не доживает до тёплого
состояния**: ~2 000 × 8.8 s ≈ **4.5 часа CPU-времени journal в сутки** на
перепроекции (оценка сверху — не все события приводят к recompute, но при TTL 2 мин
большинство). Это переводит п. 3.2 в P0 по измеримому эффекту: разделение hint-stats
overlay от lifecycle projection — устранение основного источника нагрузки, а не
оптимизация.

**Outbox:** `undelivered = 0`, `delivered_rows = 308 555`, `attempts > 5` — **16 строк**.
Backlog доставки чист: 718 MB — целиком audit-хвост delivered-строк старше 7 дней,
которые hourly cleanup (`1000 × 53 запуска ≈ 53 K`) удаляет медленнее, чем они
накапливаются при ~10 K событий/день. Живых данных в таблице — 0 строк. 16 строк с
`attempts > 5` — отвергнутые journal события, которые publisher перекладывает каждые
30 s (`noteFailure` + `quarantineIfHopeless`, 2 RT каждое) до порога карантина 10.
Стоит прочитать их `last_error` — это poison-кейсы, ради которых писали изоляцию.

## 9. Ход реализации (2026-12-02)

Порядок — по подтверждённому эффекту на стенде (8.2–8.4), а не по исходной оценке из
раздела 2.

| # | Статус | Что | Где | Ожидаемый эффект |
|---|---|---|---|---|
| 1 | ✅ код, тесты, **live-БД** | `ListAllProjects`: TTL-кеш (30 s) journal-only проектов вместо `SELECT DISTINCT` на каждый вызов | `workspace/store.go` | −83% времени БД (469 ms × 88 K вызов); один Seq Scan / 30 s вместо ~1 000 |
| 2 | ❌ **отменён** | Индекс под projection scan / skip scan | — | опровергнут стендом (9.3 в–д); вместо него шаг 2a |
| 2a | ✅ код, тесты, **стенд** | `work_mem = 64MB` на сессиях journal-пула через `pgxpool.RuntimeParams` | `observation/postgres/store.go` `Open` | **−100 MB записи на диск на каждый replay проекции** (подтверждено: external merge → quicksort in-memory)
| 3 | ✅ код, тесты | Debounce инвалидации кеша проекции для hint-телеметрии | `observation/httpapi/server.go` | ~70% recompute-цикла проекции на активном проекте |
| 4 | ✅ код, тесты, **live-БД** | `bytea` (little-endian float32) вместо JSONB для векторов; миграция in-place при boot, legacy-строки читаются. **На первой же выкатке журнал уходит в crash-loop — баг миграции, починен (9.5)** | `observation/postgres/store.go`, `migrations/observation_events.up.sql`, `…_bytea.down.sql` | −1.8 s JSON-decode на каждый `ListKnowledgeEmbeddings`; 41 MB → 23 MB на corpus |
| 5 | ✅ код, тесты, ⏳ стенд | Непагинированный `ProjectionEvents` (один запрос на фильтр) вместо постраничного `loadEvents` в проекции знаний | `observation/store.go`, `observation/postgres/store.go`, `observation/memory/store.go`, `observation/httpapi/server.go` | cold projection `omni`: 8.8 s → ~1–2 s (пейджинг был ~90%: ~190 страниц × до 4 проходов; один проход тех же строк — 0.5 s) |
| 6 | ✅ код, тесты, **live-БД** | Общий `http.Transport` (`internal/httpx`), явный конфиг `pgxpool` (`internal/pgpool`), min-heap top-K в `knowledge_embeddings.go`; outbox cleanup уже был в коде — диагностика на стенде (9.6) | `kernel/agent/activities.go`, `kernel/outbox/store.go`, `kernel/quota/quota.go`, `workspace/store.go`, `observation/postgres/store.go` | `MaxIdleConnsPerHost` 2 → 32 (нет TCP/TLS-handshake на каждый вызов сверх 2-х параллельных); до 4×8 = 32 → суммарно ≤ 48 коннектов с лимитом на пул; `statement_timeout` 120 s как страховка; neighbors O(N²) → O(N log K) |
| 7 | ⏳ вне области | `React.lazy` + `manualChunks` | `debugger/` | 3.8 MB main chunk → route-split |
| 8 | ✅ код, тесты, **стенд** | Дроп точного дубликата `observation_events_project_time_idx` (219 MB, `idx_scan = 0`); baseline больше его не строит. **Применён на стенде** (подтверждено: индекса в `pg_stat_user_indexes` нет) | `migrations/observation_events_dead_indexes.up.sql`, `observation_events.up.sql` | −219 MB индексов, −1 запись на INSERT; мёртвые-но-недоказанные (`knowledge_id`, `scope_*`) **оставлены** (9.7) |

### 9.1. Шаг 3 — чем реализация отличается от плана

В разделе 5 планировался «hint-stats overlay» (отдельный слой поверх lifecycle-
проекции). От него отказались: `hint.*` — не только статистика. `applyHint`
(`observation/knowledge.go`) по `hint.outcome: helpful` переводит элемент в
`confirmed`, по `harmful×2` — в `challenged`; `hint.used` двигает `ReuseCount` /
`LastUsedAt` — ключ сортировки листинга. Отдельный overlay сломал бы корректность.

Вместо этого — **ленивая инвалидация без фоновых горутин** (у `Server` нет `Close()`,
`NewServer` вызывается в десятках тестов — горутина бы утекла):

- `knowledgeCacheEntry` получает `dirty` / `dirtySince`; `invalidateKnowledge` больше не
  удаляет entry, а помечает его (окно не продлевается повторными метками — иначе
  непрерывный поток никогда не дошёл бы до recompute).
- `cachedKnowledge` отдаёт dirty-entry ещё `knowledgeInvalidateDebounce = 30 s`, затем
  первый читатель платит **один** recompute на весь накопленный пакет событий.
- `invalidateKnowledgeNow` — мгновенный сброс, как раньше.

**Граница debounce — только hint-телеметрия** (`debouncedKnowledgeInvalidation`:
`hint.offered` / `hint.used` / `hint.ignored`). Первый вариант дебаунсил весь ingest
и сломал `TestKnowledgeEmbeddingMapDelta`: тот пишет `knowledge.confirmed` через
ingest-эндпоинт и сразу читает карту — read-your-writes. Это не особенность теста: тот
же путь работает для kernel (outbox → ingest → UI) и batch-инструментов. Поэтому всё,
что меняет lifecycle-состояние — `knowledge.*` и `hint.outcome` — остаётся мгновенным.

Дебаунснутые ~1 280 из 1 857 инвалидаций/сутки на `omni` (69%): 981 `hint.used` +
251 `hint.ignored` + `hint.offered`. Остальные 625 (`knowledge.proposed` 575,
`hint.outcome` 50) — это реальные изменения состояния, их recompute оправдан.

Тесты: `TestIngestDebouncesKnowledgeInvalidation` (метка → stale-serve в окне →
окно не продлевается → state-change сбрасывает dirty-entry → recompute по истечении
окна → `invalidateKnowledgeNow` сразу), `TestIngestInvalidatesKnowledgeCacheOnlyOnRelevantTypes`
разбит на матрицы immediate / debounced; `./observation/...` зелёный под `-race`.

### 9.2. Проверка шагов 1, 2a, 3, 4, 6, 8 на стенде

```sql
-- Шаг 1 (кеш): проверить нечего до выкатки — SQL остался прежним.
-- После выкатки: pg_stat_statements, calls у SELECT DISTINCT project_id
-- должен расти на ~2 880/месяц (раз в 30 s), а не на 88 K.

-- Шаг 2a (work_mem): сделано в коде (observation/postgres/store.go Open),
-- применяется при подключении journal. На стенде до выкатки можно проверить эффект
-- вручную на ОДНОЙ сессии psql — это ни на что не влияет, кроме этой сессии:
SET work_mem = '64MB';
EXPLAIN (ANALYZE, BUFFERS)
SELECT source_id,event_id,type,data,evidence FROM observation_events
WHERE project_id='omni' AND type IN ('knowledge.proposed','knowledge.promoted','knowledge.confirmed','knowledge.challenged','knowledge.corrected','knowledge.invalidated','knowledge.disproved','knowledge.superseded','knowledge.used','knowledge.linked','knowledge.relation_confirmed','knowledge.relation_dismissed','hint.offered','hint.used','hint.ignored','hint.outcome')
ORDER BY occurred_at, received_at, source_id, event_id;
-- Ожидание: external merge Disk исчезает, Sort Method → in-memory,
-- temp read/written → 0, Execution Time заметно ниже 488 ms.
-- НЕ делать ALTER ROLE temporality SET work_mem — роль одна на все сервисы (27 соединений).

-- Шаг 3: после выкатки в журнале реже должен встречаться
-- "knowledge projection computed" для omni; счётчик по часам:
-- (лог journal) grep -c 'knowledge projection computed' за окно до/после.

-- Шаг 5 (ProjectionEvents): сам SQL не менялся (тот же WHERE без LIMIT) — проверять
-- надо в приложении, по длительности cold-проекции. В логе journal:
--   grep 'knowledge projection computed' | grep project=omni
-- Поле duration: до — ~8.8 s cold; ожидание после — ~1–2 s (один запрос на фильтр,
-- до 4 фильтров на recompute; SQL каждого — 0.5 s, см. 9.3 б).
-- Побочная проверка в БД: в pg_stat_statements должен появиться новый запрос
-- (тот же catch-all, но БЕЗ "LIMIT $23" в хвосте) с calls ≈ 2–4 на каждый recompute.
-- Шаг 4 (bytea): миграция выполняется при boot journal (Migrate). В БД после:
-- тип колонки, NOT NULL и размер хранилища (до: 41 MB embedding_bytes, ~2.8 KB/вектор):
SELECT atttypid::regtype::text AS embedding_type, attnotnull
FROM pg_attribute
WHERE attrelid = 'observation_knowledge_embedding'::regclass
  AND attname = 'embedding' AND NOT attisdropped;

SELECT count(*), pg_size_pretty(sum(pg_column_size(embedding))::bigint) AS embedding_bytes,
       pg_size_pretty(avg(pg_column_size(embedding))::bigint) AS avg_row
FROM observation_knowledge_embedding;
-- Ожидание: bytea, t; avg_row ≈ 1544 bytes (384×4 + заголовок), сумма ≈ 23 MB.
-- Корrupt-строк нет (миграция их удалила; kernel пере-эмбеддит через gaps):
SELECT count(*) FROM observation_knowledge_embedding WHERE octet_length(embedding) <> 4*dim;
-- Ожидание: 0.
-- Эффект: mean_exec_time у 'SELECT knowledge_id, dim, embedding FROM observation_knowledge_embedding'
-- в pg_stat_statements должен упасть с ~1832 ms до ~50–100 ms (перенос 23 MB + binary-декод).

-- Шаг 8 (дроп дубля): применяется при boot journal. Индекс должен исчезнуть, близнец — остаться:
SELECT indexrelname, idx_scan FROM pg_stat_user_indexes
WHERE relname = 'observation_events' AND indexrelname IN
  ('observation_events_project_time_idx','observation_events_project_occurred_idx');
-- Ожидание: одна строка, project_occurred_idx. Плюс:
SELECT pg_size_pretty(pg_indexes_size('observation_events'));
-- Ожидание: ~1 760 MB − 219 MB ≈ 1 540 MB (цифра до — из 8.1).

-- Шаг 6b (пулы): после выкатки каждый пул должен держать свои лимиты на сессии.
-- все четыре сервиса ходят под одной ролью, поэтому смотрим по application_name
-- (если пустой — по client_addr/числу), а не по usename:
SELECT coalesce(nullif(application_name,''),'<none>') AS app, count(*) AS conns,
       max(now()-state_change) AS oldest_state_change
FROM pg_stat_activity WHERE datname = current_database() AND usename = current_user
GROUP BY 1 ORDER BY 2 DESC;
-- Ожидание: journal + workspace + kernel-outbox + kernel-quota суммарно ≤ 48
-- (3 пула по 16 через internal/pgpool + journal-пул), а не «сколько получилось».
SHOW statement_timeout;  -- в psql это сессия psql, НЕ пул; для пула смотреть на клиенте
-- (pgxpool.Pool.Stat().MaxConns) или в логе postgres при срабатывании таймаута:
--   canceling statement due to statement timeout

-- Шаг 6d (outbox): cleanup уже есть в коде (часовой тикер, retention 7 дней).
-- 308 555 delivered-строк на 718 MB — либо код ещё не выкатан, либо строки моложе 7 дней:
SELECT count(*) FILTER (WHERE delivered_at < now() - interval '7 days') AS deletable,
       count(*) FILTER (WHERE delivered_at IS NOT NULL)              AS delivered_rows,
       min(delivered_at), max(delivered_at)
FROM kernel_event_outbox;
-- Ожидание после выкатки: deletable = 0 (тикер всё убрал), delivered_rows — только
-- за последнюю неделю. Если deletable > 0 держится часами — тикер не работает,
-- смотреть 'outbox delivered cleanup' в логе kernel.
```

Для шага 1 `pg_stat_statements` до выкатки: `calls` у `SELECT DISTINCT project_id …`
растёт непрерывно; после — только при истечении 30 s TTL.

### 9.3. Индексы `observation_events`: что показал стенд (2026-12-02)

Пошаговая проверка EXPLAIN-ом на живой базе опровергла исходный план шага 2 и
выявила три вещи, которых не было видно из кода.

**а) Catch-all-запрос листинга не даёт планировщику информации.** `ListObservationPage`
(`observation/postgres/store.go:322`) — один SQL на 22 параметра с ветками
`($1='' OR project_id=$1)`. Он выполняется 1.5 M раз/месяц с разными фильтрами, и
PostgreSQL после 5 запусков уходит в generic plan: на этапе планирования не известны
ни `project_id`, ни набор типов. Поэтому любые составные индексы под конкретный
случай (проекция) не выбираются — планировщик оптимизирует «средний» вызов.

**б) Проекция — это не первая страница, а полный replay.** `loadEvents` (`server.go:599`)
крутит страницы по 500 до конца истории. Исходная оценка «31 ms × 20× overscan на
страницу» была верна только для первой страницы. Полный replay через bitmap
(`type_time_idx`, 111 K записей) на стенде — **488 ms и 100 MB external merge sort
на диске** (3 worker'а × 25–42 MB): PostgreSQL сортирует 95 K строк с payload, не
влезающих в work_mem. Через `cursor_idx` (Index Scan в порядке курсора, без Sort)
полный проход стримится — но стоит 1.9 M index entries. Это нельзя выбрать EXPLAIN-ом
первой страницы; замер полного replay (9a, 11c) подтвердил: bitmap + external merge,
488 ms, 100 MB temp — и это устойчиво даже с литеральными значениями фильтра.

**в) Два моих индекса оказались неверными и удалены.** `(project_id, type, occurred_at)`
не даёт Index Cond по двум колонкам при `type = ANY(16)` + `ORDER BY` (это показал 2b:
`Rows Removed by Filter: 10204` не изменился), и после `ANALYZE` начал тянуть planner
на bitmap (239 ms вместо 31). `(project_id, …cursor) INCLUDE (type)` оказался **полным
дубликатом** уже существующего `project_occurred_idx` (phase 3.7). Оба удалены на стенде.

**г) Skip scan нежизнеспособен на этих данных — при любом индексе.** Проверено трижды.
На 5-колоночных `project_time_idx` / `project_occurred_idx` CTE ушёл в Seq Scan: **3.66 s,
660 K буферов (5 GB)** — в 8 раз хуже исходного `SELECT DISTINCT`. Создание одноколоночного
`observation_events_project_id_idx (project_id)` (8.8 MB, `indisvalid = t`) **не помогло**:
даже с литеральным некоррелированным `WHERE project_id > 'intake' ORDER BY project_id LIMIT 1`
планировщик берёт Parallel Seq Scan, 472 ms, 157 K буферов. И он прав: один проект (`omni`)
держит ~1.2 M из 1.16 M строк, поэтому после первого прыжка «следующий project_id» — это
проход по всему хвосту индекса. PostgreSQL не имеет loose index scan, и эмуляция через
recursive CTE работает только когда distinct-значений много и они сопоставимы по размеру.

Отсюда шаг 1 переписан: **TTL-кеш (30 s) в `workspace.Store`** вокруг `SELECT DISTINCT`.
Список проектов меняется только при создании проекта, а `ListAllProjects` вызывается из
auth-gate на каждый запрос и из UI-поллинга — ~1 000 раз/сутки. Кеш превращает это в один
Seq Scan / 30 s, без зависимости от планировщика и без риска на других данных. Stale-on-error:
при ошибке refresh отдаётся предыдущий список (пустой список скрыл бы все journal-only проекты
на целый TTL). Миграция с `project_id_idx` откачена — индекс не нужен.

**д) Найдены мёртвые и дублирующие индексы (9e):**

| Индекс | Размер | `idx_scan` | Вывод |
|---|---|---|---|
| `project_time_idx` (базовая схема) | **219 MB** | **0** | мёртвый дубликат следующего |
| `project_occurred_idx` (phase 3.7) | 218 MB | 26 678 | те же 5 колонок, что `project_time_idx` |
| `knowledge_id_idx` | 17 MB | 0 | мёртвый |
| `scope_kind_idx`, `scope_unit_idx` | 0.5 MB | 0 | мёртвые |
| `file_changed_path_idx` | 0.5 MB | 0 | мёртвый на стенде (может быть живым на других инсталлах) |
| `type_time_idx` | 93 MB | **1 610 161** | рабочий, но это bitmap-движок, уводящий проекцию в disk sort |
| `cursor_idx` | 148 MB | **901 371** | рабочий план проекции |
| `project_id_idx` (создан в ходе проверки, шаг 1) | 8.8 MB | 90 (все — Seq Scan) | мёртвый, удалить вручную (`DROP INDEX CONCURRENTLY`); в коде его нет |

Два идентичных 5-колоночных индекса по 219 MB — это ~440 MB и **2× write amplification
на каждый INSERT** (12 K событий/день). Один из них удалён миграцией (шаг 8, 9.7).
Мёртвые на стенде JSONB-expression индексы (`knowledge_id_idx`, `scope_*`) **оставлены**:
они обслуживают фильтры shared-knowledge, которых на стенде может просто не быть — 0 сканов
без живого близнеца ничего не доказывает (правило из 9.7).

**е) `work_mem = 4 MB` — причина disk sort (12c).** Default. Сортировка полного replay
проекции — 95 K строк × ~800 байт ≈ 76 MB — не влезает, и каждый recompute пишет ~100 MB
на диск в трёх worker'ах (25–42 MB каждый). Это одна настройка, и она важнее любого
индекса: убирает disk sort для всех тяжёлых запросов journal. Применять **к роли journal**, не
глобально — `work_mem` умножается на число сортировок × соединений, и глобальные 64 MB
на пуле из десятков соединений могут съесть память. На стенде это не теория: **одна роль
`temporality` на все сервисы**, 27 активных соединений (journal, kernel, workspace) —
`ALTER ROLE` поднял бы планку для каждого из них. Поэтому шаг 2a делается **в коде**:
`observation/postgres/store.go` `Open` задаёт `work_mem = 64MB` через
`pgxpool.ConnConfig.RuntimeParams` — применяется только к соединениям этого пула, при
каждом подключении, без изменения роли или `postgresql.conf`. URL-параметр
`options=-c work_mem=…` имеет приоритет — оператор может переопределить без пересборки.
Live-тест `TestOpenSetsSessionWorkMem` фиксирует оба контракта.

**Проверка на стенде (13a).** `SET work_mem = '64MB'` на одной сессии + EXPLAIN полного replay:
`external merge Disk: 40744 kB` → **`quicksort Memory: 35018 kB`** (worker'ы 33 483 /
35 116 kB), `temp read/written` исчезли. Каждому worker'у нужно ~35 MB — 64 MB хватило с запасом.
**Время выполнения не изменилось** (567 vs 488 ms — разброс холодного дискового чтения,
`read=34360` в обоих запусках): узким местом была запись 100 MB temp × ~2 000 recompute/день
≈ 200 GB/день на диск, а не CPU сортировки. Эффект шага — устранение этого I/O и вытеснения
shared buffers temp-страницами, а не латентность.

Нюанс: `work_mem` — **per sort node per worker**. В плане три сортировки (leader + 2 worker)
суммарно ~105 MB. Для одного активного recompute за раз безопасно; при параллельных тяжёлых
проекциях на одном journal это верхняя граница потребления памяти.

### 9.4. Скорректированный шаг 5 — непагинированный replay, а не `json.RawMessage`

Исходная формулировка шага 5 (`json.RawMessage` в листинге) опиралась на оценку «Go-декодинг
95 K строк в `map[string]any` на порядок дороже 0.5 s SQL». Бенчмарк
(`observation/httpapi/decode_bench_test.go`) её опроверг: `json.Unmarshal` одного события
~800 B в `map[string]any` — **4 мкс**, `json.RawMessage` — 0.9 мкс. На 95 K строк это
**~0.4 s на весь replay**, а не секунды. Пейджинг, а не декодинг, был основной ценой.

**Что изменилось.** `loadEvents` крутил `ListObservationPage` по 500 строк до конца
истории: каждая страница — отдельный round trip + planning (до 4 мс на generic plan
с 22 параметрами) + overscan `cursor_idx`. На стенде это ~190 страниц на проход и до
4 проходов на recompute (project + organization + org_unit + lifecycle общих знаний) —
**~8 из 8.8 s холодной проекции**. Тот же набор строк одним запросом — 0.5 s (9.3 б).

Решение — `Store.ProjectionEvents(ctx, filter) ([]Event, error)`: тот же WHERE, что у
`ListObservationPage` (общий построитель `observationFilterSQL` — единый источник
истины, чтобы пагинированный и однопроходный листинги не разошлись), без `LIMIT` и без
курсора, `ORDER BY` по курсору. `visibleKnowledgeEvents` читает каждый из своих фильтров
одним вызовом; мёртвый `Server.projectKnowledge` (полный replay проекта без фильтра типов —
для `omni` это 1.16 M строк) удалён вместе с `loadEvents` — все пять human-хендлеров
давно шли через `visibleKnowledgeEvents`.

Побочный эффект — заодно закрыт латентный риск: human-хендлеры (invalidate / challenge /
bulk / dismiss / promote) и `diffKnowledge`, `knowledgeChain`, team-run hints теперь тоже
не платят за пейджинг. Тесты-tripwire (`TestKnowledgeProjection*SinglePass`) фиксируют,
что проекция ходит в `ProjectionEvents` и **не** ходит в `ListObservationPage`.

Гипотеза «выделенный projection-запрос даст custom plan» опровергнута 11c: даже с
литеральным `type IN (16 значений)` планировщик выбирает bitmap по `type_time_idx`.
Это осознанный выбор для полного прохода: index scan по `project_occurred_idx` означал бы
random heap access для 95 K tuple, bitmap читает heap последовательно. Диск-сортировка
снята шагом 2a (`work_mem`).

`json.RawMessage` в `scanObservation` остаётся в списке ниже по приоритету (~0.4 s на
replay, ~0.3 s на страницу листинга 500 строк). Если после шагов 2a и 5 проекция всё ещё
дорогая — материализация (отдельная таблица / incremental view), но это уже не
оптимизация, а смена модели.

### 9.5. Шаг 4 — `bytea` для векторов: что сделано и почему не pgvector

Вопрос «образ `pgvector/pgvector:pg17` уже стоит — почему нет HNSW?» разобран по коду:
расширение в БД **не подключено** (`CREATE EXTENSION vector` в репозитории нет ни разу;
ревизия 2026-10-16 это фиксирует), а векторы лежали как JSONB по осознанному решению
из миграции («dimension-agnostic, cosine in-process, pgvector is the scale-up path»). Индекс
пока ничего не дал бы: на стенде `Seq Scan` 14 763 векторов стоит **5 мс**, а 1 832 ms
mean — это `json.Unmarshal` 41 MB JSON-массивов в Go. HNSW ускорил бы этап за 5 мс и не
тронул этап за 1.8 с; на N = 15 K brute-force — единицы миллисекунд, а ANN вдобавок даёт
приближённый результат (recall < 100%) и требует rebuild при смене модели. Плюс у нас
одна таблица на несколько моделей (`dim` — колонка, не `vector(N)`), а neighbors/explore
грузят **весь** корпус — индексу нечего сужать. Порог для pgvector — когда brute-force
станет заметным (ориентировочно 100–500 K × 384), а не «как только появились векторы».

**Что сделано.** `embedding` → `bytea` в layout little-endian float32 (`encodeVector` /
`decodeStoredVector`): 1.5 KB на 384-dim вектор вместо ~2.8 KB, декодинг — `binary.Uint32`
без JSON. Миграция — **в Go, не в SQL** (`migrateKnowledgeEmbeddingBytea` после SQL-файлов
в `Migrate`): в SQL нет float32-декодера для bytea→jsonb и наоборот, а тут тот же кодек, что
в runtime — одна реализация формата вместо двух. Guard — тип колонки в каталоге (один
метазапрос на boot после конвертации). Сама конвертация — одна транзакция: `ADD COLUMN
embedding_bytea` → keyset-стриминг по PK батчами по 500 (память ограничена при любом размере) →
`DELETE` corrupt-строк (kernel пере-эмбеддит через `ListKnowledgeEmbeddingGaps`) →
`DROP`/`RENAME`/`SET NOT NULL`. Прерванный boot — rollback и повтор.

**Совместимость.** Чтение dual: JSON-строки (старые записи в окне rolling-deploy) читаются
всегда — JSON-массив всегда длиннее `4×dim` и начинается с `[`, поэтому двусмысленности нет
(покрыто тестом, включая float32 с первым байтом `[`). Откат кода без отката схемы — старый
binary не читает bytea-строки (skip → пустые векторы, hints деградируют до не-семантических,
не падают) и **не может писать** (`$4::jsonb` в bytea → ошибка upsert). Честный откат
схемы — `migrations/observation_knowledge_embedding_bytea.down.sql`: только вручную, через
`DELETE` + `ALTER TYPE jsonb` и пере-эмбеддинг силами kernel (векторы — производные данные).

Tests: `vector_codec_test.go` (round-trip bit-exact, specials NaN/Inf, layout, legacy JSON,
`[`-байт fallback, corrupt-строки); `embedding_bytea_live_test.go` (legacy-схема → `Migrate` →
тип/NOT NULL/векторы/corrupt удалён/idempotentность/запись после миграции; скип без БД).

**Дефект, пойманный первой выкаткой на стенд (2026-12-02).** Журнал ушёл в crash-loop:
`journal migration knowledge_embedding bytea: ERROR: syntax error at or near "RENAME"
(SQLSTATE 42601)` — 7 секунд после старта, каждый рестарт заново. Финальный `ALTER TABLE` был
одним statement'ом с тремя действиями: `DROP COLUMN embedding, RENAME COLUMN embedding_bytea
TO embedding, ALTER COLUMN embedding SET NOT NULL`. PostgreSQL резолвит все имена колонок
multi-action `ALTER TABLE` **до** выполнения любого из действий — третье действие смотрит на
отсутствующую ещё `embedding` (и на дропаемую jsonb), и парсер падает на `RENAME`. Миграция
честно откатывалась: на стенде `n_tup_del = 0`, колонка осталась jsonb, 15 320 строк целы
(виден только `n_tup_upd = 153 200` = 10 рестартов × полный прогон батчей). Фикс — три
отдельных `Exec` в той же транзакции (атомарность не меняется). Живой тест
`TestKnowledgeEmbeddingByteaMigrationLive` ловил бы это, но **всегда скипался**: до этого дня
локального Postgres не было. Воспроизведено и проверено на `postgres:17` с legacy-таблицей
15 320 × 384-d JSON: `jsonb → bytea`, все строки на месте, 2.8 s; повторный `Migrate` — no-op.

**Попутно поймано live-прогоном (не продукт, тест):** уборка `TestJournalProjectIDsRefreshAfterTTL`
делала `DELETE FROM observation_events` мимо append-only-триггера (P0001) — тест из шага 1
тоже никогда не бежал на БД. Уборка переведена на retention-GUC на одном соединении.

**Правило, которое стоило выучить раньше:** live-тесты, которые скипаются без БД, — это не
тесты. Каждая миграция и каждый `Open` должны хотя бы раз выполниться против настоящего
Postgres до выкатки; на этой машине теперь есть Docker → `postgres:17` поднимается за 5 s.

### 9.6. Шаг 6 — пулы, транспорт, heap, outbox: что сделано и где границы

**6a. `http.Transport` (`internal/httpx`).** Проблема находки №6 — не «дефолтный
транспорт плох», а одна его цифра: `http.DefaultMaxIdleConnsPerHost = 2`. Каждый запрос
сверх двух параллельных к одному хосту заканчивается, находит idle-пул полным и закрывает
соединение — следующий вызов платит за новый TCP + TLS handshake. Горячий путь kernel
(модель, hints, paging журнала, канальные драйверы) ходит на 2–3 хоста на каждый ход
каждого run — ровно этот паттерн. `SharedTransport()` — это `http.DefaultTransport.Clone()`
с `MaxIdleConnsPerHost = 32`: динамик, keep-alive, TLS и HTTP/2-согласование остаются
байтово как у обычного `http.Client` (h2 мультиплексирует и лимита вообще не касается;
поднятый лимит важен для http/1.1-целей, как сервисы адресуют друг друга в compose-сети).
Применён в `kernel/agent.NewActivities` (самый горячий клиент) и в `kernel/outbox.Open`
(publisher → journal). **Границы:** почти все остальные `http.DefaultClient` живут в
`cmd/agent-kernel/` — это незакоммиченный WIP пользователя, там не трогали; при следующем
проходе их стоит перевести на тот же `httpx.SharedTransport()`.

**6b. Явный конфиг `pgxpool` (`internal/pgpool`).** Четыре пула на дефолтах к одной БД —
при том, что на стенде **одна роль на все сервисы** (27 бекендов): серверный `ALTER ROLE`
или `postgresql.conf` ударил бы по всем сразу и умножился. Поэтому лимиты — на клиенте,
per-pool: `MaxConns = 16`, `MinConns = 2`, `MaxConnLifetime = 30m`, `MaxConnIdleTime = 5m`
(`pgpool.Default()`), применено в `kernel/outbox.Open`, `kernel/quota.Open`, `workspace.Open`.
Плюс два сессионных дефолта через `RuntimeParams` (startup packet): `statement_timeout = 120 s`
и `idle_in_transaction_session_timeout = 60 s`. Первый — страховка от зависшего запроса,
который вечно держит слот пула (и от случайного seq scan в poll-цикле на 1.3 GB таблицы);
120 s — **намеренно щедро**, потому что через те же пулы идут миграции, и backfill на
большой таблице легитимно занимает минуты (redact_repair на 1.3 M строк — секунды, все
замеренные statement-ы стенда — короче). Второй закрывает бекенд, брошенный в открытой
транзакции: он держит локи и снапшот (блокирует vacuum), а для pooled-соединения в
долгоживущем процессе клиент «уйдёт» может быть никогда.

Нюанс, который всплыл при тестировании: pgx кладёт `options=-c statement_timeout=…` из URL
в `RuntimeParams["options"]` одной строкой, а **не** разворачивает в отдельный ключ. Наивный
`if _, set := params[name]` добавил бы дефолт вторым экземпляром того же GUC — и исход
решился бы порядком применения на сервере, а не намерением оператора. `pgpool.SetDefault`
разбирает `options` (`-c n=v`, `-cn=v`, `--n=v`) и считает такие имена уже заданными.
Тот же хелпер теперь используется в `observation/postgres.Open` для `work_mem` (шаг 2a) —
контракт `work_mem_test.go` («URL выигрывает») сохранён, а дыра с `options=-c work_mem`
закрыта. Пул journal остаётся с дефолтами pgx по размеру (у него свой профиль нагрузки —
`work_mem`, а не лимит соединений); при желании его тоже можно провести через `pgpool.New`.

**6c. min-heap top-K (`observation/httpapi/knowledge_embeddings.go`).** `neighbors` грузил
все векторы, считал cosine для каждого, затем **insertion sort O(N²)** по всем прошедшим
floor и обрезал до 10. Теперь — `container.Heap` размером ≤ 10 (min-heap с худшим в корне):
O(N log K). Floor `min_score` (0.35) и порядок «лучшие первыми» сохранены; при равном score
выигрывает ранее встреченный (стабильно для одинакового входа). Кандидаты другой
размерности отфильтровываются до кучи. Тесты: 1 000 случайных векторов → top-10 совпадает с
наивной стабильной сортировкой; floor/короткий корпус; end-to-end через handler.

**6d. Outbox cleanup — кода менять не нужно.** Он уже есть: часовой тикер в
`cmd/agent-kernel/main.go` → `CleanupDelivered(ctx, 7×24h)` батчами по 1000. На стенде
308 555 delivered-строк / 718 MB — это значит либо «код ещё не выкатан», либо «строки
моложе 7 дней». Диагностика — в §9.2 (`deletable`). Сокращать retention (7 d → 24 h) —
решение оператора, и оно в `main.go` (WIP-файл), поэтому здесь только предложено.

**Чего шаг 6 не делает:** четыре ~16 M-вызовов/мес poll-запроса (`conversation_*`,
artifact review) — это отдельный пункт (бэкофф поллинга), не пул и не транспорт.

**Инфраструктурный нюанс, пойманный Docker-сборкой (дважды):** `Dockerfile`
копирует исходники в build-контекст **явным списком каталогов**, а `.dockerignore` — это
**allowlist** (`*` исключает всё, `!path` возвращает). Новая директория верхнего уровня
`internal/` нуждается в **обеих** строках: без `COPY internal` сборка падала с `no required
module provides package …/internal/pgpool`, а с ней, но без `!internal` в `.dockerignore` —
с `"/internal": not found` (тот же класс, что уже был с LICENSE в dccd187d). Исправлены
обе. Правило на будущее: новый пакет верхнего уровня = `COPY` в `Dockerfile` **и** `!path`
в `.dockerignore`; проверять не `go build ./...` в репозитории, а сборкой в контексте,
собранном по allowlist (`grep '^!' .dockerignore`).

### 9.7. Шаг 8 — дроп мёртвых индексов: только доказанные

Правило из этого аудита: **не дропать и не создавать индекс без EXPLAIN на реальных
данных**. Три индексные гипотезы в ходе аудита были опровергнуты стендом (9.3) — каждая
стоила пользователю времени. Поэтому критерий «мёртвый» строгий: `idx_scan = 0` на стенде
с 1.16 M событий и неделями аптайма **И** живой близнец с теми же колонками.

| Индекс | Решение | Почему |
|---|---|---|
| `observation_events_project_time_idx` — 219 MB, 0 сканов | **дропнут** | точный дубликат `project_occurred_idx` (те же 5 колонок в том же порядке; 26 678 сканов) |
| `knowledge_id_idx`, `scope_kind_idx`, `scope_unit_idx` — 0 сканов | **оставлены** | обслуживают фильтры `knowledge_id` / `scope_kind` / `scope_id` (shared knowledge); на стенде этих данных может просто не быть — 0 сканов ничего не доказывает |
| `file_changed_path_idx` — 0 сканов | **оставлен** | то же: история файла нужна только при наличии `file.changed`-событий |
| `observation_events_project_id_idx` — 8.8 MB | **дропнуть вручную** | создан в ходе проверки шага 1, в коде его нет — `DROP INDEX CONCURRENTLY` (9.3) |

**Реализация.** Baseline `observation_events.up.sql` пересоздаёт свои индексы с
`IF NOT EXISTS` **на каждый boot**, поэтому просто `DROP INDEX` в новой миграции был бы
бессмысленным — следующий boot вернул бы 219 MB обратно. Отсюда три части:
(1) `CREATE INDEX … project_time_idx` убран из baseline (свежая установка его не строит);
(2) новый файл `observation_events_dead_indexes.up.sql` — `DROP INDEX IF EXISTS` (идемпотентен,
на следующих boot — no-op); (3) `.down.sql` для полноты. Файл зарегистрирован в
`journalMigrations` **последним**: на БД, migrated до этого изменения, близнец должен быть
построен файлом `indexes` раньше, чем дропнется дубль — проекция ни на один boot не
остаётся без индекса. `DROP INDEX` — обычный, не `CONCURRENTLY`: runner выполняет файл
multi-statement `Exec` в неявной транзакции, где `CONCURRENTLY` нелегален. Lock: ACCESS
EXCLUSIVE на `observation_events` на миллисекунды catalog-update (файлы индекса unlink-аются,
не сканируются) — на boot journal, до приёма трафика. Страховка от регресса —
`TestDeadDuplicateIndexDroppedNotRebuilt` (baseline не строит, близнец существует, дроп есть,
`CONCURRENTLY` только в комментариях, недоказанные индексы не затронуты).
