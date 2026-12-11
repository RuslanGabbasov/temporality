/**
 * Доступ к данным календаря через `getDesktopClient()` (§11.3) и сессионное
 * состояние временных блоков.
 *
 * Временной блок — выделение времени под существующее обязательство, а не задача
 * (§4.4): `task_id` опционален, задача при создании блока не создаётся.
 *
 * Блоки переживают перезапуск: снимок сервера приходит через `list_time_blocks`
 * (без дня — все), поверх него живёт сессия UI с оптимистичными черновиками.
 * Синхронизация с Core — `create_time_block` / `move_time_block`; при сбое
 * команды блок остаётся локальным черновиком (`unsyncedIds`).
 */

import { getDesktopClient } from "../../api/client";
import type {
  CalendarConflict,
  CalendarEvent,
  CreateTimeBlockCommand,
  PlanningSuggestion,
  RecurrenceRule,
  Task,
  TimeBlock,
} from "../../api/types";

import type { CreateBlockInput } from "./model";
import { makeRecurrence } from "./recurrence";
import { toIso } from "./time";

export interface CalendarSessionState {
  blocks: TimeBlock[];
  /** Блоки, не подтверждённые Core (локальные черновики). */
  unsyncedIds: string[];
  /** Предложения Supervisor, уже рассмотренные пользователем. */
  appliedSuggestionIds: string[];
  /** Блоки (базовые id), удалённые в сессии до подтверждения Core. */
  deletedIds: string[];
}

let state: CalendarSessionState = { blocks: [], unsyncedIds: [], appliedSuggestionIds: [], deletedIds: [] };
const listeners = new Set<() => void>();

function setState(patch: Partial<CalendarSessionState>): void {
  state = { ...state, ...patch };
  for (const listener of listeners) listener();
}

export function getCalendarSession(): CalendarSessionState {
  return state;
}

export function subscribeCalendarSession(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

/** Только для тестов и отладки: очистка сессии. */
export function resetCalendarSession(): void {
  setState({ blocks: [], unsyncedIds: [], appliedSuggestionIds: [], deletedIds: [] });
}

export function markSuggestionApplied(id: string): void {
  if (state.appliedSuggestionIds.includes(id)) return;
  setState({ appliedSuggestionIds: [...state.appliedSuggestionIds, id] });
}

let localIdCounter = 0;

export function makeLocalBlock(input: CreateBlockInput): TimeBlock {
  localIdCounter += 1;
  const block: TimeBlock = {
    id: `tb-local-${Date.now().toString(36)}-${localIdCounter}`,
    title: input.title,
    start: input.start.toISOString(),
    end: input.end.toISOString(),
    focus: input.focus ?? false,
  };
  if (input.taskId) block.task_id = input.taskId;
  if (input.recurrence) block.recurrence = input.recurrence;
  return block;
}

function withLocalMeta(local: TimeBlock, remote: TimeBlock): TimeBlock {
  const merged: TimeBlock = { ...remote };
  if (local.task_id && !merged.task_id) merged.task_id = local.task_id;
  if (local.focus && !merged.focus) merged.focus = true;
  if (local.recurrence && !merged.recurrence) merged.recurrence = local.recurrence;
  return merged;
}

export interface BlockMutationResult {
  block: TimeBlock;
  /** `false` — команда Core не прошла, блок остался локальным черновиком. */
  synced: boolean;
}

/** Ключ содержания блока: близнецы офлайн-реплея совпадают по нему. */
function blockKey(block: TimeBlock): string {
  return `${block.title}|${block.start}|${block.end}`;
}

/**
 * Слияние блоков сервера и сессии UI по id. Сессионная запись приоритетнее:
 * она отражает свежие оптимистичные изменения (создание, перенос), а снимок
 * сервера догоняют их через WS/перезагрузку. Локальная копия с содержанием,
 * которое уже есть на сервере под другим id (реплей offline-очереди),
 * пропускается — иначе после восстановления связи блок задваивается.
 */
export function mergeBlocks(serverBlocks: TimeBlock[], sessionBlocks: TimeBlock[]): TimeBlock[] {
  const merged = new Map<string, TimeBlock>();
  const serverKeys = new Set(serverBlocks.map(blockKey));
  for (const block of serverBlocks) merged.set(block.id, block);
  for (const block of sessionBlocks) {
    if (serverKeys.has(blockKey(block))) continue;
    merged.set(block.id, block);
  }
  return [...merged.values()];
}

/**
 * Создание временного блока: оптимистично добавляется в сессию, затем
 * синхронизируется с Core через `create_time_block`.
 */
export async function createTimeBlock(input: CreateBlockInput): Promise<BlockMutationResult> {
  const local = makeLocalBlock(input);
  setState({ blocks: [...state.blocks, local] });

  const cmd: CreateTimeBlockCommand = {
    title: local.title,
    start: local.start,
    end: local.end,
  };
  if (local.task_id) cmd.task_id = local.task_id;

  try {
    const remote = await getDesktopClient().invoke<TimeBlock>("create_time_block", { cmd });
    const merged = withLocalMeta(local, remote);
    setState({
      blocks: state.blocks.map((block) => (block.id === local.id ? merged : block)),
      unsyncedIds: state.unsyncedIds.filter((id) => id !== local.id),
    });
    return { block: merged, synced: true };
  } catch {
    setState({
      unsyncedIds: state.unsyncedIds.includes(local.id)
        ? state.unsyncedIds
        : [...state.unsyncedIds, local.id],
    });
    return { block: local, synced: false };
  }
}

/**
 * Перемещение/изменение длительности блока. Для повторяющегося блока
 * передаются новые границы базового вхождения — сдвигается вся серия.
 */
export async function moveTimeBlock(
  block: TimeBlock,
  start: Date,
  end: Date,
): Promise<BlockMutationResult> {
  const baseId = baseBlockId(block.id);
  const updated: TimeBlock = { ...block, id: baseId, start: start.toISOString(), end: end.toISOString() };
  setState({ blocks: state.blocks.map((item) => (item.id === baseId ? updated : item)) });

  try {
    // Именование аргументов: snake_case по контракту команды; blockId — для
    // camelCase-маппинга аргументов Tauri (лишние ключи игнорируются обеими сторонами).
    const remote = await getDesktopClient().invoke<TimeBlock>("move_time_block", {
      block_id: baseId,
      blockId: baseId,
      start: updated.start,
      end: updated.end,
    });
    const merged = withLocalMeta(updated, remote);
    setState({
      blocks: state.blocks.map((item) => (item.id === baseId ? merged : item)),
      unsyncedIds: state.unsyncedIds.filter((id) => id !== baseId),
    });
    return { block: merged, synced: true };
  } catch {
    setState({
      unsyncedIds: state.unsyncedIds.includes(baseId)
        ? state.unsyncedIds
        : [...state.unsyncedIds, baseId],
    });
    return { block: updated, synced: false };
  }
}

/** Id базового блока: вхождения серии имеют id «base~n». */
export function baseBlockId(id: string): string {
  return id.split("~")[0] ?? id;
}

/**
 * Удаление блока (серия целиком — по базовому id). Оптимистично убирается из
 * сессии и помечается в `deletedIds` — чтобы скрыть и серверную копию до
 * подтверждения Core; при сбое команды удаление откатывается.
 */
export async function deleteTimeBlock(block: TimeBlock): Promise<boolean> {
  const baseId = baseBlockId(block.id);
  const removed = state.blocks.find((item) => item.id === baseId) ?? null;
  setState({
    blocks: state.blocks.filter((item) => item.id !== baseId),
    unsyncedIds: state.unsyncedIds.filter((id) => id !== baseId),
    deletedIds: state.deletedIds.includes(baseId) ? state.deletedIds : [...state.deletedIds, baseId],
  });
  try {
    await getDesktopClient().invoke<void>("delete_time_block", {
      block_id: baseId,
      blockId: baseId,
    });
    return true;
  } catch {
    // Сбой Core: возвращаем блок и снимаем пометку удаления.
    setState({
      blocks: removed && !state.blocks.some((item) => item.id === baseId) ? [...state.blocks, removed] : state.blocks,
      deletedIds: state.deletedIds.filter((id) => id !== baseId),
    });
    return false;
  }
}

// --- Загрузка данных --------------------------------------------------------

export interface CalendarSnapshot {
  events: CalendarEvent[];
  tasks: Task[];
  apiConflicts: CalendarConflict[];
  apiSuggestions: PlanningSuggestion[];
  /** Блоки из Core (снимок сервера + Rust-сессия) — переживают перезапуск. */
  serverBlocks: TimeBlock[];
}

function dayIso(day: Date): string {
  return toIso(day);
}

/** Данные видимого диапазона: события, задачи, конфликты, предложения и блоки. */
export async function loadCalendarData(range: { from: Date; to: Date }, day: Date): Promise<CalendarSnapshot> {
  const client = getDesktopClient();
  const [events, tasks, apiConflicts, apiSuggestions, serverBlocks] = await Promise.all([
    client.invoke<CalendarEvent[]>("list_calendar_events", {
      from: toIso(range.from),
      to: toIso(range.to),
    }),
    client.invoke<Task[]>("list_tasks"),
    client.invoke<CalendarConflict[]>("list_calendar_conflicts", { day: dayIso(day) }),
    client.invoke<PlanningSuggestion[]>("list_planning_suggestions", { day: dayIso(day) }),
    client.invoke<TimeBlock[]>("list_time_blocks"),
  ]);
  return { events, tasks, apiConflicts, apiSuggestions, serverBlocks };
}

/** Вспомогательное: создание блока под задачу (drag&drop задачи на шкалу). */
export function blockInputForTask(task: Task, start: Date, end: Date): CreateBlockInput {
  return { title: task.title, start, end, taskId: task.id };
}

/** Правило серии для блока (создание повторяющегося блока). */
export function recurrenceFor(
  frequency: "none" | "daily" | "weekly",
  base: Date,
): RecurrenceRule | undefined {
  return frequency === "none" ? undefined : makeRecurrence(frequency, base);
}
