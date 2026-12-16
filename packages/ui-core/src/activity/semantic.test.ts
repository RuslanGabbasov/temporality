// @vitest-environment jsdom
/**
 * Semantic Processing (docs/agent-observability.md §5): детерминированные
 * описания (Механизм A), саммаризер-fallback (Механизм C), приоритет
 * фактических событий над заявлениями модели (§5.2) и политики throttling
 * (§5.3). Chain-of-Thought в описания не попадает никогда (§18.2).
 */

import { describe, expect, it } from "vitest";

import { activityCategoryOf, type ActivityEvent } from "./model";
import {
  UI_UPDATE_MIN_INTERVAL_MS,
  describeActivityEvent,
  isCriticalActivityEvent,
  shouldRefreshSummary,
  shouldUpdateUI,
  summarizeActivity,
} from "./semantic";

function event(type: string, data: Record<string, unknown>, sequence: number): ActivityEvent {
  return {
    event_id: `evt-${sequence}`,
    run_id: "run-1",
    sequence,
    timestamp: new Date(1700000000000 + sequence * 1000).toISOString(),
    type,
    source: "harness",
    visibility: "user",
    data,
  };
}

describe("категоризация активности (§5.1)", () => {
  it("тип события → категория словаря §3.3, открытый словарь не теряется", () => {
    expect(activityCategoryOf(event("tool.started", {}, 1))).toBe("execution");
    expect(activityCategoryOf(event("plan.step.started", {}, 2))).toBe("execution");
    expect(activityCategoryOf(event("human.input_required", {}, 3))).toBe("waiting");
    expect(activityCategoryOf(event("tool.custom_thing", {}, 4))).toBe("execution");
    expect(activityCategoryOf(event("vendor.thing.happened", {}, 5))).toBe("");
  });

  it("аннотация несёт свою категорию", () => {
    const annotated = {
      ...event("activity.started", {}, 1),
      activity: { id: "a1", category: "research", label: "Изучаю авторизацию", status: "running" },
    };
    expect(activityCategoryOf(annotated)).toBe("research");
  });
});

describe("саммаризер fallback (§5.1 Механизм C)", () => {
  it("без событий — нейтральный статус без выдуманного прогресса (§18.2)", () => {
    const summary = summarizeActivity([], "ru");
    expect(summary.status).toBe("unknown");
    expect(summary.label).toBe("Нет данных об активности");
    expect(summary.evidence).toEqual([]);
    expect(summary.category).toBe("");
  });

  it("описание держится на фактических событиях и ссылается на них", () => {
    const summary = summarizeActivity(
      [
        event("run.started", { title: "Перезапуск demo-сервера" }, 1),
        event("tool.started", { tool: "local_shell", operation_id: "op-1" }, 2),
      ],
      "ru",
    );
    expect(summary.label).toBe("Выполняю: local_shell");
    expect(summary.category).toBe("execution");
    expect(summary.status).toBe("running");
    expect(summary.evidence).toEqual(["evt-2"]);
  });

  it("§5.2: заявление об успехе, опровергнутое более поздним фактом, показывается ошибкой", () => {
    const summary = summarizeActivity(
      [
        {
          ...event("model.completed", {}, 1),
          activity: { id: "act-1", category: "validation", label: "Тесты пройдены", status: "completed" },
        },
        event("tool.failed", { tool: "run_command", error: "exit code 1" }, 2),
      ],
      "ru",
    );
    expect(summary.status).toBe("failed");
    expect(summary.label).toBe("Инструмент run_command завершился ошибкой");
    // Подтверждение — факт отказа и опровергнутое заявление (§5.1 evidence).
    expect(summary.evidence).toEqual(["evt-2", "evt-1"]);
  });

  it("текст рассуждений модели не попадает в описание (§18.2)", () => {
    const summary = summarizeActivity(
      [event("model.reasoning", { text: "секретные рассуждения о плане" }, 1)],
      "en",
    );
    expect(summary.label).toBe("Model thinking");
    expect(summary.label).not.toContain("секретные");
    expect(describeActivityEvent(event("model.reasoning", { text: "секретные рассуждения" }, 1), "ru")).toBe(
      "Модель размышляет",
    );
  });

  it("локализация описаний ru/en", () => {
    const events = [event("human.input_required", { question: "Какой версией пользоваться?" }, 1)];
    expect(summarizeActivity(events, "ru").label).toBe("Какой версией пользоваться?");
    expect(summarizeActivity([event("human.approval_required", {}, 1)], "en").label).toBe("Waiting for approval");
    expect(describeActivityEvent(event("plan.step.started", { title: "Сверка" }, 1), "en")).toBe("Step: Сверка");
  });
});

describe("throttling (§5.3)", () => {
  it("критические события видны немедленно, обычный текст — по интервалу", () => {
    expect(isCriticalActivityEvent(event("tool.failed", {}, 1))).toBe(true);
    expect(isCriticalActivityEvent(event("human.input_required", {}, 2))).toBe(true);
    expect(isCriticalActivityEvent(event("run.completed", {}, 3))).toBe(true);
    expect(isCriticalActivityEvent(event("tool.started", {}, 4))).toBe(false);
    expect(isCriticalActivityEvent(event("model.text_delta", {}, 5))).toBe(false);

    expect(shouldUpdateUI(1000, 1001, true)).toBe(true);
    expect(shouldUpdateUI(1000, 1001, false)).toBe(false);
    expect(shouldUpdateUI(1000, 1000 + UI_UPDATE_MIN_INTERVAL_MS, false)).toBe(true);
  });

  it("саммари не перезапускается на каждом токене", () => {
    const prev = { eventCount: 10, at: 1_700_000_000_000 };
    // Пара событий без перехода этапа в пределах интервала — не обновляем.
    expect(shouldRefreshSummary(prev, { eventCount: 11, at: prev.at + 500, stepChanged: false })).toBe(false);
    // Переход этапа — сразу.
    expect(shouldRefreshSummary(prev, { eventCount: 11, at: prev.at + 500, stepChanged: true })).toBe(true);
    // Накопление существенной активности.
    expect(shouldRefreshSummary(prev, { eventCount: 15, at: prev.at + 500, stepChanged: false })).toBe(true);
    // Или истечение интервала 5–10 секунд.
    expect(shouldRefreshSummary(prev, { eventCount: 11, at: prev.at + 8000, stepChanged: false })).toBe(true);
  });
});
