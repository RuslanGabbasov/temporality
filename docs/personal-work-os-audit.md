# Personal Work OS — аудит кодовой базы и план реализации

**Статус:** Этап 0 (аудит) выполнен; ниже — принятые решения, модель данных и
REST-контракт, по которым реализуются Этапы 1–2 и MVP-часть Этапа 3 ТЗ
[`personal-work-os.md`](personal-work-os.md).

Связанные документы: `system-dashboard.md` («Мой день» — персональный лендинг
дашборда), `supervisor-model.md` (модель-супервайзер), `sagas.md` (саги),
`org-structure.md` (люди и роли), `artifact-lifecycle.md` (согласования).

---

## 1. Карта существующих механизмов (результат аудита)

| Понятие ТЗ | Что существует в Temporality | Путь | Решение |
|---|---|---|---|
| Dashboard → «Мой день» | Персональный лендинг: бриф супервайзера + факты (запуски, согласования, обучение, метрики) + TickTick-lite GTD-доска | `debugger/src/brief/PersonalBrief.tsx`, `cmd/agent-kernel/personalbrief.go`, `workspace/userbrief.go`, миграции 0040–0041 | **Расширить**: доска todo заменяется областями Personal Work OS (фокус/план/inbox/ожидания/обзор), бриф-нарратив остаётся частью «Фокуса дня» |
| Task (личное обязательство) | `user_todo` — примитивный GTD-список (id, user_id, grp, text, note, due, sort) | `workspace/userbrief.go`, `/v1/dashboard/todos`, `/v1/internal/todos` (агентские инструменты) | **Расширить и переименовать** в `work_task` (одна модель деятельности, без параллельной сущности). Старые todo-эндпоинты сохраняются как адаптеры над `work_task` |
| Task (единица исполнения агента) | `workspace_task` + `workspace_run` (поручение агенту, запуски, делегирование) | `workspace/models.go`, `kernel/harness` | **Не трогать** — это контур исполнения («не создавать параллельную инфраструктуру исполнения», §11.1). Персональная задача связывается с запуском через `work_task.delegation` |
| Project | `workspace_project` (name, description, archived, org_units, default_agent) + `workspace_project_member` (участники с ролями) | `workspace/models.go` | **Расширить** минимумом полей ТЗ 4.2: `owner_id`, `status`, `tags`, `context_refs`, `related_projects`. Новые колонки nullable/default — существующие компоненты не затрагиваются |
| Saga | Журнальные события `saga.registered`/`saga.attached`, проекция при чтении, инструменты `saga_register`/`saga_attach`, роуты привязки задач | `docs/sagas.md`, `cmd/agent-kernel/sagalifecycle.go`, `sagacurate.go` | **Переиспользовать как есть**: `work_task.saga_id` ссылается на существующую сагу; новые саги создаются существующим механизмом |
| Agent Runs / делегирование агентам | `workspace_run`, delegate/plan, дерева делегирования, доказательства выполнения | `kernel/harness`, `DelegationTree.tsx`, `agent-delegation.md` | **Переиспользовать**: делегирование из карточки задачи создаёт связь `work_task.delegation` → run/workspace_task (Этап 4 углубляет) |
| Делегирование людям / ожидания | `HumanRequest` (ask_human: pending/delivered/answered/expired), доставка в каналы | `workspace/humanrequest.go`, `org-structure.md` §28 | **Переиспользовать как транспорт вопросов**; ожидания в органайзере — состояние `waiting`/`blocked` + `work_task.expectation` |
| Journal | append-only события, `schemas/temporality.event.v1.schema.json`, чтение с курсорами | `observation/`, `cmd/temporality-journal` | **Переиспользовать** для источников контекста (`source_refs`) и (следующая поставка) эмиссии событий `task.*` |
| Супервайзер | Installation-wide судья/наблюдатель: кейсы, очередь, вердикты; личный бриф пишет модель-супервайзер (`withSupervisorPurpose`) | `cmd/agent-kernel/personalbrief.go`, `supervisorcases.go`, `supervisorusage.go`, `Supervisor.tsx` | **Переиспользовать** модель-супервайзер (`supervisorUsageClient`) для разбора входящих и обогащения задач; личный супервайзер — новый продуктовый слой поверх той же модели |
| Inbox / входящие | `InboundMessages`, intake-классификация (task/amendment), чаты/конверсации, результаты агентов | `cmd/agent-kernel/intake.go`, `inboundmessage.go`, `channels.md` | **Новый** `work_inbox_item` как единый поток предложений; источники подключаются постепенно (сначала ручной ввод и быстрое добавление) |
| Календарь | Отсутствует (только scheduled-поля задач) | — | Контракт: `GET /v1/dashboard/workday` отдаёт `calendar: []`; интеграция подключается позже без изменения модели |
| Пользователи/участники | `workspace_user` (id, name, email, role, org_unit, job_title), ProjectMember, OrgUnitRole | `workspace/models.go` | **Переиспользовать** для owner/участников задач |
| История/события | Journal + access audit (`RecordAccessAudit`) | `observation/`, `workspace/audit.go` | **Новый** `work_task_event` — доменная история задач (§8, §11.3); эмиссия в Journal — следующая поставка |

### Что явно НЕ делается в этой поставке (§16)

Портфель проектов, оргструктура, BPM-процессы, бюджеты, компетенции, корпоративные
роли доступа, авто-назначение обязательств людям без подтверждения, замена
календаря.

---

## 2. Принятые архитектурные решения

1. **Единая модель деятельности.** `user_todo` → `work_task` (rename + расширение).
   Старые `/v1/dashboard/todos` и `/v1/internal/todos` (инструменты агентов)
   продолжают работать как адаптеры: GTD-группы ↔ статусы, text ↔ title,
   note ↔ description, due ↔ deadline. Параллельной таблицы задач нет.
2. **Задача ≠ запуск.** `work_task` — обязательство пользователя; `workspace_run` —
   исполнение. Завершение Agent Run не закрывает задачу автоматически (§7.2):
   связь через `work_task.delegation`, результат требует проверки → статус `review`.
3. **Project** — существующий `workspace_project` + минимум персональных полей.
   Одна и та же работа видна «в контексте проекта» рядом с агентской работой.
4. **Saga** — только существующие журнальные саги; `work_task.saga_id` хранит id.
5. **Супервайзер работает асинхронно** (§11.4): POST входящего → строка
   `work_inbox_item` в состоянии `processing` → фоновый разбор моделью →
   `proposal_ready` / `needs_clarification` / `failed`. Исходное сообщение не
   теряется ни при каком сбое. Стейл-`processing` доразбирается лениво при чтении.
6. **Предложение ≠ факт** (§12.4): каждый атрибут предложения несёт
   `source` (user|context|model), `confidence` (high|medium|low), `justification`,
   `needs_confirmation`. UI различает факты и предположения визуально.
7. **Идемпотентность и дедупликация** (§11.6): принятие предложения переводит
   строку в `applied` атомарно (повторное принятие ничего не создаёт); детерминированный
   поиск дубликатов + подсказка модели; при обнаружении дубликата предложение
   рекомендует обновить существующую задачу.
8. **Производительность** (§11.5): списки — серверная фильтрация + limit/offset;
   «Мой день» не читает журнал и всю историю; агрегаты загрузки считаются на
   лету из дневного среза.

---

## 3. Модель данных (миграция `0048_work_os`)

### work_task (переименованный и расширенный `user_todo`)

| Поле | Тип | Назначение |
|---|---|---|
| id | TEXT PK | `task-<hex>` |
| owner_id | TEXT NOT NULL | ответственный (backfill: user_id) |
| created_by | TEXT NOT NULL | инициатор (backfill: user_id) |
| title | TEXT NOT NULL | краткое название (backfill: text) |
| description | TEXT NOT NULL | описание результата (backfill: note) |
| intent | TEXT NOT NULL | исходное намерение |
| status | TEXT NOT NULL | inbox, proposed, ready, scheduled, in_progress, waiting, blocked, review, done, cancelled, archived |
| priority | TEXT NOT NULL | critical, high, medium, low |
| deadline | TIMESTAMPTZ | срок (backfill: due) |
| deadline_type | TEXT NOT NULL | hard, target, suggested, none — рекомендованный срок не становится обязательством автоматически |
| scheduled_start / scheduled_end | TIMESTAMPTZ | временной блок работы |
| estimated_minutes / actual_minutes | INT | трудоёмкость (длительности в минутах) |
| project_id | TEXT | → workspace_project.id |
| saga_id | TEXT | → существующая сага |
| parent_task_id | TEXT | родительская задача (иерархия) |
| tags | JSONB `[]` | теги |
| context_refs | JSONB `[]` | `[{kind, ref, title, url}]` — ссылки на контекст (§4.5) |
| source_refs | JSONB `[]` | источники возникновения |
| expectation | JSONB \| null | `{expected_result, expected_at, next_event, blocker}` — ожидания (§3.4) |
| delegation | JSONB \| null | `{kind: agent\|human, agent_id, run_id, workspace_task_id, requested_at, expected_result}` (§7) |
| sort | INT | ручной порядок |
| created_at / updated_at / completed_at | TIMESTAMPTZ | |

Старые колонки `user_id`, `text`, `note`, `grp`, `due` после миграции отсутствуют
(обратная миграция восстанавливает форму `user_todo`).

### Связанные таблицы

- `work_task_participant (task_id, user_id, role, created_at, created_by)` —
  роли: owner, contributor, reviewer, stakeholder, requester (MVP: первые три).
- `work_task_dependency (task_id, linked_task_id, kind, created_at, created_by)` —
  kind: blocks, depends_on, related, duplicate (parent/child — через parent_task_id).
- `work_task_event (id, task_id, actor, kind, payload JSONB, created_at)` —
  история изменений; kind из перечня §11.3: task.created, task.updated,
  task.status_changed, task.deadline_changed, task.assigned, task.participant_added,
  task.delegated, task.blocked, task.unblocked, task.completed, task.cancelled,
  task.review_requested, task.dependency_created, project.created, project.updated,
  agent.result_available.
- `work_inbox_item` — входящие предложения (§3.3, §11.4):

| Поле | Назначение |
|---|---|
| id | `wi-<hex>` |
| user_id | владелец потока |
| text | исходное сообщение (сохраняется всегда) |
| classification | task, commitment, idea, info, reminder, request, delegation_offer, decision, agent_result |
| state | processing, proposal_ready, needs_clarification, failed, applied, rejected, deferred |
| source_kind / source_ref / source_title | источник (message, chat, meeting, agent, journal, document, note) |
| group_key | группировка связанных предложений (одно обсуждение — одна пачка) |
| proposal | JSONB: `task` (предлагаемые атрибуты), `fields[]` (source/confidence/justification/needs_confirmation), `links` (project/saga/duplicates/participants с обоснованиями), `question`, `clarifications[]` |
| applied_task_id | созданная/обновлённая задача |
| error | причина failed (исходный текст не теряется) |
| created_at / updated_at / decided_at | |

### Расширение workspace_project

`ADD COLUMN IF NOT EXISTS owner_id TEXT NOT NULL DEFAULT ''`,
`status TEXT NOT NULL DEFAULT 'active'` (active, paused, done),
`tags JSONB NOT NULL DEFAULT '[]'`,
`context_refs JSONB NOT NULL DEFAULT '[]'`,
`related_projects JSONB NOT NULL DEFAULT '[]'`.
Участники проекта — существующие `workspace_project_member`.

---

## 4. REST-контракт (kernel API, самоскоуплено на пользователя)

Все пути ниже монтируются в `cmd/agent-kernel` (префикс прокси `/kernel-api`).
Чтение — `RoleReader`, изменение персональных объектов — как и у todo
(самоскоуп через `requestUserID`), изменение проектов — `RoleWriter`.

### Задачи

- `GET /v1/dashboard/tasks` — фильтры: `status` (CSV), `project`, `saga`, `tag`,
  `q` (поиск по title/description/intent), `due` (`overdue|today|week|none|any`),
  `scope` (`mine|all` — mine: owner/участник/инициатор), `sort`
  (`deadline|priority|updated|created`), `limit`, `offset`.
  → `{"tasks": [Task], "total": N}`.
- `POST /v1/dashboard/tasks` — быстрое создание; тело — любое подмножество полей
  Task (title обязателен). → 201 `{"task": Task}`.
- `GET /v1/dashboard/tasks/{id}` → `{"task": Task, "participants": [...], "dependencies": [...]}`.
- `PATCH /v1/dashboard/tasks/{id}` — частичное обновление любых полей; диффы
  порождают события истории (status_changed, deadline_changed, assigned, …).
  Статус→done проставляет completed_at=now; уход с done сбрасывает.
  → `{"task": Task}`.
- `DELETE /v1/dashboard/tasks/{id}` → `{"deleted": true}` (отмена/архив — через PATCH).
- `GET /v1/dashboard/tasks/{id}/events` → `{"events": [{id, kind, actor, payload, created_at}]}`.
- `GET|POST /v1/dashboard/tasks/{id}/participants`,
  `DELETE /v1/dashboard/tasks/{id}/participants/{user_id}` (role в query).
- `GET|POST /v1/dashboard/tasks/{id}/dependencies`,
  `DELETE /v1/dashboard/tasks/{id}/dependencies/{linked_task_id}` (kind в query).

Task JSON (финальный):

```json
{
  "id": "task-…", "title": "…", "description": "…", "intent": "…",
  "status": "ready", "priority": "high",
  "owner_id": "u1", "owner_name": "…", "created_by": "u1",
  "deadline": "2026-12-05T18:00:00Z", "deadline_type": "target",
  "scheduled_start": null, "scheduled_end": null,
  "estimated_minutes": 90, "actual_minutes": null,
  "project_id": "", "saga_id": "", "parent_task_id": "",
  "tags": ["…"],
  "context_refs": [{"kind": "message", "ref": "…", "title": "…", "url": "…"}],
  "source_refs": [{"kind": "user", "ref": "…", "title": "…"}],
  "expectation": {"expected_result": "…", "expected_at": "…", "next_event": "…", "blocker": "…"},
  "delegation": {"kind": "agent", "agent_id": "…", "run_id": "…", "workspace_task_id": "…",
                 "requested_at": "…", "expected_result": "…"},
  "sort": 0, "created_at": "…", "updated_at": "…", "completed_at": null
}
```

### Проекты

- `GET /v1/dashboard/projects` → `{"projects": [{id, name, description, owner_id,
  owner_name, status, tags, context_refs, related_projects, archived, created_at, updated_at}]}`.
- `POST /v1/dashboard/projects` `{name, description?, owner_id?, tags?}` → 201 `{"project"}`.
- `PATCH /v1/dashboard/projects/{id}` → `{"project"}`.

### Inbox (входящие предложения)

- `POST /v1/dashboard/inbox` `{text, source_kind?, source_ref?, source_title?, group_key?}`
  → 202 `{"item": InboxItem}` (state=processing, разбор асинхронный).
- `GET /v1/dashboard/inbox?state=open|processing|proposal_ready|needs_clarification|failed|applied|rejected|deferred|all&group=…`
  → `{"items": [InboxItem]}`.
- `POST /v1/dashboard/inbox/{id}/accept` `{"task": {… переопределения …}, "create_new": bool}` → `{"item", "task"}` —
  создаёт задачу (или обновляет найденный дубликат, если proposal рекомендовал
  `dedupe_task_id`; `create_new: true` — явное согласие на новую задачу вопреки
  дедупликации); state=applied, источник сохраняется в source_refs.
- `POST /v1/dashboard/inbox/{id}/reject` `{"reason"?}` → `{"item"}` (причина сохраняется в item).
- `POST /v1/dashboard/inbox/{id}/defer` `{"until"?}` → `{"item"}` (state=deferred).
- `POST /v1/dashboard/inbox/{id}/merge` `{"task_id"}` → `{"item", "task"}` (контекст
  приклеивается к существующей задаче).
- `POST /v1/dashboard/inbox/{id}/clarify` `{"answer"}` → `{"item"}` (повторный разбор
  с учётом ответа; вопрос и ответ сохраняются в proposal.clarifications).
- `POST /v1/dashboard/inbox/{id}/retry` → `{"item"}` (повторный асинхронный разбор
  failed/залипших элементов; исходный текст неизменен).

InboxItem / Proposal JSON:

```json
{
  "id": "wi-…", "user_id": "u1", "text": "до пятницы разобраться с производительностью базы знаний",
  "classification": "task", "state": "proposal_ready",
  "source_kind": "message", "source_ref": "", "source_title": "",
  "group_key": "",
  "proposal": {
    "task": {"title": "…", "description": "…", "intent": "…", "priority": "high",
             "deadline": "…", "deadline_type": "target", "estimated_minutes": 120,
             "tags": ["…"], "project_id": "", "saga_id": "", "parent_task_id": ""},
    "fields": [{"field": "deadline", "value": "…", "source": "user",
                "confidence": "high", "justification": "срок назван пользователем",
                "needs_confirmation": false}],
    "links": {"project_id": "", "project_reason": "", "saga_id": "", "saga_reason": "",
              "duplicates": [{"task_id": "", "title": "", "reason": ""}],
              "participants": [{"user_id": "", "name": "", "role": "contributor",
                                "reason": "", "confidence": "medium"}]},
    "question": "",
    "clarifications": [{"question": "", "answer": ""}],
    "dedupe_task_id": ""
  },
  "applied_task_id": "", "error": "",
  "created_at": "…", "updated_at": "…", "decided_at": null
}
```

### «Мой день» (фокус, план, загрузка, ожидания)

- `GET /v1/dashboard/workday?date=YYYY-MM-DD` →

```json
{
  "date": "2026-12-02",
  "focus": [{"task_id": "", "title": "", "reason": "жёсткий срок сегодня", 
             "status": "", "priority": "", "deadline": null, "estimated_minutes": null}],
  "today": [Task], "unscheduled": [Task], "overdue": [Task], "expectations": [Task],
  "blocks": [{"task_id": "", "title": "", "start": "…", "end": "…", "kind": "task|meeting|focus|buffer"}],
  "free": [{"start": "…", "end": "…"}],
  "load": {"capacity_minutes": 480, "scheduled_minutes": 0, "estimated_minutes": 0,
           "committed_minutes": 0, "overloaded": false},
  "calendar": []
}
```

Фокус — 3–5 задач с детерминированными обоснованиями (просрочка, жёсткий срок,
зависимости, загрузка); порядок — по последствиям невыполнения, не только по
приоритету (§3.1). Рабочее окно: 09:00–18:00 UTC (контракт для календаря).

- `POST /v1/dashboard/workday/replan` `{"date"}` → `{"proposals": [{"id", "task_id",
  "title", "action": "move|schedule|defer", "to_date", "to_start", "to_end", "reason"}]}` —
  предложение перепланирования при перегрузке/конфликтах (§6.3).
- `POST /v1/dashboard/workday/replan/apply` `{"proposals": [ … ]}` → `{"updated": [Task]}` —
  принять все или отдельные (idempotent; клиент выбирает, что применять).

### Служебное

- Старые `/v1/dashboard/todos` и `/v1/internal/todos` сохранены (адаптеры над
  work_task: group ↔ status, text ↔ title, note ↔ description, due ↔ deadline).
- `POST /v1/dashboard/tasks/{id}/participants` тело `{user_id, role}` → `{"participant"}`;
  `POST /v1/dashboard/tasks/{id}/dependencies` тело `{linked_task_id, kind}` → `{"dependency"}`.
- Даты: `YYYY-MM-DD` в deadline трактуется как 18:00 UTC этого дня; дедлайн,
  заданный пользователем без типа, получает `target`; предложенный моделью —
  `suggested` (никогда не становится обязательством автоматически, §4.1).
- Область видимости «Мой день» (workday) — задачи, где пользователь owner или
  создатель (день планирует его ёмкость); списки задач — owner/создатель/участник.
- Проекты: id — slug названия (конвенция существующего создания проектов),
  конфликт названия → 409.

---

## 5. Сценарии супервайзера (Этап 2, в этой поставке)

1. **Быстрое добавление** (§9.1): текст → `POST /v1/dashboard/inbox` → предложение
   с обогащением → Принять/Изменить/Отклонить/Отложить. Кнопка «создать как
   есть» — мгновенный `POST /v1/dashboard/tasks` без ожидания модели.
2. **Разбор входящих** (§5.2): извлечение намерения, срока (тип срока), приоритета,
   тегов, оценки; поиск проекта/саги/дубликатов; предложение участников; каждый
   атрибут — с источником, уверенностью и обоснованием (§5.2 «Обогащение»).
3. **Уточнение** (§5.2): при низкой уверенности — вопрос вместо необоснованного
   обязательства; ответ возвращается в разбор (`clarify`).
4. **Дедупликация** (§5.3): детерминированное сходство заголовков + подсказка
   модели; предложение «обновить существующую задачу» вместо новой.
5. **Перепланирование** (§6.3): перегрузка дня → предложения переносов с
   обоснованием; пользователь применяет выборочно.

Необоснованные обязательства не создаются автоматически: любая значимая
мутация — только после явного принятия предложения (уровень автономности 1–2,
§10; уровни 3–4 — следующие поставки).

## 6. Статус реализации (итог поставки)

Реализовано: **Этап 0** (этот документ), **Этап 1** целиком (модель, участники,
зависимости, context/source refs, история, Inbox, новый «Мой день», быстрое
добавление и редактирование), **Этап 2** в основном (разбор входящих, обогащение
с обоснованиями и уровнями уверенности, дубликаты, участники, уточнения,
асинхронность), **Этап 3** (дневное и недельное планирование, временная шкала с
drag-and-drop и сессиями, оценка загрузки, контроль конфликтов, переносы,
предложения перепланирования, ежедневные обзоры), **Этап 4** (участники,
совместные представления, делегирование людям через Inbox с подтверждением,
делегирование агентам через существующий контур исполнения, проверка
результатов Agent Runs свипом, контроль зависимостей, уведомления) и критерии
§15 целиком.

Код: миграции `migrations/workspace/0048_work_os.*`, `0049_work_task_block`,
модель и хранилище `workspace/workos.go` (+ адаптеры `workspace/userbrief.go`),
роуты и супервайзер `cmd/agent-kernel/workos.go`, `workos_supervisor.go`,
`workos_delegation.go`, UI `debugger/src/workday/*` (+ `kernelApi.ts`,
`brief/PersonalBrief.tsx`, локали). Тесты: `workspace/workos_test.go`,
`workspace/workos_live_test.go` (по `TEMPORALITY_TEST_DATABASE_URL`),
`cmd/agent-kernel/workos*_test.go`, `debugger/src/workday/*.test.*`.

## 7. Контракт Этапов 3–4 и системы меток (вторая поставка — реализована)

Хранилище и роуты готовы: миграции `0048` (метки — `text[]`, семантика каталога
артефактов) и `0049_work_task_block` (сессии на таймлайне), методы
`workspace/workos.go` (блоки CRUD, `ListWorkTaskTags`, фильтр `Tags`
с AND-семантикой, `ParticipantID`), live-тест `workspace/workos_live_test.go`
(прогоняется по `TEMPORALITY_TEST_DATABASE_URL`, включая пустые коллекции и
пересборку схемы). Замечания к wire-форме: `delegation.status`/`user_id`
выводятся производным полем поверх событий (источник — история задачи),
строки обзора дня — `{id, title, status, deadline}`.

### 7.1. Метки (единая система с артефактами)

- Семантика ровно как в `docs/artifact-registry.md`: lowercase, trim, дедуп,
  сортировка; фильтр — AND (`tag=a,b`); каталог — top-200 по частотности.
- `GET /v1/dashboard/tasks/tags` → `{"tags": [{"tag": "…", "count": N}]}` —
  каталог по видимым задачам. Подсказки в UI сливают его с существующим
  `GET /v1/workspace/artifacts/tags`.
- Теги задач/проектов нормализуются на любой записи (POST/PATCH).

### 7.2. Блоки времени (time blocking, §3.2)

Блок = рабочая сессия задачи; таблица `work_task_block` — источник истины для
таймлайна и загрузки; `scheduled_start/scheduled_end` задачи зеркалят ПЕРВЫЙ
блок (для списков/фильтров); задача со scheduled без блоков рисуется одним
синтетическим блоком.

- `GET /v1/dashboard/tasks/{id}/blocks` → `{"blocks": [Block]}`
- `POST /v1/dashboard/tasks/{id}/blocks` `{start, end, kind?, note?}` → 201 `{"block"}`
- `PATCH /v1/dashboard/blocks/{id}` `{start?, end?, kind?, note?}` → `{"block"}`
- `DELETE /v1/dashboard/blocks/{id}` → `{"deleted": true}`
- Block: `{id, task_id, start, end, kind: task|focus|buffer|meeting, note, created_by, created_at}`.
  Разделение на сессии — несколько POST; объединение — PATCH одного + DELETE
  второго (UI-экшены «Разделить»/«Объединить»).

### 7.3. Неделя, конфликты, обзор дня (Этап 3)

- `GET /v1/dashboard/workday?date=D&span=day|week`: span=day — прежний ответ +
  `load.actual_minutes` + `conflicts: [{kind: overlap|deadline|capacity, message, task_ids}]`;
  span=week — `{date, span: "week", days: [dayView × 7 (пн–вс)]}`, где dayView —
  дневной объект без focus.
- `GET /v1/dashboard/workday/review?date=D` → `{date, done, remaining, to_move,
  new_commitments, needs_confirmation: [{kind: inbox|review, id, title, text}],
  changed: [{kind, count}], summary: [string]}` — ежедневный обзор (§9.4):
  детерминированный дайджест + опциональный нарратив модели (degrade как у
  брифа).

### 7.4. Делегирование (Этап 4)

- **Людям (§7.3):** `POST /v1/dashboard/tasks/{id}/delegate-human`
  `{user_id, expected_result?, expected_at?, note?}` → `{"item", "task"}` —
  получателю уходит inbox-элемент `delegation_offer` (proposal.dedupe_task_id =
  id задачи), задача: status=waiting, expectation заполнен,
  delegation={kind: human, user_id, status: pending}. Принятие предложения
  (accept) переводит owner_id на получателя (created_by остаётся инициатор),
  status=ready, delegation.status=accepted, события `task.assigned` +
  `task.delegated`. Отклонение: delegation.status=rejected, задача возвращается
  в ready (обе стороны видят исход через уведомления).
- **Агентам (§7.2):** `POST /v1/dashboard/tasks/{id}/delegate-agent`
  `{agent_id, project_id?, mode: execute|research|decide|part|review, prompt?,
  expected_result?}` → `{"delegation", "workspace_task_id", "project_id",
  "agent_id"}` — создаётся существующий `workspace_task` (контур исполнения),
  work_task.delegation={kind: agent, agent_id, workspace_task_id, …},
  status=in_progress, событие `task.delegated`. Запуск рана — СУЩЕСТВУЮЩИЙ
  `POST /v1/workspace/tasks/{taskID}/runs` (frontend вызывает текущий
  `workspaceApi.startRun`) — политики/квоты/HITL переиспользуются без изменений.
- **Проверка результатов (§7.2):** фоновый свип `StartWorkDelegationSweep`
  (≈3 мин + ленивый проход на GET workday): ран делегации завершился успешно →
  status=review + expectation «проверить результат агента» + событие
  `agent.result_available`; все раны упали → status=blocked + blocker=ошибка +
  `task.blocked`. Прогресс рана в карточке — через существующие run-эндпоинты.
- **Участники (§7.1):** `POST /v1/dashboard/tasks/{id}/suggest-participants` →
  `{"proposal": {participants: [{user_id, name, role, reason, confidence}]}}` —
  подсказка супервайзера; применение — существующий POST participants.

### 7.5. Контроль зависимостей и уведомления (Этап 4)

- Завершение/отмена задачи T: зависимые (linked_task_id=T, kind∈{blocks,
  depends_on}) в blocked → ready + событие `task.unblocked`.
- Перевод в blocked: expectation.blocker заполняется незавершёнными
  зависимостями (заголовки).
- `GET /v1/dashboard/notifications` → `{"notifications": [{id, kind:
  delegation_offer|delegation_result|review_ready|unblocked|overdue|proposal,
  title, text, task_id?, item_id?, created_at}]}` — производная лента за 7 дней
  (без read-состояния; бейдж — количество). Канальные уведомления (Matrix и
  пр.) — следующая поставка поверх существующих каналов.

### 7.6. Совместные представления (§3.5, §7.1)

- `GET /v1/dashboard/tasks?participant=<user_id>` — задачи одного участника
  (включая owner); UI: группировка «По участникам» + фильтр в списке.

## 8. Интеграция с календарём (третья поставка — реализована)

Ответ на выбор технологии: **CalDAV (RFC 4791)** — универсальный протокол для
iCloud, Google Calendar, Nextcloud, Zimbra, SOGo, Fastmail и большинства
корпоративных серверов; **Exchange CalDAV не поддерживает** — для on-prem
Exchange/M365 нужен **EWS** (`FindItem` + `CalendarView`; для M365 — OAuth2
client credentials); универсальный запасной путь для чего угодно — **ICS-подписка**
(секретная ссылка в iCal есть у любого сервера). Реализуются все три
провайдера в режиме read-only («занятые слоты»). Повторяемые события
разворачиваются в конкретные вхождения (EWS — сервером, CalDAV/ICS —
`kernel/calendar` через rrule-go).

### 8.1. Модель (миграция `0050_work_calendar`)

- `workspace_calendar` — подключение: provider (`caldav|ews|ics`), url,
  username, auth_kind (`basic|oauth2`), oauth_tenant/client_id, запечатанные
  креденшелы (`password_ciphertext/nonce` через `workspace.SealSecret`,
  мастер-ключ `KERNEL_SECRET_MASTER_KEY`; ICS без пароля работает без ключа),
  timezone, enabled, sync_interval_minutes, last_sync_at/error.
- `workspace_calendar_event` — кэш конкретных вхождений в скользящем окне
  (события — только занятость, никогда не задачи, §6.4).

### 8.2. Пакет `kernel/calendar`

`Config{Provider, URL, Username, Password, AuthKind, OAuthTenant,
OAuthClientID, Timezone}` → `New(cfg) (Provider, error)`;
`Provider.Fetch(ctx, from, to) ([]Event, error)`;
`Event{UID, Title, Location, Start, End, AllDay, Busy, Recurring}`.
Провайдеры: `caldav.go` (go-webdav, REPORT calendar-query), `ews.go` (SOAP
FindItem/CalendarView, Basic + OAuth2), `ics.go` (GET + парсер iCalendar +
RRULE/EXDATE). `Busy=false` для TRANSPARENT/Free — рисуется как свободное
время.

### 8.3. Синхронизация и REST

Свип `StartCalendarSyncLoop` (тик ~5 мин, окно now−7д..now+30д, интервал на
календарь, ошибка → last_sync_error) + «Синхронизировать сейчас».

- `GET /v1/dashboard/calendars` → `{"calendars": [{id, name, provider, url,
  username, auth_kind, oauth_tenant, oauth_client_id, timezone, enabled,
  sync_interval_minutes, last_sync_at, last_sync_error, has_password}]}`
  (креденшелы никогда не сериализуются).
- `POST /v1/dashboard/calendars` `{name, provider, url, username?, password?,
  auth_kind?, oauth_tenant?, oauth_client_id?, timezone?, enabled?,
  sync_interval_minutes?}` → 201 `{"calendar"}`.
- `PATCH /v1/dashboard/calendars/{id}` — частичное (password write-only:
  отсутствует в запросе → не меняется) → `{"calendar"}`.
- `DELETE /v1/dashboard/calendars/{id}` → `{"deleted": true}` (с кэшем событий).
- `POST /v1/dashboard/calendars/{id}/test` → `{"ok", "message", "sample": N}` —
  проверка подключения без сохранения (маленькое окно).
- `POST /v1/dashboard/calendars/{id}/sync` → `{"calendar"}` — синхронизация
  по требованию.

Все маршруты самоскоуплены (свой календарь — свой user_id; чужой id = 404).

### 8.4. Влияние на «Мой день»

- `calendar` в workday-ответе заполняется: `[{id, calendar_id, title, start,
  end, all_day, busy, location}]` (только занятые/прозрачные события окна).
- `blocks` пополняются блоками `kind: "meeting"` (read-only: без drag/resize),
  свободные интервалы считаются с учётом встреч, `load` получает
  `meeting_minutes`, перегрузка = scheduled + estimated + meetings > capacity.
- Конфликты получают вид `meeting` (блок задачи перекрывает занятый слот).

### 8.5. UI

Панель «Календарь» в «Мой день»: список подключений (провайдер, последняя
синхронизация, ошибка), добавление (CalDAV / Exchange (EWS) / ICS-подписка с
полями по провайдеру), «Проверить подключение», вкл/выкл, «Синхронизировать»,
удаление (с подтверждением). Встречи — на дневной/недельной шкале отдельным
цветом (только чтение).

### 8.6. Примечания реализации

- CalDAV-клиент (go-webdav v0.8) не умеет Digest — добавлен минимальный
  RFC 2617-переговорщик (Basic → Digest на 401).
- EWS-пагинация через дробление окна при `IncludesLastIncompleteRange=false`
  (классический offset-пейджинг несовместим с серверным разворотом
  повторов); токен OAuth2 кэшируется в памяти до истечения.
- Разворот повторов (CalDAV/ICS): rrule-go + EXDATE/RDATE/RECURRENCE-ID,
  лимиты 1000 вхождений на событие и 200 000 шагов генератора.
- TZID: IANA → таблица Windows-имён (20 зон) → фиксированный оффсет
  VTIMEZONE (сезонный дрейф ±1ч принят) → timezone календаря → UTC.
- Всё-день события попадают в список `calendar`, но не участвуют в
  free/загрузке/конфликтах; блоки встреч идентифицируются `task_id` с
  префиксом `cal-` и read-only на шкале.
- Очистка пароля хранится как пустое значение (не NULL): SQL-обновление
  использует COALESCE, «отсутствует в запросе → не меняется».

### 8.7. Композиция «Мой день» (редакция 2 — две колонки, умный ввод)

Первая редакция screens «Мой день» была вертикальной лентой, где каждая строка
задачи/блока несла полный набор контролов (статус, приоритет, срок, тип срока,
кнопки переноса) — «полсотни свойств → полсотни контролов». Заменена:

- **Две колонки** (`WorkDay.tsx`, сетка 3fr/2fr): слева «Фокус дня» + «План дня»
  (шкала, блоки, нераспределённые), справа Inbox + «Ожидания» + «Задачи». Дата,
  переключатель дня и календарь (в шестерёнке) — в общем заголовке, а не в
  каждой секции.
- **Одно умное поле вместо формы** (`QuickAdd.tsx`, парсер `smartInput.ts` —
  чистая функция, 17 тестов). Грамматика: `#тег`, `@проект`, `!приоритет`
  (`!high/!low/!critical`, русские алиасы), длительность `2ч / 45мин / 90м`,
  даты `сегодня / завтра / послезавтра / пн…в пятницу / 25 дек / 25.12.2026 /
  через 3 дня / через неделю`, время `15:00 / в 15:00`. Всё выведенное
  показывается живыми чипами под полем, каждый чип можно сбросить (✕). Токен под
  курсором (`#`, `@`, `!`) автодополняется из каталогов тегов/проектов. При вводе,
  похожем на открытую задачу (≥60 % совпадения слов), показывается «Похоже на» —
  открыть вместо создания копии. Enter: с атрибутами — сразу готовая задача,
  голый текст — в Inbox на разбор супервайзером. Единственная «документация» —
  тихая строка-пример под пустым полем.
- **Одно действие на строку** (`TaskMenu.tsx`): «⋯» открывает popover со
  статусом, приоритетом, сроком/типом и `+1 день` / `+1 неделя`; строка
  остаётся строкой (чекбокс, заголовок, пара чипов). То же для блоков шкалы
  (действия — иконки, переносы — за календарём) и нераспределённых задач.
- **Фильтры списка** — один popover «Фильтры» (статусы, просроченные/сегодня/
  без срока, проект, участник, теги, «По участникам»), активные — сводкой в
  кнопке.
- **Ошибки больше не исчезают**: раньше каждый PATCH-обработчик имел пустой
  `catch {}` — 4xx/5xx выглядели как «кнопка ничего не делает». Теперь причина
  показывается в строке / внутри popover (`errorStyle`).

Компоненты: `Popover.tsx` (якорный popover: клик-снаружи, Escape, один
открытый), `TaskMenu.tsx`, `smartInput.ts`. ТЗ (`personal-work-os.md` §12.2–12.3:
«в компактном представлении — только важнейшее», «без отдельной страницы») —
соответствует этой редакции.

### 8.8. Интеллектуальный композер (редакция 3 — одно сообщение → N предложений)

ТЗ редизайна (`personal-work-os-ui-ux-redesing.md` §4.3–4.4, §13.3) и его
контрольный эксперимент: одно сообщение с несколькими обязательствами должно
распадаться на несколько готовых предложений, каждый атрибут — с источником и
уверенностью, правка — в один клик по чипу, и ни одной формы с десятком полей.
Что было до: один текст → одно предложение, саги модель не видела (и не могла
предложить), участники из `links.participants` терялись при принятии, карточка
предложения — таблица «метка: значение» плюс форма «Изменить» на пять инпутов.

**Backend (`cmd/agent-kernel/workos_supervisor.go`, `workos.go`).**

- Промпт супервайзера (`workOSSystemPrompt`) теперь отвечает `items[]` — по
  элементу на каждое обязательство: личные действия («закончить», «подготовить»)
  и действия для других («попросить X», «согласовать с командой») — разные
  элементы, для чужого действия предлагается исполнитель из людей контекста.
  Срок ставится только если он назван; `question` на верхнем уровне — только
  если сообщение не разобрано вовсе. Легковесная форма `{"task": …}` по-прежнему
  принимается (`sanitizeWorkProposals` сворачивает её в один элемент).
- `analyzeInboxNow`: первый элемент ложится на отправленный item (root — он
  хранит историю уточнений), каждый следующий — новой строкой `WorkInboxItem`
  с `source_kind="split"`, `source_ref=root.ID`, тем же текстом (связь с
  исходным намерением) и общим `group_key="split:<root id>`. Фильтр
  `GET /v1/dashboard/inbox?group=` отдаёт всю партию.
- Саги в контексте: `workOSSagaLister` (`newWorkOSSagaLister` в `main.go`)
  читает живые саги до 10 недавних проектов через `agent.Activities.LiveSagas`
  — ту же проекцию `saga.registered/renamed/merged/deleted`, что рендерит
  `saga_list` (рефакторинг `kernel/agent/sagatools.go`: `projectSagas` +
  `list()`), с TTL-кэшем 5 минут на проект. Модель может linkage только ту сагу,
  которую ей показали.
- При принятии (`doAccept`) `links.participants` попадают в задачу: high/medium
  confidence — автоматически, low — только если пользователь подтвердил,
  отправив его в теле `POST …/accept` (`participants: [{user_id, role}]`); роль
  из тела побеждает предложенную. Тело только фильтрует предложение, но не
  добавляет людей, которых модель не называла. Provenance задачи, созданной из
  sibling, резолвится через root (`workItemProvenanceRef`) — в `source_refs`
  попадает исходное сообщение, а не `wi-…`.

**Frontend (`debugger/src/workday/`).**

- `InboxItemCard.tsx`: заголовок предложения — heading с `AiBadge`; под ним ряд
  чипов — проект, Saga, срок, оценка, приоритет, `#теги`, участники. Каждый чип —
  `AiBadge` (факт / из контекста / предположение, confidence и «почему» в title),
  low-confidence — пунктир. Клик по чипу открывает `Popover`: обоснование,
  смена значения (проект — select из каталога, приоритет — меню, срок — дата,
  оценка — меню), «убрать» (✕). Участник с low confidence — «Добавить участника»
  и выбор роли. Формы «Изменить» нет; переименование — поповер «переименовать».
  Правки собираются в `overrides` и уходят в `acceptWorkInbox(id, overrides,
  participants)`; ошибки показываются в строке (`role="alert"`), а не гасятся.
- `Inbox.tsx`: группа `split:*` рендерится как «Разобрано на N предложений» с
  исходным текстом один раз (свёрнутым, клик — развернуть) и N карточек без
  дублирования текста; обычные группы — как раньше.
- `QuickAdd.tsx` не менялся: голый текст уже уходит в Inbox, супервайзер
  разбивает его, Inbox перечитывается по `refreshSignal`.

Тесты: Go — `TestSanitizeWorkProposalsSplit`, `TestWorkInboxSplitCreatesSiblings`,
`TestWorkInboxAcceptAddsProposedParticipants`; vitest — `Inbox.test.tsx`
(рендер чипов и provenance, overrides, участники, split-группа, ошибка accept).

## 9. Что остаётся на следующие поставки
- **Этап 2 доработки:** разбор сообщений из чатов/каналов автоматически
  (подключение к intake/conversation), инициативный периодический анализ
  (§5.5) с механизмом подавления повторных рекомендаций, эмиссия событий
  `task.*` в Journal.
- **Интерактивность (§9.3):** разговорное планирование — команды текстом
  («перенеси всё, что можно», «освободи три часа») поверх операций
  перепланирования.
- **Канальные уведомления:** доставка важных изменений через существующие
  каналы (Matrix и пр.) и глубокая интеграция HumanRequest для согласований.
- **Этап 5:** периодический анализ, уровни автономности 3–4, метрики качества
  (§13): `work_task_event` + решения по inbox — готовая база для метрик
  классификации, обогащения, планирования и полезности инициатив.
