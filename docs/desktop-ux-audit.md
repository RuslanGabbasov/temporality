# Аудит Desktop UX (Этап 1 по `docs/desktop-ux-improvement.md`)

Технический документ: карта экранов, сопоставление с веб-клиентом, дублирование,
источники данных, неподдерживаемые функции (с корневой причиной) и предлагаемые
изменения по этапам 2–4. План работ — `docs/desktop-ux-improvement.md` (§11).

---

## 1. Карта экранов и компонентов

### Desktop (`desktop/ui/src/`)

| Слой | Файлы | Содержимое |
|---|---|---|
| Shell | `app/AppShell.tsx`, `app/Sidebar.tsx`, `app/routes.ts`, `app/QuickPanel.tsx` | навигация, ⌘K, tray-мост (`shell://quick-task`) |
| Агенты | `features/agents/`: `index.tsx`, `DialogWorkspace.tsx`, `ArtifactsPanel.tsx`, `ArtifactPreview.tsx`, `AgentActivityPanel.tsx`, `api.ts`, `streaming.ts`, `mentions.ts` | диалог, предпросмотр артефактов, лента активности |
| My Day | `features/myday/`: `index.tsx`, `TaskEditModal.tsx`, `DayTimeline.tsx`, `QuickAdd.tsx`, `Recommendations.tsx`, `grouping.ts`, `quickInput.ts`, `personal.ts` | день, задачи, повторы, делегирование |
| Календарь | `features/calendar/`: `DayView/WeekView/MonthView/AgendaView`, `conflicts.ts`, `snap.ts`, `store.ts`, `suggestions.ts` | неделя/день, DnD, конфликты |
| Team OS | `features/workspaces/`: `index.tsx`, `WorkspaceOverview.tsx`, `BoardViews.tsx`, `TeamViews.tsx`, `api.ts` | workspaces, цели, канбан, зависимости |
| Прочее | `features/{inbox,hitl,execution,cockpit,settings}` | входящие, Waiting for Me, Execution Panel, виджеты, настройки |
| База | `shared/` + `packages/ui-core` | строки задач/поручений, тона статусов, тела артефактов, лента диалога |
| UI-kit | `design/` | Button/Input/Select/Modal/Badge/Markdown/VirtualList + токены |

### Web (`debugger/src/`) — эталон опыта

| Сценарий | Файлы-эталоны |
|---|---|
| Чат | `Workspace.tsx` (~4k строк): лента стрима (`formatStreamEvent`), question-карточки (`HumanForm`), планы (`PlanGraph`), дерево делегаций (`DelegationTree`), материалы (`MediaViewer`), презентации (`PresentationView`), консоль рана (`ConsoleOutput`), упоминания (`MentionMenu`) |
| Артефакты | `Artifacts.tsx`, `ArtifactEditor.tsx` (mdxroundtrip!), `DocumentOutline.tsx`, `useFragmentNoteMenu.ts`, `RichDiff.tsx`, `markdownDiff.ts`, `MermaidDiagram.tsx`, `artifactLinks.ts`, `filePreview.ts`, `imageResolution.ts` |
| Прочее | Supervisor, Triggers, Skills/MCP, Org*, Dashboard, KnowledgeExplorer, Storage, Sandbox |

**Вывод:** эталон чата и артефактов — это не пара файлов, а связанный стек; переносить нужно сценарии (слоями через `packages/ui-core`), а не внешний вид.

---

## 2. Сопоставление Desktop ↔ Web (по сценариям)

| Сценарий | Web | Desktop сейчас | Разрыв |
|---|---|---|---|
| Лента чата | `formatStreamEvent`, фрагменты ответов, tool-блоки, вопросы HITL, карточки планов | пузыри + тихая лента ходов (`splitDialog`) | **tool-блоки, вопрос-карточки, планы, фрагменты** — их нет |
| Потоковая выдача | стрим-строки + reveal | reveal + «печатает» | частично |
| Вопросы агента (HITL) | карточка с кнопками прямо в чате (`HumanForm`) | отдельный экран Waiting + карточка в My Day | **в контексте диалога нет** |
| Запуск работы | `start_background_task` из хода, карточка DISPATCH_TASK | команды чата запускают ходы | ок |
| Артефакты: просмотр | `Markdown.tsx` (таблицы, mermaid, ссылки на файлы/артефакты), `DocumentOutline` | `shared/ArtifactBody` (markdown/текст/картинки), без mermaid/ссылок/навигации | **mermaid, outline, ссылки** |
| Артефакты: правка | `ArtifactEditor` (mdx-roundtrip, unsaved guard, ревизии) | textarea в панели + PATCH-ревизии (сервер ок) | **редактор уровня веба** |
| Замечания по фрагментам | `useFragmentNoteMenu` + annotations API | нет (в API десктопа annotations не заведены) | **нет сценария** |
| Diff | `RichDiff`/`markdownDiff` | построчный `artifactDiff` | ок для базы, веб богаче |
| Локальные инструменты | через ядро (см. §5) | узел и UI есть, агент их не вызывает | **цепь не замкнута** |

---

## 3. Дублирование логики

Уже схлопнуто (коммиты `2534922e`, `c5794217`):

- `packages/ui-core` — `formatStreamEvent`/`chatFragmentLine`/`toolArgDetail`/`pseudoToolLabel`, `formatDuration`/`compactTokens`/`pluralT`, `previewKind`, `splitDialog`, тона статусов. Веб и десктоп потребляют одну реализацию (веб — через реэкспорты, тесты веба — страховка).
- `desktop/ui/src/shared` — TaskRow/AgentTaskRow, токены статусов, ArtifactBody.

Остатки дублирования (в план Этапа 2–3):

| Дубль | Где | Решение |
|---|---|---|
| Markdown-рендер | `design/Markdown.tsx` vs `debugger/src/Markdown.tsx` | вынести pipeline в ui-core (gfm+breaks+подсветка+линки), веб добавляет mermaid/presentations поверх |
| Строки «результатов» (артефакты в ленте) | чипы `DialogWorkspace` vs карточки `Workspace.tsx` | общий ArtifactCard/ссылки через ui-core |
| Редактор артефакта | `TaskEditModal`-подобные textarea vs `ArtifactEditor` | перенос логики веб-редактора в ui-core |
| Временные форматы | `design/format.ts` vs `eventSummary`/`format.ts` веба | частично в ui-core (`formatDuration`), остальное по мере переноса |
| Статусы HITL/задач | `hitl/`, `myday/`, `workspaces/` | покрыто `shared/tones` — проверить остатки |

---

## 4. Карта источников данных (server-first)

| Сущность | Источник истины | Desktop API | Чтение | Запись | Комментарий |
|---|---|---|---|---|---|
| Workspace | `workspace.WorkProject` (проекция Team OS: `collectWorkspaces`, `desktop_tasks.go:767`) | `GET /v1/desktop/state` | ✅ | ❌ | запись — только веб-контрактами |
| Goal | Saga (проекция `collectGoals`) | `GET state`, `POST /v1/desktop/goals` | ✅ | ✅ создание | переименование/переходы статусов — нет |
| Task | `workspace.WorkTask` | `tasks` CRUD + delegate + recurrence | ✅ | ✅ | ок |
| Dependencies | **нет серверной сущности в десктоп-протоколе** | — | ❌ | ❌ | UI рисует пустой список |
| Activity | журнал событий (`collectAgentActivity`) | `GET /v1/desktop/agents/activity` | ✅ | — | только события ранов |
| Budget | `kernel/cost` (в вебе `runCost`/`taskCost`) | **нет в протоколе** | ❌ | ❌ | UI показывает бюджетные метрики из пустоты |
| Decisions | HumanRequest / HITL | `list_hitl_requests` + decision | ✅ | ✅ | ок |
| Stages / обсуждения | **нет** | — | ❌ | ❌ | пустые карточки |
| Артефакты | `workspace.Artifact` + ревизии | artifacts CRUD/versions/review | ✅ | ✅ | версии/дифф есть; annotations — только веб-API |
| Диалоги | Conversation + журнал ранов | dialogs/messages | ✅ | ✅ | ок |
| Local Runtime | `desktop_execution_node` / `desktop_tool_request` | nodes/tool-requests/streams | ✅ | ⚠️ | см. §5 |

**Нарушения server-first в текущем UI** (§7 → правки в Этапе 4):

- `features/workspaces/api.ts::loadTeamData()` **подавляет ошибки** (`.catch(() => [])`) и возвращает `stages/decisions/discussions/dependencies = []`, `budget: undefined` — пустые контейнеры выглядят как данные.
- `WorkspaceOverview.tsx` рисует секции «Бюджет/Этапы/Обсуждения/Решения/Зависимости» поверх этих пустот.
- `mock.ts` содержит демо-объекты (допустимо только для dev — проверить, что в прод-сборке не подмешиваются: `isMockMode()` ограничивает ✅).

---

## 5. Неподдерживаемые функции: Local Runtime (корневая причина)

Проверка от 2026-12-08: агент, запущенный из desktop-чата, отказался от вызова локальных
тул-кол. Причина найдена — **цепь исполнения не замкнута на стороне ядра**.

### Что реализовано (существует и работает)

- **Узел внутри десктопа**: `desktop/crates/localruntime` — lifecycle Tool Request
  (машина статусов Pending → Authorized → AwaitingHuman → Running →
  Completed/Failed/Denied/Cancelled, `tool_request.rs`), локальная политика
  (`policy.rs`), исполнители Shell/PTY, Docker, Compose, HTTP, Files
  (`executor/*`), Runtime Monitor (`monitor.rs`).
- **Серверная поверхность**: `cmd/agent-kernel/desktop_nodes.go` (реестр узлов,
  `desktop_tool_request`, WS-рассылка `broadcastExec`), `desktop_execution.go`
  (`POST /v1/desktop/tool-requests` — в доке назван «приём ToolRequest (от
  ядра/агента)», мост `tool_request_id↔operation_id` с agent.Console).
- **Клиентская часть**: `desktop/src-tauri/src/commands/execution.rs`
  (`execute_tool_request` — повторная проверка политики, поток `execution_stream`,
  отправка результата на сервер; `cancel_tool_request`), UI `features/execution`.

### Чего нет (разрыв)

1. **Ядро не создаёт Tool Request.** В `kernel/` нет ни одного упоминания
   `tool_request`/`tool-requests` — `POST /v1/desktop/tool-requests` не вызывает
   никто. Единственный путь создать запрос сегодня — ручной (UI Execution Panel).
2. **У агента нет локальных инструментов.** `Activities::RunTool`
   (`kernel/agent/activities.go:1588`) исполняет инструменты только в серверной
   песочнице (`sandbox.Request`). Диалоговые тиры (`conversationassistanttools.go`,
   `conversationdirecttools.go`) отдают модели личные/поисковые инструменты и
   `start_background_task` — ни один не ведёт на локальный узел.
3. **Результат не возвращается в ход**: нет обратного моста «Tool Request →
   ToolResult хода» (в веб-концепции §10.5 шаги 10–13: Result Inspection →
   маскирование → решение Supervisor → данные агенту).

### Что требуется доделать (предложение по §10.5)

1. Инструменты локального исполнения в тире агента (состав по §10.4:
   `local_shell`, `local_docker`, `local_compose`, `local_http`, `local_files`)
   с диспатчем: вызов → `POST /v1/desktop/tool-requests` (та же каноника
   `payload_hash`) → Supervision (риск/HITL уже реализованы: `supervision` crate,
   `desktop_hitl.go`).
2. Ожидание результата в ходе: подписка на завершение запроса (WS/поллинг),
   Result Inspection (есть в `supervision`) → нормализация → `ToolResult`.
3. Отрисовка вызовов в ленте диалога (§4.3 «В») с действиями
   разрешить/отклонить/отменить прямо в контексте (критерий Local Runtime ×2).
4. Runtime Monitor — только диагностика узлов (§6), не смешивать с работой.

Оценка: правка лежит в `kernel/agent` (реестр инструментов + RunTool-маршрут),
`cmd/agent-kernel/desktop_execution.go` (каноника запроса уже готова) и в
отрисовке чата. Серверная механика (жизненный цикл, политика, безопасность §17.2)
**сохраняется без изменений** — это доделывание недостающего звена, не переписывание.

### Прочие неподдерживаемые функции

- Замечания по выделенным фрагментам артефакта (annotations) — в desktop-протокол
  не заведены (веб-API `artifacts/{id}/annotations` существует).
- Бюджеты/этапы/обсуждения/зависимости Team OS (см. §4).
- Отмена/перезапуск рана из чата (в вебе есть) — в desktop-протоколе нет
  контракта отмены рана.

---

## 6. Переиспользование: целевая схема

- `packages/ui-core` — логика/поведение/форматирование (растёт на веб-эталоне:
  следующие кандидаты — `formatStreamEvent`-потребление десктопом, markdown
  pipeline, `useFragmentNoteMenu`-логика, diff-логика).
- `desktop/ui/src/shared` + `design/` — скин десктопа (компоненты базы через
  токены).
- Web остаётся на Carbon, но его поведенческие модули уезжают в ui-core
  реэкспортами (как сделано для `formatStreamEvent`).

---

## 7. Целевая композиция приложения

Навигация (§8):

- **Основная**: Мой день, Календарь, Входящие, Рабочие пространства, Агентские
  диалоги, **Ожидают моего решения** (`waiting` → в основную группу).
- **Вторичная/контекстная**: Cockpit, Настройки. Execution как раздел
  исчезает: работа инструментов — в контексте чата/задачи (§6), технический
  **Runtime Monitor** живёт в «Настройки → Локальная среда» + индикатор
  узла в строке соединения (не добавляем основной раздел).

Композиция чата (§4.1): слева диалоги, центр — переписка с лентой активности и
блоками инструментов, справа — сворачиваемая контекстная панель (задачи,
операции, артефакты агента, профиль агента).

Артефакты (§5.5): модалка — только быстрый просмотр вложений; документы —
отдельная рабочая поверхность с outline слева и действиями (правка/ревизии/
замечания/согласование).

---

## 8. Изменения по этапам (конкретные файлы)

### Этап 2. Чат

1. Лента: подключить `formatStreamEvent` из ui-core к данным десктопа —
   события журнала рана (`desktop_agents.go: desktopDialogEventTypes`) добавить
   `model.completed`, `tool.*` и маппить в активность; i18n-ключи `chat.stream.*`
   портировать в `desktop/ui/src/i18n`.
   Файлы: `cmd/agent-kernel/desktop_agents.go`, `desktopmodel.go`,
   `desktop/ui/src/features/agents/DialogWorkspace.tsx`, `shared/dialogActivity.ts`.
2. Tool-блоки в ленте (сворачиваемые, §4.3 В) поверх `splitDialog`.
3. Вопросы HITL в контексте чата: карточка с ответом/разрешением поверх
   `hitl`-логики (`features/hitl/HitlRequestCard` → общий компонент).
4. Композер: вложения артефактов (чипы есть — вернуть выбор из каталога
   компактным меню), отмена отправки, восстановление текста при ошибке.
5. Правая контекстная панель (сворачиваемая) — задачи/артефакты/агент.

### Этап 3. Артефакты

1. Просмотрщик: перенести `Markdown.tsx` веба в ui-core (таблицы, mermaid,
   ссылки на файлы/артефакты), поверх — `shared/ArtifactBody`.
2. `DocumentOutline` → панель навигации рядом с документом.
3. Замечания по фрагментам: сначала desktop-контракт annotations
   (зеркало `GET/POST /v1/workspace/artifacts/{id}/annotations`), затем
   `useFragmentNoteMenu`-сценарий.
4. Редактор: логика `ArtifactEditor` (mdxroundtrip, unsaved guard) в ui-core;
   в десктопе — рабочая поверхность вместо textarea.
5. Diff: `markdownDiff`/`RichDiff` как улучшение поверх текущего `artifactDiff`.

### Этап 4. Композиция и Local Runtime

1. Навигация по §7 (waiting → основная, Execution → Runtime Monitor в настройки).
2. **Local Runtime**: доделать цепь «агент → Tool Request → узел → результат»
   (раздел 5) + показ вызовов в чате.
3. Team OS: урезать до обеспеченного (таблица §4), ошибки — не пустыми
   состояниями; бюджеты/этапы/обсуждения/зависимости убрать до контрактов.
4. `loadTeamData()` — убрать `.catch(() => [])`: ошибки показывать явно.

---

## 9. Критерии готовности этапа (самопроверка)

- [ ] Аудит согласован с планом §11 — этот документ.
- [ ] Каждый пункт изменений привязан к файлам и серверным контрактам.
- [ ] Новых фиктивных сущностей не добавлено.
- [ ] Регрессий веб-клиента нет (его тесты — страховка переносов).
