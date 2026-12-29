// @vitest-environment jsdom
/**
 * Лента диалога с агентом.
 *
 * Регрессия, ради которой это написано: человек видел своё сообщение и ответ
 * агента ДВАЖДЫ — «вначале было дублирование моего сообщения, потом осталось
 * одно». Причина: ответ добавлялся в ленту сразу после отправки и одновременно
 * приходил из истории сервера, когда лента узнавала о сообщении из событий
 * журнала. Гонка между двумя путями давала дубль.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";
import { setLocale } from "../../i18n";
import { SessionWorkspace } from "./SessionWorkspace";
import type { WorkSession } from "../../api/types";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
Element.prototype.scrollIntoView = Element.prototype.scrollIntoView ?? (() => undefined);

let client: MockDesktopClient;
let root: Root;
let container: HTMLElement;

const session = {
  id: "wsess-sync",
  title: "Тикет #1842",
  created_at: "2026-12-20T10:00:00Z",
  updated_at: "2026-12-20T10:00:00Z",
  last_activity_at: "2026-12-27T10:00:00Z",
  links: [{ session_id: "wsess-sync", kind: "dialog", ref_id: "at-1", added_at: "2026-12-20T10:00:00Z" }],
} as unknown as WorkSession;

beforeEach(() => {
  globalThis.localStorage?.clear();
  setLocale("ru");
  client = new MockDesktopClient();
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
    }
);
  }
}

/** Сессия открывается на «Обзоре» (§4.2 ТЗ) — диалог открываем вкладкой. */
async function openDialogTab(): Promise<void> {
  const tab = [...container.querySelectorAll('[role="tab"]')].find(
    (el) => el.textContent?.trim() === "Диалог",
  );
  if (tab !== undefined) {
    await act(async () => (tab as HTMLElement).click());
    await settle();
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
}

async function send(value: string): Promise<void> {
  const input = container.querySelector(".chat__input") as HTMLTextAreaElement;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set?.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await settle();
  await act(async () => {
    (container.querySelector(".chat__send") as HTMLElement).click();
  });
  await settle();
}

function bodies(): string[] {
  return [...container.querySelectorAll(".msg__body")].map((node) => node.textContent?.trim() ?? "");
}

describe("лента диалога", () => {
  it("сообщение и ответ не дублируются, сколько бы раз лента ни перечиталась", async () => {
    await render();
    await openDialogTab();
    await send("один вопрос");
    const afterFirst = bodies();
    expect(afterFirst.filter((text) => text === "один вопрос")).toHaveLength(1);

    await send("второй вопрос");
    const afterSecond = bodies();
    expect(afterSecond.filter((text) => text === "один вопрос")).toHaveLength(1);
    expect(afterSecond.filter((text) => text === "второй вопрос")).toHaveLength(1);

    // Каждый ответ агента встречается ровно один раз.
    const answers = afterSecond.filter((text) => text.startsWith("Принял:"));
    expect(new Set(answers).size, "одинаковых ответов-дублей в ленте быть не должно").toBe(answers.length);
  });

  it("ключи сообщений в ленте уникальны", async () => {
    await render();
    await openDialogTab();
    await send("вопрос");
    await send("ещё вопрос");
    const articles = [...container.querySelectorAll(".msg")];
    expect(articles.length).toBeGreaterThan(2);
    // React предупреждает о неуникальных ключах; здесь проверяем, что в ленте
    // нет двух сообщений с одинаковым текстом подряд — внешний признак дубля.
    const texts = bodies();
    for (let i = 1; i < texts.length; i += 1) {
      expect(texts[i] === texts[i - 1] && texts[i] !== "", `сообщение продублировано: ${texts[i]}`).toBe(false);
    }
  });
});
