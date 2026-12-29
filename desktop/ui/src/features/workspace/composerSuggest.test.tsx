// @vitest-environment jsdom
/**
 * «Саггесты в диалоге работают плохо: выбор стрелками не работает, и Enter
 * сразу отправляет сообщение в чат вместо того, чтобы вставить текст
 * подсказки.»
 *
 * Проверяется поведение композера целиком: человек набирает `@`, видит
 * подсказки, ходит по ним стрелками и вставляет выбранное по Enter. Сообщение
 * при этом не уходит.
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
let sent: string[] = [];

const session = {
  id: "wsess-sync",
  title: "Подсказки в композере",
  created_at: "2026-12-20T10:00:00Z",
  updated_at: "2026-12-20T10:00:00Z",
  last_activity_at: "2026-12-27T10:00:00Z",
  links: [{ session_id: "wsess-sync", kind: "dialog", ref_id: "at-1", added_at: "2026-12-20T10:00:00Z" }],
} as unknown as WorkSession;

beforeEach(() => {
  globalThis.localStorage?.clear();
  setLocale("ru");
  sent = [];
  client = new MockDesktopClient();
  const original = client.invoke.bind(client);
  client.invoke = (async <T,>(cmd: string, args?: Record<string, unknown>): Promise<T> => {
    if (cmd === "send_message") {
      const cmd0 = (args?.cmd ?? {}) as { text?: string };
      sent.push(String(cmd0.text ?? ""));
    }
    return original<T>(cmd, args);
  }) as typeof client.invoke;
  setDesktopClient(client);
  // Каталоги сессии: именно они дают варианты подсказки на @ (§9.1). Два,
  // чтобы было по чему ходить стрелками.
  globalThis.localStorage?.setItem(
    "temporality.desktop.workspace.environment",
    JSON.stringify({
      "wsess-sync": {
        folders: ["/Users/dev/Projects/backend", "/Users/dev/Projects/frontend"],
        checkoutPath: "/Users/dev/Projects/backend",
      },
    }),
  );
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
  // Сессия открывается на «Обзоре» — диалог открываем вкладкой.
  const tab = [...container.querySelectorAll('[role="tab"]')].find((el) => el.textContent?.trim() === "Диалог");
  if (tab !== undefined) {
    await act(async () => (tab as HTMLElement).click());
    await settle();
  }
}

function input(): HTMLTextAreaElement {
  return container.querySelector(".chat__input") as HTMLTextAreaElement;
}

/** Набрать текст в поле ввода так, как это делает человек. */
async function type(text: string): Promise<void> {
  const el = input();
  await act(async () => {
    const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set;
    setter?.call(el, text);
    // Курсор ставится до события ввода: обработчик читает его из события и по
    // нему понимает, где человек набирает упоминание.
    el.focus();
    el.selectionStart = text.length;
    el.selectionEnd = text.length;
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await settle();
}

async function press(key: string, init: KeyboardEventInit = {}): Promise<void> {
  const el = input();
  await act(async () => {
    el.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, ...init }));
  });
  await settle();
}

function options(): HTMLElement[] {
  return [...container.querySelectorAll(".composer-suggest__item")] as HTMLElement[];
}

function activeLabel(): string {
  const active = container.querySelector('.composer-suggest__item[aria-selected="true"]');
  return active?.textContent ?? "";
}

describe("подсказки в композере диалога", () => {
  it("на @ появляется список вариантов, первый уже выбран", async () => {
    await render();
    await type("посмотри @");
    expect(options().length, "варианты каталогов показаны").toBeGreaterThan(0);
    expect(container.querySelector(".composer-suggest"), "список на экране").not.toBeNull();
    const first = options()[0]!;
    expect(first.getAttribute("aria-selected"), "первый вариант выбран сразу").toBe("true");
  });

  it("стрелки ходят по вариантам, а не двигают курсор в тексте", async () => {
    await render();
    await type("посмотри @");
    const first = activeLabel();
    await press("ArrowDown");
    const second = activeLabel();
    expect(second, "выбран следующий вариант").not.toBe(first);
    await press("ArrowUp");
    expect(activeLabel(), "стрелка вверх вернула предыдущий").toBe(first);
    expect(input().value, "текст при ходьбе по списку не меняется").toBe("посмотри @");
  });

  it("Enter вставляет подсказку и НЕ отправляет сообщение", async () => {
    await render();
    await type("посмотри @");
    const chosen = activeLabel();
    expect(chosen.length).toBeGreaterThan(0);

    await press("Enter");

    expect(sent, "сообщение не должно уходить в чат").toEqual([]);
    expect(input().value, "в поле вставлен выбранный вариант").toContain("@folder:");
    expect(input().value, "набранный текст до @ сохранён").toContain("посмотри");
    expect(container.querySelector(".composer-suggest"), "список закрылся после вставки").toBeNull();
  });

  it("Enter после вставки подсказки отправляет сообщение как обычно", async () => {
    await render();
    await type("посмотри @");
    await press("Enter");
    expect(sent).toEqual([]);

    await press("Enter");

    expect(sent.length, "теперь сообщение ушло").toBe(1);
    expect(sent[0]).toContain("@folder:");
  });

  it("Escape закрывает подсказку, и Enter снова отправляет", async () => {
    await render();
    await type("посмотри @");
    expect(container.querySelector(".composer-suggest")).not.toBeNull();

    await press("Escape");
    expect(container.querySelector(".composer-suggest"), "список закрыт по Escape").toBeNull();
    expect(input().value, "текст при этом не изменился").toBe("посмотри @");

    await press("Enter");
    expect(sent.length, "после Escape Enter отправляет сообщение").toBe(1);
  });

  it("Tab тоже вставляет подсказку", async () => {
    await render();
    await type("@");
    await press("Tab");
    expect(sent, "Tab не отправляет сообщение").toEqual([]);
    expect(input().value).toContain("@folder:");
  });

  it("без @ подсказок нет и Enter отправляет сразу", async () => {
    await render();
    await type("обычное сообщение");
    expect(container.querySelector(".composer-suggest"), "подсказок нет").toBeNull();
    await press("Enter");
    expect(sent).toEqual(["обычное сообщение"]);
  });

  it("выбор мышью вставляет вариант так же, как Enter", async () => {
    await render();
    await type("посмотри @");
    const second = options()[1]!;
    await act(async () => second.click());
    await settle();
    expect(sent, "клик по варианту не отправляет сообщение").toEqual([]);
    expect(input().value).toContain("@folder:");
  });
});
