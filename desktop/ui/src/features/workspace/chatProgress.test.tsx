// @vitest-environment jsdom
/**
 * «В чате совсем непонятен прогресс: ты пишешь и как в пустоту, а через
 * минуту появляется готовый ответ.»
 *
 * Проверяется, что происходит между отправкой сообщения и ответом агента:
 * чат обязан сказать, что работа идёт, а не молчать.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";
import { setLocale } from "../../i18n";
import { SessionWorkspace } from "./SessionWorkspace";
import type { AgentRun, DialogMessage, WorkSession } from "../../api/types";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
Element.prototype.scrollIntoView = Element.prototype.scrollIntoView ?? (() => undefined);

let client: MockDesktopClient;
let root: Root;
let container: HTMLElement;
/** Ответ агента приходит не сразу: тест сам решает, когда он появится. */
let sentText: string[] = [];

const session = {
  id: "wsess-sync",
  title: "Прогресс в чате",
  created_at: "2026-12-20T10:00:00Z",
  updated_at: "2026-12-20T10:00:00Z",
  last_activity_at: "2026-12-27T10:00:00Z",
  links: [{ session_id: "wsess-sync", kind: "dialog", ref_id: "at-1", added_at: "2026-12-20T10:00:00Z" }],
} as unknown as WorkSession;

beforeEach(() => {
  globalThis.localStorage?.clear();
  setLocale("ru");
  sentText = [];
  client = new MockDesktopClient();
  const original = client.invoke.bind(client);
  client.invoke = (async <T,>(cmd: string, args?: Record<string, unknown>): Promise<T> => {
    if (cmd === "send_message") {
      const cmd0 = (args?.cmd ?? {}) as { text?: string; agent_task_id?: string };
      sentText.push(String(cmd0.text ?? ""));
      // Сообщение принято, но ответ агента придёт позже — как в жизни.
      return null as T;
    }
    return original<T>(cmd, args);
  }) as typeof client.invoke;
  setDesktopClient(client);
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});

afterEach(() => {
  act(() => root.unmount());
  container.remove();
  setDesktopClient(null);
});

async function settle(): Promise<void> {
  for (let i = 0; i < 8; i += 1) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 15));
    });
  }
}

async function render(): Promise<void> {
  await act(async () => {
    root.render(
      <SessionWorkspace
        session={session}
        sessions={[session]}
        projects={[]}
        home="/Users/dev"
        onSessionChanged={() => undefined}
      />,
    );
  });
  await settle();
  const tab = [...container.querySelectorAll('[role="tab"]')].find((el) => el.textContent?.trim() === "Диалог");
  if (tab !== undefined) {
    await act(async () => (tab as HTMLElement).click());
    await settle();
  }
}

async function typeAndSend(text: string): Promise<void> {
  const input = container.querySelector(".chat__input") as HTMLTextAreaElement;
  await act(async () => {
    const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set;
    setter?.call(input, text);
    input.selectionStart = text.length;
    input.selectionEnd = text.length;
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await settle();
  await act(async () => {
    (container.querySelector(".chat__send") as HTMLButtonElement).click();
  });
  await settle();
}

function text(): string {
  return container.textContent ?? "";
}

describe("прогресс в чате, пока агент отвечает", () => {
  it("после отправки чат говорит, что агент работает, а не молчит", async () => {
    await render();
    await typeAndSend("сделай разбор");

    expect(sentText, "сообщение ушло").toEqual(["сделай разбор"]);
    const working = container.querySelector(".chat__working");
    expect(working, "индикатор работы показан сразу после отправки").not.toBeNull();
    expect(text()).toContain("работает");
  });

  it("в шапке диалога статус меняется на «в работе»", async () => {
    await render();
    await typeAndSend("сделай разбор");
    expect(container.querySelector(".chat__status--running"), "статус диалога — в работе").not.toBeNull();
    expect(text()).toContain("В работе");
  });

  it("индикатор живой: роль status и объявление для скринридеров", async () => {
    await render();
    await typeAndSend("сделай разбор");
    const working = container.querySelector(".chat__working") as HTMLElement;
    expect(working.getAttribute("role")).toBe("status");
    expect(working.getAttribute("aria-live")).toBe("polite");
  });

  it("с приходом ответа индикатор гаснет, а ответ виден", async () => {
    await render();
    await typeAndSend("сделай разбор");
    expect(container.querySelector(".chat__working")).not.toBeNull();

    // Ответ агента появился в истории — чат перестаёт ждать.
    const internals = client as unknown as { dialogs: Record<string, DialogMessage[]> };
    const history = internals.dialogs["at-1"] ?? [];
    internals.dialogs["at-1"] = [
      ...history,
      {
        id: "answer-1",
        role: "agent",
        content: "Готово: разобрал и починил.",
        created_at: new Date().toISOString(),
        done: true,
        attachment_ids: [],
        linked_task_ids: [],
      },
    ];
    // Лента узнаёт об ответе по событию журнала — так же, как в приложении.
    const internals2 = client as unknown as {
      emit: (msg: unknown) => void;
      cursor: number;
    };
    await act(async () => {
      internals2.emit({
        type: "events",
        payload: {
          cursor: "1",
          gap: false,
          events: [
            {
              event_type: "agent.message",
              occurred_at: new Date().toISOString(),
              context: { agent_task_id: "at-1" },
            },
          ],
        },
      });
    });
    for (let i = 0; i < 30; i += 1) {
      await act(async () => {
        await new Promise((resolve) => setTimeout(resolve, 20));
      });
      if (container.querySelector(".chat__working") === null) break;
    }
    expect(container.querySelector(".chat__working"), "ответ пришёл — ждать больше нечего").toBeNull();
    expect(text()).toContain("Готово: разобрал и починил.");
  });

  it("заблокированный фоновый ран диалога показывает «Ждёт подтверждения» и причину вместо «Работает»", async () => {
    const blockedRun: AgentRun = {
      run_id: "bgtask-ccc-run",
      task_id: "bgtask-ccc",
      project: "rd",
      agent_id: "agent-1",
      title: "Разбор документации",
      status: "blocked",
      started_at: "2026-12-29T12:00:00Z",
      dialog_id: "at-1",
      error: "Разрешить локальный инструмент «shell» на вашей машине?",
    };
    const internals = client as unknown as {
      agentTasks: Array<{
        id: string;
        agent_id: string;
        title: string;
        status: "idle";
        artifact_ids: string[];
        created_at: string;
        updated_at: string;
      }>;
      agentRuns: AgentRun[];
      dialogs: Record<string, DialogMessage[]>;
    };
    internals.agentTasks = [
      {
        id: "at-1",
        agent_id: "agent-1",
        title: "Инструменты персональной эффективности",
        status: "idle",
        artifact_ids: [],
        created_at: "2026-12-29T11:00:00Z",
        updated_at: "2026-12-29T12:00:00Z",
      },
    ];
    internals.agentRuns = [blockedRun];
    internals.dialogs["at-1"] = [
      {
        id: "u-1",
        role: "user",
        content: "Разбери md-файлы в репозитории",
        created_at: "2026-12-29T12:00:00Z",
        done: true,
        attachment_ids: [],
        linked_task_ids: ["bgtask-ccc-run"],
      },
    ];

    await render();

    const statusEl = container.querySelector(".chat__status--blocked") as HTMLElement | null;
    expect(statusEl, "шапка диалога перешла в blocked").not.toBeNull();
    expect(statusEl!.textContent).toContain("Ждёт подтверждения");
    expect(statusEl!.getAttribute("title")).toBe(blockedRun.error);
    expect(container.querySelector(".chat__status--running")).toBeNull();

    const runCard = container.querySelector(".msg__run--blocked") as HTMLElement | null;
    expect(runCard, "карточка запуска в ленте помечена blocked").not.toBeNull();
    expect(runCard!.textContent).toContain("Ждёт подтверждения");
    expect(runCard!.getAttribute("title")).toBe(blockedRun.error);
    expect(runCard!.querySelector(".msg__run-reason")?.textContent).toContain(blockedRun.error);

    expect(container.querySelector(".ws-progress__spinner--blocked"), "спиннер прогресса в состоянии ожидания").not.toBeNull();
    expect(container.querySelector(".ws-progress__title")?.textContent).toBe("Ждёт подтверждения");
    expect(container.querySelector(".ws-progress__blocked-reason")?.textContent).toContain(blockedRun.error);
    const blockedStep = container.querySelector(".ws-progress__step--blocked") as HTMLElement | null;
    expect(blockedStep, "шаг прогресса честно сообщает об ожидании подтверждения").not.toBeNull();
    expect(blockedStep!.textContent).toContain("Ждёт подтверждения");
    expect(blockedStep!.textContent).toContain(blockedRun.error);
    const activeSteps = [...container.querySelectorAll(".ws-progress__step--active")];
    expect(activeSteps.some((el) => el.textContent?.includes("Работает"))).toBe(false);
  });
});
