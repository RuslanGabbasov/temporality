/**
 * Логика разбора Inbox (§3.4): фильтры/сортировки, группировка подсказок
 * Supervisor, вывод оснований для создания задачи, редьюсеры экрана.
 *
 * Подсказки Supervisor — всегда предложения: никаких авто-действий.
 * Ручной разбор работает без LLM: все поля правятся вручную.
 */

import type {
  CreateTaskCommand,
  InboxItem,
  InboxItemState,
  InboxSource,
  Priority,
  Task,
  TriageHint,
} from "../../api/types";
import type { MessageKey } from "../../i18n";
import { t } from "../../i18n";

// --- Фильтры и сортировка ---------------------------------------------------

export type SourceFilter = "all" | InboxSource["kind"];
export type InboxSort = "newest" | "oldest" | "state";

export interface InboxFilters {
  source: SourceFilter;
  /** Поиск по заголовку и телу. */
  query: string;
  sort: InboxSort;
  /** Показывать уже обработанные и отклонённые. */
  showProcessed: boolean;
}

export const defaultInboxFilters: InboxFilters = {
  source: "all",
  query: "",
  sort: "newest",
  showProcessed: false,
};

const SOURCE_LABEL_KEYS: Record<string, MessageKey> = {
  manual: "inbox.source.manual",
  agent_dialog: "inbox.source.agent_dialog",
  email: "inbox.source.email",
  calendar_event: "inbox.source.calendar_event",
  external_task_system: "inbox.source.external_task_system",
  workspace: "inbox.source.workspace",
  meeting: "inbox.source.meeting",
  note: "inbox.source.note",
};

export const SOURCE_FILTERS: Array<{ value: SourceFilter; labelKey: MessageKey }> = [
  { value: "all", labelKey: "inbox.filter.all" },
  { value: "manual", labelKey: "inbox.filter.manual" },
  { value: "email", labelKey: "inbox.filter.email" },
  { value: "calendar_event", labelKey: "inbox.filter.calendar_event" },
  { value: "meeting", labelKey: "inbox.filter.meeting" },
  { value: "note", labelKey: "inbox.filter.note" },
  { value: "agent_dialog", labelKey: "inbox.filter.agent_dialog" },
  { value: "workspace", labelKey: "inbox.filter.workspace" },
  { value: "external_task_system", labelKey: "inbox.filter.external_task_system" },
];

export function sourceLabel(source: InboxSource): string {
  return t(SOURCE_LABEL_KEYS[source.kind] ?? "inbox.source.unknown");
}

const STATE_RANK: Record<InboxItemState, number> = {
  new: 0,
  triaging: 1,
  processed: 2,
  dismissed: 3,
};

export function sourceFilterMatches(item: InboxItem, filter: SourceFilter): boolean {
  return filter === "all" || item.source.kind === filter;
}

export function queryMatches(item: InboxItem, query: string): boolean {
  const q = query.trim().toLowerCase();
  if (q.length === 0) return true;
  return (
    item.title.toLowerCase().includes(q) || (item.body ?? "").toLowerCase().includes(q)
  );
}

export function sortInboxItems(items: InboxItem[], sort: InboxSort): InboxItem[] {
  const next = [...items];
  switch (sort) {
    case "newest":
      return next.sort((a, b) => b.received_at.localeCompare(a.received_at));
    case "oldest":
      return next.sort((a, b) => a.received_at.localeCompare(b.received_at));
    case "state":
      return next.sort(
        (a, b) =>
          STATE_RANK[a.state] - STATE_RANK[b.state] || b.received_at.localeCompare(a.received_at),
      );
    default:
      return next;
  }
}

export function filterInboxItems(items: InboxItem[], filters: InboxFilters): InboxItem[] {
  const filtered = items.filter((item) => {
    if (!filters.showProcessed && (item.state === "processed" || item.state === "dismissed")) {
      return false;
    }
    return sourceFilterMatches(item, filters.source) && queryMatches(item, filters.query);
  });
  return sortInboxItems(filtered, filters.sort);
}

// --- Подсказки Supervisor ---------------------------------------------------

export interface HintGroup {
  kind: string;
  label: string;
  hints: TriageHint[];
}

const HINT_LABELS: Record<string, MessageKey> = {
  type: "inbox.hint.type",
  obligation: "inbox.hint.obligation",
  deadline: "inbox.hint.deadline",
  person: "inbox.hint.person",
  project: "inbox.hint.project",
  duplicate: "inbox.hint.duplicate",
  delegation: "inbox.hint.delegation",
};

const HINT_ORDER = ["type", "obligation", "deadline", "person", "project", "duplicate", "delegation"];

export function hintLabel(kind: string): string {
  return HINT_LABELS[kind] !== undefined ? t(HINT_LABELS[kind]) : kind.charAt(0).toUpperCase() + kind.slice(1);
}

/** Группировка подсказок по типу с устойчивым порядком. */
export function groupHints(hints: TriageHint[]): HintGroup[] {
  const byKind = new Map<string, TriageHint[]>();
  for (const hint of hints) {
    const list = byKind.get(hint.kind) ?? [];
    list.push(hint);
    byKind.set(hint.kind, list);
  }
  const kinds = [...byKind.keys()].sort((a, b) => {
    const ia = HINT_ORDER.indexOf(a);
    const ib = HINT_ORDER.indexOf(b);
    return (ia === -1 ? HINT_ORDER.length : ia) - (ib === -1 ? HINT_ORDER.length : ib) || a.localeCompare(b);
  });
  return kinds.map((kind) => ({ kind, label: hintLabel(kind), hints: byKind.get(kind) ?? [] }));
}

// --- Основания для создания задачи ------------------------------------------

export interface TaskGrounds {
  title: string;
  /** Откуда взят заголовок: подсказка или сам элемент. */
  titleSource: "hint" | "item";
  dueAt?: string;
  dueSource?: "hint";
  projectId?: string;
  /** Подсказки, легшие в основания (для показа в подтверждении). */
  usedHints: TriageHint[];
}

/**
 * Вывод оснований из подсказок. Задача создаётся только после явного
 * подтверждения пользователем (§3.4) — функция лишь готовит основания.
 */
export function deriveTaskGrounds(item: InboxItem): TaskGrounds {
  const usedHints: TriageHint[] = [];
  const obligation = (item.triage_hints ?? []).find((h) => h.kind === "obligation" && h.value.trim().length > 0);
  const deadline = (item.triage_hints ?? []).find((h) => h.kind === "deadline" && h.due_at);
  const project = (item.triage_hints ?? []).find((h) => h.kind === "project" && h.project_id);

  let title = item.title;
  let titleSource: TaskGrounds["titleSource"] = "item";
  if (obligation) {
    title = obligation.value.trim();
    titleSource = "hint";
    usedHints.push(obligation);
  }

  const grounds: TaskGrounds = {
    title,
    titleSource,
    usedHints,
    dueAt: deadline?.due_at,
    projectId: project?.project_id,
  };
  if (deadline) {
    grounds.dueSource = "hint";
    usedHints.push(deadline);
  }
  if (project) usedHints.push(project);
  return grounds;
}

/** Достаточные основания: хотя бы непустой заголовок. */
export function hasSufficientGrounds(grounds: TaskGrounds): boolean {
  return grounds.title.trim().length > 0;
}

// --- Ручная форма разбора ---------------------------------------------------

export interface TriageForm {
  title: string;
  dueAt: string;
  priority: Priority;
  projectId: string;
  /** Агент для делегирования ("" — не делегировать). */
  agentId: string;
}

export type TriageFormAction =
  | { type: "set_title"; title: string }
  | { type: "set_due"; dueAt: string }
  | { type: "set_priority"; priority: Priority }
  | { type: "set_project"; projectId: string }
  | { type: "set_agent"; agentId: string }
  | { type: "reset"; form: TriageForm };

export const emptyTriageForm: TriageForm = {
  title: "",
  dueAt: "",
  priority: "normal",
  projectId: "",
  agentId: "",
};

export function formFromGrounds(grounds: TaskGrounds): TriageForm {
  return {
    title: grounds.title,
    dueAt: grounds.dueAt ? toLocalInputValue(grounds.dueAt) : "",
    priority: "normal",
    projectId: grounds.projectId ?? "",
    agentId: "",
  };
}

/** ISO → значение `<input type="datetime-local">` (локальное время). */
export function toLocalInputValue(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

export function fromLocalInputValue(value: string): string | undefined {
  if (!value) return undefined;
  const d = new Date(value);
  return Number.isNaN(d.getTime()) ? undefined : d.toISOString();
}

export function triageFormReducer(state: TriageForm, action: TriageFormAction): TriageForm {
  switch (action.type) {
    case "set_title":
      return { ...state, title: action.title };
    case "set_due":
      return { ...state, dueAt: action.dueAt };
    case "set_priority":
      return { ...state, priority: action.priority };
    case "set_project":
      return { ...state, projectId: action.projectId };
    case "set_agent":
      return { ...state, agentId: action.agentId };
    case "reset":
      return action.form;
    default:
      return state;
  }
}

export type ClientInvoke = (cmd: string, args?: Record<string, unknown>) => Promise<unknown>;

export interface TriageCreateOutcome {
  task: Task;
  /** Шаги после создания задачи, которые не подтвердились. */
  warnings: string[];
}

/**
 * Создание задачи из разбора (§3.4): приоритет и связи передаются в одной
 * команде `create_task`. Сбой создания пробрасывается вызывающему; сбои
 * последующих шагов не отменяют созданную задачу и возвращаются как предупреждения.
 */
export async function createTaskFromTriage(
  invoke: ClientInvoke,
  item: InboxItem,
  form: TriageForm,
): Promise<TriageCreateOutcome> {
  const cmd: CreateTaskCommand = {
    text: form.title,
    ...(form.projectId !== "" ? { project_id: form.projectId } : {}),
    ...(fromLocalInputValue(form.dueAt) !== undefined ? { due_at: fromLocalInputValue(form.dueAt) } : {}),
    ...(form.priority !== "normal" ? { priority: form.priority } : {}),
    source_inbox_item_id: item.id,
  };
  const task = (await invoke("create_task", { cmd })) as Task;
  const warnings: string[] = [];
  if (form.agentId !== "") {
    try {
      await invoke("delegate_task", { cmd: { task_id: task.id, agent_id: form.agentId } });
    } catch {
      warnings.push("delegation");
    }
  }
  try {
    await invoke("triage_inbox_item", { item_id: item.id, action: "process", task_id: task.id });
  } catch {
    warnings.push("triage sync");
  }
  return { task, warnings };
}

// --- Переходы состояния элемента -------------------------------------------

export type TriageItemAction = "process" | "dismiss" | "reopen";

export function applyTriageAction(state: InboxItemState, action: TriageItemAction): InboxItemState {
  switch (action) {
    case "process":
      return "processed";
    case "dismiss":
      return "dismissed";
    case "reopen":
      return "new";
    default:
      return state;
  }
}

// --- Редьюсер экрана --------------------------------------------------------

export interface InboxState {
  items: InboxItem[];
  selectedId: string | null;
  /** Элементы, чьё состояние меняется (оптимистично). */
  pendingIds: string[];
}

export type InboxAction =
  | { type: "load"; items: InboxItem[] }
  | { type: "select"; id: string | null }
  | { type: "add_optimistic"; item: InboxItem }
  | { type: "set_state"; id: string; state: InboxItemState; taskId?: string }
  | { type: "confirm"; id: string }
  | { type: "fail"; id: string; previousState: InboxItemState };

export const initialInboxState: InboxState = { items: [], selectedId: null, pendingIds: [] };

export function inboxReducer(state: InboxState, action: InboxAction): InboxState {
  switch (action.type) {
    case "load": {
      const pending = state.items.filter((i) => state.pendingIds.includes(i.id));
      const merged = [...pending];
      for (const item of action.items) {
        if (!merged.some((i) => i.id === item.id)) merged.push(item);
      }
      return { ...state, items: merged };
    }
    case "select":
      return { ...state, selectedId: action.id };
    case "add_optimistic":
      return {
        ...state,
        items: [action.item, ...state.items.filter((i) => i.id !== action.item.id)],
        selectedId: state.selectedId ?? action.item.id,
      };
    case "set_state":
      return {
        ...state,
        items: state.items.map((i) =>
          i.id === action.id
            ? { ...i, state: action.state, extracted_task_id: action.taskId ?? i.extracted_task_id }
            : i,
        ),
        pendingIds: state.pendingIds.includes(action.id)
          ? state.pendingIds
          : [...state.pendingIds, action.id],
      };
    case "confirm":
      return {
        ...state,
        pendingIds: state.pendingIds.filter((id) => id !== action.id),
      };
    case "fail":
      return {
        ...state,
        items: state.items.map((i) => (i.id === action.id ? { ...i, state: action.previousState } : i)),
        pendingIds: state.pendingIds.filter((id) => id !== action.id),
      };
    default:
      return state;
  }
}
