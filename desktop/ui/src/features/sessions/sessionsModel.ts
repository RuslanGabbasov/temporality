/**
 * Модель рабочих сессий (docs/worksession-improvments.md §2, §3.1, §12 этап 1).
 *
 * Сессия — долговременный рабочий контекст и общее пространство команды.
 * Персональное рабочее место (выбранный диалог, позиция просмотра, локальные
 * пути) остаётся на машине человека (§2.2) — здесь же чистая логика карточки,
 * списка и персонального состояния. Без React и без транспорта.
 */

import type { SessionLink, WorkSession } from "../../api/types";

/** Порядок разделения списка (§3.1): закреплённые, затем недавние. */
export interface SessionListSplit {
  pinned: WorkSession[];
  recent: WorkSession[];
}

/**
 * Закреплённые сессии — персональный выбор (§2.2): один и тот же участник
 * команды закрепляет своё, и это не должно менять рабочее место другого.
 * Поэтому список закреплённых живёт локально, а не в состоянии сессии.
 */
export function splitSessions(
  sessions: WorkSession[],
  pinnedIds: string[],
  archived: boolean,
): SessionListSplit {
  const visible = sessions.filter((session) => (session.archived_at !== undefined) === archived);
  const pinned = visible.filter((session) => pinnedIds.includes(session.id));
  const recent = visible.filter((session) => !pinnedIds.includes(session.id));
  const byActivity = (a: WorkSession, b: WorkSession): number =>
    activityTime(b) - activityTime(a);
  return {
    pinned: [...pinned].sort(byActivity),
    recent: [...recent].sort(byActivity),
  };
}

/** Время последней активности: по нему список и упорядочен. */
export function activityTime(session: WorkSession): number {
  const raw = session.last_activity_at ?? session.updated_at ?? session.created_at;
  const parsed = Date.parse(raw ?? "");
  return Number.isNaN(parsed) ? 0 : parsed;
}

/**
 * Что показать на карточке (§3.1): название, предмет работы, проект или сага,
 * резюме последнего существенного изменения, нуждается ли участие человека и
 * когда была активность. Никаких счётчиков репозиториев, диалогов и запусков —
 * карточка не панель мониторинга.
 */
export interface SessionCardView {
  title: string;
  description?: string;
  /** Проект или сага, если связаны. */
  context?: string;
  /** Краткое резюме последнего существенного изменения. */
  lastChange?: string;
  /** Требуется ли участие пользователя (пока — по наличию диалогов в работе). */
  needsHuman: boolean;
  /** ISO-время последней активности. */
  lastActivity?: string;
}

export function sessionCardView(
  session: WorkSession,
  context: { projectName?: string; sagaTitle?: string; needsHuman?: boolean } = {},
): SessionCardView {
  const parts = [context.projectName, context.sagaTitle].filter(
    (part): part is string => part !== undefined && part !== "",
  );
  return {
    title: session.title.trim() === "" ? session.id : session.title,
    description: nonEmpty(session.description),
    context: parts.length > 0 ? parts.join(" · ") : undefined,
    lastChange: nonEmpty(session.last_change_summary),
    needsHuman: context.needsHuman ?? false,
    lastActivity: session.last_activity_at ?? session.updated_at ?? session.created_at,
  };
}

function nonEmpty(value: string | undefined): string | undefined {
  const trimmed = (value ?? "").trim();
  return trimmed === "" ? undefined : trimmed;
}

/** Ссылки одного вида: что лежит в сессии (§2.1). */
export function linksOfKind(session: WorkSession, kind: SessionLink["kind"]): SessionLink[] {
  return (session.links ?? []).filter((link) => link.kind === kind);
}

/**
 * Работа, к которой можно вернуться, не открывая технических подробностей:
 * диалоги сессии. Порядок — как добавляли: первый диалог сессии обычно и
 * основной.
 */
export function dialogIdsOf(session: WorkSession): string[] {
  return linksOfKind(session, "dialog").map((link) => link.ref_id);
}

/** Work items сессии — задачи, тикеты, поручения. */
export function taskIdsOf(session: WorkSession): string[] {
  return linksOfKind(session, "task").map((link) => link.ref_id);
}

/**
 * Что требует участия человека (§3.1, §3.2 этап 2 — центр активности).
 *
 * Признак приходит из очереди центра активности, и сессия помечается, если
 * ожидающий запрос относится к ней: напрямую через `session_id` запроса
 * (§5.2) либо через её диалог или запуск. Раньше учитывались только диалоги и
 * запуски, а в приложении `pendingRefs` вообще не передавался — индикатор
 * «Требуется участие» не мог появиться никогда.
 */
export function sessionNeedsHuman(
  session: WorkSession,
  pendingRefs: { dialogIds?: string[]; runIds?: string[]; sessionIds?: string[] } = {},
): boolean {
  if ((pendingRefs.sessionIds ?? []).includes(session.id)) return true;
  const dialogs = new Set(dialogIdsOf(session));
  const runs = new Set(linksOfKind(session, "run").map((link) => link.ref_id));
  if ((pendingRefs.dialogIds ?? []).some((id) => dialogs.has(id))) return true;
  return (pendingRefs.runIds ?? []).some((id) => runs.has(id));
}

/**
 * Ссылки ожидающих участие человека запросов (§3.1): из очереди центра
 * активности — по ней помечаются карточки сессий. Один источник на всё
 * приложение, а не отдельный опрос в каждом экране.
 */
export function pendingRefsFromItems(
  items: readonly {
    resolved: boolean;
    request?: { session_id?: string; run_id?: string; task_id?: string };
  }[],
): { sessionIds: string[]; dialogIds: string[]; runIds: string[] } {
  const sessionIds = new Set<string>();
  const dialogIds = new Set<string>();
  const runIds = new Set<string>();
  for (const item of items) {
    if (item.resolved) continue;
    const request = item.request;
    if (request === undefined) continue;
    if (request.session_id !== undefined && request.session_id !== "") sessionIds.add(request.session_id);
    if (request.task_id !== undefined && request.task_id !== "") dialogIds.add(request.task_id);
    if (request.run_id !== undefined && request.run_id !== "") runIds.add(request.run_id);
  }
  return { sessionIds: [...sessionIds], dialogIds: [...dialogIds], runIds: [...runIds] };
}

/** Поиск и быстрый переход (§3.1): по названию и предмету работы. */
export function searchSessions(sessions: WorkSession[], query: string): WorkSession[] {
  const needle = query.trim().toLowerCase();
  if (needle === "") return sessions;
  return sessions.filter((session) =>
    [session.title, session.description].some((field) => (field ?? "").toLowerCase().includes(needle)),
  );
}

/** Проверка формы создания: название обязательно, остальное — по желанию. */
export function validateSessionDraft(draft: { title: string }): { ok: boolean; messageKey?: string } {
  if (draft.title.trim() === "") return { ok: false, messageKey: "sessions.create.titleRequired" };
  return { ok: true };
}

/**
 * Подбор названия сессии по тому, чем человек занят.
 *
 * Требование продукта: «ему должно быть без разницы что там с чем связано,
 * он просто начинает работу и это сразу создает сессию предлагая подбирая к
 * ней какое-то подходящее название». Поэтому название не спрашивают, а
 * выводят из контекста работы. Порядок — от самого характерного к общему:
 * явное название → начало работы (первая мысль/запрос) → рабочая папка →
 * проект → агентная роль → дата. Возвращается всегда непустая строка, чтобы
 * сессия никогда не создавалась безымянной.
 */
export function suggestSessionTitle(context: {
  /** Явно введённое человеком название — используется как есть. */
  explicit?: string;
  /** Первое сообщение/запрос, с которого началась работа. */
  firstText?: string;
  /** Рабочая папка (в том числе с инициализированным git). */
  folder?: string;
  /** Имя проекта. */
  projectName?: string;
  /** Имя агента, с которым идёт работа. */
  agentName?: string;
  /** Дата — последний фолбэк. */
  now?: Date;
}): string {
  const explicit = trimmed(context.explicit);
  if (explicit !== undefined) return explicit;

  const fromText = titleFromText(context.firstText);
  if (fromText !== undefined) return fromText;

  const folder = folderLeaf(context.folder);
  if (folder !== undefined) return folder;

  const project = trimmed(context.projectName);
  if (project !== undefined) return project;

  const agent = trimmed(context.agentName);
  if (agent !== undefined) return agent;

  const now = context.now ?? new Date();
  const day = String(now.getDate()).padStart(2, "0");
  const month = String(now.getMonth() + 1).padStart(2, "0");
  return `Сессия ${day}.${month}`;
}

/** Обрезка до границы слова, чтобы название не обрывалось посреди слова. */
function titleFromText(raw: string | undefined): string | undefined {
  const text = trimmed(raw);
  if (text === undefined) return undefined;
  // Берём первую осмысленную строку и схлопываем пробелы — название должно
  // читаться как заголовок, а не как абзац из переписки.
  const line = text.split("\n").map((part) => part.trim()).find((part) => part !== "");
  if (line === undefined) return undefined;
  const collapsed = line.replace(/\s+/g, " ");
  const limit = 60;
  if (collapsed.length <= limit) return collapsed;
  const cut = collapsed.slice(0, limit);
  const lastSpace = cut.lastIndexOf(" ");
  return (lastSpace > 20 ? cut.slice(0, lastSpace) : cut).trimEnd() + "…";
}

/** Последний осмысленный сегмент пути: «~/Projects/hh» → «hh». */
function folderLeaf(raw: string | undefined): string | undefined {
  const path = trimmed(raw);
  if (path === undefined) return undefined;
  // Сегменты-мусор отбрасываются целиком, а не обрезаются: путь, оканчивающийся
  // на .git, — это путь репозитория, и имя сессии даёт папка НАД ним, а не пустая
  // строка после снятия расширения.
  const parts = path
    .split(/[\\/]+/)
    .map((part) => part.trim())
    .filter((part) => part !== "" && part !== "." && part !== "~")
    .filter((part) => !/^\.(git|bzr|hg)$/i.test(part));
  const leaf = parts[parts.length - 1];
  if (leaf === undefined) return undefined;
  const cleaned = leaf.replace(/\.(git|bzr|hg)$/i, "").trim();
  return cleaned === "" ? undefined : cleaned;
}

function trimmed(value: string | undefined): string | undefined {
  const result = (value ?? "").trim();
  return result === "" ? undefined : result;
}

// --- Персональное состояние рабочего места (§2.2, §9.4) ---------------------

/** Что запоминаем за человеком для конкретной сессии. */
export interface SessionPersonalState {
  /** Выбранный диалог сессии. */
  dialogId?: string;
  /** Открытая вкладка/представление внутри сессии. */
  view?: string;
  /** Состояние раскрытых деталей: не сбрасывать при возврате. */
  detailsOpen?: boolean;
  /** Когда человек последний раз смотрел эту сессию (ISO) — от этой точки
   *  считается сводка «пока вас не было» (§4.1). Личное, поэтому хранится
   *  на машине: у коллеги своя точка отсчёта. */
  lastSeenAt?: string;
}

const PERSONAL_STATE_KEY = "temporality.desktop.sessions.personal";

/** Читает персональное состояние всех сессий. */
export function loadPersonalStates(): Record<string, SessionPersonalState> {
  try {
    const raw = globalThis.localStorage?.getItem(PERSONAL_STATE_KEY);
    if (raw === null || raw === undefined) return {};
    const parsed: unknown = JSON.parse(raw);
    if (typeof parsed !== "object" || parsed === null) return {};
    return parsed as Record<string, SessionPersonalState>;
  } catch {
    // Испорченное хранилище не должно мешать работе: начинаем с пустого.
    return {};
  }
}

export function loadPersonalState(sessionId: string): SessionPersonalState {
  return loadPersonalStates()[sessionId] ?? {};
}

/** Сохраняет персональное состояние сессии, не трогая остальные. */
export function savePersonalState(sessionId: string, state: SessionPersonalState): void {
  const all = loadPersonalStates();
  all[sessionId] = { ...all[sessionId], ...state };
  try {
    globalThis.localStorage?.setItem(PERSONAL_STATE_KEY, JSON.stringify(all));
  } catch {
    // Недоступное хранилище — не повод падать: состояние проживёт сессию.
  }
}

/** Закреплённые сессии — персональный выбор того, кто их закрепил. */
const PINNED_KEY = "temporality.desktop.sessions.pinned";

export function loadPinnedSessionIds(): string[] {
  try {
    const raw = globalThis.localStorage?.getItem(PINNED_KEY);
    if (raw === null || raw === undefined) return [];
    const parsed: unknown = JSON.parse(raw);
    return Array.isArray(parsed) ? parsed.filter((id): id is string => typeof id === "string") : [];
  } catch {
    return [];
  }
}

export function togglePinnedSession(sessionId: string): string[] {
  const current = loadPinnedSessionIds();
  const next = current.includes(sessionId)
    ? current.filter((id) => id !== sessionId)
    : [...current, sessionId];
  try {
    globalThis.localStorage?.setItem(PINNED_KEY, JSON.stringify(next));
  } catch {
    // См. выше: недоступное хранилище не ломает работу.
  }
  return next;
}
