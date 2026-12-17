/**
 * Semantic Processing (docs/agent-observability.md §5): превращение
 * технического потока событий в понятное описание деятельности.
 *
 * - Механизм A — детерминированные описания по шаблонам и словарям (§5.1);
 * - Механизм B — аннотации модели (activity.label) с приоритетом ниже фактов;
 * - Механизм C — лёгкий саммарайзер как fallback: категория, label, описание
 *   и ссылки на подтверждающие события, без выводов из текста модели;
 * - §5.2 — фактические события важнее заявлений модели: заявление об успехе,
 *   опровергнутое более поздним фактом отказа, показывается ошибкой;
 * - §5.3 — политики throttling: обычный текст UI не чаще 3–5 секунд
 *   (критические события — немедленно), саммари — при существенном изменении
 *   деятельности, а не на каждом токене.
 *
 * Chain-of-Thought не используется никогда: текст рассуждений (data.text
 * model.*) в описания не попадает (§18.2).
 */

import { useEffect, useRef, useState } from "react";

import { activityCategoryOf, semanticSteps, type ActivityEvent, type ActivityInfo } from "./model";

type Locale = "ru" | "en";

interface Template {
  ru: string;
  en: string;
}

function pick(entry: Template, locale: string): string {
  return entry[(locale === "ru" ? "ru" : "en") as Locale];
}

function fill(template: string, vars: Record<string, string>): string {
  let out = template;
  for (const [key, value] of Object.entries(vars)) {
    out = out.replace(`{${key}}`, value);
  }
  return out;
}

/** Механизм A (§5.1): детерминированные шаблоны типов событий. */
const TYPE_TEMPLATES: Record<string, Template> = {
  "run.started": { ru: "Запуск начат", en: "Run started" },
  "run.updated": { ru: "Запуск обновлён", en: "Run updated" },
  "run.paused": { ru: "Запуск на паузе", en: "Run paused" },
  "run.resumed": { ru: "Запуск продолжен", en: "Run resumed" },
  "run.completed": { ru: "Запуск завершён", en: "Run completed" },
  "run.failed": { ru: "Запуск завершился ошибкой", en: "Run failed" },
  "run.cancelled": { ru: "Запуск отменён", en: "Run cancelled" },
  "tool.started": { ru: "Выполняю: {tool}", en: "Running: {tool}" },
  "tool.completed": { ru: "Инструмент {tool} завершён", en: "Tool {tool} finished" },
  "tool.failed": { ru: "Инструмент {tool} завершился ошибкой", en: "Tool {tool} failed" },
  "plan.created": { ru: "План составлен", en: "Plan created" },
  "plan.updated": { ru: "План обновлён", en: "Plan updated" },
  "plan.step.started": { ru: "Этап: {title}", en: "Step: {title}" },
  "plan.step.completed": { ru: "Этап завершён: {title}", en: "Step done: {title}" },
  "plan.step.failed": { ru: "Этап с ошибкой: {title}", en: "Step failed: {title}" },
  "plan.step.skipped": { ru: "Этап пропущен: {title}", en: "Step skipped: {title}" },
  "human.input_required": { ru: "Нужен ответ человека", en: "Waiting for human input" },
  "human.approval_required": { ru: "Нужно подтверждение человека", en: "Waiting for approval" },
  "human.input_received": { ru: "Получен ответ человека", en: "Human answered" },
  "human.approved": { ru: "Подтверждено человеком", en: "Approved by human" },
  "human.rejected": { ru: "Отклонено человеком", en: "Rejected by human" },
  "human.intervention": { ru: "Человек вмешался в выполнение", en: "Human intervened" },
  "artifact.created": { ru: "Создаю артефакт {id}", en: "Creating artifact {id}" },
  "artifact.updated": { ru: "Обновляю артефакт {id}", en: "Updating artifact {id}" },
  "artifact.validated": { ru: "Артефакт проверен: {id}", en: "Artifact validated: {id}" },
  "model.started": { ru: "Модель размышляет", en: "Model thinking" },
  "model.reasoning": { ru: "Модель размышляет", en: "Model thinking" },
  "model.completed": { ru: "Получен ответ модели", en: "Model responded" },
  "hypothesis.created": { ru: "Выдвинута гипотеза", en: "Hypothesis proposed" },
  "hypothesis.confirmed": { ru: "Гипотеза подтверждена", en: "Hypothesis confirmed" },
  "hypothesis.rejected": { ru: "Гипотеза отклонена", en: "Hypothesis rejected" },
  "finding.created": { ru: "Зафиксирована находка", en: "Finding recorded" },
  "health.changed": { ru: "Состояние исполнения изменилось", en: "Execution health changed" },
  "health.anomaly_detected": { ru: "Обнаружена аномалия", en: "Anomaly detected" },
  "health.recovered": { ru: "Аномалия устранена", en: "Recovered" },
  "budget.exceeded": { ru: "Бюджет превышен", en: "Budget exceeded" },
};

/** Целевые объекты: «Читаю файл конфигурации» (§5.1) — операция над целью. */
const OPERATION_TEMPLATES: Record<string, Template> = {
  read: { ru: "Читаю {target}", en: "Reading {target}" },
  create: { ru: "Создаю {target}", en: "Creating {target}" },
  update: { ru: "Обновляю {target}", en: "Updating {target}" },
  delete: { ru: "Удаляю {target}", en: "Deleting {target}" },
  search: { ru: "Ищу в {target}", en: "Searching {target}" },
  validate: { ru: "Проверяю {target}", en: "Validating {target}" },
};

/** Цели, для которых шаблон операции информативнее имени инструмента. */
const TARGET_TYPES = new Set(["file", "directory", "repository", "document", "database", "database_table", "api", "url", "artifact"]);

function targetOf(event: ActivityEvent): { template: Template; vars: Record<string, string> } | undefined {
  for (const target of event.targets ?? []) {
    const template = OPERATION_TEMPLATES[target.operation ?? ""];
    if (template && TARGET_TYPES.has(target.type)) {
      return { template, vars: { target: target.id } };
    }
  }
  return undefined;
}

/**
 * Описание события для ленты и саммари: приоритет — человекочитаемые поля
 * (аннотации §5.1B), затем детерминированные шаблоны (§5.1A), затем имя
 * типа. Raw CoT не показывается никогда (§18.2).
 */
export function describeActivityEvent(event: ActivityEvent, locale: string): string {
  const data = event.data ?? {};
  if (event.activity?.label) return event.activity.label;
  const question = typeof data.question === "string" ? data.question : "";
  if (question !== "") return question;
  const target = targetOf(event);
  if (target) return fill(pick(target.template, locale), target.vars);
  const template = TYPE_TEMPLATES[event.type];
  if (template) {
    const tool = typeof data.tool === "string" ? data.tool : "";
    const title =
      (typeof data.title === "string" && data.title) ||
      (typeof data.label === "string" && data.label) ||
      (typeof data.step_id === "string" && data.step_id) ||
      "";
    const id = (typeof data.artifact_id === "string" && data.artifact_id) || (event.targets?.[0]?.id ?? "");
    return fill(pick(template, locale), { tool, title, id });
  }
  // Открытый словарь типов (§3.2): известное семейство получает шаблон
  // своей категории, неизвестный тип показывается как есть.
  const category = activityCategoryOf(event);
  if (category !== "") {
    return fill(pick({ ru: "Активность: {type}", en: "Activity: {type}" }, locale), { type: event.type });
  }
  return event.type;
}

/** Событие критической важности (§5.3 «UI Updates»): показывается немедленно. */
export function isCriticalActivityEvent(event: Pick<ActivityEvent, "type">): boolean {
  return (
    event.type === "tool.failed" ||
    event.type === "process.failed" ||
    event.type === "run.failed" ||
    event.type === "run.completed" ||
    event.type === "run.cancelled" ||
    event.type === "health.anomaly_detected" ||
    event.type === "budget.exceeded" ||
    event.type.startsWith("human.") ||
    event.type.startsWith("approval.")
  );
}

/** Политика UI-обновлений (§5.3): обычный текст — не чаще интервала,
 *  критические события — немедленно. */
export const UI_UPDATE_MIN_INTERVAL_MS = 3000;

export function shouldUpdateUI(lastAt: number, now: number, critical: boolean): boolean {
  return critical || now - lastAt >= UI_UPDATE_MIN_INTERVAL_MS;
}

/** Политика Semantic Summaries (§5.3): существенное изменение деятельности —
 *  переход этапа плана, накопление активности или истечение интервала;
 *  на каждом токене суммаризация не запускается. */
export const SUMMARY_MIN_INTERVAL_MS = 5000;
export const SUMMARY_MIN_NEW_EVENTS = 5;

export function shouldRefreshSummary(
  prev: { eventCount: number; at: number },
  next: { eventCount: number; at: number; stepChanged: boolean },
): boolean {
  if (next.stepChanged) return true;
  if (next.eventCount - prev.eventCount >= SUMMARY_MIN_NEW_EVENTS) return true;
  return next.at - prev.at >= SUMMARY_MIN_INTERVAL_MS;
}

/** Результат саммаризера (§5.1 «Выход»): категория, label, описание и
 *  ссылки на подтверждающие события. */
export interface ActivitySummary extends ActivityInfo {
  evidence: string[];
}

function isFailureFact(event: ActivityEvent): boolean {
  return event.type.endsWith(".failed") || event.type === "budget.exceeded";
}

function isSuccessClaim(event: ActivityEvent): boolean {
  return event.activity?.status === "completed";
}

/**
 * Механизм C (§5.1): краткий статус из фактических событий и состояния плана.
 * Приоритет источников (§5.2): заявления модели дают формулировку, но факты
 * решают состояние — заявление об успехе, опровергнутое более поздним фактом
 * отказа, показывается ошибкой с доказательством. При отсутствии данных —
 * нейтральный статус (§18.2), без выдуманного прогресса.
 */
export function summarizeActivity(events: readonly ActivityEvent[], locale: string): ActivitySummary {
  // Саммари — пользовательское описание деятельности (§5.1): restricted-
  // контент в него не попадает даже у читателя с правом на raw-данные (§14),
  // устаревший debug — тоже никогда (словарь приведён к §14).
  const visible = events.filter((event) => event.visibility !== "debug" && event.visibility !== "restricted");
  if (visible.length === 0) {
    return {
      id: "activity-summary",
      category: "",
      label: pick({ ru: "Нет данных об активности", en: "No activity data yet" }, locale),
      status: "unknown",
      evidence: [],
    };
  }
  // Последний факт отказа (§5.2) и последнее заявление об успехе.
  let failure: ActivityEvent | undefined;
  let claim: ActivityEvent | undefined;
  for (const event of visible) {
    if (isFailureFact(event)) failure = event;
    if (isSuccessClaim(event)) claim = event;
  }
  // Конфликт: более поздний факт отказа перечёркивает заявление об успехе.
  if (failure && claim && Date.parse(failure.timestamp) > Date.parse(claim.timestamp)) {
    return {
      id: `activity-summary:${failure.event_id}`,
      category: activityCategoryOf(failure),
      label: describeActivityEvent(failure, locale),
      status: "failed",
      evidence: [failure.event_id, claim.event_id],
    };
  }
  // Факуальность (§5.2): описание держится на последнем событии; текст
  // модели — только через его аннотацию (activity), никогда через data.text.
  const anchor = visible[visible.length - 1]!;
  const category = anchor.activity?.category || activityCategoryOf(anchor);
  return {
    id: `activity-summary:${anchor.event_id}`,
    category,
    label: describeActivityEvent(anchor, locale),
    status: summaryStatus(anchor),
    evidence: [anchor.event_id],
  };
}

function summaryStatus(event: ActivityEvent): string {
  if (event.activity?.status) return event.activity.status;
  if (isFailureFact(event)) return "failed";
  switch (event.type) {
    case "run.completed":
      return "completed";
    case "run.cancelled":
      return "cancelled";
    case "run.paused":
      return "paused";
    case "human.input_required":
    case "human.approval_required":
      return "waiting_human";
    default:
      return "running";
  }
}

/**
 * Саммари текущей активности с политикой §5.3 «Semantic Summaries»:
 * пересчёт — только при существенном изменении деятельности (переход
 * этапа, накопление активности, интервал), старое описание сохраняется до
 * следующего обновления и не мигает на каждом событии.
 */
export function useActivitySummary(events: readonly ActivityEvent[], locale: string): ActivitySummary {
  const [summary, setSummary] = useState<ActivitySummary>(() => summarizeActivity(events, locale));
  const gate = useRef({ eventCount: 0, at: 0, steps: "" });
  useEffect(() => {
    const steps = semanticSteps(events as ActivityEvent[])
      .map((step) => `${step.id}:${step.status}`)
      .join("|");
    const next = {
      eventCount: events.length,
      at: Date.now(),
      stepChanged: steps !== gate.current.steps,
    };
    if (!shouldRefreshSummary(gate.current, next)) return;
    gate.current = { eventCount: next.eventCount, at: next.at, steps };
    setSummary(summarizeActivity(events, locale));
  }, [events, locale]);
  return summary;
}
