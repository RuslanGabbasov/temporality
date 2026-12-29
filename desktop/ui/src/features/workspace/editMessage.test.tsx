// @vitest-environment jsdom
/**
 * «Я не могу исправить сообщение в чате, чтобы перезапустить цикл разговора
 * с этого шага, как это сделано сейчас во всех харнесах.»
 *
 * Проверяется не наличие кнопки, а поведение: правка своего сообщения
 * перезапускает разговор именно с этого шага — всё, что было после него,
 * уходит из ленты, а ответ агента появляется заново.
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

function text(): string {
  return container.textContent ?? "";
}

function setValue(input: HTMLTextAreaElement | HTMLInputElement, value: string): void {
  const proto = input instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
  Object.getOwnPropertyDescriptor(proto, "value")?.set?.call(input, value);
  input.dispatchEvent(new Event("input", { bubbles: true }));
}

async function sendMessage(value: string): Promise<void> {
  const input = container.querySelector(".chat__input") as HTMLTextAreaElement;
  await act(async () => setValue(input, value));
  await settle();
  await act(async () => {
    (container.querySelector(".chat__send") as HTMLElement).click();
  });
  await settle();
}

function editButtons(): HTMLElement[] {
  return [...container.querySelectorAll(".msg__edit-start")] as HTMLElement[];
}

/** Кнопка правки на сообщении с этим текстом, а не первая попавшаяся. */
function editButtonFor(text: string): HTMLElement {
  const articles = [...container.querySelectorAll(".msg")] as HTMLElement[];
  const article = articles.find((node) => node.querySelector(".msg__body")?.textContent?.trim() === text);
  if (article === undefined) throw new Error(`сообщение не найдено в ленте: ${text}`);
  const button = article.querySelector(".msg__edit-start") as HTMLElement | null;
  if (button === null) throw new Error(`у сообщения нет кнопки правки: ${text}`);
  return button;
}

describe("правка сообщения и перезапуск разговора", () => {
  it("своё сообщение можно исправить, и разговор идёт с этого шага заново", async () => {
    await render();
    await openDialogTab();
    await sendMessage("первый вопрос");
    await sendMessage("второй вопрос");
    expect(text()).toContain("первый вопрос");
    expect(text()).toContain("второй вопрос");
    const agentAnswersBefore = [...container.querySelectorAll(".msg--agent")].length;

    // Правим ПЕРВОЕ из отправленных — значит, второй вопрос и ответы на него
    // уходят из активной ветки.
    await act(async () => {
      editButtonFor("первый вопрос").click();
    });
    await settle();
    const editor = container.querySelector(".msg__edit-input") as HTMLTextAreaElement;
    expect(editor, "редактор появился на месте сообщения").not.toBeNull();
    expect(editor.value).toBe("первый вопрос");

    await act(async () => setValue(editor, "исправленный вопрос"));
    await settle();
    await act(async () => {
      const save = [...container.querySelectorAll("button")].find(
        (button) => button.textContent?.trim() === "Сохранить и перезапустить",
      );
      (save as HTMLElement).click();
    });
    await settle();

    const feed = text();
    expect(feed).toContain("исправленный вопрос");
    // Разговор перезапущен с этого шага: второго вопроса в ленте больше нет.
    expect(feed).not.toContain("второй вопрос");
    // И агент ответил заново, а не промолчал.
    const agentAnswersAfter = [...container.querySelectorAll(".msg--agent")].length;
    expect(agentAnswersAfter).toBeGreaterThan(0);
    expect(agentAnswersAfter).not.toBe(agentAnswersBefore + 2);
  });

  it("правка отменяется и ничего не меняет", async () => {
    await render();
    await openDialogTab();
    await sendMessage("первый вопрос");
    await sendMessage("второй вопрос");

    await act(async () => {
      editButtonFor("первый вопрос").click();
    });
    await settle();
    const editor = container.querySelector(".msg__edit-input") as HTMLTextAreaElement;
    await act(async () => setValue(editor, "совсем другое"));
    await settle();
    await act(async () => {
      const cancel = [...container.querySelectorAll("button")].find((button) => button.textContent?.trim() === "Отмена");
      (cancel as HTMLElement).click();
    });
    await settle();

    expect(text()).toContain("первый вопрос");
    expect(text()).toContain("второй вопрос");
    expect(text()).not.toContain("совсем другое");
    expect(container.querySelector(".msg__edit-input")).toBeNull();
  });

  it("ответ агента исправить нельзя — кнопки правки на нём нет", async () => {
    await render();
    await openDialogTab();
    await sendMessage("вопрос");
    const buttons = editButtons();
    // Кнопка есть только на сообщениях человека.
    const userMessages = container.querySelectorAll(".msg--user").length;
    const agentMessages = container.querySelectorAll(".msg--agent").length;
    expect(agentMessages).toBeGreaterThan(0);
    expect(buttons.length).toBe(userMessages);
  });

  it("подсказка в редакторе говорит, что разговор пойдёт заново", async () => {
    await render();
    await openDialogTab();
    await sendMessage("вопрос");
    await act(async () => {
      editButtonFor("вопрос").click();
    });
    await settle();
    expect(text()).toContain("Разговор пойдёт заново с этого шага");
  });
});
