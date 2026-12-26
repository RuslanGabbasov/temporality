/**
 * Парсер быстрого ввода задачи обычным текстом (§3.2).
 *
 * Распознаётся без LLM, на клиенте:
 * - рабочая папка агента: `@folder:<путь>` (workspace-относимый или на машине
 *   пользователя) — где агенту можно работать, docs/chat-mentions.md;
 * - сроки: today/сегодня, tomorrow/завтра, weekday (Fri/пт), `in 3 days`/`через 3 дня`,
 *   `next week`; время `at 15:30` / `к 15:30` / `в 15:30` / `15:30`;
 * - проект: `#метка` (сопоставляется с проектом по имени в UI);
 * - приоритет: `!!` (high), `!!!` (critical), `!high|!normal|!low|!critical`;
 * - оценка времени: `~30m`, `~1.5h`, `~2h`, `~30мин`;
 * - упоминания: `@имя` (контекст задачи).
 *
 * Срок без явного времени — конец рабочего дня (18:00 локально).
 */

import type { CreateTaskCommand, Priority } from "../../api/types";

export type QuickTokenKind = "due" | "time" | "project" | "priority" | "estimate" | "mention" | "folder";

export interface QuickToken {
  kind: QuickTokenKind;
  raw: string;
  label: string;
}

export interface ParsedQuickTask {
  /** Заголовок без распознанных токенов. */
  title: string;
  /** ISO-момент срока. */
  dueAt?: string;
  /** Метка проекта `#tag` в нижнем регистре (без `#`). */
  projectTag?: string;
  priority?: Priority;
  estimateMinutes?: number;
  mentions: string[];
  /** Рабочая папка агента из `@folder:<путь>` — путь как его написал пользователь. */
  folder?: string;
  tokens: QuickToken[];
}

// `@folder:` — путь может быть вложенным (`src/backend`), домашним
// (`~/Projects`) и абсолютным (`/Users/me/foo`), поэтому слэш, тире, точка
// и `~` входят в токен. Разбирается ДО `@`-упоминаний: иначе `@folder:x`
// распадался бы на голое `@folder` и остаток пути.
const RE_FOLDER = /(?:^|\s)@folder:([A-Za-z0-9~./_-]+)/iu;
const RE_TAG = /(?:^|\s)([#@])([\w][\wа-яё.\-]*)/giu;
const RE_PRIORITY = /(?:^|\s)(!!!|!!|!(?:critical|urgent|high|normal|low))(?=\s|$)/iu;
const RE_ESTIMATE =
  /(?:^|\s)~?(\d+(?:[.,]\d+)?)\s*(hours?|hrs?|h|minutes?|mins?|m|часа?|часов|ч|минуты?|мин)(?=\s|$)/iu;
const RE_ESTIMATE_COMPACT = /(?:^|\s)~(\d+(?:[.,]\d+)?)(h|m|min)(?=\s|$)/iu;
const RE_TIME = /(?:^|\s)(?:at|к|в)?\s*(\d{1,2}):(\d{2})(?=\s|$)/iu;
const RE_TODAY = /(?:^|\s)(?:on\s+)?(today|сегодня)(?=\s|$)/iu;
const RE_TOMORROW = /(?:^|\s)(tomorrow|tmr|завтра)(?=\s|$)/iu;
const RE_IN_DAYS = /(?:^|\s)(?:in|через)\s+(\d+)\s*(?:days?|дн(?:я|ей)?|день)(?=\s|$)/iu;
const RE_NEXT_WEEK = /(?:^|\s)(?:next\s+week|на\s+следующей\s+неделе)(?=\s|$)/iu;
const RE_WEEKDAY =
  /(?:^|\s)(?:by|до|к)?\s*(monday|tuesday|wednesday|thursday|friday|saturday|sunday|mon|tue|tues|wed|thu|thur|thurs|fri|sat|sun|понедельник|вторник|сред[аыу]?|четверг|пятниц[аыу]?|суббот[аыу]?|воскресенье|пн|вт|ср|чт|пт|сб|вс)(?=\s|$)/iu;

const WEEKDAYS: Record<string, number> = {
  sun: 0, sunday: 0, вс: 0, воскресенье: 0,
  mon: 1, monday: 1, пн: 1, понедельник: 1,
  tue: 2, tues: 2, tuesday: 2, вт: 2, вторник: 2,
  wed: 3, wednesday: 3, ср: 3, "среда": 3, "среду": 3, "среды": 3,
  thu: 4, thur: 4, thurs: 4, thursday: 4, чт: 4, четверг: 4,
  fri: 5, friday: 5, пт: 5, "пятница": 5, "пятницу": 5, "пятницы": 5,
  sat: 6, saturday: 6, сб: 6, "суббота": 6, "субботу": 6, "субботы": 6,
};

const PRIORITY_MARKS: Record<string, Priority> = {
  "!!!": "critical",
  "!!": "high",
  "!critical": "critical",
  "!urgent": "critical",
  "!high": "high",
  "!normal": "normal",
  "!low": "low",
};

const DEFAULT_DUE_HOUR = 18;

interface Match {
  raw: string;
  index: number;
  length: number;
}

function firstMatch(text: string, re: RegExp): (RegExpExecArray & { index: number }) | null {
  const m = re.exec(text);
  return m && typeof m.index === "number" ? (m as RegExpExecArray & { index: number }) : null;
}

function toMinutes(value: string, unit: string): number {
  const amount = Number.parseFloat(value.replace(",", "."));
  const u = unit.toLowerCase();
  if (u.startsWith("h") || u.startsWith("ч")) return Math.round(amount * 60);
  return Math.round(amount);
}

function weekdayFrom(text: string): number | null {
  const key = text.toLowerCase();
  return key in WEEKDAYS ? WEEKDAYS[key] : null;
}

function startOfLocalDay(base: Date): Date {
  const d = new Date(base);
  d.setHours(0, 0, 0, 0);
  return d;
}

function strip(text: string, matches: Match[]): string {
  let out = text;
  for (const m of matches) {
    out = out.slice(0, m.index) + " ".repeat(m.length) + out.slice(m.index + m.length);
  }
  return out.replace(/\s+/g, " ").trim();
}

/**
 * Разбор строки быстрого ввода. `now` передаётся для тестируемости.
 * Повторные вхождения одного типа срока не разбираются (остаются в заголовке).
 */
export function parseQuickTask(input: string, now: Date = new Date()): ParsedQuickTask {
  const text = input ?? "";
  const tokens: QuickToken[] = [];
  const removed: Match[] = [];

  // --- рабочая папка агента (`@folder:<путь>`) ---
  let folder: string | undefined;
  let folderSpan: { start: number; end: number } | null = null;
  {
    const m = firstMatch(text, RE_FOLDER);
    if (m) {
      const raw = m[1].replace(/\.+$/, "");
      if (raw !== "") {
        folder = raw;
        const index = m.index + (m[0].length - m[0].trimStart().length);
        const trimmed = m[0].trim();
        folderSpan = { start: index, end: index + trimmed.length };
        tokens.push({ kind: "folder", raw: trimmed, label: `@folder:${raw}` });
        removed.push({ raw: trimmed, index, length: trimmed.length });
      }
    }
  }

  // --- метки проекта и упоминания ---
  let projectTag: string | undefined;
  const mentions: string[] = [];
  for (const m of text.matchAll(RE_TAG)) {
    const raw = m[0];
    const prefix = m[1];
    const name = m[2];
    const index = (m.index ?? 0) + (raw.length - raw.trimStart().length);
    const trimmed = raw.trim();
    // `@folder:` уже разобран выше — его голое `@folder` внутри того же
    // токена не должно стать отдельным упоминанием.
    if (folderSpan !== null && index < folderSpan.end && index + trimmed.length > folderSpan.start) {
      continue;
    }
    if (prefix === "#") {
      if (projectTag === undefined) {
        projectTag = name.toLowerCase();
        tokens.push({ kind: "project", raw: trimmed, label: `#${name}` });
        removed.push({ raw: trimmed, index, length: trimmed.length });
      }
    } else {
      mentions.push(name.toLowerCase());
      tokens.push({ kind: "mention", raw: trimmed, label: `@${name}` });
      removed.push({ raw: trimmed, index, length: trimmed.length });
    }
  }

  // --- приоритет ---
  let priority: Priority | undefined;
  {
    const m = firstMatch(text, RE_PRIORITY);
    if (m) {
      const raw = m[1];
      priority = PRIORITY_MARKS[raw.toLowerCase()];
      const index = m.index + (m[0].length - m[0].trimStart().length);
      tokens.push({ kind: "priority", raw, label: `Priority: ${priority}` });
      removed.push({ raw, index, length: raw.length });
    }
  }

  // --- оценка времени ---
  let estimateMinutes: number | undefined;
  {
    const compact = firstMatch(text, RE_ESTIMATE_COMPACT);
    const loose = compact ? null : firstMatch(text, RE_ESTIMATE);
    const m = compact ?? loose;
    if (m) {
      const raw = (compact ? m[0] : m[1] + m[2]).trim();
      estimateMinutes = toMinutes(m[1], m[2]);
      const index = m.index + (m[0].length - m[0].trimStart().length);
      const rawLength = m[0].trimStart().length;
      tokens.push({ kind: "estimate", raw, label: `Estimate: ${estimateMinutes}m` });
      removed.push({ raw: m[0].trim(), index, length: rawLength });
    }
  }

  // --- срок: дата ---
  let dueDate: Date | null = null;
  const datePatterns: Array<[RegExp, (m: RegExpExecArray) => Date | null]> = [
    [RE_TODAY, () => startOfLocalDay(now)],
    [RE_TOMORROW, () => {
      const d = startOfLocalDay(now);
      d.setDate(d.getDate() + 1);
      return d;
    }],
    [RE_IN_DAYS, (m) => {
      const d = startOfLocalDay(now);
      d.setDate(d.getDate() + Number.parseInt(m[1], 10));
      return d;
    }],
    [RE_NEXT_WEEK, () => {
      const d = startOfLocalDay(now);
      d.setDate(d.getDate() + 7);
      return d;
    }],
    [RE_WEEKDAY, (m) => {
      const target = weekdayFrom(m[1]);
      if (target === null) return null;
      const d = startOfLocalDay(now);
      const delta = (target - now.getDay() + 7) % 7;
      d.setDate(d.getDate() + delta);
      return d;
    }],
  ];

  for (const [re, resolve] of datePatterns) {
    const m = firstMatch(text, re);
    if (!m) continue;
    const raw = m[0].trim();
    const index = m.index + (m[0].length - m[0].trimStart().length);
    if (dueDate === null) {
      dueDate = resolve(m);
      tokens.push({ kind: "due", raw, label: raw });
    }
    removed.push({ raw, index, length: m[0].trimStart().length });
  }

  // --- срок: время ---
  {
    const m = firstMatch(text, RE_TIME);
    if (m) {
      const hours = Number.parseInt(m[1], 10);
      const minutes = Number.parseInt(m[2], 10);
      if (hours < 24 && minutes < 60) {
        const base = dueDate ?? startOfLocalDay(now);
        base.setHours(hours, minutes, 0, 0);
        dueDate = base;
        const raw = m[0].trim();
        const index = m.index + (m[0].length - m[0].trimStart().length);
        tokens.push({ kind: "time", raw, label: `${m[1]}:${m[2]}` });
        removed.push({ raw, index, length: m[0].trimStart().length });
      }
    }
  }

  if (dueDate !== null && tokens.every((t) => t.kind !== "time")) {
    dueDate.setHours(DEFAULT_DUE_HOUR, 0, 0, 0);
  }

  return {
    title: strip(text, removed),
    dueAt: dueDate ? dueDate.toISOString() : undefined,
    projectTag,
    priority,
    estimateMinutes,
    mentions,
    folder,
    tokens,
  };
}

/** Дополнения к `CreateTaskCommand`, которые mock-клиент хранит в Task. */
export interface CreateTaskExtras {
  estimate_minutes?: number;
  source_inbox_item_id?: string;
  /** Описание задачи: его несёт делегирование агенту (промпт рана). */
  description?: string;
}

/**
 * Сборка аргумента `create_task` из распознанного ввода.
 * `projectId` — уже сопоставленный идентификатор проекта (`#метка` → Project.id).
 */
export function buildCreateTaskCmd(
  parsed: ParsedQuickTask,
  projectId?: string,
  extras: CreateTaskExtras = {},
): CreateTaskCommand & CreateTaskExtras {
  const cmd: CreateTaskCommand & CreateTaskExtras = { text: parsed.title };
  if (projectId !== undefined) cmd.project_id = projectId;
  if (parsed.dueAt !== undefined) cmd.due_at = parsed.dueAt;
  if (parsed.priority !== undefined && parsed.priority !== "normal") cmd.priority = parsed.priority;
  if (parsed.estimateMinutes !== undefined) cmd.estimate_minutes = parsed.estimateMinutes;
  // Рабочая папка агента уезжает описанием задачи: делегирование агенту
  // строит промпт рана из заголовка И описания (workDelegationPrompt), так
  // что `@folder:` доходит до исполнителя дословно — в заголовке ему не место.
  const description = [extras.description, parsed.folder !== undefined ? `@folder:${parsed.folder}` : undefined]
    .filter((part): part is string => part !== undefined && part !== "")
    .join("\n");
  if (description !== "") cmd.description = description;
  if (extras.source_inbox_item_id !== undefined) cmd.source_inbox_item_id = extras.source_inbox_item_id;
  return cmd;
}
