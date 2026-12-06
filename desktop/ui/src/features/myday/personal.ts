/**
 * Personal Supervisor на клиенте (§14): детерминированное зеркало правил
 * `crates/supervision/src/personal.rs`. Проблема → рекомендация → карточка
 * с обоснованием и затрагиваемыми сущностями (§14.3). LLM не требуется.
 *
 * Договорённости и цели живут в Core; на клиенте доступны задачи, календарь,
 * блоки, делегированные задачи и согласования — для них действуют те же правила.
 */

import type {
  AgentTask,
  CalendarEvent,
  HITLRequestWithContext,
  PlanningSuggestion,
  SupervisorProblemReport,
  SupervisorRecommendationReport,
  SupervisorReport,
  Task,
  TimeBlock,
} from "../../api/types";
import { getDesktopClient } from "../../api/client";
import { addDays, startOfDay } from "../../design/format";

import { suggestionFingerprint } from "./suggestions";

export const DEFAULT_WORKDAY_MINUTES = 480;
export const FORGOTTEN_AFTER_DAYS = 14;
export const STALLED_AFTER_DAYS = 3;
export const DEADLINE_WINDOW_HOURS = 48;
/** Максимум карточек за раз — принцип ненавязчивости (§14.5). */
export const MAX_CARDS = 6;

export type Severity = "low" | "medium" | "high" | "critical";

export type ProblemKind =
  | "overload"
  | "schedule_conflict"
  | "forgotten_obligation"
  | "approaching_deadline"
  | "stalled_task"
  | "unkept_agreement"
  | "priority_mismatch"
  | "team_blocker"
  | "delegation_candidate"
  | "external";

export interface SupervisorProblem {
  kind: ProblemKind;
  severity: Severity;
  summary: string;
  detail: string;
  target_ids: string[];
  due_at?: string;
}

export type RecommendationKind =
  | "replan_day"
  | "move_task"
  | "change_priority"
  | "delegate_to_agent"
  | "ask_colleague"
  | "reserve_time"
  | "reduce_commitments"
  | "custom";

export interface SupervisorRecommendation {
  kind: RecommendationKind;
  summary: string;
  rationale: string;
  target_ids: string[];
  /** Затрагивает других участников — только с явным подтверждением (§4.5). */
  requires_authority: boolean;
}

export interface SupervisorCard {
  /** Канонический контракт API (§4.5). */
  suggestion: PlanningSuggestion;
  severity: Severity;
  problem: SupervisorProblem;
  recommendation: SupervisorRecommendation;
}

export interface PersonalInput {
  now: Date;
  tasks: readonly Task[];
  events: readonly CalendarEvent[];
  blocks: readonly TimeBlock[];
  agentTasks?: readonly AgentTask[];
  approvals?: readonly HITLRequestWithContext[];
  workdayMinutes?: number;
}

const MINUTE_MS = 60_000;
const SEVERITY_RANK: Record<Severity, number> = { critical: 0, high: 1, medium: 2, low: 3 };

function isActive(task: Task): boolean {
  return task.status !== "completed" && task.status !== "cancelled";
}

function isDelegated(task: Task): boolean {
  return task.status === "delegated" || task.delegated_agent_id !== undefined;
}

function date(value: string | undefined): Date | null {
  return value === undefined ? null : new Date(value);
}

function overlapMinutes(aStart: Date, aEnd: Date, bStart: Date, bEnd: Date): number {
  const start = Math.max(aStart.getTime(), bStart.getTime());
  const end = Math.min(aEnd.getTime(), bEnd.getTime());
  return end > start ? Math.round((end - start) / MINUTE_MS) : 0;
}

function idleDays(since: string, now: Date): number {
  return Math.floor((now.getTime() - new Date(since).getTime()) / (24 * 60 * MINUTE_MS));
}

function eventWithAttendees(events: readonly CalendarEvent[], id: string): boolean {
  return events.some((event) => event.id === id && event.attendees.length > 0);
}

function makeCard(problem: SupervisorProblem, recommendation: SupervisorRecommendation): SupervisorCard {
  const suggestion: PlanningSuggestion = {
    id: `personal:${suggestionFingerprint({ kind: recommendation.kind, target_ids: problem.target_ids })}:${problem.kind}`,
    kind: recommendation.kind,
    summary: recommendation.summary,
    rationale: recommendation.rationale,
    target_ids: problem.target_ids,
    requires_authority: recommendation.requires_authority,
  };
  return { suggestion, severity: problem.severity, problem, recommendation };
}

/** Дневная загрузка в минутах и её соотношение с бюджетом рабочего времени. */
export function dayLoad(input: PersonalInput): { loadMinutes: number; budgetMinutes: number; overloaded: boolean } {
  const budgetMinutes = input.workdayMinutes ?? DEFAULT_WORKDAY_MINUTES;
  const day = startOfDay(input.now);
  const dayEnd = addDays(day, 1);
  let loadMinutes = 0;

  for (const event of input.events) {
    if (event.all_day) continue;
    loadMinutes += overlapMinutes(new Date(event.start), new Date(event.end), day, dayEnd);
  }
  const coveredTaskIds = new Set<string>();
  for (const block of input.blocks) {
    loadMinutes += overlapMinutes(new Date(block.start), new Date(block.end), day, dayEnd);
    if (block.task_id !== undefined) coveredTaskIds.add(block.task_id);
  }
  for (const task of input.tasks) {
    if (!isActive(task) || isDelegated(task)) continue;
    const due = date(task.due_at);
    const scheduled = date(task.scheduled_at);
    const dueToday = due !== null && due >= day && due < dayEnd;
    const scheduledToday = scheduled !== null && scheduled >= day && scheduled < dayEnd;
    if ((dueToday || scheduledToday) && !coveredTaskIds.has(task.id)) {
      loadMinutes += task.estimate_minutes ?? 0;
    }
  }

  return { loadMinutes, budgetMinutes, overloaded: loadMinutes > budgetMinutes };
}

/** Задачи без движения (§14.2) — для секции My Day. */
export function stalledTasks(tasks: readonly Task[], now: Date): Task[] {
  return tasks.filter(
    (task) =>
      (task.status === "in_progress" || task.status === "blocked") &&
      !isDelegated(task) &&
      idleDays(task.updated_at, now) > STALLED_AFTER_DAYS,
  );
}

/** Кандидаты на делегирование агенту (§14.2) — для секции My Day. */
export function delegationCandidates(tasks: readonly Task[]): Task[] {
  return tasks.filter(
    (task) =>
      isActive(task) &&
      !isDelegated(task) &&
      (task.priority === "low" || task.priority === "normal") &&
      (task.estimate_minutes ?? 0) >= 60,
  );
}

function detectProblems(input: PersonalInput): SupervisorProblem[] {
  const { now, tasks, events, blocks, agentTasks = [], approvals = [] } = input;
  const day = startOfDay(now);
  const dayEnd = addDays(day, 1);
  const problems: SupervisorProblem[] = [];

  // Перегрузка (§14.2): обязательств больше рабочего времени.
  const load = dayLoad(input);
  if (load.overloaded) {
    const targets = [
      ...events.filter((e) => !e.all_day).map((e) => e.id),
      ...blocks.map((b) => b.id),
    ];
    problems.push({
      kind: "overload",
      severity: load.loadMinutes * 2 > load.budgetMinutes * 3 ? "critical" : "high",
      summary: `Перегрузка дня: ${load.loadMinutes} мин обязательств при бюджете ${load.budgetMinutes} мин`,
      detail: "Обязательств больше рабочего времени: часть работы не поместится в день.",
      target_ids: targets,
      due_at: dayEnd.toISOString(),
    });
  }

  // Конфликты расписания (§14.2).
  const timed = [
    ...events
      .filter((e) => !e.all_day)
      .map((e) => ({ id: e.id, title: e.title, start: new Date(e.start), end: new Date(e.end), external: e.attendees.length > 0 })),
    ...blocks.map((b) => ({ id: b.id, title: b.title, start: new Date(b.start), end: new Date(b.end), external: false })),
  ]
    .filter((item) => overlapMinutes(item.start, item.end, day, dayEnd) > 0)
    .sort((a, b) => a.start.getTime() - b.start.getTime() || a.id.localeCompare(b.id));
  for (let i = 0; i < timed.length; i += 1) {
    for (let j = i + 1; j < timed.length; j += 1) {
      if (timed[j].start.getTime() >= timed[i].end.getTime()) break;
      const a = timed[i];
      const b = timed[j];
      problems.push({
        kind: "schedule_conflict",
        severity: a.external || b.external ? "high" : "medium",
        summary: `Конфликт расписания: «${a.title}» и «${b.title}» пересекаются`,
        detail: "Интервалы пересекаются — одно из обязательств нужно перенести.",
        target_ids: [a.id, b.id],
        due_at: b.start.toISOString(),
      });
    }
  }

  for (const task of tasks) {
    const due = date(task.due_at);

    // Забытые обязательства (§14.2).
    if (isActive(task) && !isDelegated(task)) {
      const idle = idleDays(task.updated_at, now);
      if (idle > FORGOTTEN_AFTER_DAYS) {
        problems.push({
          kind: "forgotten_obligation",
          severity: due !== null && due.getTime() < now.getTime() + 3 * 24 * 60 * MINUTE_MS ? "high" : "medium",
          summary: `Обязательство «${task.title}» не трогали ${idle} дн.`,
          detail: "Обязательство давно не обновлялось и могло быть забыто.",
          target_ids: [task.id],
          ...(task.due_at !== undefined ? { due_at: task.due_at } : {}),
        });
      }
    }

    // Приближающиеся сроки (§14.2).
    if (isActive(task) && due !== null) {
      if (due.getTime() < now.getTime()) {
        problems.push({
          kind: "approaching_deadline",
          severity: "critical",
          summary: `Срок задачи «${task.title}» пропущен`,
          detail: "Срок истёк — обязательство не выполнено.",
          target_ids: [task.id],
          due_at: task.due_at,
        });
      } else if (due.getTime() < now.getTime() + DEADLINE_WINDOW_HOURS * 60 * MINUTE_MS) {
        problems.push({
          kind: "approaching_deadline",
          severity: "high",
          summary: `Срок задачи «${task.title}» наступает скоро`,
          detail: "Срок близко, но под задачу не выделено достаточно времени.",
          target_ids: [task.id],
          due_at: task.due_at,
        });
      }
    }

    // Задачи без движения (§14.2).
    if ((task.status === "in_progress" || task.status === "blocked") && !isDelegated(task)) {
      const idle = idleDays(task.updated_at, now);
      if (idle > STALLED_AFTER_DAYS) {
        problems.push({
          kind: "stalled_task",
          severity: task.status === "blocked" ? "high" : "medium",
          summary: `Задача «${task.title}» без движения ${idle} дн.`,
          detail:
            task.status === "blocked"
              ? "Задача заблокирована и не двигается."
              : "Задача в работе, но прогресса давно нет.",
          target_ids: [task.id],
          ...(task.due_at !== undefined ? { due_at: task.due_at } : {}),
        });
      }
    }

    // Несоответствие приоритетов (§14.2).
    if (isActive(task) && !isDelegated(task)) {
      const nearDue = due !== null && due.getTime() < now.getTime() + DEADLINE_WINDOW_HOURS * 60 * MINUTE_MS;
      if (nearDue && (task.priority === "low" || task.priority === "normal")) {
        problems.push({
          kind: "priority_mismatch",
          severity: "medium",
          summary: `Приоритет задачи «${task.title}» не соответствует сроку`,
          detail: "Срок близко, но приоритет низкий: задача рискует не попасть в работу.",
          target_ids: [task.id],
          due_at: task.due_at,
        });
      } else if (
        (task.priority === "high" || task.priority === "critical") &&
        idleDays(task.updated_at, now) > STALLED_AFTER_DAYS
      ) {
        problems.push({
          kind: "priority_mismatch",
          severity: "low",
          summary: `Заявленный приоритет задачи «${task.title}» не подтверждается прогрессом`,
          detail: "Высокий приоритет заявлен, но задача давно не двигалась.",
          target_ids: [task.id],
          ...(task.due_at !== undefined ? { due_at: task.due_at } : {}),
        });
      }
    }

    // Блокировки командной работы (§14.2).
    if (isActive(task) && task.workspace_ids.length > 0) {
      const targets = [task.id, ...task.workspace_ids];
      if (task.status === "blocked") {
        problems.push({
          kind: "team_blocker",
          severity: "high",
          summary: `Командная задача «${task.title}» заблокирована`,
          detail: "Блокировка командной задачи задерживает работу workspace.",
          target_ids: targets,
          ...(task.due_at !== undefined ? { due_at: task.due_at } : {}),
        });
      } else if (due !== null && due.getTime() < now.getTime()) {
        problems.push({
          kind: "team_blocker",
          severity: "medium",
          summary: `Командное обязательство «${task.title}» просрочено`,
          detail: "Сорвано командное обязательство — участники полагаются на результат.",
          target_ids: targets,
          due_at: task.due_at,
        });
      }
    }

    // Задачи, целесообразные для делегирования (§14.2).
    if (isActive(task) && !isDelegated(task)) {
      const routine = task.priority === "low" || task.priority === "normal";
      if (routine && (task.estimate_minutes ?? 0) >= 60) {
        problems.push({
          kind: "delegation_candidate",
          severity: "low",
          summary: `Задача «${task.title}» подходит для делегирования агенту`,
          detail: `Оценка ${task.estimate_minutes} мин при приоритете «${task.priority}»: рутина может быть передана агенту.`,
          target_ids: [task.id],
          ...(task.due_at !== undefined ? { due_at: task.due_at } : {}),
        });
      }
    }
  }

  // Заблокированные задачи агентов (§14.2).
  for (const agentTask of agentTasks) {
    if (agentTask.status !== "blocked" && agentTask.blocked_reason === undefined) continue;
    problems.push({
      kind: "stalled_task",
      severity: "high",
      summary: `Делегированная задача «${agentTask.title}» заблокирована`,
      detail: agentTask.blocked_reason ?? "Агент остановлен и ждёт решения.",
      target_ids: [agentTask.id],
    });
  }

  // Ожидающие согласования блокируют исполнителей (§14.2).
  for (const approval of approvals) {
    if (approval.state !== "pending" && approval.state !== "deferred") continue;
    const ageDays = idleDays(approval.request.created_at, now);
    if (ageDays <= 1) continue;
    problems.push({
      kind: "team_blocker",
      severity: "medium",
      summary: `Согласование «${approval.request.reason}» ждёт решения больше суток`,
      detail: "Отложенное согласование блокирует исполнителей.",
      target_ids: [approval.request.id],
    });
  }

  return problems;
}

function recommend(problem: SupervisorProblem, input: PersonalInput): SupervisorRecommendation {
  const { events, tasks, agentTasks = [] } = input;
  const targets = problem.target_ids;
  const authorityFromEvents = targets.some((id) => eventWithAttendees(events, id));
  const base = { target_ids: targets, rationale: problem.detail };

  switch (problem.kind) {
    case "overload":
      return problem.severity === "critical"
        ? {
            ...base,
            kind: "reduce_commitments",
            summary: "Сократить число активных обязательств",
            requires_authority: authorityFromEvents,
          }
        : {
            ...base,
            kind: "replan_day",
            summary: "Перепланировать день",
            requires_authority: authorityFromEvents,
          };
    case "schedule_conflict":
      return {
        ...base,
        kind: "move_task",
        summary: "Перенести одно из пересекающихся событий",
        requires_authority: authorityFromEvents,
      };
    case "forgotten_obligation":
    case "approaching_deadline":
      return {
        ...base,
        kind: "reserve_time",
        summary: "Выделить время под обязательство до срока",
        requires_authority: false,
      };
    case "stalled_task": {
      const blocked = targets.some(
        (id) =>
          tasks.some((t) => t.id === id && t.status === "blocked") ||
          agentTasks.some((a) => a.id === id),
      );
      return blocked
        ? { ...base, kind: "ask_colleague", summary: "Запросить помощь коллеги", requires_authority: true }
        : { ...base, kind: "move_task", summary: "Перепланировать задачу", requires_authority: false };
    }
    case "priority_mismatch": {
      const foreign = targets.some((id) => tasks.some((t) => t.id === id && t.assignee !== undefined));
      return {
        ...base,
        kind: "change_priority",
        summary: "Изменить приоритет задачи",
        requires_authority: foreign,
      };
    }
    case "team_blocker":
      return {
        ...base,
        kind: "ask_colleague",
        summary: "Запросить помощь коллеги по командной работе",
        requires_authority: true,
      };
    case "delegation_candidate":
      return {
        ...base,
        kind: "delegate_to_agent",
        summary: "Делегировать задачу агенту",
        requires_authority: false,
      };
    case "unkept_agreement":
    case "external":
      return {
        ...base,
        kind: "custom",
        summary: problem.summary,
        requires_authority: false,
      };
  }
}

/** Ранжирование: значимость ↓, срок ↑ (без срока — в конце), затем отпечаток. */
export function rankProblems(problems: SupervisorProblem[]): SupervisorProblem[] {
  return [...problems].sort((a, b) => {
    const bySeverity = SEVERITY_RANK[a.severity] - SEVERITY_RANK[b.severity];
    if (bySeverity !== 0) return bySeverity;
    const aDue = a.due_at ?? null;
    const bDue = b.due_at ?? null;
    if (aDue !== null && bDue !== null && aDue !== bDue) return aDue < bDue ? -1 : 1;
    if (aDue !== null && bDue === null) return -1;
    if (aDue === null && bDue !== null) return 1;
    return a.kind.localeCompare(b.kind) || a.summary.localeCompare(b.summary);
  });
}

/** Карточки Supervisor: ранжировано, без дублей, не больше `MAX_CARDS` (§14.5). */
export function deriveSupervisorCards(input: PersonalInput): SupervisorCard[] {
  const ranked = rankProblems(detectProblems(input));
  const cards: SupervisorCard[] = [];
  const seen = new Set<string>();
  for (const problem of ranked) {
    const card = makeCard(problem, recommend(problem, input));
    const fingerprint = suggestionFingerprint(card.suggestion);
    if (seen.has(fingerprint)) continue;
    seen.add(fingerprint);
    cards.push(card);
    if (cards.length >= MAX_CARDS) break;
  }
  return cards;
}

/** Карточка из предложения API: контракт `PlanningSuggestion` приоритетнее. */
export function cardFromSuggestion(suggestion: PlanningSuggestion): SupervisorCard {
  const problem: SupervisorProblem = {
    kind: "external",
    severity: "medium",
    summary: suggestion.summary,
    detail: suggestion.rationale ?? "",
    target_ids: suggestion.target_ids,
  };
  const recommendation: SupervisorRecommendation = {
    kind: "custom",
    summary: suggestion.summary,
    rationale: suggestion.rationale ?? "",
    target_ids: suggestion.target_ids,
    requires_authority: suggestion.requires_authority,
  };
  return { suggestion, severity: "medium", problem, recommendation };
}

/**
 * Объединение карточек: предложения API приоритетнее personal-выводов,
 * дубли по отпечатку и id не показываются (§14.5).
 */
export function mergeCards(
  apiSuggestions: readonly PlanningSuggestion[],
  personalCards: readonly SupervisorCard[],
): SupervisorCard[] {
  const merged: SupervisorCard[] = [];
  const seen = new Set<string>();
  for (const card of [...apiSuggestions.map(cardFromSuggestion), ...personalCards]) {
    const fingerprint = suggestionFingerprint(card.suggestion);
    if (seen.has(card.suggestion.id) || seen.has(fingerprint)) continue;
    seen.add(card.suggestion.id);
    seen.add(fingerprint);
    merged.push(card);
  }
  return merged;
}

function fromReportProblem(problem: SupervisorProblemReport): SupervisorProblem {
  return {
    kind: problem.kind,
    severity: problem.severity,
    summary: problem.summary,
    detail: problem.detail,
    target_ids: problem.target_ids ?? [],
    ...(problem.due_at !== undefined ? { due_at: problem.due_at } : {}),
  };
}

function fromReportRecommendation(
  recommendation: SupervisorRecommendationReport,
): SupervisorRecommendation {
  return {
    kind: recommendation.kind,
    summary: recommendation.summary,
    rationale: recommendation.rationale,
    target_ids: recommendation.target_ids ?? [],
    requires_authority: recommendation.requires_authority,
  };
}

/** Карточки из отчёта Core `analyze_commitments` (проблемы ↔ рекомендации по индексу). */
export function cardsFromReport(report: SupervisorReport): SupervisorCard[] {
  const cards: SupervisorCard[] = [];
  const seen = new Set<string>();
  report.problems.forEach((problem, index) => {
    const recommendation = report.recommendations[index];
    if (recommendation === undefined) return;
    const card = makeCard(fromReportProblem(problem), fromReportRecommendation(recommendation));
    const suggestion = report.suggestions[index];
    const full: SupervisorCard = suggestion !== undefined ? { ...card, suggestion } : card;
    const fingerprint = suggestionFingerprint(full.suggestion);
    if (seen.has(fingerprint)) return;
    seen.add(fingerprint);
    cards.push(full);
  });
  return cards.slice(0, MAX_CARDS);
}

/**
 * Сквозной вызов Personal Supervisor (§14): отчёт Core приоритетнее; если команда
 * недоступна (mock, старый Core) — детерминированное клиентское зеркало правил.
 */
export async function analyzeCommitments(input: PersonalInput): Promise<SupervisorCard[]> {
  try {
    const report = await getDesktopClient().invoke<SupervisorReport>("analyze_commitments");
    return cardsFromReport(report);
  } catch {
    return deriveSupervisorCards(input);
  }
}
