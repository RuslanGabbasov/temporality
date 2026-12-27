/**
 * Приоритеты событий (§9.4 ТЗ next-ux-refactoring): «Разделять: обычный
 * прогресс; существенный промежуточный результат; завершение; ошибку;
 * блокировку; запрос к человеку; подтверждение потенциально опасного
 * действия. Обычный прогресс не должен отвлекать пользователя».
 */

import { describe, expect, it } from "vitest";

import type { Artifact, Notification, Task } from "../../api/types";
import { buildWaitingItems, type WaitingItem } from "./aggregate";
import {
  classifyAgentEvent,
  classifyWaitingItem,
  eventClassRank,
  eventReaction,
  needsHuman,
  sortByEventClass,
} from "./eventClass";

const now = new Date("2026-12-26T12:00:00Z");

function notification(patch: Partial<Notification>): Notification {
  return {
    id: patch.id ?? "n-1",
    class: patch.class ?? "informational",
    priority: patch.priority ?? "normal",
    title: patch.title ?? "событие",
    created_at: patch.created_at ?? "2026-12-26T11:00:00Z",
    read: patch.read ?? false,
    ...patch,
  } as Notification;
}

function waiting(patch: Partial<WaitingItem>): WaitingItem {
  return {
    id: patch.id ?? "hitl:1",
    kind: patch.kind ?? "hitl",
    title: patch.title ?? "вопрос",
    created_at: "2026-12-26T11:00:00Z",
    critical: patch.critical ?? false,
    resolved: patch.resolved ?? false,
    ...patch,
  } as WaitingItem;
}

describe("классификация событий работы (§9.4)", () => {
  it("различает все семь классов, которые требует ТЗ", () => {
    expect(classifyAgentEvent({ notificationClass: "progress" })).toBe("progress");
    expect(classifyAgentEvent({ artifactReview: "pending" })).toBe("result");
    expect(classifyAgentEvent({ runStatus: "completed" })).toBe("completion");
    expect(classifyAgentEvent({ runStatus: "failed" })).toBe("error");
    expect(classifyAgentEvent({ runStatus: "blocked" })).toBe("blocked");
    expect(classifyAgentEvent({ humanRequest: { risk: "R1" } })).toBe("human_request");
    expect(classifyAgentEvent({ humanRequest: { risk: "R4" } })).toBe("dangerous_action");
  });

  it("опасное подтверждение отличается от обычного запроса к человеку", () => {
    // Обычный вопрос агента.
    expect(classifyAgentEvent({ humanRequest: { risk: "R1", critical: false } })).toBe("human_request");
    // Критичный запрос — подтверждение потенциально опасного действия.
    expect(classifyAgentEvent({ humanRequest: { risk: "R1", critical: true } })).toBe("dangerous_action");
    // Высокий риск — тоже опасное действие, даже без флага critical.
    expect(classifyAgentEvent({ humanRequest: { risk: "R3" } })).toBe("dangerous_action");
    // Политика потребовала явного подтверждения — это и есть опасное действие.
    expect(classifyAgentEvent({ humanRequest: { requiresExplicitConfirmation: true } })).toBe("dangerous_action");
  });

  it("ошибка действия человека важнее его же запроса, но опасное действие важнее всего", () => {
    // Обычный вопрос, ответ на который не ушёл, — это ошибка: пока отправка не
    // прошла, ответ не засчитан.
    expect(classifyAgentEvent({ humanRequest: { risk: "R1" }, actionFailed: true })).toBe("error");
    // Подтверждение опасного действия остаётся опасным действием, даже если
    // отправка не удалась: человек должен видеть, что именно не дошло.
    expect(classifyAgentEvent({ humanRequest: { risk: "R4" }, actionFailed: true })).toBe("dangerous_action");
    expect(classifyAgentEvent({ actionFailed: true })).toBe("error");
  });

  it("вид уведомления определяет класс точнее, чем его класс", () => {
    // Сервер присылает оба вида как attention, но это разные события §9.4.
    expect(classifyAgentEvent({ notificationClass: "attention", notificationKind: "review_ready" })).toBe("result");
    expect(classifyAgentEvent({ notificationClass: "attention", notificationKind: "delegation_offer" })).toBe(
      "human_request",
    );
    expect(classifyAgentEvent({ notificationClass: "critical", notificationKind: "overdue" })).toBe("blocked");
    expect(classifyAgentEvent({ notificationClass: "progress", notificationKind: "unblocked" })).toBe("progress");
  });

  it("расставляет приоритеты: опасное впереди обычного прогресса", () => {
    const order = sortByEventClass([
      waiting({ id: "run", kind: "artifact_review" }),
      waiting({ id: "ask", request: { risk: "R1", critical: false } as never, kind: "hitl" }),
      waiting({ id: "danger", request: { risk: "R4", critical: true } as never, kind: "hitl" }),
    ]);
    expect(order.map((item) => item.id)).toEqual(["danger", "ask", "run"]);
    expect(eventClassRank("dangerous_action")).toBeLessThan(eventClassRank("human_request"));
    expect(eventClassRank("human_request")).toBeLessThan(eventClassRank("progress"));
  });

  it("обычный прогресс не отвлекает: он не требует человека", () => {
    expect(eventReaction("progress")).toBe("silent");
    expect(needsHuman("progress")).toBe(false);
    expect(needsHuman("completion")).toBe(false);
    expect(eventReaction("completion")).toBe("inform");
    // А вот ошибка, блокировка и запрос — требуют.
    for (const value of ["dangerous_action", "error", "blocked", "human_request"] as const) {
      expect(needsHuman(value), value).toBe(true);
    }
  });

  it("обычный прогресс не попадает в очередь внимания", () => {
    const items = buildWaitingItems(
      {
        hitl: [],
        artifacts: [],
        tasks: [],
        notifications: [
          notification({ id: "n-progress", class: "progress", group_key: "delegation_result" }),
          notification({ id: "n-info", class: "informational", group_key: "proposal" }),
          notification({ id: "n-success", class: "success" }),
        ],
      },
      now,
    );
    expect(items).toEqual([]);
  });

  it("очередь классифицируется тем же классификатором (§9.4, §9.1)", () => {
    const artifact = {
      id: "art-1",
      kind: "report",
      title: "Сводка",
      review_state: "pending",
      created_at: "2026-12-26T10:00:00Z",
    } as Artifact;
    const overdue = {
      id: "task-1",
      title: "Просроченная задача",
      status: "in_progress",
      priority: "critical",
      due_at: "2026-12-25T10:00:00Z",
      workspace_ids: [],
      created_at: "2026-12-20T10:00:00Z",
      updated_at: "2026-12-20T10:00:00Z",
    } as unknown as Task;
    const items = buildWaitingItems(
      {
        hitl: [
          {
            state: "pending",
            request: {
              id: "hreq-danger",
              requester: "agent-1",
              reason: "Перезаписать рабочую копию",
              effect_summary: "Локальные изменения будут заменены",
              affected_resources: ["repo/backend"],
              risks: ["потеря локальной работы"],
              reviewer_summaries: [],
              risk: "R4",
              critical: true,
              created_at: "2026-12-26T11:30:00Z",
            },
          },
          {
            state: "pending",
            request: {
              id: "hreq-ask",
              requester: "agent-2",
              reason: "Какую ветку использовать?",
              effect_summary: "Агент создаст ветку",
              affected_resources: ["repo/frontend"],
              risks: [],
              reviewer_summaries: [],
              risk: "R1",
              critical: false,
              created_at: "2026-12-26T11:00:00Z",
            },
          },
        ],
        artifacts: [artifact],
        tasks: [overdue],
        notifications: [notification({ id: "n-crit", class: "critical", priority: "urgent", group_key: "overdue" })],
      },
      now,
    );

    const byId = new Map(items.map((item) => [item.id, item]));
    expect(classifyWaitingItem(byId.get("hitl:hreq-danger")!)).toBe("dangerous_action");
    expect(classifyWaitingItem(byId.get("hitl:hreq-ask")!)).toBe("human_request");
    expect(classifyWaitingItem(byId.get("artifact:art-1")!)).toBe("result");
    expect(classifyWaitingItem(byId.get("task:task-1")!)).toBe("blocked");
    expect(classifyWaitingItem(byId.get("notice:n-crit")!)).toBe("blocked");
  });

  it("разобранное — история, а не требование внимания", () => {
    expect(classifyWaitingItem(waiting({ resolved: true, kind: "artifact_review" }))).toBe("completion");
    expect(needsHuman(classifyWaitingItem(waiting({ resolved: true, kind: "artifact_review" })))).toBe(false);
  });
});
