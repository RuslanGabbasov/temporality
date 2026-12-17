/**
 * Модель Activity UI (docs/agent-observability.md §3–4, §9): типы
 * Unified Activity Event Protocol и Activity Snapshot в форме JSON-API
 * (`/v1/observations/runs/activity*`), категории/статусы с локализацией и
 * разбивка ленты на фильтры (§9.5). Общее для web и desktop.
 */

/**
 * Уровень видимости события (§3.1, словарь §14: `user|team|internal|restricted`).
 * `debug` — устаревший уровень до приведения словаря к ТЗ: сервер нормализует
 * его в `internal`, в выдаче его быть не должно (сохранён для обратной
 * совместимости со старыми источниками).
 */
export type ActivityVisibility = "user" | "team" | "internal" | "restricted" | "debug";

/**
 * Правило показа события в UI (§14): `user` — всегда; `team` — уровень
 * команды (модели членства команды нет — показывается в пределах доступа к
 * run, ограничение задокументировано); `internal` — служебный шум, только с
 * правом на технические данные (как raw); `restricted` — только со
 * спецполномочиями (как raw-данные, §9.5); устаревший `debug` — никогда.
 * Сервер применяет тот же ACL (§14) — это защита клиента, а не единственная
 * граница.
 */
export function activityEventVisible(event: Pick<ActivityEvent, "visibility">, canViewRaw: boolean): boolean {
  switch (event.visibility) {
    case "restricted":
    case "internal":
      return canViewRaw;
    case "debug":
      return false;
    default:
      return true;
  }
}

export interface ActivityInfo {
  id: string;
  category: string;
  label: string;
  description?: string;
  status: string;
  confidence?: number;
}

export interface ActivityTarget {
  type: string;
  id: string;
  operation?: string;
  status?: string;
}

export interface ActivityEvent {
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
  activity?: ActivityInfo;
  targets?: ActivityTarget[];
}

export interface ActivityProgress {
  completed_steps: number;
  total_steps: number;
  /** Процент существует только при известных этапах плана (§4.3). */
  percentage: number | null;
}

export interface ActivityHealth {
  status: string;
  issues: number;
  warnings: number;
}

export interface ActivitySnapshot {
  run_id: string;
  version: number;
  status: string;
  started_at?: string;
  updated_at?: string;
  current_activity?: ActivityInfo;
  progress: ActivityProgress;
  health: ActivityHealth;
  active_agents: string[];
  active_targets: ActivityTarget[];
  artifacts: string[];
  pending_human_actions: string[];
}

// ── Focus Map (§7) и Execution Health (§8) ─────────────────────────────

/** Одно обращение к ресурсу (§7.2): переход к событию — по event_id. */
export interface FocusOperation {
  event_id: string;
  type: string;
  operation?: string;
  status?: string;
  at: string;
}

/** Ресурс фокуса (§7): объект внимания с историей последних обращений. */
export interface FocusTarget {
  target: ActivityTarget;
  first_at: string;
  last_at: string;
  /** Изменённый объект выделяется (§7.2). */
  modified: boolean;
  operations: FocusOperation[];
}

/** Focus Map запуска (§7): MVP — список активных ресурсов. */
export interface FocusMapData {
  run_id: string;
  targets: FocusTarget[];
}

// ── Provenance (docs/uee-execution-control-fixes.md §6.6) ─────────────

/** Происхождение информации события: кто наблюдал и насколько подтверждено. */
export interface EventProvenance {
  /** dispatcher | adapter | desktop_connector | runtime | agent | model | external | unknown. */
  source: string;
  /** confirmed | reported | inferred | unknown. */
  confidence: string;
}

/**
 * Provenance события (§6.6) из данных журнала: событие обязано честно называть
 * наблюдателя (observation_method) и степень подтверждения
 * (observation_confidence). Отсутствие слоя наблюдения — «неизвестно», а не
 * молчаливое «подтверждено».
 */
export function eventProvenance(event: Pick<ActivityEvent, "data">): EventProvenance {
  const data = event.data ?? {};
  const source = typeof data.observation_method === "string" ? data.observation_method : "unknown";
  const confidence = typeof data.observation_confidence === "string" ? data.observation_confidence : "unknown";
  return { source, confidence };
}

/** Ресурсы Focus Map по типам (§7.2 фильтры): файлы, процессы, хосты и пр. */
export function focusTargetKinds(map: FocusMapData): string[] {
  const kinds = new Set<string>();
  for (const entry of map.targets) kinds.add(entry.target.type);
  return [...kinds].sort();
}

/** Фильтр Focus Map по типу ресурса; "all" — все ресурсы (§7.2). */
export function filterFocusTargets(map: FocusMapData, kind: string): FocusTarget[] {
  if (kind === "all") return map.targets;
  return map.targets.filter((entry) => entry.target.type === kind);
}

/** Проблема исполнения с доказательством (§8.4). */
export interface HealthIssue {
  event_id: string;
  type: string;
  detail?: string;
  resolved: boolean;
}

/** Аномалия исполнения (§8.3): вид открыт, известные — повторы и
 *  отсутствие прогресса. */
export interface HealthAnomaly {
  kind: string;
  label?: string;
  evidence: string[];
  at: string;
}

/** Минимальный набор метрик (§8.2). */
export interface HealthMetrics {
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
export interface ExecutionHealth {
  run_id: string;
  status: string;
  metrics: HealthMetrics;
  issues: HealthIssue[];
  anomalies: HealthAnomaly[];
}

/** Узел графа исполнения (§6.1): этап, подзадача, агент, артефакт,
 *  проверка. Статусы — §6.2 (pending/running/completed/failed/warning/
 *  abandoned/blocked/cancelled), типы расширяемы. */
export interface GraphNode {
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
export interface GraphEdge {
  id: string;
  from: string;
  to: string;
  kind?: string;
}

/** Execution Graph запуска (§6): дерево этапов и зависимости. */
export interface ExecutionGraphData {
  run_id: string;
  nodes: GraphNode[];
  edges: GraphEdge[];
}

/** Наблюдение Supervisor с доказательствами (§8.4) и рекомендацией
 *  по вмешательству (§13.1); действия исполняет Execution Control Plane. */
export interface SupervisorFinding {
  kind: string;
  severity: string;
  label?: string;
  detail?: string;
  evidence: string[];
  at: string;
  /** Код управляющего действия (pause_run/stop_run/…, §13.1). */
  recommendation?: string;
  reason?: string;
}

/** Разбор поведения запуска (§17 «Анализ поведения»). */
export interface SupervisorReport {
  run_id: string;
  findings: SupervisorFinding[];
}

/** Локализация фиксированных категорий и состояний (§3.3, §9). */
const CATEGORY_LABELS: Record<string, { ru: string; en: string }> = {
  planning: { ru: "Планирование", en: "Planning" },
  research: { ru: "Поиск", en: "Research" },
  analysis: { ru: "Анализ", en: "Analysis" },
  execution: { ru: "Выполнение", en: "Execution" },
  validation: { ru: "Проверка", en: "Validation" },
  communication: { ru: "Взаимодействие", en: "Communication" },
  waiting: { ru: "Ожидание", en: "Waiting" },
  recovery: { ru: "Восстановление", en: "Recovery" },
  completed: { ru: "Завершение", en: "Completion" },
};

const STATUS_LABELS: Record<string, { ru: string; en: string }> = {
  running: { ru: "Выполняется", en: "Running" },
  completed: { ru: "Завершено", en: "Completed" },
  failed: { ru: "Ошибка", en: "Failed" },
  cancelled: { ru: "Отменено", en: "Cancelled" },
  skipped: { ru: "Пропущено", en: "Skipped" },
  paused: { ru: "На паузе", en: "Paused" },
  unknown: { ru: "Неизвестно", en: "Unknown" },
  healthy: { ru: "Здоров", en: "Healthy" },
  degraded: { ru: "Деградация", en: "Degraded" },
  blocked: { ru: "Заблокирован", en: "Blocked" },
  waiting_human: { ru: "Ждёт человека", en: "Waiting for human" },
};

type Locale = "ru" | "en";

function pick(entry: { ru: string; en: string }, locale: string): string {
  return entry[(locale === "ru" ? "ru" : "en") as Locale];
}

/** Локализованная подпись категории (неизвестная категория показывается как есть — словарь расширяем, §3.3). */
export function activityCategoryLabel(category: string, locale: string): string {
  const entry = CATEGORY_LABELS[category];
  return entry ? pick(entry, locale) : category;
}

/** Локализованная подпись статуса; неизвестный статус показывается как есть. */
export function activityStatusLabel(status: string, locale: string): string {
  const entry = STATUS_LABELS[status];
  return entry ? pick(entry, locale) : status;
}

/** Типы целевых объектов Focus Map (§3.4; словарь observation/activity):
 *  локализованные подписи вместо сырых значений («custom»/«file»); неизвестный
 *  тип показывается как есть. */
const TARGET_KIND_LABELS: Record<string, { ru: string; en: string }> = {
  file: { ru: "Файл", en: "File" },
  directory: { ru: "Папка", en: "Directory" },
  repository: { ru: "Репозиторий", en: "Repository" },
  document: { ru: "Документ", en: "Document" },
  database: { ru: "База данных", en: "Database" },
  database_table: { ru: "Таблица БД", en: "Database table" },
  api: { ru: "API", en: "API" },
  url: { ru: "URL", en: "URL" },
  artifact: { ru: "Артефакт", en: "Artifact" },
  task: { ru: "Задача", en: "Task" },
  agent: { ru: "Агент", en: "Agent" },
  process: { ru: "Процесс", en: "Process" },
  service: { ru: "Сервис", en: "Service" },
  custom: { ru: "Прочее", en: "Custom" },
};

/** Операции над объектами (§3.4): локализованные подписи вместо сырых
 *  значений («execute»/«create»); неизвестная показывается как есть. */
const OPERATION_LABELS: Record<string, { ru: string; en: string }> = {
  read: { ru: "чтение", en: "read" },
  create: { ru: "создание", en: "create" },
  update: { ru: "изменение", en: "update" },
  delete: { ru: "удаление", en: "delete" },
  execute: { ru: "выполнение", en: "execute" },
  search: { ru: "поиск", en: "search" },
  validate: { ru: "проверка", en: "validate" },
  communicate: { ru: "обмен", en: "communicate" },
  custom: { ru: "операция", en: "custom" },
};

/** Локализованная подпись типа ресурса; неизвестный тип — как есть. */
export function targetKindLabel(type: string, locale: string): string {
  const entry = TARGET_KIND_LABELS[type];
  return entry ? pick(entry, locale) : type;
}

/** Локализованная подпись операции; неизвестная операция — как есть. */
export function operationLabel(operation: string, locale: string): string {
  const entry = OPERATION_LABELS[operation];
  return entry ? pick(entry, locale) : operation;
}

/** Фильтры ленты событий (§9.5). */
export type ActivityFeedFilter =
  | "all"
  | "activity"
  | "tools"
  | "results"
  | "errors"
  | "delegation"
  | "human";

export const ACTIVITY_FEED_FILTERS: readonly ActivityFeedFilter[] = [
  "all",
  "activity",
  "tools",
  "results",
  "errors",
  "delegation",
  "human",
];

/**
 * Разбивка события по фильтрам ленты (§9.5): тип события → корзина.
 * Словарь типов открыт (§3.2) — неизвестные типы попадают в «Активность».
 */
export function activityFeedBucket(event: ActivityEvent): ActivityFeedFilter {
  const type = event.type;
  if (
    type === "run.failed" ||
    type === "activity.failed" ||
    type === "plan.step.failed" ||
    type === "node.failed" ||
    type === "tool.failed" ||
    type === "process.failed" ||
    type.startsWith("health.") ||
    type === "budget.exceeded"
  ) {
    return "errors";
  }
  if (
    type.startsWith("tool.") ||
    type.startsWith("process.") ||
    type.startsWith("resource.") ||
    type.startsWith("network.")
  ) {
    return "tools";
  }
  if (type.startsWith("human.") || type.startsWith("approval.") || type.startsWith("hitl.")) {
    return "human";
  }
  if (type.startsWith("delegation.") || type.startsWith("node.") || type.startsWith("edge.")) {
    return "delegation";
  }
  if (
    type.startsWith("finding.") ||
    type.startsWith("hypothesis.") ||
    type.startsWith("artifact.") ||
    type === "plan.step.completed" ||
    type === "plan.step.skipped" ||
    type === "node.completed"
  ) {
    return "results";
  }
  return "activity";
}

/**
 * Категория события (§5.1 «категоризация активности»): явная категория
 * аннотации, затем привязка типа события к словарю §3.3 и префиксный
 * фолбэк — открытый словарь §3.2 не теряет события без категории.
 * Зеркало серверной категоризации (observation/activity/semantic.go).
 */
const CATEGORY_BY_TYPE: Record<string, string> = {
  "run.started": "execution",
  "run.updated": "execution",
  "run.paused": "waiting",
  "run.resumed": "execution",
  "run.completed": "completed",
  "run.failed": "recovery",
  "run.cancelled": "completed",
  "plan.created": "planning",
  "plan.updated": "planning",
  "plan.step.started": "execution",
  "plan.step.completed": "validation",
  "plan.step.failed": "validation",
  "plan.step.skipped": "planning",
  "node.created": "planning",
  "node.completed": "completed",
  "node.failed": "recovery",
  "tool.started": "execution",
  "tool.completed": "execution",
  "tool.failed": "execution",
  "hypothesis.created": "research",
  "finding.created": "analysis",
  "artifact.validated": "validation",
  "health.changed": "validation",
  "health.anomaly_detected": "recovery",
  "health.recovered": "validation",
  "human.input_required": "waiting",
  "human.approval_required": "waiting",
  "human.intervention": "communication",
  "budget.exceeded": "recovery",
};

const CATEGORY_BY_PREFIX: Record<string, string> = {
  "plan.": "planning",
  "node.": "planning",
  "edge.": "planning",
  "tool.": "execution",
  "process.": "execution",
  "resource.": "execution",
  "artifact.": "execution",
  "run.": "execution",
  "network.": "communication",
  "human.": "waiting",
  "approval.": "waiting",
  "hitl.": "waiting",
  "model.": "analysis",
  "annotation.": "analysis",
  "hypothesis.": "research",
  "finding.": "analysis",
  "health.": "validation",
  "budget.": "planning",
};

export function activityCategoryOf(event: ActivityEvent): string {
  if (event.activity?.category) return event.activity.category;
  const direct = CATEGORY_BY_TYPE[event.type];
  if (direct) return direct;
  for (const [prefix, category] of Object.entries(CATEGORY_BY_PREFIX)) {
    if (event.type.startsWith(prefix)) return category;
  }
  return "";
}

// ── LLM-аннотации Activity (docs/uee-execution-control-fixes.md §7) ──────

/** Типы аннотаций модели (§7.3). */
export const ANNOTATION_TYPES = [
  "progress",
  "summary",
  "explanation",
  "warning",
  "decision_context",
  "result",
] as const;

export type ActivityAnnotationType = (typeof ANNOTATION_TYPES)[number];

/**
 * Аннотация модели (§7.3): производное событие `annotation.<тип>` с
 * полями аннотации и ссылками на события-основания. Аннотация — только
 * наблюдение: не заменяет факты исполнения и не даёт полномочий (§7.4).
 */
export interface ActivityAnnotation {
  annotation_id: string;
  annotation_type: string;
  text: string;
  related_event_ids: string[];
  related_operation_ids: string[];
  model?: string;
  model_version?: string;
  prompt_version?: string;
  generation_status?: string;
  created_at?: string;
}

/** isAnnotationEvent — событие является аннотацией модели (§7), а не фактом. */
export function isAnnotationEvent(event: Pick<ActivityEvent, "type">): boolean {
  return event.type.startsWith("annotation.");
}

/**
 * activityAnnotationOf — аннотация модели из события (null для фактов).
 * Chain of Thought никогда не читается (§7.4.1): единственный текст,
 * который показывается, — text самой аннотации (или её activity.label).
 */
export function activityAnnotationOf(
  event: Pick<ActivityEvent, "type" | "data" | "activity">,
): ActivityAnnotation | null {
  const data = event.data ?? {};
  const declared = typeof data.annotation_type === "string" ? data.annotation_type.trim() : "";
  if (declared === "" && !isAnnotationEvent(event)) return null;
  const related = Array.isArray(data.related_event_ids)
    ? data.related_event_ids.filter((id): id is string => typeof id === "string" && id !== "")
    : [];
  const operations = Array.isArray(data.related_operation_ids)
    ? data.related_operation_ids.filter((id): id is string => typeof id === "string" && id !== "")
    : [];
  const text =
    (typeof data.text === "string" && data.text.trim() !== "" ? data.text.trim() : "") ||
    event.activity?.label ||
    "";
  return {
    annotation_id:
      (typeof data.annotation_id === "string" && data.annotation_id) || event.activity?.id || "",
    annotation_type: declared || event.type.slice("annotation.".length),
    text,
    related_event_ids: related,
    related_operation_ids: operations,
    model: typeof data.model === "string" ? data.model : undefined,
    model_version: typeof data.model_version === "string" ? data.model_version : undefined,
    prompt_version: typeof data.prompt_version === "string" ? data.prompt_version : undefined,
    generation_status: typeof data.generation_status === "string" ? data.generation_status : undefined,
    created_at: typeof data.created_at === "string" ? data.created_at : undefined,
  };
}

/** Шаг Semantic Stepper (§9.4). */
export interface SemanticStep {
  id: string;
  label: string;
  status: string;
  startedAt?: string;
  finishedAt?: string;
  /** Длительность шага по таймингу событий («12s», «2m 05s»). */
  duration?: string;
  result?: string;
}

/** Длительность шага из тайминга событий плана; без тайминга — нет подписи. */
function stepDuration(startedAt?: string, finishedAt?: string): string | undefined {
  if (!startedAt || !finishedAt) return undefined;
  const ms = Date.parse(finishedAt) - Date.parse(startedAt);
  if (!Number.isFinite(ms) || ms < 0) return undefined;
  const seconds = Math.round(ms / 1000);
  if (seconds < 60) return `${seconds}s`;
  return `${Math.floor(seconds / 60)}m ${String(seconds % 60).padStart(2, "0")}s`;
}

/**
 * Шаги шкалы строятся только из реального плана (§9.4: «будущие этапы не
 * должны создаваться искусственно ради визуального прогресса»): события
 * plan.step.* дают id/статус/тайминг; результат — из завершающего события.
 */
export function semanticSteps(events: ActivityEvent[]): SemanticStep[] {
  const steps: SemanticStep[] = [];
  const byID = new Map<string, SemanticStep>();
  for (const event of events) {
    if (!event.type.startsWith("plan.step.")) continue;
    const data = event.data ?? {};
    const id =
      (typeof data.step_id === "string" && data.step_id) ||
      (typeof data.task_id === "string" && data.task_id) ||
      event.event_id;
    const label =
      (typeof data.title === "string" && data.title) ||
      (typeof data.label === "string" && data.label) ||
      id;
    let step = byID.get(id);
    if (!step) {
      step = { id, label, status: "running" };
      byID.set(id, step);
      steps.push(step);
    }
    switch (event.type) {
      case "plan.step.started":
        step.status = "running";
        step.startedAt = step.startedAt ?? event.timestamp;
        break;
      case "plan.step.completed":
        step.status = "completed";
        step.finishedAt = event.timestamp;
        step.duration = stepDuration(step.startedAt, step.finishedAt) ?? step.duration;
        step.result =
          (typeof data.result === "string" && data.result) ||
          (typeof data.summary === "string" && data.summary) ||
          step.result;
        break;
      case "plan.step.failed":
        step.status = "failed";
        step.finishedAt = event.timestamp;
        step.duration = stepDuration(step.startedAt, step.finishedAt) ?? step.duration;
        step.result =
          (typeof data.error === "string" && data.error) ||
          (typeof data.reason === "string" && data.reason) ||
          step.result;
        break;
      case "plan.step.skipped":
        step.status = "skipped";
        step.finishedAt = event.timestamp;
        step.duration = stepDuration(step.startedAt, step.finishedAt) ?? step.duration;
        break;
    }
  }
  return steps;
}
