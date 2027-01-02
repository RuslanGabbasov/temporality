/**
 * TS-зеркало доменных типов `crates/protocol` (единственный контракт данных UI).
 * Соответствует §15 ТЗ. При изменении Rust-типов обновить и этот файл.
 */

// --- Идентификаторы ---------------------------------------------------------

export type EventId = string;
export type PersonId = string;
export type TaskId = string;
export type ProjectId = string;
export type WorkspaceId = string;
export type GoalId = string;
export type CalendarEventId = string;
export type TimeBlockId = string;
export type AgentId = string;
export type AgentTaskId = string;
export type ArtifactId = string;
export type ArtifactVersionId = string;
export type ApprovalId = string;
export type MandateId = string;
export type ToolRequestId = string;
export type ExecutionNodeId = string;
export type ExecutionSessionId = string;
export type NotificationId = string;
export type WidgetId = string;
export type MessageId = string;

export const PROTOCOL_VERSION = "temporality.desktop/1";
export const EVENT_ENVELOPE_VERSION = "temporality.event/1";

// --- Person / Task ----------------------------------------------------------

export type Availability = "unknown" | "available" | "busy" | "away" | "offline";

export interface Person {
  id: PersonId;
  display_name: string;
  email?: string;
  avatar_url?: string;
  availability: Availability;
}

export type TaskStatus =
  | "inbox"
  | "planned"
  | "in_progress"
  | "blocked"
  | "delegated"
  | "completed"
  | "cancelled";

export type Priority = "low" | "normal" | "high" | "critical";

export interface RecurrenceRule {
  frequency: string;
  interval?: number;
  by_weekday: string[];
  until?: string;
  occurrences?: number;
}

export type SyncState = "in_sync" | "stale" | "conflict" | "broken";

export interface ExternalSourceRef {
  system: string;
  external_id: string;
  url?: string;
  last_synced_at?: string;
  sync_state?: SyncState;
}

export interface Task {
  id: TaskId;
  title: string;
  description?: string;
  status: TaskStatus;
  priority: Priority;
  due_at?: string;
  scheduled_at?: string;
  estimate_minutes?: number;
  assignee?: PersonId;
  project_id?: ProjectId;
  workspace_ids: WorkspaceId[];
  delegated_agent_id?: AgentId;
  delegated_agent_task_id?: AgentTaskId;
  recurrence?: RecurrenceRule;
  source?: ExternalSourceRef;
  created_at: string;
  updated_at: string;
  completed_at?: string;
}

// --- Project / Workspace ----------------------------------------------------

export interface Project {
  id: ProjectId;
  name: string;
  description?: string;
  /** Архивный проект — скрыт из переключателя текущего проекта. */
  archived?: boolean;
  outcome?: string;
  task_ids: TaskId[];
  members: PersonId[];
  workspace_ids: WorkspaceId[];
  agent_ids: AgentId[];
  due_at?: string;
  artifact_ids: ArtifactId[];
  created_at: string;
  updated_at: string;
  archived_at?: string;
}

export type WorkspaceRole = "owner" | "member" | "observer" | "agent";

export interface WorkspaceMember {
  person_id: PersonId;
  role: WorkspaceRole;
  display_name?: string;
}

export interface Workspace {
  id: WorkspaceId;
  name: string;
  purpose?: string;
  expected_outcome?: string;
  owner_id?: PersonId;
  /** Жизненный цикл Team OS (§4.2): active | archived. */
  status?: "active" | "archived";
  members: WorkspaceMember[];
  goal_ids: GoalId[];
  task_ids: TaskId[];
  project_ids: ProjectId[];
  agent_ids: AgentId[];
  artifact_ids: ArtifactId[];
  /** Этапы workspace (§8): порядок id = позиция. */
  stage_ids?: string[];
  /** Прогресс в ПРОЦЕНТАХ 0..100, считает сервер; absent — не вычислим. */
  progress?: number;
  created_at: string;
  updated_at: string;
}

export type GoalStatus =
  | "draft"
  | "active"
  | "paused"
  | "achieved"
  | "missed"
  | "cancelled"
  // легаси-статусы прежнего desktop-view
  | "proposed"
  | "at_risk";

/** Критерий цели (§5.2): checkbox{done}, count{target,current}, percent{current}. */
export interface GoalCriterion {
  id: string;
  kind: "checkbox" | "count" | "percent";
  title?: string;
  weight?: number;
  done?: boolean;
  current?: number;
  target?: number;
}

export interface Goal {
  id: GoalId;
  workspace_id: WorkspaceId;
  title: string;
  description?: string;
  status: GoalStatus;
  owner_id?: PersonId;
  priority?: string;
  parent_goal_id?: GoalId;
  /** Связь с исполнительным представлением (сага проекта). */
  saga_id?: string;
  /** Как считается прогресс: criteria | tasks | manual. */
  progress_kind?: "criteria" | "tasks" | "manual";
  due_at?: string;
  /** ПРОЦЕНТЫ 0..100 с сервера (§5.2); absent — не вычислим, показываем «—». */
  progress?: number;
  criteria?: GoalCriterion[];
  created_at?: string;
  task_ids?: TaskId[];
  updated_at: string;
}

/** Создание цели (Goal ↔ Saga): цель живёт в проекте (workspace). */
export interface CreateGoalCommand {
  title: string;
  description?: string;
  workspace_id: WorkspaceId;
  task_id?: TaskId;
}

export interface ActivityEntry {
  id: string;
  /** Сервер может не присылать workspace у записи (task-scope). */
  workspace_id?: WorkspaceId;
  occurred_at: string;
  actor: string;
  event_type: string;
  summary: string;
  correlation_id?: string;
}

// --- Calendar ---------------------------------------------------------------

export interface CalendarEvent {
  id: CalendarEventId;
  title: string;
  description?: string;
  start: string;
  end: string;
  all_day: boolean;
  calendar_id: string;
  attendees: PersonId[];
  location?: string;
  meeting_url?: string;
  source?: ExternalSourceRef;
  recurring: boolean;
}

export interface TimeBlock {
  id: TimeBlockId;
  title: string;
  start: string;
  end: string;
  task_id?: TaskId;
  calendar_id?: string;
  recurrence?: RecurrenceRule;
  focus: boolean;
}

export interface FreeBusyInterval {
  person_id: PersonId;
  start: string;
  end: string;
  busy: boolean;
}

export type ConflictKind = "event_overlap" | "overload" | "deadline_risk" | "attendee_busy";

export interface CalendarConflict {
  kind: ConflictKind;
  subject: string;
  start: string;
  end: string;
  overlapping_ids: string[];
  message: string;
}

export interface PlanningSuggestion {
  id: string;
  kind: string;
  summary: string;
  rationale?: string;
  target_ids: string[];
  requires_authority: boolean;
}

// --- Repositories (§20) -----------------------------------------------------

/** ОБЩИЙ репозиторий проекта: каноническая запись на сервере. У проекта их
 *  несколько, и они одни и те же у всей команды. */
export interface ProjectRepository {
  id: string;
  project_id: ProjectId;
  name: string;
  /** Канонический адрес (git remote) — по нему разработчик узнаёт свою копию. */
  remote_url?: string;
  default_branch?: string;
  description?: string;
  created_by?: string;
  created_at: string;
  updated_at?: string;
}

/** ЛОКАЛЬНАЯ копия общего репозитория на этой машине. Путь, текущая ветка и
 *  разрешение локального исполнения — свойства машины, а не репозитория:
 *  у коллеги те же репозитории лежат по своим путям. */
export interface RepositoryCheckout {
  repository_id: string;
  /** Абсолютный путь копии на этой машине. */
  path: string;
  branch?: string;
  /** Папка внутри домашнего каталога — только такие разрешает политика
   *  локального исполнения по умолчанию. false: агенту сюда хода не дадут. */
  under_home: boolean;
  added_at: string;
}

/** Результат осмотра папки перед привязкой копии. */
export interface RepositoryProbe {
  path: string;
  exists: boolean;
  is_dir: boolean;
  is_git: boolean;
  name: string;
  branch?: string;
  remote?: string;
  under_home: boolean;
}

/** Кандидат дополнения пути `@folder:` — каталог на машине пользователя. */
export interface FolderCandidate {
  /** Абсолютный путь. */
  path: string;
  /** Путь для показа и вставки: домашний каталог как `~`. */
  display: string;
  name: string;
  is_git: boolean;
}

/** Ответ дополнения: что показать в меню `@folder:` (§20). */
export interface FolderCompletion {
  /** Каталог, содержимое которого перечислено. */
  base: string;
  /** Сам набранный путь, если это существующий каталог. */
  current?: FolderCandidate | null;
  candidates: FolderCandidate[];
}

/** Состояние Git рабочей копии (§4.2, §6.3 переработки Desktop). */
export interface CheckoutGitState {
  path: string;
  branch?: string;
  /** Короткий хеш текущего коммита. */
  commit?: string;
  detached: boolean;
  upstream?: string;
  ahead: number;
  behind: number;
  /** Удалённая ветка исчезла — обновляться не откуда. */
  upstream_gone: boolean;
  no_commits: boolean;
  staged: string[];
  unstaged: string[];
  untracked: string[];
  /** Файлы с конфликтами слияния — их нельзя трогать автоматически. */
  conflicted: string[];
  changed_count: number;
  clean: boolean;
  /** Что помешало прочитать состояние: нет git, путь не найден. */
  error?: string;
  checked_at?: string;
}

/** Одна рабочая копия репозитория: основной checkout или worktree (§6.2). */
export interface RepoWorktree {
  path: string;
  branch?: string;
  commit?: string;
  detached: boolean;
  /** Основной worktree репозитория. */
  main: boolean;
  /** Повреждённый worktree (`prunable`). */
  prunable: boolean;
}

/** Diff рабочей копии — для просмотра по запросу (§6.3, §6.4). */
export interface CheckoutDiff {
  path: string;
  staged: boolean;
  file?: string;
  diff: string;
  /** Diff обрезан по размеру — показан не полностью. */
  truncated: boolean;
  files: string[];
  error?: string;
}

/** Проверка патча: ложится ли он на рабочую копию (§7.2). */
export interface PatchCheck {
  path: string;
  clean: boolean;
  /** Почему не ложится: конфликт, не патч, не репозиторий. */
  reason?: string;
  files: string[];
}

/** Итог применения результата агента (§7.2). */
export interface PatchApplyResult {
  path: string;
  applied: boolean;
  files: string[];
  reason?: string;
}

/** Одна git-операция агента в контексте сессии (§6.4). */
export interface SessionGitEvent {
  event_id: string;
  occurred_at: string;
  /** Какой агентский цикл это сделал. */
  run_id?: string;
  operation: string;
  /** success | failed | conflict. */
  result: string;
  repository?: string;
  branch?: string;
  commit_sha?: string;
  author?: string;
  /** Затронутые файлы, если видны в выводе команды. */
  files?: string[];
  command?: string;
  /** Поля, выведенные из аргументов и не подтверждённые выводом. */
  inferred?: string[];
}

export interface SessionGitCommit {
  sha: string;
  branch?: string;
  author?: string;
  run_id?: string;
  repository?: string;
  at: string;
}

/** Сервис локальной среды (§7.3): то, что показывает `docker compose ps`. */
export interface EnvService {
  name: string;
  /** running | exited | … */
  state: string;
  /** Опубликованные порты — адреса запущенных приложений (§7.3). */
  ports: string[];
  health: string;
}

/** Итог выполнения команды в среде (§7.3 «терминалы»). */
export interface EnvCommandResult {
  output: string;
  exit_code?: number;
  /** Отказ политики или среды: команда не выполнилась, и причина названа. */
  error?: string;
}

/** Состояние локальной среды в каталоге (§7.3). Только чтение. */
export interface EnvironmentState {
  path: string;
  /** Найденный compose-файл проекта. */
  compose_file?: string;
  services: EnvService[];
  /** ИМЕНА переменных окружения — значения не читаются и не возвращаются. */
  env_vars: string[];
  is_git: boolean;
  /** Что помешало прочитать состояние: docker недоступен, каталога нет. */
  error?: string;
}

/** Участник рабочей сессии (§2.2): состав общий для команды. */
export interface SessionMember {
  session_id: string;
  user_id: string;
  /** owner | member. */
  role: string;
  added_by?: string;
  added_at: string;
  /** Имя человека, если сервер его отдал. */
  name?: string;
}

/** Действие другого участника команды в сессии (§4.1). */
export interface MemberChange {
  event_id: string;
  occurred_at: string;
  /** Кто изменил: имя или его id. */
  actor: string;
  actor_id: string;
  /** Тип события журнала. */
  type: string;
  /** Что произошло, человеческим языком. */
  text: string;
  ref?: string;
  run_id?: string;
}

/** Факт о сессии, на который ссылается вывод модели (§8.1). */
export interface SessionFact {
  /** run | artifact | request | task | git | session. */
  kind: string;
  text: string;
  /** Ссылка на источник: id сущности. */
  ref: string;
  at?: string;
}

/** Предложение или вывод модели со ссылкой на источник (§8.1). */
export interface SessionSuggestion {
  text: string;
  ref?: string;
}

/** Объяснение причины проблемы от модели (§8.1). */
export interface SessionProblem {
  text: string;
  ref?: string;
}

/** Факт, отнесённый моделью к смысловому классу (§8.1). */
export interface SessionClassifiedFact {
  ref: string;
  text: string;
  /** significant | background | problem. */
  class: string;
}

/** Смысловое обобщение состояния сессии (§8.1): вывод модели отделён от
 *  формальных фактов, предположения — от подтверждённого. */
export interface SessionSummary {
  session_id: string;
  /** Вывод модели, помеченный как вывод модели. */
  summary: string;
  /** Предположения модели — отдельно от фактов. */
  assumptions: string[];
  next_step?: string;
  /** Предложения следующих действий со ссылками на источники (§8.1). */
  next_steps?: SessionSuggestion[];
  /** Существенные изменения, выделенные моделью (§8.1). */
  significant?: SessionSuggestion[];
  /** Объяснения причин проблем (§8.1). */
  problems?: SessionProblem[];
  /** Классификация событий по смыслу (§8.1). */
  classification?: SessionClassifiedFact[];
  /** Формальные факты, на которых построен вывод. */
  facts: SessionFact[];
  model?: string;
  generated_at: string;
  /** Почему обобщение не удалось: честный отказ вместо выдуманного текста. */
  error?: string;
}

/** Git-активность агентов на уровне сессии (§6.4). */
export interface SessionGitActivity {
  session_id: string;
  events: SessionGitEvent[];
  commits: SessionGitCommit[];
  branches: string[];
  repositories: string[];
  files: string[];
  /** Операции, закончившиеся конфликтом: их разрешает человек. */
  conflicts: SessionGitEvent[];
}

/** Эпик (сага) проекта — событийный реестр на сервере. */
export interface SagaBrief {
  saga_id: string;
  title?: string;
  goal?: string;
  /** Незавершённые и завершённые запуски, связанные с сагой (cost rollup). */
  running?: number;
  completed?: number;
}

// --- Work sessions (§12 этап 1) --------------------------------------------

/** Виды связей сессии (§2.3): понятия не смешиваются. */
export type SessionLinkKind = "task" | "dialog" | "run" | "repository" | "checkout" | "environment";

/** Связь сессии с сущностью другого вида. */
export interface SessionLink {
  session_id: string;
  kind: SessionLinkKind;
  ref_id: string;
  added_by?: string;
  added_at: string;
}

/**
 * Рабочая сессия — долговременный рабочий контекст (§2.1): «исследование и
 * переработка архитектуры синхронизации», «устранение сложного дефекта».
 * Живёт дни и недели. Состояние ОБЩЕЕ для команды; персональное рабочее
 * место (выбранный диалог, позиция просмотра, локальные пути) хранится
 * отдельно, на машине человека (§2.2).
 */
export interface WorkSession {
  id: string;
  title: string;
  description?: string;
  /** Проект и сага необязательны: сессия может быть самостоятельной работой. */
  project_id?: ProjectId;
  saga_id?: string;
  /** Резюме последнего существенного изменения — человеческим языком. */
  last_change_summary?: string;
  created_by?: string;
  created_at: string;
  updated_at?: string;
  last_activity_at?: string;
  archived_at?: string;
  links?: SessionLink[];
}

// --- Agents -----------------------------------------------------------------

export type AgentStatus = "idle" | "running" | "waiting" | "blocked" | "failed" | "completed";

export interface Agent {
  id: AgentId;
  name: string;
  description?: string;
  model?: string;
  status?: AgentStatus;
}

export interface AgentTask {
  id: AgentTaskId;
  agent_id: AgentId;
  saga_id?: string;
  source_task_id?: TaskId;
  workspace_id?: WorkspaceId;
  title: string;
  status: AgentStatus;
  stage?: string;
  expected_result?: string;
  blocked_reason?: string;
  progress?: number;
  /** Завершённые ходы рана — компактный сигнал прогресса карточки запуска. */
  turns?: number;
  budget_used?: Record<string, unknown>;
  artifact_ids: ArtifactId[];
  created_at: string;
  updated_at: string;
  completed_at?: string;
}

export interface DialogMessage {
  id: MessageId;
  role: "user" | "agent" | "system" | "supervisor";
  content: string;
  created_at: string;
  done: boolean;
  attachment_ids: ArtifactId[];
  linked_task_ids: TaskId[];
  correlation_id?: string;
  /** Служебные сообщения: `turn` — прогресс хода, `turn_failed` — сбой. */
  kind?: string;
  /** Событие журнала и его данные (tool.*, human.*, model.*) — для трассы. */
  event?: string;
  data?: Record<string, unknown>;
}

export interface AgentActivity {
  agent_id: AgentId;
  agent_task_id?: AgentTaskId;
  occurred_at: string;
  kind: string;
  summary: string;
  detail?: string;
}

/** Фоновый ран пользователя из журнала наблюдений (в т.ч. conversation-запуски). */
export interface AgentRun {
  run_id: string;
  task_id?: string;
  project?: string;
  agent_id?: string;
  title: string;
  status: AgentRunStatus;
  actor?: string;
  started_at?: string;
  completed_at?: string;
  error?: string;
  /** Поток диалога, из которого запущен ран (пусто — ран не из разговора). */
  dialog_id?: string;
}

export type AgentRunStatus = "running" | "blocked" | "completed" | "failed" | "cancelled";

/**
 * Источник превью строки трейса: ядро кладёт его в каждую tool-запись
 * (cmd/agent-kernel/desktop_agentruns.go), маппинг «событие → что показать»
 * общий с вебом (packages/ui-core/src/trace/preview.ts — тот же tracePreviewOf,
 * что в веб-дебаггере). Ключи — ровно как в JSON ядра.
 */
export interface AgentRunTracePreview {
  /** id рана: адресует endpoint сохранённых originals-картинок. */
  run?: string;
  /** Имя инструмента (view_image, write_file) — по нему выбирается вид превью. */
  tool?: string;
  /** Аргументы вызова: строка JSON (обрезанный ядром фрагмент — не разбирается). */
  arguments?: string;
  /** Ссылки на сохранённые картинки originals — приоритетный источник превью. */
  images?: { name: string; mime_type?: string }[];
}

/** Компактное событие трейса в карточке фонового рана. */
export interface AgentRunTraceEntry {
  occurred_at: string;
  event: string;
  /** Заголовок строки: имя тулза, вопрос, заметка. */
  text?: string;
  /** Разворачиваемое тело: output тулза / текст модели (см. markdown). */
  detail?: string;
  /** Длительность слитой tool-операции (started → completed). */
  duration_ms?: number;
  turn?: number;
  tokens?: number;
  exit_code?: number;
  /** Тело — markdown (текст модели, итог), рендерить Markdown'ом. */
  markdown?: boolean;
  /** Операция ещё выполняется (tool.started без терминала). */
  running?: boolean;
  /** Источник превью (картинка/фрагмент файла), см. AgentRunTracePreview. */
  preview?: AgentRunTracePreview;
  /** Идентификатор операции консоли run_command: по нему живой вывод. */
  operation_id?: string;
}

/** Карточка фонового рана: статус, итог (agent.summary) и компактный трейс. */
export interface AgentRunDetail extends Omit<AgentRun, "actor"> {
  answer?: string;
  trace: AgentRunTraceEntry[];
  /** Журнал длиннее потолка: трейс урезан по границе хода (старые ходы выпали). */
  trace_truncated?: boolean;
}

// --- Unified Activity Protocol (docs/agent-observability.md §3–§4) ---------
// Зеркало observation/activity и crates/protocol: контракт Activity UI.

export type ActivityVisibility = "user" | "internal" | "debug";

/** Семантическое описание деятельности (§3.3): категории расширяемы. */
export interface AgentActivityInfo {
  id: string;
  category: string;
  label: string;
  description?: string;
  status: string;
  confidence?: number;
}

/** Целевой объект события (§3.4): типы и операции расширяемы. */
export interface AgentActivityTarget {
  type: string;
  id: string;
  operation?: string;
  status?: string;
}

/** Событие Unified Activity Protocol (§3.1): словарь типов открытый. */
export interface AgentActivityEvent {
  event_id: string;
  run_id: string;
  sequence: number;
  parent_event_id?: string;
  timestamp: string;
  type: string;
  source: string;
  agent_id?: string;
  task_id?: string;
  data?: Record<string, unknown>;
  visibility: ActivityVisibility;
  metadata?: Record<string, unknown>;
  activity?: AgentActivityInfo;
  targets?: AgentActivityTarget[];
}

/** Выполнение плана (§4.3): процент существует только при известных этапах. */
export interface AgentActivityProgress {
  completed_steps: number;
  total_steps: number;
  percentage: number | null;
}

/** Здоровье исполнения (§4.3, §8). */
export interface AgentActivityHealth {
  status: string;
  issues: number;
  warnings: number;
}

/** Activity Snapshot (§4.3): агрегат журнала, состояние вне журнала нет. */
export interface AgentActivitySnapshot {
  run_id: string;
  version: number;
  status: string;
  started_at?: string;
  updated_at?: string;
  current_activity?: AgentActivityInfo;
  progress: AgentActivityProgress;
  health: AgentActivityHealth;
  active_agents: string[];
  active_targets: AgentActivityTarget[];
  artifacts: string[];
  pending_human_actions: string[];
}

/** Activity UI карточки рана: снапшот §4.3, события протокола и агрегаты
 * Focus Map (§7) / Execution Health (§8) / Execution Graph (§6) /
 * Supervisor (§17). */
export interface AgentRunActivity {
  snapshot: AgentActivitySnapshot;
  events: AgentActivityEvent[];
  focus: AgentFocusMap;
  health: AgentExecutionHealth;
  graph: AgentExecutionGraph;
  supervisor: AgentSupervisorReport;
}

/** Узел графа исполнения (§6.1); статусы §6.2, типы расширяемы. */
export interface AgentGraphNode {
  id: string;
  parent_id?: string;
  type: string;
  title: string;
  description?: string;
  status: string;
  started_at?: string;
  finished_at?: string;
  executor?: string;
  edges?: string[];
  artifacts?: string[];
  result?: string;
  /** Последнее событие узла — переход к Activity Feed (§6.3). */
  event_id?: string;
}

/** Зависимость между узлами (§6.1 «Edge»). */
export interface AgentGraphEdge {
  id: string;
  from: string;
  to: string;
  kind?: string;
}

/** Execution Graph запуска (§6): дерево этапов и зависимости. */
export interface AgentExecutionGraph {
  run_id: string;
  nodes: AgentGraphNode[];
  edges: AgentGraphEdge[];
}

/** Наблюдение Supervisor с доказательствами (§8.4) и рекомендацией (§13.1). */
export interface AgentSupervisorFinding {
  kind: string;
  severity: string;
  label?: string;
  detail?: string;
  evidence: string[];
  at: string;
  recommendation?: string;
  reason?: string;
}

/** Разбор поведения запуска (§17 «Анализ поведения»). */
export interface AgentSupervisorReport {
  run_id: string;
  findings: AgentSupervisorFinding[];
}

/** Обращение к ресурсу (§7.2): переход к событию — по event_id. */
export interface AgentFocusOperation {
  event_id: string;
  type: string;
  operation?: string;
  status?: string;
  at: string;
}

/** Ресурс фокуса (§7): объект внимания с историей последних обращений. */
export interface AgentFocusTarget {
  target: AgentActivityTarget;
  first_at: string;
  last_at: string;
  modified: boolean;
  operations: AgentFocusOperation[];
}

/** Focus Map запуска (§7). */
export interface AgentFocusMap {
  run_id: string;
  targets: AgentFocusTarget[];
}

/** Проблема исполнения с доказательством (§8.4). */
export interface AgentHealthIssue {
  event_id: string;
  type: string;
  detail?: string;
  resolved: boolean;
}

/** Аномалия исполнения (§8.3). */
export interface AgentHealthAnomaly {
  kind: string;
  label?: string;
  evidence: string[];
  at: string;
}

/** Минимальный набор метрик (§8.2). */
export interface AgentHealthMetrics {
  elapsed_ms: number;
  since_progress_ms: number;
  errors: number;
  retries: number;
  validations_passed: number;
  unresolved_issues: number;
  active_agents: number;
  pending_subtasks: number;
  tokens: number;
  cost_usd: number;
  budget_used_pct: number;
  human_requests: number;
}

/** Execution Health запуска (§8): статусы §8.1, метрики, аномалии. */
export interface AgentExecutionHealth {
  run_id: string;
  status: string;
  metrics: AgentHealthMetrics;
  issues: AgentHealthIssue[];
  anomalies: AgentHealthAnomaly[];
}

// --- Artifacts --------------------------------------------------------------

export type ArtifactKind =
  | "document"
  | "report"
  | "code"
  | "image"
  | "table"
  | "structured_data"
  | "plan"
  | "check_result"
  | "evidence_package";

export type ArtifactReviewState = "pending" | "approved" | "rejected" | "changes_requested";

export interface ArtifactVersion {
  id: ArtifactVersionId;
  version: number;
  content_hash?: string;
  uri?: string;
  summary?: string;
  /** Тело версии (для диффа и просмотра истории). */
  content?: string;
  /** Статус версии (draft / in_review / approved / rejected). */
  status?: string;
  created_at: string;
}

export interface Artifact {
  id: ArtifactId;
  kind: ArtifactKind;
  title: string;
  /** Описание — поле поиска по списку (как в вебе: title/id/description). */
  description?: string;
  mime_type?: string;
  /** Тело документа (текст или base64 для бинарных вложений); только в GET по id. */
  content?: string;
  size_bytes?: number;
  created_at: string;
  created_by?: string;
  current_version: ArtifactVersionId;
  versions: ArtifactVersion[];
  agent_task_id?: AgentTaskId;
  task_id?: TaskId;
  workspace_id?: WorkspaceId;
  review_state: ArtifactReviewState;
}

/**
 * Замечание к фрагменту артефакта (§6.4): привязка к тексту — версия + офсеты
 * + цитата (устойчивая к правкам копия фрагмента).
 */
export interface ArtifactAnnotation {
  id: string;
  version: number;
  kind: "comment" | "change" | "approve" | "reject";
  quote: string;
  start_offset: number;
  end_offset: number;
  replacement?: string;
  comment?: string;
  created_by: string;
  created_at: string;
  /** Состояние обработки (Team OS); старые серверы не присылают — открыто. */
  resolved?: boolean;
  resolved_by?: string;
  resolved_at?: string;
}

// --- Inbox ------------------------------------------------------------------

export type InboxSource =
  | { kind: "manual" }
  | { kind: "agent_dialog"; agent_id: string }
  | { kind: "email" }
  | { kind: "calendar_event" }
  | { kind: "external_task_system" }
  | { kind: "workspace"; workspace_id: WorkspaceId }
  | { kind: "meeting" }
  | { kind: "note" };

export type InboxItemState = "new" | "triaging" | "processed" | "dismissed";

export interface TriageHint {
  kind: string;
  value: string;
  confidence?: number;
  due_at?: string;
  person_id?: PersonId;
  project_id?: ProjectId;
  duplicate_of_item_id?: string;
}

export interface InboxItem {
  id: string;
  source: InboxSource;
  title: string;
  body?: string;
  received_at: string;
  state: InboxItemState;
  triage_hints: TriageHint[];
  extracted_task_id?: TaskId;
  source_url?: string;
}

// --- Notifications / Widgets ------------------------------------------------

export type NotificationClass =
  | "informational"
  | "progress"
  | "success"
  | "attention"
  | "critical"
  | "runtime";

export type NotificationPriority = "normal" | "high" | "urgent";

export interface Notification {
  id: NotificationId;
  class: NotificationClass;
  priority: NotificationPriority;
  title: string;
  body?: string;
  created_at: string;
  action_route?: string;
  group_key?: string;
  read: boolean;
  origin?: string;
}

export interface NotificationSettings {
  do_not_disturb: boolean;
  min_native_class: NotificationClass;
  per_origin: [string, boolean][];
}

export type WidgetCategory = "personal" | "team" | "agents" | "runtime" | "extension";

export interface WidgetPosition {
  x: number;
  y: number;
  w: number;
  h: number;
}

export interface WidgetSpec {
  id: WidgetId;
  kind: string;
  category: WidgetCategory;
  title: string;
  position?: WidgetPosition;
  refresh_seconds: number;
  config: Record<string, unknown>;
  granted_capabilities: string[];
  owner?: PersonId;
}

export interface WidgetSuggestion {
  id: string;
  widget_kind: string;
  rationale: string;
  title: string;
}

// --- Mandate / Supervision --------------------------------------------------

export type MandateScope =
  | { kind: "agent"; agent_id: AgentId }
  | { kind: "task"; task_id: TaskId }
  | { kind: "saga"; saga_id: string }
  | { kind: "workspace"; workspace_id: WorkspaceId }
  | { kind: "node"; node_id: ExecutionNodeId };

export interface NetworkPolicy {
  allowed_hosts?: string[];
  allowed_ports?: number[];
  deny_by_default: boolean;
}

export interface MandateLimits {
  allowed_tools?: string[];
  allowed_resources?: string[];
  allowed_data?: string[];
  allowed_operations?: string[];
  max_cost?: number;
  max_tokens?: number;
  max_duration_seconds?: number;
  max_delegations?: number;
  allowed_side_effects?: string[];
  network_policy?: NetworkPolicy;
  required_checks?: string[];
  human_required?: string[];
}

export interface Mandate {
  id: MandateId;
  scope: MandateScope;
  limits: MandateLimits;
  issued_at: string;
  expires_at?: string;
  issued_by: string;
  parent_mandate_id?: MandateId;
  revoked: boolean;
}

// --- Unified Execution Environment (§2–3, §13) ------------------------------

/** Типы Execution Target (§2.1). */
export type ExecutionTargetType = "native" | "workstation" | "server" | "vm" | "container";

/** Уровни доверия среды (§2.1): влияют на политику согласования операций. */
export type TargetTrustLevel = "trusted" | "standard" | "untrusted";

/** Производное состояние доступности среды (§3.3) — не состояние авторизации. */
export type TargetConnectionState = "online" | "offline" | "unavailable" | "disabled" | "revoked";

/** Виды рабочих областей среды (§2.2). */
export type ExecutionWorkspaceKind = "repository" | "directory" | "project" | "native";

/** Строка реестра сред исполнения (`GET /v1/desktop/execution-targets`). */
export interface ExecutionTarget {
  id: string;
  owner_id: string;
  name: string;
  type: ExecutionTargetType;
  adapter: string;
  trust_level: TargetTrustLevel;
  org_unit_id?: string;
  enabled: boolean;
  capabilities: string[];
  node_id?: string;
  registered_at: string;
  updated_at: string;
  revoked_at?: string;
  connection_state: TargetConnectionState;
  workspaces_count: number;
}

/** Рабочая область внутри среды (§2.2). Путь не расширяет доступ за Mandate. */
export interface ExecutionWorkspace {
  id: string;
  target_id: string;
  owner_id: string;
  name: string;
  kind: ExecutionWorkspaceKind;
  root_path: string;
  project_id?: string;
  /** Метаданные подключения (§2.2, §4.3): НЕ секреты (§9) — значения живут
   *  в Credential Broker и через интерфейс не возвращаются. */
  connection?: ExecutionWorkspaceConnection;
  created_at: string;
  updated_at: string;
}

/** Видимые параметры подключения рабочей области: только известные ключи
 *  ssh-подключения, без сырых настроек и без секретов (§9). */
export interface ExecutionWorkspaceConnection {
  host?: string;
  port?: number;
  user?: string;
  credential_ref?: string;
  host_key_fingerprint?: string;
}

/** Карточка среды (§3.4): рабочие области, активные сессии, последняя активность. */
export interface ExecutionTargetDetail {
  target: ExecutionTarget;
  workspaces: ExecutionWorkspace[];
  active_sessions: number;
  last_seen_at?: string;
}

/** Команда регистрации среды (§3.1). Секреты не передаются (§3.4). */
export interface CreateExecutionTargetCommand {
  name: string;
  type: ExecutionTargetType;
  adapter?: string;
  trust_level?: TargetTrustLevel;
  org_unit_id?: string;
  node_id?: string;
  capabilities?: string[];
  /** Параметры подключения адаптера (ssh: host, port, user, credential_ref, host_key_fingerprint). */
  settings?: Record<string, unknown>;
}

/** Изменение среды (§3.5): availability paused|enabled — тот же флаг, что enabled. */
export interface UpdateExecutionTargetCommand {
  target_id: string;
  name?: string;
  trust_level?: TargetTrustLevel;
  enabled?: boolean;
  availability?: "paused" | "enabled";
}

/** Команда регистрации рабочей области (§2.2). */
export interface CreateExecutionWorkspaceCommand {
  target_id: string;
  name: string;
  kind: ExecutionWorkspaceKind;
  root_path?: string;
  project_id?: string;
  /** Настройки подключения (§2.2): ssh — host/port/user/credential_ref/host_key_fingerprint. Секретов нет. */
  settings?: Record<string, unknown>;
}

/** Область действия мандата в проекции desktop API (§2.3). */
export interface MandateScopeRef {
  kind: string;
  agent_id?: AgentId;
  task_id?: TaskId;
  saga_id?: string;
  workspace_id?: WorkspaceId;
  node_id?: ExecutionNodeId;
}

/** Действительный мандат пользователя (`GET /v1/desktop/mandates`, §6). */
export interface DesktopMandate {
  id: MandateId;
  scope: MandateScopeRef;
  scope_kind?: string;
  scope_id?: string;
  limits: Record<string, unknown>;
  issued_by: string;
  parent_id?: MandateId;
  expires_at?: string;
  revoked: boolean;
}

export type RiskLevel = "R0" | "R1" | "R2" | "R3" | "R4";

export type SupervisionStage =
  | "intent"
  | "authorization"
  | "preflight"
  | "execution"
  | "postflight"
  | "handoff";

export type SupervisionDecision =
  | "allow"
  | "allow_with_constraints"
  | "require_additional_review"
  | "require_human_approval"
  | "deny"
  | "abort";

export interface DecisionConstraints {
  max_duration_seconds?: number;
  max_output_bytes?: number;
  allowed_paths: string[];
  allowed_hosts: string[];
  note?: string;
}

export interface DecisionReason {
  kind: string;
  detail: string;
}

export type ReviewVerdict =
  | "approve"
  | "approve_with_concerns"
  | "uncertain"
  | "reject"
  | "no_response";

export interface ReviewerReport {
  reviewer: string;
  reviewer_model?: string;
  verdict: ReviewVerdict;
  summary: string;
  concerns: string[];
  risk_flags: string[];
  context_id?: string;
  produced_at?: string;
}

export interface PolicyDecision {
  id: string;
  tool_request_id: ToolRequestId;
  stage: SupervisionStage;
  risk: RiskLevel;
  decision: SupervisionDecision;
  constraints: DecisionConstraints;
  reasons: DecisionReason[];
  reviewer_reports: ReviewerReport[];
  human_decision?: HITLDecision;
  decided_at: string;
  policy_versions: string[];
}

// --- HITL -------------------------------------------------------------------

export type HITLDecisionKind =
  | "approve"
  | "reject"
  | "request_changes"
  | "ask_agent"
  | "grant_scoped_permission"
  | "revoke_permission"
  | "defer";

export interface HITLRequest {
  id: ApprovalId;
  requester: string;
  reason: string;
  effect_summary: string;
  affected_resources: string[];
  risks: string[];
  reviewer_summaries: string[];
  on_reject?: string;
  grants_permission?: string;
  risk: RiskLevel;
  tool_request_id?: ToolRequestId;
  policy_decision_id?: string;
  /** Привязка к диалогу (desktop-протокол): ран/задача, operation_id. */
  run_id?: string;
  operation_id?: string;
  task_id?: string;
  artifact_id?: string;
  /** Рабочая сессия, в контексте которой возник запрос (§5.2 переработки
   *  Desktop): к какой работе относится вопрос и откуда его открыть. */
  session_id?: string;
  session_title?: string;
  created_at: string;
  deadline?: string;
  critical: boolean;
  /**
   * Совместная обработка (§9.5): запрос команды может закрыть любой участник,
   * и остальные видят, кто именно это сделал и когда.
   */
  answered_by?: string;
  answered_at?: string;
}

export interface HITLDecision {
  request_id: ApprovalId;
  decision: HITLDecisionKind;
  decided_by: string;
  decided_at: string;
  comment?: string;
  /** Ответ на вопрос агенту (вариант/текст) — попадает в Response workflow. */
  response?: string;
  /** Значения формы (ask_human: schema) для workflow. */
  values?: Record<string, unknown>;
  granted_mandate_id?: MandateId;
  requested_changes?: string;
}

export type HITLRequestState = "pending" | "deferred" | "decided" | "expired" | "cancelled";

export interface HITLRequestWithContext {
  request: HITLRequest;
  state: HITLRequestState;
  policy_decision?: PolicyDecision;
}

// --- Local Runtime ----------------------------------------------------------

export interface ToolRequest {
  request_id: ToolRequestId;
  task_id?: TaskId;
  saga_id?: string;
  agent_id: AgentId;
  supervisor_context_id?: string;
  node_id: ExecutionNodeId;
  tool_id: string;
  tool_version: string;
  arguments: Record<string, unknown>;
  working_directory?: string;
  requested_resources: string[];
  expected_effects: string[];
  expected_result_schema?: Record<string, unknown>;
  risk_context?: Record<string, unknown>;
  requested_capabilities: string[];
  timeout_seconds?: number;
  expiration?: string;
  payload_hash: string;
  created_at: string;
}

export type ToolRequestStatus =
  | "pending"
  | "authorized"
  | "awaiting_human"
  | "running"
  | "completed"
  | "failed"
  | "denied"
  | "cancelled";

export interface RedactionReport {
  kind: string;
  count: number;
}

export interface ResultProvenance {
  node_id: ExecutionNodeId;
  session_id: ExecutionSessionId;
  tool_id: string;
  observed_at?: string;
  content_hash?: string;
}

export interface ToolResult {
  request_id: ToolRequestId;
  status: ToolRequestStatus;
  exit_code?: number;
  output?: string;
  output_truncated?: boolean;
  result_data?: Record<string, unknown>;
  redactions: RedactionReport[];
  provenance?: ResultProvenance;
  finished_at: string;
}

export type NodeConnectionState =
  | "connected"
  | "connecting"
  | "disconnected"
  | "revoked"
  | "unavailable";

export type NodeSecurityStatus = "ok" | "warning" | "blocked";

export interface ExecutionNode {
  id: ExecutionNodeId;
  /**
   * Владелец записи в реестре. Сервер перезаписывает его идентификатором
   * пользователя, поэтому для показа «какая это машина» он не годится —
   * см. name и host_user.
   */
  owner: string;
  os: string;
  client_version: string;
  available_tools: string[];
  connection_state: NodeConnectionState;
  security_status: NodeSecurityStatus;
  last_seen_at?: string;
  /** Имя машины (hostname), как его сообщил коннектор. */
  name?: string;
  /** Пользователь машины ($USER коннектора), а не учётная запись сервера. */
  host_user?: string;
  /** Домашний каталог машины ($HOME коннектора). */
  home?: string;
}

export interface ExecutionSession {
  id: ExecutionSessionId;
  request_id: ToolRequestId;
  node_id: ExecutionNodeId;
  started_at: string;
  finished_at?: string;
  status: ToolRequestStatus;
  pid?: number;
}

export interface ExecutionStreamChunk {
  tool_request_id: ToolRequestId;
  session_id?: ExecutionSessionId;
  stream: "stdout" | "stderr" | "status" | "progress";
  chunk: string;
  seq?: number;
}

// --- События и потоковый протокол -------------------------------------------

export interface EventSource {
  id: string;
  kind?: string;
  version?: string;
}

export interface EventContext {
  project?: string;
  run?: string;
  task?: TaskId;
  actor?: string;
  parent_event_id?: EventId;
}

export interface EvidenceRef {
  evidence_id: string;
  kind?: string;
  hash?: string;
  uri?: string;
}

export interface EventEnvelope {
  version: string;
  event_id: EventId;
  event_type: string;
  occurred_at: string;
  received_at?: string;
  source: EventSource;
  context: EventContext;
  correlation_id?: string;
  causation_id?: EventId;
  data: Record<string, unknown>;
  evidence: EvidenceRef[];
}

export interface HelloRequest {
  protocol_version: string;
  client_id: string;
  client_version: string;
  last_event_cursor?: string;
}

export interface HelloAck {
  protocol_version: string;
  session_id: string;
  resume_supported: boolean;
}

export interface Subscription {
  topics: string[];
}

export interface EventBatch {
  cursor: string;
  events: EventEnvelope[];
  gap: boolean;
}

/** Живая дельта текста модели (эфемерный поток desktop-протокола, §6):
 *  текст хода приходит накопленно и заменяет показанное; durable-журнал
 *  диалога остаётся источником истины. */
export interface TokenStreamChunk {
  run_id: string;
  task_id: string;
  turn: number;
  kind: "snapshot" | "delta" | "label" | "done";
  text: string;
  reasoning: string;
  /** Thinking digest — суть размышлений одной фразой на языке пользователя. */
  thinking_label?: string;
  tool: string;
  args: string;
}

export interface ProtocolError {
  code: string;
  message: string;
  retryable?: boolean;
}

export type ClientMessage =
  | { type: "hello"; payload: HelloRequest }
  | { type: "subscribe"; payload: Subscription }
  | { type: "ack"; payload: { cursor: string } }
  | { type: "resume"; payload: { from_cursor: string } }
  | { type: "ping" };

export type ServerMessage =
  | { type: "hello_ack"; payload: HelloAck }
  | { type: "subscribed"; payload: Subscription }
  | { type: "events"; payload: EventBatch }
  | { type: "token_stream"; payload: TokenStreamChunk }
  | { type: "execution_stream"; payload: ExecutionStreamChunk }
  | { type: "pong" }
  | { type: "error"; payload: ProtocolError };

// --- Снимок состояния и команды ----------------------------------------------

export interface UserStateSnapshot {
  taken_at: string;
  person?: Person;
  tasks: Task[];
  projects: Project[];
  workspaces: Workspace[];
  goals: Goal[];
  calendar_events: CalendarEvent[];
  time_blocks: TimeBlock[];
  inbox: InboxItem[];
  agent_tasks: AgentTask[];
  agents: Agent[];
  artifacts: Artifact[];
  hitl_requests: HITLRequestWithContext[];
  mandates: Mandate[];
  execution_nodes: ExecutionNode[];
  execution_sessions: ExecutionSession[];
  notifications: Notification[];
  event_cursor?: string;
}

export interface CreateTaskCommand {
  text: string;
  title?: string;
  /** Полный текст (например, ответ агента, из которого создана задача). */
  description?: string;
  project_id?: ProjectId;
  due_at?: string;
  scheduled_at?: string;
  /** Приоритет из текста: `low` | `normal` | `high` | `critical`. */
  priority?: string;
  estimate_minutes?: number;
  source_inbox_item_id?: string;
}

export interface UpdateTaskCommand {
  task_id: TaskId;
  title?: string;
  description?: string;
  status?: string;
  priority?: string;
  /** Передача задачи человеку (делегирование, §3.2). */
  assignee?: string;
  due_at?: string;
  scheduled_at?: string;
  estimate_minutes?: number;
  /** Явная очистка даты (поле не трогается без флага). */
  clear_due_at?: boolean;
  clear_scheduled_at?: boolean;
  expected_version?: number;
}

export interface DelegateTaskCommand {
  task_id: TaskId;
  agent_id: AgentId;
  instructions?: string;
}

export interface CreateTimeBlockCommand {
  title: string;
  start: string;
  end: string;
  task_id?: TaskId;
  /** Фокус-сессия (глубокая работа без переключений). */
  focus?: boolean;
  /** Повторяющийся блок (§3.5). */
  recurrence?: RecurrenceRule;
}

export interface SendMessageCommand {
  agent_id?: AgentId;
  agent_task_id?: AgentTaskId;
  text: string;
  attachment_ids: ArtifactId[];
  /** Текущий проект пользователя: контекст разговора для запуска работ (§5.5). */
  project_id?: string;
}

export interface ArtifactReviewCommand {
  artifact_id: ArtifactId;
  version_id: ArtifactVersionId;
  action: "approve" | "reject" | "request_changes";
  comment?: string;
}

/** Правка артефакта: approved открывает новую редакцию (draft v+1). */
export interface UpdateArtifactCommand {
  artifact_id: ArtifactId;
  title?: string;
  description?: string;
  content?: string;
}

export interface HITLDecisionCommand {
  decision: HITLDecision;
}

// --- Run Lifecycle (контракт паритета §5.2) ---------------------------------

/**
 * Итог операции над Run: статус отражает СЕРВЕРНЫЙ ответ (§5.4), а не
 * локальную трактовку: `accepted` — команда принята (не «выполнено»),
 * `cancel_requested` — отмена запрошена, `already_gone` — workflow уже нет,
 * `stale` — Run терминален, команда не применима, `not_found` — Run неизвестен.
 */
export type RunOpStatus =
  | "accepted"
  | "cancel_requested"
  | "already_gone"
  | "stale"
  | "not_found";

export interface RunOpResult {
  status: RunOpStatus;
  run_id: string;
  detail?: string;
}

/** Команда запуска Run (start_run/continue_run): новая задача или существующая. */
export interface StartRunCommand {
  task_id?: string;
  project_id?: string;
  agent_id?: AgentId;
  title?: string;
  prompt?: string;
  hint_query?: string;
}

/** Подтверждённый сервером запуск Run. */
export interface StartedRun {
  run_id: string;
  task_id: string;
  project: string;
  status: string;
}

/** Итог прерывания текущего хода (cancel_turn): Run не затрагивается (R-06). */
export interface CancelTurnResult {
  status: "cancelled" | "not_in_flight";
  detail?: string;
}

/**
 * Итог решения HITL (H-07..H-09): `applied` — сервер принял решение;
 * `stale`/`missing` — запрос уже закрыт/неизвестен; `queued` — решение ждёт
 * восстановления связи и НЕ считается принятым; `unavailable` — неизвестно.
 */
export interface HitlOutcome {
  status: "applied" | "stale" | "missing" | "queued" | "unavailable";
  request_id: string;
  state?: string;
  detail?: string;
  /** Машиночитаемая причина отказа сервера (§9.5): already_decided, cancelled… */
  reason?: string;
  /** Кто уже разобрал запрос (§9.5 «совместная обработка»). */
  answered_by?: string;
  /** Когда запрос разобрал другой участник. */
  answered_at?: string;
}

// --- Personal Supervisor -----------------------------------------------------

export type SupervisorSeverity = "low" | "medium" | "high" | "critical";

export type SupervisorProblemKind =
  | "overload"
  | "schedule_conflict"
  | "forgotten_obligation"
  | "approaching_deadline"
  | "stalled_task"
  | "unkept_agreement"
  | "priority_mismatch"
  | "team_blocker"
  | "delegation_candidate";

export type SupervisorRecommendationKind =
  | "replan_day"
  | "move_task"
  | "change_priority"
  | "delegate_to_agent"
  | "ask_colleague"
  | "reserve_time"
  | "reduce_commitments";

export interface SupervisorProblemReport {
  kind: SupervisorProblemKind;
  severity: SupervisorSeverity;
  summary: string;
  detail: string;
  target_ids?: string[];
  due_at?: string;
}

export interface SupervisorRecommendationReport {
  kind: SupervisorRecommendationKind;
  summary: string;
  rationale: string;
  target_ids?: string[];
  requires_authority: boolean;
  problem_kind: SupervisorProblemKind;
  due_at?: string;
}

/** Ответ команды `analyze_commitments` (§14): проблемы → рекомендации → предложения. */
export interface SupervisorReport {
  problems: SupervisorProblemReport[];
  recommendations: SupervisorRecommendationReport[];
  suggestions: PlanningSuggestion[];
}

export interface DiagnosticsSnapshot {
  connection_state: string;
  last_event_at?: string;
  queued_mutations: number;
  reconnect_attempts: number;
  protocol_version: string;
  /** Состояние авторизации: unconfigured | authenticated | unauthenticated. */
  auth_state?: string;
  /** Изменения, которые сервер отверг: сняты с очереди и повторены не будут. */
  rejected_mutations?: number;
  /** Причина последнего отказа — показывается пользователю. */
  sync_error?: string;
}

export interface AppSettings {
  theme: "system" | "light" | "dark";
  /** Адрес Temporality Server (agent-kernel); токен живёт в Secure Storage. */
  server_url?: string;
  server_profile_id?: string;
  /** Последний логин (подставляется в форму; пароль — только Secure Storage). */
  last_login?: string;
  do_not_disturb: boolean;
  launch_at_login: boolean;
  /** Язык интерфейса: system — по navigator.language. */
  language?: "system" | "ru" | "en";
  /** Текущий проект пользователя: контекст новых задач и запусков работ (§5.5). */
  active_project_id?: string;
}

/** Ответ `GET /v1/desktop/ping`: версия протокола и серверное время. */
export interface ServerPing {
  protocol_version: string;
  server_time?: string;
}

/** Ответ `POST /v1/auth/login`: bearer-токен (сохраняется в Secure Storage). */
export interface LoginResult {
  token: string;
  user_id: string;
  subject: string;
}

/** Состояние авторизации сервера (Settings, offline-индикатор §16.3). */
export interface ServerAuthStatus {
  base_url: string;
  auth_state: "unconfigured" | "authenticated" | "unauthenticated" | string;
  user_id?: string;
}
