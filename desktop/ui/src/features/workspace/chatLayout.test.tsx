// @vitest-environment jsdom
/**
 * Диалог с агентом: ширина чата и разметка ответов.
 *
 * Две жалобы человека: «очень узкое окошко для чата» и «не поддерживается
 * рендер маркдауна».
 *
 * Ширина. Раньше доля чата была жёстко задана в css, и он получал треть
 * экрана, а рядом стояла панель изменений, в которой при каталоге без git
 * было одно извинение «изменения кода здесь показать не получится».
 * Теперь граница перетаскивается и запоминается, а если показывать в панели
 * нечего — чат занимает всю ширину.
 *
 * Разметка. Ответ агента приходит markdown-ом, а показывался как текст, и
 * «**Что произошло**» было видно вместе со звёздочками.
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

const RATIO_KEY = "temporality.desktop.workspace.chat-ratio";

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
    });
  }
}

async function render(folder?: string): Promise<void> {
  // Каталог сессии задаётся через хранилище окружения — так же, как это делает
  // приложение при выборе папки. Читается он один раз при монтировании,
  // поэтому задаём до рендера, а не после.
  if (folder !== undefined) {
    globalThis.localStorage?.setItem(
      "temporality.desktop.workspace.environment",
      JSON.stringify({ "wsess-sync": { folders: [folder], checkoutPath: folder } }),
    );
  }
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

describe("ширина диалога", () => {
  it("каталог без git не отнимает у чата пол-экрана", async () => {
    // «~/Projects/workspace» — обычная папка, git в ней нет.
    await render("~/Projects/workspace");
    const split = container.querySelector(".ws__split")!;
    expect(split.classList.contains("ws__split--full"), "чат занимает всю ширину").toBe(true);
    expect(container.querySelector(".ws__resizer"), "границы нет — делить нечего").toBeNull();
    // И панель с одним извинением не показывается: она скрыта, а не просто
    // сдвинута за край — читалки и поиск по странице её тоже не видят.
    const main = container.querySelector(".ws__split-main") as HTMLElement | null;
    expect(main === null || main.hidden, "панель изменений скрыта").toBe(true);
    // Чат при этом на месте и работает.
    expect(container.querySelector(".chat__input"), "написать агенту можно сразу").not.toBeNull();
  });

  it("там, где git есть, граница между панелями перетаскивается", async () => {
    await render("/Users/dev/Projects/backend");
    const resizer = container.querySelector(".ws__resizer");
    expect(resizer, "граница между изменениями и диалогом есть").not.toBeNull();
    expect(resizer!.getAttribute("role")).toBe("separator");

    const split = container.querySelector(".ws__split") as HTMLElement;
    const before = split.style.gridTemplateColumns;

    // Перетаскиваем границу: ширина чата должна измениться.
    await act(async () => {
      (resizer as HTMLElement).dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
    });
    await act(async () => {
      window.dispatchEvent(new PointerEvent("pointermove", { bubbles: true, clientX: 400 }));
    });
    await act(async () => {
      window.dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
    });
    await settle();

    const after = split.style.gridTemplateColumns;
    expect(after).not.toBe(before);
    // Положение запоминается — рабочее место настроено под человека.
    expect(globalThis.localStorage?.getItem(RATIO_KEY)).not.toBeNull();
  });

  it("запомненная ширина применяется при следующем открытии", async () => {
    globalThis.localStorage?.setItem(RATIO_KEY, "0.62");
    await render("/Users/dev/Projects/backend");
    const split = container.querySelector(".ws__split") as HTMLElement;
    expect(split.style.gridTemplateColumns).toContain("0.62fr");
  });

  it("двойной щелчок по границе возвращает ширину по умолчанию", async () => {
    globalThis.localStorage?.setItem(RATIO_KEY, "0.7");
    await render("/Users/dev/Projects/backend");
    const resizer = container.querySelector(".ws__resizer") as HTMLElement;
    await act(async () => {
      resizer.dispatchEvent(new MouseEvent("dblclick", { bubbles: true }));
    });
    await settle();
    expect(globalThis.localStorage?.getItem(RATIO_KEY)).toBe("0.48");
  });
});

describe("разметка в ответах агента", () => {
  it("ответ агента рисуется markdown-ом, а не текстом со звёздочками", async () => {
    await render("/Users/dev/Projects/backend");
    const input = container.querySelector(".chat__input") as HTMLTextAreaElement;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set?.call(input, "покажи разметку");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await settle();
    await act(async () => {
      (container.querySelector(".chat__send") as HTMLElement).click();
    });
    await settle();

    // Последний ответ агента — тот, что пришёл на только что отправленное
    // сообщение; первые в ленте — заранее засеянные, они без разметки.
    const blocks = [...container.querySelectorAll(".msg__markdown")];
    const markdown = blocks[blocks.length - 1];
    expect(markdown, "ответ агента размечен").not.toBeNull();
    expect(markdown!.querySelector("strong"), "жирный текст стал жирным").not.toBeNull();
    expect(markdown!.querySelector("code"), "код стал кодом").not.toBeNull();
    expect(markdown!.querySelector("li"), "список стал списком").not.toBeNull();
    // Главное: звёздочки больше не видны как текст.
    expect(text()).not.toContain("**");
  });

  it("своё сообщение человека показывается как набрано", async () => {
    await render("/Users/dev/Projects/backend");
    const input = container.querySelector(".chat__input") as HTMLTextAreaElement;
    const typed = "посмотри `*.ts` и --флаг в путь_с_подчёркиванием";
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set?.call(input, typed);
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await settle();
    await act(async () => {
      (container.querySelector(".chat__send") as HTMLElement).click();
    });
    await settle();

    const userBodies = [...container.querySelectorAll(".msg--user .msg__body")];
    const own = userBodies[userBodies.length - 1]!;
    // В набранном человеком не должно появиться ни курсива от подчёркиваний,
    // ни кода от обратных кавычек: он видит ровно то, что написал.
    expect(own.textContent).toBe(typed);
    expect(own.querySelector("em")).toBeNull();
    expect(own.querySelector("code")).toBeNull();
  });
});
