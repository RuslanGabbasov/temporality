/**
 * Состояние рабочего места разработчика (§4.2, §4.4 ТЗ next-ux-refactoring2).
 *
 * Здесь три разные области ответственности, которые ТЗ прямо запрещает
 * смешивать (§3.4):
 *
 * 1. Серверное состояние сессии (`WorkSession`) — общее для команды, живёт на
 *    сервере и приходит через `session/api`.
 * 2. Локальное рабочее окружение (рабочие копии, каталоги, ветки) — свойство
 *    этой машины, хранится здесь и привязано к конкретной сессии.
 * 3. Персональное состояние интерфейса (открытая вкладка, выбранный диалог,
 *    выбранная копия) — принадлежит человеку, а не сессии: его изменение одним
 *    участником не сбрасывает рабочее место другому.
 *
 * Агентские циклы сюда не попадают вовсе: они независимы от интерфейса и живут
 * на сервере (§4.3).
 */

import type { AgentTask, DialogMessage, WorkSession } from "../../api/types";
import { linksOfKind } from "../session/sessionsModel";

/** Вкладки рабочего пространства (§8 ТЗ: диалог, изменения, терминалы). */
export type WorkspaceTab = "overview" | "dialog" | "changes" | "terminals";

/** Персональное рабочее место человека в конкретной сессии. */
export interface WorkspaceState {
  /** Открытая вкладка. */
  tab?: WorkspaceTab;
  /** Выбранный диалог сессии. */
  dialogId?: string;
  /** Рабочая копия, выбранная в «Изменениях» (путь на этой машине). */
  checkoutPath?: string;
  /** Файл, выбранный в просмотре изменений. */
  file?: string;
}

/** Локальное окружение сессии на этой машине. */
export interface SessionEnvironment {
  /** Рабочие каталоги, привязанные к сессии (пути на этой машине). */
  folders: string[];
  /** Рабочая копия, выбранная по умолчанию. */
  checkoutPath?: string;
  /** Когда человек последний раз был в этой сессии (ISO). */
  lastSeenAt?: string;
}

const WORKSPACE_KEY = "temporality.desktop.workspace.state";
const ENVIRONMENT_KEY = "temporality.desktop.workspace.environment";

function readJson<T>(key: string): Record<string, T> {
  try {
    const raw = globalThis.localStorage?.getItem(key);
    if (raw === null || raw === undefined) return {};
    const parsed: unknown = JSON.parse(raw);
    if (typeof parsed !== "object" || parsed === null) return {};
    return parsed as Record<string, T>;
  } catch {
    // Испорченное хранилище не должно мешать работе: начинаем с пустого.
    return {};
  }
}

function writeJson<T>(key: string, value: Record<string, T>): void {
  try {
    globalThis.localStorage?.setItem(key, JSON.stringify(value));
  } catch {
    // Недоступное хранилище — не повод падать: состояние проживёт сеанс.
  }
}

// --- Персональное состояние интерфейса ------------------------------------

export function loadWorkspaceStates(): Record<string, WorkspaceState> {
  return readJson<WorkspaceState>(WORKSPACE_KEY);
}

export function loadWorkspaceState(sessionId: string): WorkspaceState {
  return loadWorkspaceStates()[sessionId] ?? {};
}

/** Сохраняет состояние рабочего места, не трогая остальные сессии. */
export function saveWorkspaceState(sessionId: string, patch: WorkspaceState): WorkspaceState {
  const all = loadWorkspaceStates();
  const next = { ...all[sessionId], ...patch };
  all[sessionId] = next;
  writeJson(WORKSPACE_KEY, all);
  return next;
}

// --- Локальное рабочее окружение ------------------------------------------

export function loadEnvironments(): Record<string, SessionEnvironment> {
  const stored = readJson<SessionEnvironment>(ENVIRONMENT_KEY);
  const result: Record<string, SessionEnvironment> = {};
  for (const [sessionId, value] of Object.entries(stored)) {
    result[sessionId] = { folders: value.folders ?? [], checkoutPath: value.checkoutPath, lastSeenAt: value.lastSeenAt };
  }
  return result;
}

export function loadEnvironment(sessionId: string): SessionEnvironment {
  return loadEnvironments()[sessionId] ?? { folders: [] };
}

export function saveEnvironment(sessionId: string, patch: Partial<SessionEnvironment>): SessionEnvironment {
  const all = loadEnvironments();
  const next: SessionEnvironment = { ...all[sessionId], ...patch };
  next.folders = next.folders ?? [];
  all[sessionId] = next;
  writeJson(ENVIRONMENT_KEY, all);
  return next;
}

/**
 * Рабочий каталог, в котором пойдёт локальная работа этой сессии (§7.1 ТЗ:
 * «Нельзя определять рабочую директорию по текущей открытой сессии в
 * интерфейсе. Нельзя допускать, чтобы агент из фоновой сессии случайно
 * выполнял команды в рабочем каталоге активной сессии»).
 *
 * Каталог принадлежит СЕССИИ, а не текущему состоянию интерфейса, поэтому
 * функция принимает id сессии явно и не смотрит на то, что открыто на экране.
 */
export function sessionWorkingFolder(sessionId: string): string | undefined {
  const environment = loadEnvironment(sessionId);
  return environment.checkoutPath ?? environment.folders[0];
}

/** Привязывает рабочую копию к сессии на этой машине. */
export function attachCheckout(sessionId: string, path: string): SessionEnvironment {
  const environment = loadEnvironment(sessionId);
  const folders = environment.folders.includes(path) ? environment.folders : [...environment.folders, path];
  return saveEnvironment(sessionId, { folders, checkoutPath: path });
}

/** Отвязывает рабочую копию от сессии (файлы на диске остаются). */
export function detachCheckout(sessionId: string, path: string): SessionEnvironment {
  const environment = loadEnvironment(sessionId);
  const folders = environment.folders.filter((folder) => folder !== path);
  const checkoutPath = environment.checkoutPath === path ? folders[0] : environment.checkoutPath;
  return saveEnvironment(sessionId, { folders, checkoutPath });
}

/** Отметка о посещении: от неё считается «что произошло без меня» (§6 ТЗ). */
export function markVisited(sessionId: string, at: string = new Date().toISOString()): void {
  saveEnvironment(sessionId, { lastSeenAt: at });
}

// --- Производные данные сессии --------------------------------------------

/**
 * Репозитории, чьи рабочие копии принадлежат сессии (§4.1, §4.2).
 *
 * Связи бывают двух видов: `repository` — репозиторий сессии, и `checkout` —
 * рабочая копия, выбранная для работы; в обоих случаях `ref_id` указывает на
 * репозиторий, а путь копии живёт локально на машине.
 */
export function sessionRepositoryIds(session: WorkSession): string[] {
  return [
    ...linksOfKind(session, "repository").map((link) => link.ref_id),
    ...linksOfKind(session, "checkout").map((link) => link.ref_id),
  ];
}

/** Диалоги сессии на сервере (§4.1). */
export function sessionDialogIds(session: WorkSession): string[] {
  return linksOfKind(session, "dialog").map((link) => link.ref_id);
}

/** Запуски агентов, связанные с сессией (§4.3). */
export function sessionRunIds(session: WorkSession): string[] {
  return linksOfKind(session, "run").map((link) => link.ref_id);
}

/**
 * Самая свежая сессия — общий фолбэк «куда открыть», когда сущность не
 * привязана ни к одной из известных сессий (тот же порядок, что при
 * восстановлении активной сессии в главном окне).
 */
export function pickRecentSession(sessions: WorkSession[]): WorkSession | undefined {
  const byActivity = [...sessions].sort(
    (a, b) =>
      Date.parse(b.last_activity_at ?? b.updated_at ?? b.created_at) -
      Date.parse(a.last_activity_at ?? a.updated_at ?? a.created_at),
  );
  return byActivity[0];
}

/** Work items сессии (§4.1). */
export function sessionTaskIds(session: WorkSession): string[] {
  return linksOfKind(session, "task").map((link) => link.ref_id);
}

/** Имя диалога по первому сообщению: без служебных упоминаний и без лишней длины. */
export function dialogTitle(text: string, fallback: string): string {
  const cleaned = text
    .replace(/@folder:[^\s]+/gi, "")
    .replace(/\s+/g, " ")
    .trim();
  if (!meaningfulTitle(cleaned)) return fallback;
  const line = cleaned.split("\n")[0] ?? cleaned;
  return line.length > 60 ? `${line.slice(0, 60).trimEnd()}…` : line;
}

/**
 * Осмысленно ли имя: «@», «.» или «-» — это не название разговора, а след
 * неудачной отправки. Таким именем диалог называть нельзя.
 */
function meaningfulTitle(text: string): boolean {
  return /[\p{L}\p{N}]/u.test(text);
}

/**
 * Диалог сессии, известный по собственной переписке (§4.1 ТЗ worksessions).
 *
 * Список диалогов сессии — это её собственные связи, а не пересечение с общим
 * списком агентских задач. Общий список описывает не все диалоги: диалог,
 * породивший запуск, ядро из него убирало, и сессия оставалась вовсе без
 * диалогов — «диалог всегда пуст». Поэтому диалог, которого в общем списке
 * нет, восстанавливается по его же переписке.
 *
 * Связь без единого сообщения диалога не даёт: это след неотправленного
 * сообщения, а не разговор, и показывать его пустым диалогом нечестно.
 */
export function dialogTaskFromHistory(
  dialogId: string,
  history: DialogMessage[],
  fallbackTitle: string,
): AgentTask | undefined {
  if (history.length === 0) return undefined;
  const first = history.find((message) => message.role === "user") ?? history[0];
  const last = history[history.length - 1];
  // Имя даёт первое осмысленное сообщение человека: «@» вместо названия —
  // это не имя разговора, а след неудачной отправки.
  const title =
    history
      .filter((message) => message.role === "user")
      .map((message) => dialogTitle(message.content, ""))
      .find((candidate) => candidate !== "") ?? fallbackTitle;
  return {
    id: dialogId,
    agent_id: "",
    title,
    status: "idle",
    artifact_ids: [],
    created_at: first.created_at,
    updated_at: last.created_at,
  } as AgentTask;
}

/**
 * Заметка `@folder:<путь>` для запроса агенту (§7.1): существующий механизм
 * ядра превращает её в рабочую директорию локального инструмента. Так рабочая
 * папка привязывается к запросу исполнения явно, а не выводится из того, какая
 * сессия открыта на экране.
 */
export function folderMention(path: string): string {
  return `@folder:${path} `;
}

/**
 * Забыть всё, что эта машина помнила об удалённой сессии.
 *
 * Удаление — общее действие на сервере, а локальное состояние принадлежит
 * человеку: привязанные каталоги, выбранная вкладка и диалог. Оставить их
 * значило бы, что новая сессия с тем же id унаследует чужое рабочее место.
 */
export function forgetSessionLocally(sessionId: string): void {
  try {
    const environments = loadEnvironments();
    delete environments[sessionId];
    writeJson(ENVIRONMENT_KEY, environments);

    const states = loadWorkspaceStates();
    delete states[sessionId];
    writeJson(WORKSPACE_KEY, states);
  } catch {
    // Недоступное хранилище не мешает удалению: сессии уже нет на сервере.
  }
}
