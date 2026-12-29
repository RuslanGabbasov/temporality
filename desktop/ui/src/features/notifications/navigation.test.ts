/**
 * «В центре уведомлений появляются операции, которые делает агент, но перейти
 * к ним невозможно.»
 *
 * Уведомление несёт глубокую ссылку; по нажатию приложение обязано открыть
 * то, о чём оно было, а не просто выйти на передний план.
 */

import { describe, expect, it } from "vitest";

import { parseNotificationLink } from "./navigation";

describe("разбор глубокой ссылки уведомления", () => {
  it("ссылка на локальную операцию ведёт к запуску", () => {
    expect(parseNotificationLink("task://bgtask-647978a7cee3d752628df2e801f16f50")).toEqual({
      taskId: "bgtask-647978a7cee3d752628df2e801f16f50",
      requestId: undefined,
    });
  });

  it("ссылка с запросом решения несёт и id запроса", () => {
    expect(parseNotificationLink("task://bgtask-1#hreq-call_499fcf26f8174a64a75cbc15")).toEqual({
      taskId: "bgtask-1",
      requestId: "call_499fcf26f8174a64a75cbc15",
    });
  });

  it("id запроса со слэшами внутри не ломает разбор", () => {
    const target = parseNotificationLink("task://bgtask-1#hreq-trigger-x/turn/26/call_abc");
    expect(target?.requestId).toBe("trigger-x/turn/26/call_abc");
  });

  it("непонятная ссылка не открывает наугад первый попавшийся экран", () => {
    expect(parseNotificationLink("")).toBeNull();
    expect(parseNotificationLink("просто текст")).toBeNull();
    expect(parseNotificationLink("task://")).toBeNull();
    // Чужие схемы не наши: открывать по ним что попало нельзя.
    expect(parseNotificationLink("http://example.com/task/1")).toBeNull();
    expect(parseNotificationLink("hitl://request/1")).toBeNull();
  });
});
